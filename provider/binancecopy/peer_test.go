package binancecopy

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/shopspring/decimal"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSameMillisecondPeerIdentity(t *testing.T) {
	a := Event{Symbol: "NVDAUSDT", Side: "SELL", PositionSide: "LONG", OrderTime: 1796002404761, OrderUpdateTime: 1796002404761, ExecutedQty: decimal.NewFromInt(1500), AvgPrice: decimal.RequireFromString("150.3402104")}
	b := a
	b.AvgPrice = decimal.RequireFromString("150.3898164")
	batch := []Event{b, a}
	if err := identifyPagePeers(batch); err != nil {
		t.Fatal(err)
	}
	if batch[1].Fingerprint() != a.Fingerprint() || batch[0].Key() == batch[1].Key() {
		t.Fatal("legacy anchor lost or colliding peers")
	}
	replay := []Event{a, b}
	if err := identifyPagePeers(replay); err != nil || replay[0].Fingerprint() != batch[1].Fingerprint() || replay[1].Fingerprint() != batch[0].Fingerprint() {
		t.Fatal("reordered page changed identity")
	}
	if identifyPagePeers([]Event{a, a}) == nil {
		t.Fatal("accepted indistinguishable rows")
	}
}

func TestLimitOrderPeersWithDistinctUpdateTimes(t *testing.T) {
	earlier := Event{Symbol: "1000PEPEUSDT", Side: "SELL", PositionSide: "LONG", OrderTime: 1796105452532, OrderUpdateTime: 1796105454015, ExecutedQty: decimal.NewFromInt(9186), AvgPrice: decimal.RequireFromString("0.0037436")}
	later := earlier
	later.OrderUpdateTime = 1796105454243
	later.ExecutedQty = decimal.NewFromInt(7833)
	later.AvgPrice = decimal.RequireFromString("0.0037447")
	page := []Event{later, earlier}
	if err := identifyPagePeers(page); err != nil {
		t.Fatal(err)
	}
	if page[1].Key() != earlier.Key() || page[0].Key() == page[1].Key() {
		t.Fatal("overwrote earlier fill")
	}
	replay := []Event{earlier, later}
	if err := identifyPagePeers(replay); err != nil || replay[1].Fingerprint() != page[0].Fingerprint() {
		t.Fatal("unstable replay")
	}
	later.OrderUpdateTime = earlier.OrderUpdateTime
	later.AvgPrice = earlier.AvgPrice
	if err := identifyPagePeers([]Event{earlier, later}); err != nil {
		t.Fatal(err)
	}
}

func TestLimitPeersAcrossPagesKeepKeysOnNextPoll(t *testing.T) {
	const a = `{"symbol":"1000PEPEUSDT","baseAsset":"1000PEPE","quoteAsset":"USDT","side":"SELL","positionSide":"LONG","executedQty":9186,"avgPrice":0.0037436,"orderTime":10,"orderUpdateTime":15}`
	const b = `{"symbol":"1000PEPEUSDT","baseAsset":"1000PEPE","quoteAsset":"USDT","side":"SELL","positionSide":"LONG","executedQty":7833,"avgPrice":0.0037447,"orderTime":10,"orderUpdateTime":17}`
	const older = `{"symbol":"BTCUSDT","baseAsset":"BTC","quoteAsset":"USDT","side":"BUY","positionSide":"LONG","executedQty":1,"avgPrice":100,"orderTime":8,"orderUpdateTime":8}`
	const newest = `{"symbol":"BTCUSDT","baseAsset":"BTC","quoteAsset":"USDT","side":"BUY","positionSide":"LONG","executedQty":1,"avgPrice":100,"orderTime":20,"orderUpdateTime":20}`
	shifted := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ PageNumber int }
		_ = json.NewDecoder(r.Body).Decode(&q)
		pages := [][]string{{b, a}, {older}}
		if shifted {
			pages = [][]string{{newest, b}, {a, older}}
		}
		fmt.Fprintf(w, `{"code":"000000","success":true,"data":{"list":[%s]}}`, strings.Join(pages[q.PageNumber-1], ","))
	}))
	defer srv.Close()
	c := Client{BaseURL: srv.URL, HTTP: srv.Client(), PageSize: 2}
	s, err := c.HistorySince(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	shifted = true
	next, err := c.Snapshot(context.Background(), s.Head)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]string{}
	for _, e := range s.Events {
		known[e.Key()] = e.Fingerprint()
	}
	var peers int
	for _, e := range next.Events {
		if e.Symbol == "1000PEPEUSDT" {
			peers++
			if known[e.Key()] != e.Fingerprint() {
				t.Fatal("identity changed after page shifted")
			}
		}
	}
	if peers != 2 {
		t.Fatal("missing PEPE fills", peers)
	}
}
