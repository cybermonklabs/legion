package daemon

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheDaemonAsksOnceToCloseAMergedIssueWhoseCheckHasNoPass(t *testing.T) {
	t.Parallel()
	declared := time.Now().UTC().Truncate(time.Microsecond)
	deadline := declared.Add(time.Hour)
	r := newCwRig(t, declared)
	m := &cwArchitect{name: "ledger", check: "ledger-smoke", pull: 42, merge: fmt.Sprintf("%040x", 1000)}
	r.openIssues(m)
	r.startDaemonSide(m)
	r.deliverTheirWork(m)
	r.declare(t, m, deadline)
	r.handle(t, m.token, supervise.StreamTurnEnd{Claim: m.token, Generation: m.generation})
	r.fullRead(t, m, "after the declaration")

	since := func(at time.Time) string { return "T0+" + at.Sub(declared).String() }
	var queued []string
	for _, checkpoint := range []struct {
		name string
		at   time.Time
	}{
		{"at the deadline", deadline},
		{"at the next controller tick", declared.Add(firstControllerTick + time.Hour)},
		{"at twice the deadline", declared.Add(2 * time.Hour)},
		{"at three times the deadline", declared.Add(3 * time.Hour)},
	} {
		r.at(checkpoint.at)
		refused := slices.ContainsFunc(r.asksOf(m.issue), func(ask cwAsk) bool { return ask.answer == "CLOSE_CHECK_PENDING" })
		r.fullRead(t, m, checkpoint.name)
		var rows int
		if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = $2`,
			m.issue, string(record.OutboxKindDispatchStatus)).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if refused && rows != 0 {
			queued = append(queued, since(checkpoint.at))
		}
		r.sweep(t)
		r.stillOpenForItsCheck(t, m, checkpoint.name)
	}

	asks, refusedAt := r.asksOf(m.issue), -1
	for i, ask := range asks {
		if ask.answer == "CLOSE_CHECK_PENDING" {
			refusedAt = i
			break
		}
	}
	if refusedAt < 0 {
		t.Fatalf("the daemon asked to close %s %d times with the answers %v, want Dispatch to refuse one with CLOSE_CHECK_PENDING", m.issue, len(asks), asks)
	}
	var again, told []string
	for _, ask := range asks[refusedAt+1:] {
		again = append(again, since(ask.at)+" "+ask.answer)
	}
	for _, at := range r.closeRefusedTo(m) {
		told = append(told, since(at))
	}
	if len(again) != 0 || len(told) > 1 {
		t.Fatalf("after Dispatch refused the close of %s with CLOSE_CHECK_PENDING at %s, the reads at %v queued a new close, "+
			"asked %d more times to close it (%v) and told its architect %d close-refusals (%v); want no new close and at most one close-refusal while the cause is unchanged",
			m.issue, since(asks[refusedAt].at), queued, len(again), again, len(told), told)
	}
}
