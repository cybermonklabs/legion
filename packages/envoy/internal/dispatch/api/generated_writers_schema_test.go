//go:build testhooks

package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestMergeBotTellRepeatsItsWholeGeneratedCommentOrCommitsNothing(t *testing.T) {
	for _, moves := range []int{1, 2} {
		t.Run(map[int]string{1: "retry", 2: "refuse"}[moves], func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			teller, database, left := newTellerCase(t, mergebot.ModeStage)
			schema := pmdoc.ServedSchema()
			installs := []pmdoc.BlockSchema{pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2)}
			installAtDirectCommit(t, installs[:moves]...)
			told, err := teller.Tell(t.Context(), left)
			want := 1
			if moves == 2 {
				want = 0
				if told || !errors.Is(err, docs.ErrSchemaChangedDuringWrite) {
					t.Fatalf("Tell=%t error=%v, want retryable refusal", told, err)
				}
			} else if !told || err != nil || pmdoc.ServedSchema() == schema {
				t.Fatalf("Tell=%t error=%v, want one accepted tell after an install", told, err)
			}
			var tells, comments, events, indexed int
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from merge_bot_tells),
				(select count(*) from comments where author ->> 'id' = 'merge-bot'),
				(select count(*) from events where type = 'comment.created' and actor ->> 'id' = 'merge-bot'),
				(select count(distinct comment_id) from comment_blocks)` ).Scan(&tells, &comments, &events, &indexed); err != nil {
				t.Fatal(err)
			}
			if tells != want || comments != want || events != want || indexed != want {
				t.Fatalf("tells=%d comments=%d events=%d indexed=%d, want each %d", tells, comments, events, indexed, want)
			}
			docs.OnTransactionSchemaCheckForTest(nil)
			if moves == 2 {
				if told, err := teller.Tell(t.Context(), left); !told || err != nil {
					t.Fatalf("same tell on the next pass=%t error=%v", told, err)
				}
			}
			if told, err := teller.Tell(t.Context(), left); told || err != nil {
				t.Fatalf("duplicate tell=%t error=%v, want no second comment", told, err)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestStatusChangeSummaryRetriesWithoutRepeatingItsCommittedSteps(t *testing.T) {
	for _, moves := range []int{1, 2} {
		t.Run(map[int]string{1: "retry", 2: "refuse"}[moves], func(t *testing.T) {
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
			wantSummary := 1
			if moves == 2 {
				wantSummary = 0
				if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "DOC_SERVICE_UNAVAILABLE" {
					t.Fatalf("summary refusal=%d %s, want 503 DOC_SERVICE_UNAVAILABLE", response.Code, response.Body.String())
				}
			} else if response.Code != http.StatusOK {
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
			if rootComments != wantSummary || rootEvents != wantSummary || childComments != 1 || childEvents != 1 || updates != 2 {
				t.Fatalf("root comments/events=%d/%d child=%d/%d updates=%d, want %d/%d, 1/1, 2", rootComments, rootEvents, childComments, childEvents, updates, wantSummary, wantSummary)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAskRepairKeepsItsDebtAndRowsAfterTwoSchemaMoves(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	fixture := newRepairFixtureSettlingAfter(t, time.Hour)
	issue := createInteractionIssue(t, fixture.handler, "TEST", "Closed before repair", "Plain context.\n")
	ask := createSessionAsk(t, fixture.handler, issue.Key, "Which region?")
	closer := repairActor("session-repair-schema")
	closeWithoutWithdrawing(t, fixture, issue.Key, &closer, time.Now().Add(-time.Hour))
	rows := askRowTexts(t, fixture.database, ask)
	resolved := askEventCount(t, fixture.database, ask, "ask.resolved")
	installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	repair, _, retry, err := fixture.served.repairIssueAsks(t.Context(), nil, nil)
	if err != nil || repair.Changed() || !slices.Equal(retry, []string{issue.Key}) {
		t.Fatalf("repair=%+v retry=%v error=%v, want unchanged and the issue owed", repair, retry, err)
	}
	if after := askRowTexts(t, fixture.database, ask); !slices.Equal(rows, after) {
		t.Fatalf("the refused repair changed ask rows from %v to %v", rows, after)
	}
	if after := askEventCount(t, fixture.database, ask, "ask.resolved"); after != resolved {
		t.Fatalf("the refused repair appended %d resolution events", after-resolved)
	}
	closed, _, err := IssueAsksOwed(t.Context(), fixture.database)
	if err != nil || closed != 1 {
		t.Fatalf("closed issues owing repair=%d error=%v, want one", closed, err)
	}
	docs.OnTransactionSchemaCheckForTest(nil)
	if next := repairNow(t, fixture); next.Withdrawn != 1 {
		t.Fatalf("next repair=%+v, want the ask withdrawn", next)
	}
	requireWithdrawn(t, fixture.handler, issue.Key, ask, closer)
	if after := askEventCount(t, fixture.database, ask, "ask.resolved"); after != resolved+1 {
		t.Fatalf("next repair resolution events=%d, want %d", after, resolved+1)
	}
}
