package allincrypto

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"nofx/provider/binancecopy"
	"nofx/store"
)

// RecordRuntimeStatus uses the existing decision feed, independently of trade
// events. The checkpoint and log share a transaction so restarts do not create
// duplicate heartbeats or suppress a report whose write failed.
// Call after a source poll, or after a drain cycle with stopping=true.
func (r *Runner) RecordRuntimeStatus(checkErr error, stopping bool) error {
	s, err := r.load()
	if err != nil {
		return err
	}
	now := r.now().UTC()
	if !s.LastRuntimeReportAt.IsZero() && now.Sub(s.LastRuntimeReportAt) < 15*time.Minute {
		return nil
	}
	if checkErr == nil && s.SourceFault != "" {
		checkErr = errors.New(s.SourceFault)
	}
	waiting := len(s.Waiting)
	if s.Pending != nil {
		waiting++
	}
	status := "轮询检查通过；跟单执行结果以最近信号记录为准"
	if waiting > 0 {
		status = "订单对账处理中，等待确认后继续跟单"
	}
	if stopping {
		status = "停止中，仅核对已有订单和止损，不接收新信号"
	}
	if checkErr != nil {
		status = "检查异常，暂不执行新跟单，等待后续检查恢复"
	}
	name := strings.TrimSpace(r.StrategyName)
	if name == "" {
		name = "跟单策略"
	}
	logs := []string{
		"跟单 · 15 分钟运行日志（固定规则）",
		"策略名称：" + name,
		"本次检查：" + now.Format(time.RFC3339),
		"跟单来源：" + r.sourceID(),
		"跟单周期：" + s.PeriodID,
		"运行状态：" + status,
		fmt.Sprintf("固定规则：%d 倍杠杆；实际成交均价反向 %d%% 止损", r.leverage(), store.AllinCryptoStopPercent),
		fmt.Sprintf("已记录跟单持仓：%d；待处理订单流程：%d", len(s.Positions), waiting),
		"检查频率：带单信号每 1 分钟；订单和止损每 5 秒。交易事件仍实时单独记录。",
	}
	if s.LedgerBaseline > 0 {
		logs = append(logs, "源仓位零基线（用户确认）："+time.UnixMilli(s.LedgerBaseline).UTC().Format(time.RFC3339))
		keys := make([]string, 0, len(s.Lead))
		for key := range s.Lead {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			line := fmt.Sprintf("源账本仓位：%s = %s（非机器人实际持仓）", key, s.Lead[key])
			if s.Lead[key].IsPositive() {
				if prices := s.LeadPrices[key]; prices.Average.IsPositive() {
					line += fmt.Sprintf("；首次开仓价 %s；持仓均价 %s", prices.First, prices.Average.Round(12))
				} else {
					line += "；开仓价暂不可用"
				}
			}
			logs = append(logs, line)
		}
	} else {
		logs = append(logs, "无全组合零仓位基线，按合约和方向核验历史平仓。未核实的仓位不按零计算，成交价不代表持仓均价。")
		keys := make([]string, 0, len(s.Lead))
		for k := range s.Lead {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			logs = append(logs, fmt.Sprintf("源仓位推算：%s = %s（非机器人实际持仓）", k, s.Lead[k]))
		}
	}
	recent, err := r.recentCopyActivity(s)
	if err != nil {
		return err
	}
	logs = append(logs, recent...)
	message := ""
	if checkErr != nil {
		message = checkErr.Error()
		logs = append(logs, "异常原因："+message)
	}
	detail, _ := json.Marshal(map[string]any{"type": "allincrypto_runtime_status", "checked_at": now, "stopping": stopping, "tracked_positions": len(s.Positions), "pending_workflows": waiting, "error": message})
	rec := &store.DecisionRecord{
		TraderID: r.id, Timestamp: now, Success: checkErr == nil, ErrorMessage: message,
		DecisionJSON: string(detail), ExecutionLog: logs,
		Decisions: []store.DecisionAction{{Action: "wait", Symbol: "", Reasoning: status, Success: checkErr == nil, Error: message, Timestamp: now}},
	}
	s.LastRuntimeReportAt = now
	return r.save(s, nil, rec)
}

// A single source fill may have several execution steps. Only show its latest
// result. Local reconciliation has no source fill and belongs on a separate line.
func (r *Runner) recentCopyActivity(s *state) ([]string, error) {
	var rows []store.DecisionRecordDB
	err := r.db.Select("timestamp, decisions, decision_json").
		Where("trader_id = ? AND id > ? AND decisions LIKE ?", r.id, s.PeriodDecisionFloor, `%"action":"allincrypto"%`).
		Order("id desc").Limit(64).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	var logs []string
	seen := map[string]bool{}
	for i, row := range rows {
		var p pending
		var actions []store.DecisionAction
		if json.Unmarshal([]byte(row.DecisionJSON), &p) != nil || json.Unmarshal([]byte(row.Decisions), &actions) != nil || len(actions) == 0 {
			continue
		}
		a := actions[0]
		e := p.Event
		if !isSourceTrade(e) {
			if i == 0 {
				logs = append(logs, fmt.Sprintf("最近跟单操作（%s）：%s %s", row.Timestamp.UTC().Format(time.RFC3339), a.Symbol, a.Reasoning))
			}
			continue
		}
		if seen[e.Key()] {
			continue
		}
		seen[e.Key()] = true
		result := "已记录"
		if a.Skipped {
			result = "跳过或未完成"
		} else if a.Reasoning == "followed source fill" {
			result = "已跟单"
		}
		reason := a.Reasoning
		if reason == "" {
			reason = a.SkipReason
		}
		switch {
		case reason == "target position or pending orders conflict with tracked exposure":
			reason = "目标交易所持仓数量或挂单数与机器人记录不一致"
		case reason == "followed source fill":
			reason = "已完成本笔跟单"
		case strings.Contains(reason, "no verified flat boundary"):
			reason = "未找到该合约同方向的历史全平记录，无法核实源仓位"
		case reason == "quantity outside target market size limits":
			reason = "折算后不符合交易所数量或名义金额限制"
			if p.Notional.IsPositive() {
				reason += fmt.Sprintf("（折算名义金额 %s）", p.Notional.Round(6))
			}
		}
		target := p.Symbol
		if target == "" {
			target = "未核实映射"
		}
		logs = append(logs, fmt.Sprintf("%s；目标交易所（当前配置）：%s；目标合约：%s；跟单结果（%s）：%s；原因：%s",
			sourceTradeLine(e), r.venue.Venue(), target, row.Timestamp.UTC().Format(time.RFC3339), result, reason))
		if len(seen) == 3 {
			break
		}
	}
	return logs, nil
}

func isSourceTrade(e binancecopy.Event) bool {
	return e.Symbol != "" && e.OrderUpdateTime > 0 && e.ExecutedQty.IsPositive() && e.AvgPrice.IsPositive()
}

func sourceTradeLine(e binancecopy.Event) string {
	kind := "方向未核实"
	if (e.PositionSide == "LONG" || e.PositionSide == "SHORT") && (e.Side == "BUY" || e.Side == "SELL") {
		kind = "减仓/平仓"
		if e.Opening() {
			kind = "开仓/加仓"
		}
	}
	return fmt.Sprintf("源信号：%s %s %s（%s）；成交价 %s；成交量 %s；订单更新时间 %s", e.Symbol, e.PositionSide, e.Side, kind, e.AvgPrice, e.ExecutedQty, time.UnixMilli(e.OrderUpdateTime).UTC().Format(time.RFC3339))
}
