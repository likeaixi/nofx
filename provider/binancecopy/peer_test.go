package binancecopy

import (
	"github.com/shopspring/decimal"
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
