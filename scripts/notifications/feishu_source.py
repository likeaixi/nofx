"""Forward new AllinCrypto source fills from the production SQLite journal."""
import hashlib
import json
import logging
import os
import sqlite3
import time
import urllib.request
from datetime import datetime, timedelta, timezone
from decimal import Decimal, InvalidOperation
from pathlib import Path

SOURCE = "5075281354358777856"
ZONE = timezone(timedelta(hours=8))
QUERY = """
SELECT l.rowid, l.key, l.event_json, l.before, l.after, l.order_update_time,
       COALESCE(p.source_id, json_extract(c.body, '$.SourceID'), '') AS source,
       COALESCE(json_extract(p.body, '$.Baseline'), json_extract(c.body, '$.Baseline'), 0)
FROM allincrypto_source_ledger l
LEFT JOIN allincrypto_checkpoints c ON c.trader_id = l.trader_id
LEFT JOIN allincrypto_periods p ON p.id = l.trader_id
WHERE l.rowid > ?
ORDER BY l.rowid LIMIT 100
"""


def post(path, payload, token=None):
    headers = {"Content-Type": "application/json"}
    if token:
        headers["Authorization"] = "Bearer " + token
    req = urllib.request.Request("https://open.feishu.cn/open-apis/" + path,
                                 json.dumps(payload).encode(), headers)
    with urllib.request.urlopen(req, timeout=12) as response:
        result = json.load(response)
    if result.get("code") != 0:
        raise RuntimeError(f"Feishu API code {result.get('code')}")
    return result


def source_equity():
    url = ("https://www.binance.com/bapi/futures/v1/friendly/future/copy-trade/"
           "lead-portfolio/detail?portfolioId=" + SOURCE)
    req = urllib.request.Request(url, headers={"clienttype": "web", "User-Agent": "Mozilla/5.0",
        "Referer": "https://www.binance.com/en/copy-trading/lead-details/" + SOURCE})
    try:
        with urllib.request.urlopen(req, timeout=6) as response:
            result = json.load(response, parse_float=Decimal)
        data = result.get("data")
        if (result.get("code") == "000000" and result.get("success") is True
                and isinstance(data, dict) and str(data.get("leadPortfolioId")) == SOURCE
                and data.get("initInvestAsset") == "USDT" and data.get("futuresType") == "UM"
                and data.get("status") == "ACTIVE"):
            balance = Decimal(str(data.get("marginBalance")))
            if balance.is_finite() and balance > 0:
                return balance
    except (OSError, ValueError, InvalidOperation):
        pass
    return None


def message(raw, before, after, stamp, equity=None):
    event = json.loads(raw)
    old, new = Decimal(before), Decimal(after)
    action = ("开仓" if old == 0 else "加仓") if new > old else ("平仓" if new == 0 else "减仓")
    qty = Decimal(str(event["ExecutedQty"]))
    value = qty * Decimal(str(event["AvgPrice"]))
    base = new if new > old else old
    label = "占调整后" if new > old else "占调整前"
    share = f"{qty * 100 / base:.2f}%"
    fund_share = f"占当前权益 {value * 100 / equity:.2f}%" if equity else "权益暂不可用"
    side = {"LONG": "多", "SHORT": "空"}[event["PositionSide"]]
    when = datetime.fromtimestamp(stamp / 1000, ZONE).strftime("%Y-%m-%d %H:%M:%S")
    icon = {"开仓": "🆕", "加仓": "➕", "减仓": "➖", "平仓": "🏁"}[action]
    unit = event.get("BaseAsset") or event["Symbol"].removesuffix("USDT")
    prices = event.get("SourcePrices") or {}
    entry = ""
    if prices and Decimal(str(prices["Average"])) > 0:
        first = Decimal(str(prices["First"]))
        average = Decimal(str(prices["Average"])).quantize(Decimal("1e-12")).normalize()
        label_avg = "平仓前均价" if new == 0 else "持仓均价"
        entry = f"首次开仓价 {first:,f} · {label_avg} {average:,f} USDT\n"
    return (f"{icon} 熬鹰 · {event['Symbol']}｜{side}单{action}\n"
            f"成交 {qty:,f} {unit} × {Decimal(str(event['AvgPrice'])):,f} USDT\n"
            f"{entry}"
            f"名义额 {value:,.2f} USDT · {fund_share}\n"
            f"仓位 {old:,f} → {new:,f} {unit} · {label} {share}\n"
            f"🕒 {when} 北京时间")


def run():
    chat = os.environ["FEISHU_CHAT_ID"]
    hook = os.environ.get("FEISHU_HOOK_KEY")
    ledger = sqlite3.connect(Path(os.environ["SOURCE_DB"]).resolve().as_uri() + "?mode=ro", uri=True)
    state = sqlite3.connect("notification-state.sqlite")
    state.execute("CREATE TABLE IF NOT EXISTS cursor (chat TEXT PRIMARY KEY, seq INTEGER, since INTEGER)")
    state.execute("CREATE TABLE IF NOT EXISTS sent (id TEXT PRIMARY KEY)")
    latest, = ledger.execute("SELECT COALESCE(MAX(rowid),0) FROM allincrypto_source_ledger").fetchone()
    state.execute("INSERT OR IGNORE INTO cursor VALUES (?,?,?)", (chat, latest, int(time.time()*1000)))
    state.commit()
    logging.info("Watching verified source fills")
    token, expires = None, 0
    while True:
        seq, since = state.execute("SELECT seq,since FROM cursor WHERE chat=?", (chat,)).fetchone()
        rows = ledger.execute(QUERY, (seq,)).fetchall()
        for seq, key, raw, before, after, stamp, source, baseline in rows:
            ident = hashlib.sha256(f"{chat}/{SOURCE}/{key}".encode()).hexdigest()[:48]
            if source == SOURCE and stamp > max(since, baseline) and not state.execute(
                    "SELECT 1 FROM sent WHERE id=?", (ident,)).fetchone():
                body = message(raw, before, after, stamp, source_equity())
                if hook:
                    post("bot/v2/hook/" + hook, {"msg_type": "text", "content": {"text": body}})
                else:
                    if time.monotonic() >= expires:
                        auth = post("auth/v3/tenant_access_token/internal", {
                            "app_id": os.environ["FEISHU_APP_ID"], "app_secret": os.environ["FEISHU_APP_SECRET"]})
                        token = auth["tenant_access_token"]
                        expires = time.monotonic() + auth["expire"] - 60
                    post("im/v1/messages?receive_id_type=chat_id", {
                        "receive_id": chat, "msg_type": "text", "uuid": ident,
                        "content": json.dumps({"text": body}, ensure_ascii=False)
                    }, token)
                state.execute("INSERT INTO sent VALUES (?)", (ident,))
            state.execute("UPDATE cursor SET seq=? WHERE chat=?", (seq, chat))
            state.commit()
        if len(rows) < 100:
            time.sleep(5)


if __name__ == "__main__":
    logging.basicConfig(level=logging.INFO)
    run()
