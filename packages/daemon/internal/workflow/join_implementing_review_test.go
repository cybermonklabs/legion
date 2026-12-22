package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestJoinedImplementingReviewReturnsOnlyIdentifiedWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		listed        []string
		failed        []string
		reviewerFirst bool
		returnA       bool
		returnC       bool
		clarify       bool
	}{
		{name: "listed input", listed: []string{"a"}, failed: []string{"a"}, returnA: true},
		{name: "own input", listed: []string{"a"}, failed: []string{"c"}, returnC: true},
		{name: "both inputs", listed: []string{"a"}, failed: []string{"a", "c"}, reviewerFirst: true, returnA: true, returnC: true},
		{name: "unnamed inputs", listed: []string{"a"}, clarify: true},
		{name: "own work alone needs no list", returnC: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer", "tester", "+reviewer"}, agents: []claim.Agent{"impl-c", "test-c", "rev-c"},
					needs: []string{"a"}, attests: tc.listed, state: record.TaskRunning, place: stepPlace(2)})
			pr := f.pulls["c"]
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			onTask(t, f.pool, f.engine, f.issue.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				if err := f.engine.store.SetPassedHead(ctx, tx, f.issue.Key, f.issue.Generation, "c", pr.HeadSHA); err != nil {
					return err
				}
				run, err := f.engine.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
				if err != nil {
					return err
				}
				// The completion runner does not load joined steps; give the webhook the evidence a report would file.
				for _, id := range tc.failed {
					if err := f.engine.store.PutAttestation(ctx, tx, record.Attestation{Issue: f.issue.Key, Generation: f.issue.Generation,
						Task: id, Attester: "c", Position: 3, Entry: run.Entry.Entry, Attempt: s.walk.JoinAttempt,
						SourceHead: f.pulls[id].HeadSHA, ReadHead: pr.HeadSHA, Verdict: "fail", Report: "review-report"}); err != nil {
						return err
					}
				}
				return nil
			})
			testerReports := func() {
				onTask(t, f.pool, f.engine, f.issue.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					if err := f.engine.store.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key,
						Role: claim.RoleTester, StepTask: "c", StepPlace: 2, Verdict: "pass", CompletedAt: stepClock,
						HandoffCommit: pr.HeadSHA, HandoffRecord: "test-report", HandoffVersion: 1}); err != nil {
						return err
					}
					return f.engine.reportJoined(ctx, tx, s, 2, 0, &pr)
				})
			}
			if !tc.reviewerFirst {
				testerReports()
			}
			assertNotReturned := func() {
				t.Helper()
				tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
				if a, c := tasks["a"], tasks["c"]; a.State != record.TaskPassed || a.Counts.Pass != 0 ||
					c.Place != stepPlace(2) || c.State != record.TaskRunning || c.StepWait != record.StepWaitNone || c.Counts.Pass != 0 {
					t.Fatalf("A = %s at pass %d; C = %s at %v, wait %q, pass %d; neither should have returned",
						a.State, a.Counts.Pass, c.State, c.Place, c.StepWait, c.Counts.Pass)
				}
			}
			assertNotReturned()
			event := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested", CommitID: pr.HeadSHA,
				HeadSHA: pr.HeadSHA, Author: "maintainer", AuthorCanWrite: true, Body: "The tested changes do not work."}
			mustTake(t, "the joined request for changes", applyFactsRaw(t, f.pool, f.engine)("rejection", event))
			if tc.reviewerFirst {
				assertNotReturned()
				testerReports()
			}
			if tc.clarify {
				assertNotReturned()
				row := taskRoleRow(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer)
				if row.Decision == nil || row.Decision.State != "changes_requested" {
					t.Fatalf("the joined round did not keep the rejection: %+v", row.Decision)
				}
				if messages := attestationMessages(t, f.pool, f.issue.Key); len(messages) != 1 ||
					messages[0].Claim != agentClaim(t, f.issue.Key, "rev-c") || !strings.Contains(messages[0].Body, "failed_tasks") {
					t.Errorf("the joined round did not ask the reviewer which tasks failed: %+v", messages)
				}
				return
			}
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			a, c := tasks["a"], tasks["c"]
			aStarts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a")
			cStarts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "c")
			if tc.returnA {
				if a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 || len(aStarts) != 1 {
					t.Errorf("A = %s at %v, pass %d, %d starts; want one return to implementation", a.State, a.Place, a.Counts.Pass, len(aStarts))
				}
			} else if a.State != record.TaskPassed || a.Counts.Pass != 0 || len(aStarts) != 0 {
				t.Errorf("A = %s at pass %d, %d starts; want it left passed", a.State, a.Counts.Pass, len(aStarts))
			}
			if tc.returnC {
				if c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone || c.Counts.Pass != 1 || len(cStarts) != 1 {
					t.Errorf("C = %s at %v, wait %q, pass %d, %d starts; want one return to implementation", c.State, c.Place, c.StepWait, c.Counts.Pass, len(cStarts))
				}
			} else if c.State != record.TaskRunning || c.Place != stepPlace(2) || c.StepWait != record.StepWaitAttestation || c.Counts.Pass != 0 || len(cStarts) != 0 {
				t.Errorf("C = %s at %v, wait %q, pass %d, %d starts; want it held at the join for A", c.State, c.Place, c.StepWait, c.Counts.Pass, len(cStarts))
			}
		})
	}
}
