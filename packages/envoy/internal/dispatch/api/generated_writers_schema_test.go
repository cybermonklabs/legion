//go:build testhooks

package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestMergeBotTellRepeatsItsWholeGeneratedCommentUntilNoInstallOvertakesIt(t *testing.T) {
	for _, moves := range []int{1, 2} {
		t.Run(map[int]string{1: "one install", 2: "two installs"}[moves], func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			teller, database, left := newTellerCase(t, mergebot.ModeStage)
			installs := []pmdoc.BlockSchema{pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2)}
			checks := installAtDirectCommit(t, installs[:moves]...)
			if told, err := teller.Tell(t.Context(), left); !told || err != nil {
				t.Fatalf("Tell=%t error=%v, want one accepted tell after the installs", told, err)
			}
			if got := int(checks.Load()); got <= moves {
				t.Fatalf("the tell reached %d commit checks, want one more attempt after each of %d installs", got, moves)
			}
			var tells, comments, events, indexed int
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from merge_bot_tells),
				(select count(*) from comments where author ->> 'id' = 'merge-bot'),
				(select count(*) from events where type = 'comment.created' and actor ->> 'id' = 'merge-bot'),
				(select count(distinct comment_id) from comment_blocks)`).Scan(&tells, &comments, &events, &indexed); err != nil {
				t.Fatal(err)
			}
			if tells != 1 || comments != 1 || events != 1 || indexed != 1 {
				t.Fatalf("tells=%d comments=%d events=%d indexed=%d, want one of each", tells, comments, events, indexed)
			}
			docs.OnTransactionSchemaCheckForTest(nil)
			if told, err := teller.Tell(t.Context(), left); told || err != nil {
				t.Fatalf("duplicate tell=%t error=%v, want no second comment", told, err)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestStatusChangeSummaryRetriesWithoutRepeatingItsCommittedSteps(t *testing.T) {
	for _, moves := range []int{1, 2} {
		t.Run(map[int]string{1: "one install", 2: "two installs"}[moves], func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			rig := newStatusChangeRig(t, true)
			root := rig.file(t, "Root put back on the backlog", "in_progress", "")
			child := rig.file(t, "Child in work", "in_progress", root)
			rig.quiet(t)
			steps := 0
			rig.afterStep(t, func(_ context.Context, step int) {
				steps++
				if step == 1 {
					installs := []pmdoc.BlockSchema{pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2)}
					installAtDirectCommit(t, installs[:moves]...)
				}
			})
			before := pmdoc.ServedSchema()
			response := rig.send(t, statusChangeOf(root, map[string]any{"status": "backlog", "include_children": true}))
			docs.OnTransactionSchemaCheckForTest(nil)
			if steps != 2 || pmdoc.ServedSchema() == before {
				t.Fatalf("committed steps=%d schema moved=%t, want two steps before the summary install", steps, pmdoc.ServedSchema() != before)
			}
			if response.Code != http.StatusOK {
				t.Fatalf("summary=%d %s, want 200", response.Code, response.Body.String())
			}
			rig.requireIssue(t, root, "backlog", "")
			rig.requireIssue(t, child, "backlog", root)
			var rootComments, childComments, rootEvents, childEvents, updates int
			if err := rig.database.Pool.QueryRow(t.Context(), `select
				(select count(*) from comments where issue_key = $1),
				(select count(*) from comments where issue_key = $2),
				(select count(*) from events where issue_key = $1 and type = 'comment.created'),
				(select count(*) from events where issue_key = $2 and type = 'comment.created'),
				(select count(*) from events where issue_key = any($3::text[]) and type = 'issue.updated' and payload ->> 'status' = 'backlog')`, root, child, []string{root, child}).Scan(&rootComments, &childComments, &rootEvents, &childEvents, &updates); err != nil {
				t.Fatal(err)
			}
			if rootComments != 1 || rootEvents != 1 || childComments != 1 || childEvents != 1 || updates != 2 {
				t.Fatalf("root comments/events=%d/%d child=%d/%d updates=%d, want 1/1, 1/1, 2", rootComments, rootEvents, childComments, childEvents, updates)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAskRepairTwoInstallsOvertakeWithdrawsTheAskOnceInThatPass(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	fixture := newRepairFixtureSettlingAfter(t, time.Hour)
	issue := createInteractionIssue(t, fixture.handler, "TEST", "Closed before repair", "Plain context.\n")
	ask := createSessionAsk(t, fixture.handler, issue.Key, "Which region?")
	closer := repairActor("session-repair-schema")
	closeWithoutWithdrawing(t, fixture, issue.Key, &closer, time.Now().Add(-time.Hour))
	resolved := askEventCount(t, fixture.database, ask, "ask.resolved")
	checks := installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	repair, _, retry, err := fixture.served.repairIssueAsks(t.Context(), nil, nil)
	if err != nil || repair.Withdrawn != 1 || len(retry) != 0 {
		t.Fatalf("repair=%+v retry=%v error=%v, want the ask withdrawn and no issue owed", repair, retry, err)
	}
	if got := checks.Load(); got < 3 {
		t.Fatalf("the repair reached %d commit checks, want a third attempt after its second install", got)
	}
	docs.OnTransactionSchemaCheckForTest(nil)
	requireWithdrawn(t, fixture.handler, issue.Key, ask, closer)
	if after := askEventCount(t, fixture.database, ask, "ask.resolved"); after != resolved+1 {
		t.Fatalf("the repair left %d resolution events, want %d", after, resolved+1)
	}
	closed, _, err := IssueAsksOwed(t.Context(), fixture.database)
	if err != nil || closed != 0 {
		t.Fatalf("closed issues owing repair=%d error=%v, want none", closed, err)
	}
	if next := repairNow(t, fixture); next.Changed() {
		t.Fatalf("next repair=%+v, want nothing left to change", next)
	}
}
