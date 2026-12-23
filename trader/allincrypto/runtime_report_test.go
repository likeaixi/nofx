package allincrypto

import (
	"errors"
	"nofx/store"
	"strings"
	"testing"
	"time"
)

func TestRuntimeReportCadenceSurvivesRestartWithoutOrders(t *testing.T) {
	r, v, src, _ := setup(t)
	if err := r.RecordRuntimeStatus(nil, false); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(r.db, r.id, r.account, src, v, v)
	if err != nil {
		t.Fatal(err)
	}
	restarted.now = r.now
	v.now = v.now.Add(14 * time.Minute)
	if err := restarted.RecordRuntimeStatus(nil, false); err != nil {
		t.Fatal(err)
	}
	var count int64
	r.db.Model(&store.DecisionRecordDB{}).Count(&count)
	if count != 1 {
		t.Fatalf("duplicate status before 15 minutes: %d", count)
	}
	v.now = v.now.Add(time.Minute)
	if err := restarted.RecordRuntimeStatus(nil, false); err != nil {
		t.Fatal(err)
	}
	var rows []store.DecisionRecordDB
	r.db.Order("id").Find(&rows)
	if len(rows) != 2 || !rows[1].Success || rows[1].CycleNumber != 2 {
		t.Fatalf("missing periodic status: %+v", rows)
	}
	if !strings.Contains(rows[1].ExecutionLog, "15 分钟") {
		t.Fatal(rows[1].ExecutionLog)
	}
	if len(v.orders) != 0 {
		t.Fatal("status reporting submitted an order")
	}
}

func TestRuntimeReportShowsFailureRecoveryAndDraining(t *testing.T) {
	r, v, _, _ := setup(t)
	if err := r.RecordRuntimeStatus(errors.New("lead data HTTP 429"), false); err != nil {
		t.Fatal(err)
	}
	var row store.DecisionRecordDB
	r.db.Order("id desc").First(&row)
	if row.Success || !strings.Contains(row.ErrorMessage, "429") {
		t.Fatalf("failure hidden: %+v", row)
	}
	v.now = v.now.Add(15 * time.Minute)
	if err := r.RecordRuntimeStatus(nil, false); err != nil {
		t.Fatal(err)
	}
	row = store.DecisionRecordDB{}
	r.db.Order("id desc").First(&row)
	if !row.Success || row.ErrorMessage != "" {
		t.Fatalf("recovery not shown: %+v", row)
	}
	v.now = v.now.Add(15 * time.Minute)
	if err := r.RecordRuntimeStatus(nil, true); err != nil {
		t.Fatal(err)
	}
	row = store.DecisionRecordDB{}
	r.db.Order("id desc").First(&row)
	if !strings.Contains(row.ExecutionLog, "停止中") {
		t.Fatal(row.ExecutionLog)
	}
}

func TestRuntimeReportUsesGenericCopyTitle(t *testing.T) {
	r, _, _, _ := setup(t)
	r.StrategyName = "自定义跟单"
	r.SourceID = "123"
	if err := r.RecordRuntimeStatus(nil, false); err != nil {
		t.Fatal(err)
	}
	var row store.DecisionRecordDB
	if err := r.db.Order("id desc").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(row.ExecutionLog, "策略名称：自定义跟单") || !strings.Contains(row.ExecutionLog, "跟单来源：123") {
		t.Fatal("missing configured identity", row.ExecutionLog)
	}
	if !strings.Contains(row.ExecutionLog, "跟单 · 15 分钟运行日志（固定规则）") || strings.Contains(row.ExecutionLog, "AllinCrypto ·") {
		t.Fatal("hardcoded source title", row.ExecutionLog)
	}
}

func TestReportWithoutGlobalBaselineSeparatesReconciliation(t *testing.T) {
	r, v, src, add := setup(t)
	s, err := r.load()
	if err != nil {
		t.Fatal(err)
	}
	save := func(p *pending, reason string, ok bool) {
		t.Helper()
		if err := r.save(s, nil, r.record(p, reason, ok)); err != nil {
			t.Fatal(err)
		}
	}
	old := src.events[0]
	old.Symbol = "OLDUSDT"
	save(&pending{Event: old}, "previous period", true)
	var prev store.DecisionRecordDB
	if err := r.db.Last(&prev).Error; err != nil {
		t.Fatal(err)
	}
	s.PeriodDecisionFloor = prev.ID
	e := src.events[0]
	e.Symbol = "ETHUSDT"
	e.PositionSide = "SHORT"
	e.Side = "SELL"
	p := &pending{Event: e, Symbol: e.Symbol, Notional: e.ExecutedQty}
	save(p, "intermediate", true)
	save(p, "quantity outside target market size limits", false)
	add("SELL", "5")
	btc := src.events[1]
	btc.PositionSide = "SHORT"
	save(&pending{Event: btc, Symbol: btc.Symbol}, "unable to establish lead position from a verified flat boundary: no verified flat boundary for lead position", false)
	save(&pending{Symbol: e.Symbol}, "exchange confirmed flat with no open orders", true)
	if err := r.RecordRuntimeStatus(nil, false); err != nil {
		t.Fatal(err)
	}
	var row store.DecisionRecordDB
	if err := r.db.Last(&row).Error; err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"无全组合零仓位基线", "BTCUSDT SHORT SELL", "ETHUSDT SHORT SELL", "开仓/加仓", "成交价 100", "成交量 5", "未找到该合约同方向", "折算名义金额 99", "exchange confirmed flat"} {
		if !strings.Contains(row.ExecutionLog, want) {
			t.Fatalf("missing %s: %s", want, row.ExecutionLog)
		}
	}
	if strings.Count(row.ExecutionLog, "源信号：") != 2 || strings.Contains(row.ExecutionLog, "OLDUSDT") || strings.Contains(row.ExecutionLog, "intermediate") || len(v.orders) > 0 {
		t.Fatal(row.ExecutionLog)
	}
}
