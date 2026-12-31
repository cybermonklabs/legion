package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	coreworkflow "github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify/rolestandin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const (
	keptHookPrompt = "a hook prompt"
	keptPhaseEnded = "a phase-ended message"
	keptCapPrompt  = "the review round cap's prompt"
	keptIssue      = "LEGION-208"
)

var keptMessages = []string{keptHookPrompt, keptPhaseEnded, keptCapPrompt}

func (r *servedRow) inStore(t *testing.T, write func(ctx context.Context, tx pgx.Tx, records record.Store) error) {
	t.Helper()
	if err := store.Transact(t.Context(), r.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		return write(ctx, tx, r.runner.records)
	}); err != nil {
		t.Fatal(err)
	}
}

func (r *servedRow) issueBecomes(t *testing.T, change func(*record.Issue)) {
	t.Helper()
	issue := readIssue(t, r.runner.pool, keptIssue)
	waited := issue.WaitsOnChildren()
	change(issue)
	r.inStore(t, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		if waited && !issue.WaitsOnChildren() {
			return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: issue.Phase})
		}
		return recordtest.WriteIssue(ctx, tx, records, *issue)
	})
}

func (r *servedRow) under(t *testing.T, change func(root *record.Issue)) record.Issue {
	t.Helper()
	root := runningRoot("LEGION-1", phase.Done)
	until := time.Now().Add(72 * time.Hour)
	root.LingerUntil = &until
	change(&root)
	putOutboxIssue(t, r.runner.pool, r.runner.records, root)
	if root.StoppedBy != "" {
		r.inStore(t, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			marked, err := records.MarkStopped(ctx, tx, []string{root.Key}, root.StoppedBy)
			if err == nil && len(marked) != 1 {
				return fmt.Errorf("UNKNOWN: the stop marked %v, want the root", marked)
			}
			return err
		})
	}
	r.issueBecomes(t, func(issue *record.Issue) { issue.Tree, issue.Parent = root.Key, &root.Key })
	return root
}

func closedDone(root *record.Issue) {
	root.Status, root.DispatchStatus = record.DoneStatus, record.DoneStatus
}

func parkedByItsStop(root *record.Issue) {
	root.Status, root.DispatchStatus, root.StoppedBy = "backlog", "backlog", root.Key
}

func (r *servedRow) isAdmittedAgain(t *testing.T) {
	t.Helper()
	issue := readIssue(t, r.runner.pool, keptIssue)
	issue.SetChildrenWait(nil)
	issue.Phase, issue.Generation = phase.Admitted, 2
	r.inStore(t, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Admitted})
	})
}

func (r *servedRow) ranUnderAnotherRoot(t *testing.T) {
	t.Helper()
	r.runStarts(t, 1, "LEGION-1", time.Now().Add(-3*time.Hour))
}

func (r *servedRow) goesOnAsARootOfItsOwn(t *testing.T) {
	t.Helper()
	r.inStore(t, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		if _, err := tx.Exec(ctx, `update issues set generation = 2 where key = $1`, keptIssue); err != nil {
			return err
		}
		if err := records.PutHandedOverRoot(ctx, tx, record.HandedOverRoot{Issue: keptIssue, Generation: 2}); err != nil {
			return err
		}
		return records.CarryRunRetro(ctx, tx, keptIssue, 1, 2, keptIssue)
	})
}

func (r *servedRow) startsAStepInItsNewTree(t *testing.T) {
	t.Helper()
	run := r.runBegins(t, claim.RoleImplementer, time.Now().Add(time.Minute))
	r.inStore(t, func(ctx context.Context, tx pgx.Tx, _ record.Store) error {
		moved, err := tx.Exec(ctx, `update step_starts set generation = 2 where issue = $1 and task = $2 and kind = $3 and attempt = row($4::integer, $5::bigint)::retained_attempt`,
			keptIssue, run.Ref.Task().String(), run.Ref.Kind(), run.Ref.Position(), run.Ref.Starts())
		if err == nil && moved.RowsAffected() != 1 {
			return fmt.Errorf("UNKNOWN: %d starts moved to run 2, want the one of %+v", moved.RowsAffected(), run)
		}
		return err
	})
}

func (r *servedRow) runStarts(t *testing.T, generation uint64, tree string, at time.Time) {
	t.Helper()
	r.inStore(t, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.MarkRunStarted(ctx, tx, keptIssue, generation, tree, at, false)
	})
}

func (r *servedRow) firstRunStarted(t *testing.T) {
	t.Helper()
	r.runStarts(t, 1, keptIssue, time.Now().Add(-3*time.Hour))
}

func (r *servedRow) roleRun(t *testing.T, role claim.Role) record.Run {
	t.Helper()
	var run record.Run
	r.inStore(t, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		runs, err := records.Runs(ctx, tx, []string{keptIssue})
		found := false
		if run, found = recordtest.RunOfRole(runs, keptIssue, role); err == nil && !found {
			return fmt.Errorf("UNKNOWN: the %s has no run in %+v", role, runs)
		}
		return err
	})
	return run
}

func (r *servedRow) runBegins(t *testing.T, role claim.Role, at time.Time) record.Run {
	t.Helper()
	run := r.roleRun(t, role)
	r.inStore(t, func(ctx context.Context, tx pgx.Tx, records record.Store) (err error) {
		run, err = restartRun(ctx, tx, records, run, run.Claim, record.RunEntry{}, at)
		return err
	})
	return run
}

func (r *servedRow) runEnds(t *testing.T, run record.Run, completedAt time.Time) {
	t.Helper()
	r.inStore(t, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil || completedAt.IsZero() {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: keptIssue, Role: run.Role, Claim: run.Claim, HandoffCommit: "abc",
			CompletedAt: completedAt, StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position()})
	})
}

func (r *servedRow) roleFinishesANewRun(t *testing.T) {
	t.Helper()
	role := claim.RoleImplementer
	if r.kind == record.OutboxKindCapPrompt {
		role = claim.RoleReviewer
	}
	r.runEnds(t, r.runBegins(t, role, time.Now().Add(time.Minute)), time.Now().Add(2*time.Minute))
}

func (r *servedRow) sentFor(t *testing.T, toService bool) (sends func() int) {
	t.Helper()
	if toService {
		return func() int { return len(r.service.Sends()) }
	}
	service := r.listener.answersAsRoleService(answeredTaken)
	r.listener.holds(r.role, r.target)
	service.holderTakes()
	r.runner.notices = r.listener.publisher
	return func() int { return len(r.listener.publishes()) }
}

func TestAKeptMessageGoesOutUntilItsWorkHasEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		to      []string
		happens func(*testing.T, *servedRow)
		ended   string
	}{
		{name: "nothing happened", to: keptMessages, happens: func(t *testing.T, r *servedRow) { r.firstRunStarted(t) }},

		{name: "the issue left the workflow", to: keptMessages, ended: "LEGION-208 left the workflow", happens: func(t *testing.T, r *servedRow) {
			r.issueBecomes(t, func(issue *record.Issue) { issue.Status, issue.DispatchStatus = "backlog", "backlog" })
		}},
		{name: "a root left the workflow whose tree the operator holds", to: keptMessages, happens: func(t *testing.T, r *servedRow) {
			r.issueBecomes(t, func(issue *record.Issue) { issue.Status, issue.DispatchStatus = "backlog", "backlog" })
			if _, err := r.runner.pool.Exec(t.Context(), `update tree_lifecycles set authority = $1 where tree = $2`, string(treelifecycle.AuthorityOperator), keptIssue); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "its root closed as done", to: keptMessages, ended: "the root LEGION-1 of LEGION-208 closed done", happens: func(t *testing.T, r *servedRow) {
			r.under(t, closedDone)
		}},
		{name: "the stop of its root reached it", to: keptMessages, ended: "the stop of the root LEGION-1 reached LEGION-208", happens: func(t *testing.T, r *servedRow) {
			r.under(t, parkedByItsStop)
		}},
		{name: "the stop of its root left it running", to: keptMessages, happens: func(t *testing.T, r *servedRow) {
			root := r.under(t, parkedByItsStop)
			r.inStore(t, func(ctx context.Context, tx pgx.Tx, _ record.Store) error {
				return record.SpareThroughLinger(ctx, tx, root, []string{keptIssue})
			})
		}},

		{name: "a new run started", to: keptMessages, ended: "a new run of LEGION-208 started after", happens: func(t *testing.T, r *servedRow) {
			r.firstRunStarted(t)
			r.isAdmittedAgain(t)
			r.runStarts(t, 2, keptIssue, time.Now().Add(time.Minute))
		}},
		{name: "a new run is admitted and has no phase yet", to: keptMessages, ended: "a new run of LEGION-208 started after", happens: func(t *testing.T, r *servedRow) {
			r.firstRunStarted(t)
			r.isAdmittedAgain(t)
		}},
		{name: "the issue closed and its next change started", to: keptMessages, ended: "a new run of LEGION-208 started after", happens: func(t *testing.T, r *servedRow) {
			r.firstRunStarted(t)
			closed := time.Now()
			r.issueBecomes(t, func(issue *record.Issue) {
				issue.SetChildrenWait(nil)
				issue.Phase = phase.Done
				issue.OwnState, issue.Status, issue.DispatchStatus, issue.ClosedOnChecksAt = record.IssueDone, record.DoneStatus, record.DoneStatus, &closed
			})
			r.startsItsNextChange(t)
		}},
		{name: "a new run began, dated back to a merge that the record learned late", to: keptMessages, ended: "a new run of LEGION-208 started after",
			happens: func(t *testing.T, r *servedRow) {
				r.firstRunStarted(t)
				r.pullRequestIs(t, record.PullRequest{State: record.PullRequestOpen})
				r.isAdmittedAgain(t)
				r.pullRequestIs(t, record.PullRequest{State: record.PullRequestMerged, MergeSHA: "c3", MergedAt: time.Now().Add(-2 * time.Minute)})
				startFirstPhaseOf(t, r.runner.pool, r.engine(), keptIssue)
				r.wantRunDatedBeforeTheMessage(t, 2)
			}},
		{name: "the issue is admitted again as a root of its own, with the run it had", to: keptMessages, happens: func(t *testing.T, r *servedRow) {
			r.ranUnderAnotherRoot(t)
			r.goesOnAsARootOfItsOwn(t)
			r.startsAStepInItsNewTree(t)
		}},

		{name: "the role finished a run that started after the message", to: []string{keptHookPrompt},
			ended: "the implementer finished a run of its step that started after the hook fired", happens: finishesANewRun},
		{name: "the role finished a run that started after the message, and the issue is a root of its own since", to: []string{keptHookPrompt},
			ended: "the implementer finished a run of its step that started after the hook fired", happens: func(t *testing.T, r *servedRow) {
				r.ranUnderAnotherRoot(t)
				r.roleFinishesANewRun(t)
				r.goesOnAsARootOfItsOwn(t)
			}},
		{name: "the role finished a run that started after the message, and its step has started again", to: []string{keptHookPrompt},
			ended: "the implementer finished a run of its step that started after the hook fired", happens: func(t *testing.T, r *servedRow) {
				r.worksForReal(t)
				r.isBuiltAndSentBack(t)
				r.isBuiltAndSentBack(t)
			}},
		{name: "the role finished one run before the message and one after it, and its step has started again", to: []string{keptHookPrompt},
			ended: "the implementer finished a run of its step that started after the hook fired", happens: func(t *testing.T, r *servedRow) {
				r.worksForReal(t)
				r.completes(t, claim.RoleImplementer, "")
				r.isQueuedNow(t)
				r.completes(t, claim.RoleTester, coreworkflow.VerdictFail)
				r.isBuiltAndSentBack(t)
			}},
		{name: "the role finished its run before the message, and its step has started again", to: []string{keptHookPrompt}, happens: func(t *testing.T, r *servedRow) {
			r.worksForReal(t)
			r.completes(t, claim.RoleImplementer, "")
			r.isQueuedNow(t)
			r.completes(t, claim.RoleTester, coreworkflow.VerdictFail)
		}},
		{name: "the role's new run went back unfinished, and its step has started again", to: []string{keptHookPrompt}, happens: func(t *testing.T, r *servedRow) {
			r.worksForReal(t)
			r.isBuiltAndSentBack(t)
			r.goesBackToPlanning(t)
			r.completes(t, claim.RolePlanner, "")
		}},
		{name: "the role reported its new run after the step went back, and its step has started again", to: []string{keptHookPrompt},
			ended: "the implementer finished a run of its step that started after the hook fired", happens: func(t *testing.T, r *servedRow) {
				r.worksForReal(t)
				r.isBuiltAndSentBack(t)
				r.goesBackToPlanning(t)
				r.reports(t, claim.RoleImplementer, "")
				r.completes(t, claim.RolePlanner, "")
			}},
		{name: "the role reported before the message, and its step ended on that report after a new start of the same entry", to: []string{keptHookPrompt},
			happens: reportsBeforeItsEntryStartsAgain(false)},
		{name: "the role reported before the message in a run of no date, and its step ended on that report after a new start of the same entry", to: []string{keptHookPrompt},
			happens: reportsBeforeItsEntryStartsAgain(true)},
		{name: "the role finished a run that started before the message", to: []string{keptHookPrompt}, happens: func(t *testing.T, r *servedRow) {
			r.runEnds(t, r.roleRun(t, claim.RoleImplementer), time.Now().Add(time.Minute))
		}},
		{name: "the role's new run ended for a wait on its children", to: []string{keptHookPrompt}, happens: func(t *testing.T, r *servedRow) {
			r.runEnds(t, r.roleRun(t, claim.RoleImplementer), time.Now())
			r.runEnds(t, r.runBegins(t, claim.RoleImplementer, time.Now().Add(time.Minute)), time.Time{})
		}},
		{name: "the role finished a new run of one of its two tasks", to: []string{keptHookPrompt}, happens: func(t *testing.T, r *servedRow) {
			r.inStore(t, planOfTwoTasks)
			r.roleFinishesANewRun(t)
		}},
		{name: "the role finished a new run, and its message orders no work", to: []string{keptCapPrompt}, happens: finishesANewRun},

		{name: "the issue no longer waits on its children", to: []string{keptPhaseEnded}, ended: "LEGION-208 no longer waits on its children", happens: func(t *testing.T, r *servedRow) {
			issue := readIssue(t, r.runner.pool, keptIssue)
			issue.SetChildrenWait(nil)
			issue.Phase = phase.Testing
			putOutboxIssue(t, r.runner.pool, r.runner.records, *issue)
		}},
	} {
		for _, name := range tc.to {
			for _, toService := range []bool{true, false} {
				for _, waited := range []time.Duration{5 * time.Minute, 70 * time.Minute} {
					t.Run(fmt.Sprintf("%s, %s, after %s, to the role service: %t", tc.name, name, waited, toService), func(t *testing.T) {
						t.Parallel()
						r := rowNamed(t, name).served(t, rolestandin.Delivers("ses_live", 0))
						seen, sends := watched(r), r.sentFor(t, toService)
						tc.happens(t, r)
						r.run(t, waited)
						r.wantOutcome(t, seen, sends(), tc.ended)
					})
				}
			}
		}
	}

	for _, tc := range []struct {
		name    string
		role    claim.Role
		stands  phase.Phase
		status  string
		happens func(*testing.T, *servedRow)
		ended   string
	}{
		{name: "a reviewer whose step comes after the issue's testing", role: claim.RoleReviewer, stands: phase.Testing, status: "testing",
			happens: func(t *testing.T, r *servedRow) { r.runEnds(t, r.roleRun(t, claim.RoleImplementer), time.Now()) }},
		{name: "a tester that failed the work since, and whose step has started again", role: claim.RoleTester, stands: phase.Implementing, status: "in_progress",
			ended: "the tester finished a run of its step that started after the hook fired", happens: func(t *testing.T, r *servedRow) {
				r.worksForReal(t)
				r.isBuiltAndSentBack(t)
				r.completes(t, claim.RoleImplementer, "")
			}},
	} {
		for _, toService := range []bool{true, false} {
			t.Run(fmt.Sprintf("a hook prompt to %s, to the role service: %t", tc.name, toService), func(t *testing.T) {
				t.Parallel()
				row := rowNamed(t, keptHookPrompt)
				row.queue = func(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
					t.Helper()
					runner, _, pool := runnerIn(t, tc.stands, tc.status, listener.publisher, quietLogger())
					token, prompt := mustClaimToken(t, keptIssue, tc.role), firedHook
					prompt.Role = tc.role
					enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, keptIssue, prompt, time.Now()))
					return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(token)
				}
				r := row.served(t, rolestandin.Delivers("ses_live", 0))
				seen, sends := watched(r), r.sentFor(t, toService)
				tc.happens(t, r)
				r.run(t, 70*time.Minute)
				r.wantOutcome(t, seen, sends(), tc.ended)
			})
		}
	}
}

func finishesANewRun(t *testing.T, r *servedRow) {
	t.Helper()
	r.firstRunStarted(t)
	r.roleFinishesANewRun(t)
}

func (r *servedRow) wantOutcome(t *testing.T, seen *watchedRecords, sends int, ended string) {
	t.Helper()
	comments := slices.DeleteFunc(heldMessages(t, r.runner.pool), func(m issueMessageRow) bool { return strings.HasPrefix(m.body, "Legion moved this issue from ") })
	if ended == "" {
		if sends != 1 || r.waits(t) || len(comments) != 0 {
			t.Fatalf("the message went out %d times, waits: %t, and the issue has the comments %+v; want one delivery and no comment", sends, r.waits(t), comments)
		}
		return
	}
	if sends != 0 || r.waits(t) {
		t.Fatalf("the message went out %d times and waits: %t, want it ended with no send", sends, r.waits(t))
	}
	if said := seen.logs.String(); !strings.Contains(said, ended) {
		t.Fatalf("the log is %s, want it to say %q", said, ended)
	}
	if r.kind != record.OutboxKindHookPrompt {
		if said := seen.logs.String(); len(comments) != 0 || !strings.Contains(said, "finished undelivered: the work it is about has ended") {
			t.Fatalf("the issue has the comments %+v and the log is %s; want no comment and the line of ended work", comments, said)
		}
		return
	}
	if len(comments) != 1 {
		t.Fatalf("the issue has the comments %+v, want one", comments)
	}
	requireSays(t, comments[0].body, ended, "was not delivered, because", "received its words", firedHook.Prompt)
}

func (r *servedRow) pullRequestIs(t *testing.T, pr record.PullRequest) {
	t.Helper()
	pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.Task, pr.Generation = keptIssue, "acme/widgets", 86, claim.IssueBranch(keptIssue), stepplan.DefaultTask, 1
	pr.HeadSHA, pr.Failing = "c2", []string{}
	r.inStore(t, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutPullRequest(ctx, tx, pr)
	})
}

func (r *servedRow) wantRunDatedBeforeTheMessage(t *testing.T, generation uint64) {
	t.Helper()
	r.inStore(t, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		var queued time.Time
		if err := tx.QueryRow(ctx, `select created_at from outbox where id = $1`, r.id).Scan(&queued); err != nil {
			return err
		}
		run, err := records.RunRetro(ctx, tx, keptIssue, generation)
		if err == nil && (run == nil || !run.StartedAt.Before(queued)) {
			return fmt.Errorf("UNKNOWN: run %d is %+v, want it dated before the message of %s", generation, run, queued)
		}
		return err
	})
}

func (r *servedRow) isQueuedNow(t *testing.T) {
	t.Helper()
	if _, err := r.runner.pool.Exec(t.Context(), `update outbox set created_at = $2 where id = $1`, r.id, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func reportsBeforeItsEntryStartsAgain(undated bool) func(*testing.T, *servedRow) {
	return func(t *testing.T, r *servedRow) {
		t.Helper()
		r.firstRunStarted(t)
		r.entersImplementing(t)
		r.reports(t, claim.RoleImplementer, "")
		r.isQueuedNow(t)
		run := r.roleRun(t, claim.RoleImplementer)
		r.inStore(t, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			_, err := restartRun(ctx, tx, records, run, run.Claim, run.Entry, time.Time{})
			return err
		})
		r.pullRequestIs(t, record.PullRequest{State: record.PullRequestOpen})
		r.coreTakes(t, "the pull request", coreworkflow.NewPullRequest(0, coreworkflow.PullRequestEvent{Task: stepplan.DefaultTask,
			PullRequest: coreworkflow.PullRequest{State: coreworkflow.PullRequestOpen, Head: "c2", Repo: "acme/widgets", Number: 86}}))
		if again := r.roleRun(t, claim.RoleImplementer); again.Entry.Entry != run.Entry.Entry || again.Ref.Starts() == run.Ref.Starts() || again.Mark != record.RunEnded {
			t.Fatalf("UNKNOWN: after the pull request the run is %+v, want a second run of entry %d, ended", again, run.Entry.Entry)
		}
		if !undated {
			return
		}
		r.inStore(t, func(ctx context.Context, tx pgx.Tx, _ record.Store) error {
			tag, err := tx.Exec(ctx, `update retained_runs set started_at = null where issue = $1 and claim = $2 and starts = $3`,
				keptIssue, string(run.Claim), run.Ref.Starts())
			if err == nil && tag.RowsAffected() != 1 {
				return fmt.Errorf("UNKNOWN: %d runs lost their date, want the first run of the entry", tag.RowsAffected())
			}
			return err
		})
	}
}

func (r *servedRow) worksForReal(t *testing.T) {
	t.Helper()
	r.firstRunStarted(t)
	r.pullRequestIs(t, record.PullRequest{State: record.PullRequestOpen})
	r.entersImplementing(t)
}

func (r *servedRow) entersImplementing(t *testing.T) {
	t.Helper()
	r.inStore(t, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		_, err := recordtest.SeedEntry(ctx, tx, records, keptIssue, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "implement", Given: "implement"},
			time.Now().Add(-time.Hour))
		return err
	})
}

func (r *servedRow) isBuiltAndSentBack(t *testing.T) {
	t.Helper()
	r.completes(t, claim.RoleImplementer, "")
	r.completes(t, claim.RoleTester, coreworkflow.VerdictFail)
}

func (r *servedRow) goesBackToPlanning(t *testing.T) {
	t.Helper()
	run := r.roleRun(t, claim.RoleImplementer)
	r.coreTakes(t, "", coreworkflow.NewBackward(0, coreworkflow.Backward{Role: string(claim.RoleImplementer), To: coreworkflow.Planning,
		Reason: "The plan names no widget.", By: string(run.Claim), Entry: run.Entry.Entry, Generation: 1}))
}

func (r *servedRow) completes(t *testing.T, role claim.Role, verdict string) {
	t.Helper()
	r.reports(t, role, verdict)
	if run := r.roleRun(t, role); run.Mark != record.RunEnded {
		t.Fatalf("UNKNOWN: the completion of the %s left its run %+v, want it ended", role, run)
	}
}

func (r *servedRow) reports(t *testing.T, role claim.Role, verdict string) {
	t.Helper()
	run := r.roleRun(t, role)
	key := fmt.Sprintf("handoff:%s:%s:%d", keptIssue, role, run.Ref.Starts())
	r.coreTakes(t, key, coreworkflow.NewReport(0, coreworkflow.Report{Key: key, Claim: string(run.Claim), Role: string(role), Task: stepplan.DefaultTask,
		Generation: 1, Serving: 1, Entry: run.Entry.Entry, Commit: "c2", Verdict: verdict, Summary: "The " + string(role) + " is done.", Body: `{"head":"c2"}`,
		Record: "record of " + key, Version: 1, Session: "ses-" + string(role)}))
}

func (r *servedRow) coreTakes(t *testing.T, key string, event coreworkflow.Event) {
	t.Helper()
	engine := r.engine()
	if err := store.TransactScoped(engine.OpenFact(t.Context()), r.runner.pool, "the fact of a step", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		result, err := workflowtest.Core(r.runner.records, engine).Request(ctx, tx, keptIssue, key, event)
		if err != nil {
			return err
		}
		if result.Refusal != nil || result.Duplicate {
			return fmt.Errorf("UNKNOWN: the core answered %s with %+v", event.Kind, result)
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
}

func (r *servedRow) engine() *workflow.Engine {
	return workflow.New(r.runner.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
}

func (r *servedRow) startsItsNextChange(t *testing.T) {
	t.Helper()
	engine := r.engine()
	if err := store.TransactScoped(t.Context(), r.runner.pool, "the next change", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		started, err := engine.StartRequestedChange(ctx, tx, keptIssue, workflow.Request{Requester: record.RequesterPerson, Person: "alice", Text: "Go on."}, workflow.ChangePlace{})
		if err != nil {
			return err
		}
		if started == nil || !record.InWorkflow(*started) || started.Generation != 2 {
			return fmt.Errorf("UNKNOWN: the change started %+v, want run 2 in the workflow", started)
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
}

func planOfTwoTasks(ctx context.Context, tx pgx.Tx, records record.Store) error {
	version := record.PlanVersion{Issue: keptIssue, Generation: 1, Source: record.PlanSourceDefault, GivenAt: time.Now().UTC()}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, name := range []string{"a", "b"} {
		task := record.PlanTask{Issue: keptIssue, Generation: 1, Task: name, BlockText: "Do " + name + ".", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
		if name == "b" {
			task.Needs, task.State, task.Place = []string{"a"}, record.TaskWaiting, record.TaskPlace{}
		}
		tasks = append(tasks, task)
		steps = append(steps, record.PlanStep{Issue: keptIssue, Generation: 1, Task: name, Position: 1, Role: string(claim.RoleImplementer),
			Type: stepplan.TypeImplementation, AgentKey: "k"})
	}
	steps = record.NameAgents(nil, nil, nil, steps)
	if agents := []claim.Agent{steps[0].AgentName(), steps[1].AgentName()}; !slices.Equal(agents, []claim.Agent{"implementer", "implementer"}) {
		return fmt.Errorf("UNKNOWN: the two steps have the agents %v, want the implementer's for both", agents)
	}
	return seedRunningPlan(ctx, tx, records, version, tasks, steps, nil, nil)
}
