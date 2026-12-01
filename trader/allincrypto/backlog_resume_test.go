package allincrypto

import (
	"context"
	"errors"
	"nofx/provider/binancecopy"
	"testing"
	"time"
)

type countedLedgerFeed struct {
	*ledgerSourceFixture
	snapshots int
	failPoll  bool
}

func (f *countedLedgerFeed) Snapshot(ctx context.Context, anchor string) (binancecopy.Snapshot, error) {
	f.snapshots++
	if f.failPoll {
		return binancecopy.Snapshot{}, errors.New("source temporarily unavailable")
	}
	return f.sourceFixture.Snapshot(ctx, anchor)
}

func TestReconciledStopContinuesVerifiedBacklog(t *testing.T) {
	for _, mode := range []string{"resume", "source failure", "stopping"} {
		t.Run(mode, func(t *testing.T) {
			r, v, src, add := setup(t)
			feed := &countedLedgerFeed{ledgerSourceFixture: &ledgerSourceFixture{sourceFixture: src}}
			r.source = feed
			r.ConfirmedSourceBaseline = time.UnixMilli(src.events[0].OrderTime - 1)
			ctx := context.Background()
			if err := r.Poll(ctx); err != nil {
				t.Fatal(err)
			}
			add("BUY", "10")
			if err := r.Poll(ctx); err != nil {
				t.Fatal(err)
			}
			add("SELL", "54.5")
			add("SELL", "54.5")
			v.ignoreCancel = true
			if err := r.Poll(ctx); err == nil || v.held.String() != "1" {
				t.Fatal("expected first reduction awaiting cancellation", v.held, err)
			}
			if resumed, err := r.ReconcileAndContinue(ctx); err == nil || resumed || v.held.String() != "1" {
				t.Fatal("continued before previous stop was final")
			}
			if mode == "source failure" {
				feed.failPoll = true
				if err := r.Poll(ctx); err == nil {
					t.Fatal("expected source failure")
				}
			}
			if mode == "stopping" {
				r.Stopping = func() bool { return true }
			}
			calls := feed.snapshots
			v.ignoreCancel = false
			resumed, err := r.ReconcileAndContinue(ctx)
			if err != nil || resumed != (mode == "resume") || v.held.IsZero() != (mode == "resume") || calls != feed.snapshots {
				t.Fatal("unexpected continuation", resumed, err, v.held, feed.snapshots, calls)
			}
			n := len(v.orders)
			if _, err = r.ReconcileAndContinue(ctx); err != nil || len(v.orders) != n {
				t.Fatal("replayed signal", err)
			}
		})
	}
}
