package daemon

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A second close of a claim the first close ended changes nothing anyone sees (AgentsDeleteFinish's
// ruling of 2026-12-16 on the repeat close, under R42's three claim states, which leave no state to
// say a claim was closed already): the issue_close row run again finishes, and the stored claim,
// the outbox and the notices published are as the first close left them. The control is the first
// close itself, from a running claim, which changes the stored claim, so each comparison below can
// fail.
func TestASecondIssueCloseOfAnEndedClaimChangesNothingAnyoneSees(t *testing.T) {
	t.Parallel()
	r := newPodStopRig(t, podIssueRecord(), true)
	ctx := context.Background()
	token := mustClaimToken(t, pauseIssue, claim.RoleTester)
	machine, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: pauseIssue, Issue: pauseIssue,
		Role: claim.RoleTester, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the tester: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, From: supervise.AskedLaunch(), Exempt: true}); err != nil {
		t.Fatalf("start the tester: %v", err)
	}
	running := machine.Claim()
	publisher := r.runner.notices.(*outboxPublisher)
	closeRow := func() record.OutboxRow {
		return mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "issue_close", Tree: pauseIssue, Role: claim.RoleTester,
			Generation: 1}, time.Now())
	}
	outbox := func() []string {
		t.Helper()
		rows, err := r.pool.Query(ctx, `select kind || ' ' || payload::text from outbox order by id`)
		if err != nil {
			t.Fatalf("read the outbox: %v", err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			got = append(got, row)
		}
		return got
	}

	if err := r.runner.execute(ctx, closeRow()); err != nil {
		t.Fatalf("the first close: %v", err)
	}
	ended, queued, published := machine.Claim(), outbox(), publisher.publishes()
	if ended.State != supervise.StateQueued || reflect.DeepEqual(ended, running) {
		t.Fatalf("control: the first close left the claim %s, as it was before (%t): the comparison below could not fail",
			ended.State, reflect.DeepEqual(ended, running))
	}

	for _, again := range []string{"a second close", "a third close"} {
		if err := r.runner.execute(ctx, closeRow()); err != nil {
			t.Fatalf("%s: %v", again, err)
		}
		if got := machine.Claim(); !reflect.DeepEqual(got, ended) {
			t.Fatalf("the claim after %s = %+v, want the claim the first close left, %+v", again, got, ended)
		}
		if got := outbox(); !reflect.DeepEqual(got, queued) {
			t.Fatalf("the outbox after %s = %q, want what the first close left, %q", again, got, queued)
		}
		if got := publisher.publishes(); !reflect.DeepEqual(got, published) {
			t.Fatalf("the notices published after %s = %+v, want those published by the first, %+v", again, got, published)
		}
	}
}
