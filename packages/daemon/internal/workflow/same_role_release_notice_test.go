package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func sameRoleNoticeRun(ctx context.Context, tx pgx.Tx, records record.Store, task record.TaskID, place record.TaskPlace,
	role claim.Role, token claim.Token, entry int64, pr *record.PullRequest,
) (record.Run, error) {
	return records.StartRun(ctx, tx, task, place, record.RunStart{
		Claim: token, StartedAt: stepClock, Entry: record.RunEntry{Entry: entry, Task: "Work on " + task.String() + "."},
		PullRequest: pr, PullRequestRead: true,
		Record: func(ref record.StepRef) record.StepRecord {
			return record.StepRecord{ID: StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()), Task: task.String(),
				Step: ref.Position(), Kind: ref.Kind(), Role: string(role), Agent: string(token), Generation: ref.Generation(), StartedAt: &stepClock}
		},
	})
}

func TestConflictRowsStayWithTheirOwnSameRoleRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stale string
		role  claim.Role
		at    phase.Phase
	}{
		{"a", conflictChecker, phase.Step},
		{"b", conflictChecker, phase.Step},
		{"a", claim.RoleReviewer, phase.Reviewing},
		{"b", claim.RoleReviewer, phase.Reviewing},
	} {
		t.Run(string(tc.at)+"/cancelled "+tc.stale, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			issue, stale := stepRoot(t, pool, tc.at), tc.stale
			seedTasks(t, pool, issue.Key, issue.Generation,
				planTask{id: "a", steps: []string{"implementer", string(tc.role)}, agents: []claim.Agent{"implementer", "check-a"}, state: record.TaskRunning, place: stepPlace(2)},
				planTask{id: "b", steps: []string{"implementer", string(tc.role)}, agents: []claim.Agent{"implementer-2", "check-b"}, state: record.TaskRunning, place: stepPlace(2)})
			pulls, tokens, runs := map[string]*record.PullRequest{}, map[string]claim.Token{}, map[string]record.Run{}
			for i, task := range []string{"a", "b"} {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					ctx, records := t.Context(), engine.store
					id := storedTaskID(t, tx, records, issue.Key, issue.Generation, task)
					branch, err := records.AssignTaskBranch(ctx, tx, id)
					if err != nil {
						return err
					}
					token, err := claim.AgentToken("legion", issue.Key, claim.Agent("check-"+task))
					if err != nil {
						return err
					}
					pr := &record.PullRequest{Issue: issue.Key, Repo: issue.GitHubRepo, Number: 42 + i, Branch: branch, Base: "main",
						State: record.PullRequestOpen, HeadSHA: "head-" + task, ConflictingHead: "head-" + task, Failing: []string{}}
					if err := records.PutPullRequest(ctx, tx, *pr); err != nil {
						return err
					}
					run, err := sameRoleNoticeRun(ctx, tx, records, id, stepPlace(2), tc.role, token, int64(3+i), pr)
					pulls[task], tokens[task], runs[task] = pr, token, run
					return err
				})
			}
			for _, task := range []string{"a", "b"} {
				onTask(t, pool, engine, issue.Key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					return engine.tellConfirmedConflict(ctx, tx, s, pulls[task])
				})
			}
			before := conflictNoticeRowsDeliver(t, pool, engine)
			if len(before) != 2 || !before[string(tokens["a"])] || !before[string(tokens["b"])] {
				t.Fatalf("queued conflicts before cancellation = %v; want one deliverable row for each claim %v", before, tokens)
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx, run := t.Context(), runs[stale]
				if _, _, err := engine.store.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
				return engine.store.StopTask(ctx, tx, run.Ref.Task(), "cancelled with a notice still queued")
			})
			live := "b"
			if stale == "b" {
				live = "a"
			}
			if got := conflictNoticeRowsDeliver(t, pool, engine); len(got) != 2 || got[string(tokens[stale])] || !got[string(tokens[live])] {
				t.Errorf("conflict deliveries after %s stopped = %v; want only %s's notice deliverable to %s", stale, got, live, tokens[live])
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				pr := pulls[stale]
				_, got, err := ConflictNoticeAt(ctx, engine.store, tx, issue.Key, record.ConflictDelivery{Generation: issue.Generation,
					Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA, Phase: tc.at}, tokens[live])
				if got != nil {
					t.Errorf("%s can receive cancelled %s's pull request #%d", tokens[live], stale, pr.Number)
				}
				return err
			})
			if tc.at == phase.Reviewing {
				// A replacement worker can use the same claim slot that the cancelled task previously held.
				seedRecord(t, pool, func(tx pgx.Tx) error {
					ctx, run := t.Context(), runs[live]
					if _, _, err := engine.store.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
					_, err := sameRoleNoticeRun(ctx, tx, engine.store, run.Ref.Task(), stepPlace(2), tc.role, tokens[stale], 7, pulls[live])
					return err
				})
				newHead := *pulls[live]
				newHead.HeadSHA, newHead.ConflictingHead, newHead.ConflictNotice = "replacement-"+live, "replacement-"+live, nil
				seedPR(t, pool, newHead)
				onTask(t, pool, engine, issue.Key, live, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					return engine.tellConfirmedConflict(ctx, tx, s, &newHead)
				})
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					for _, pr := range []*record.PullRequest{pulls[stale], &newHead} {
						_, got, err := ConflictNoticeAt(ctx, engine.store, tx, issue.Key, record.ConflictDelivery{Generation: issue.Generation,
							Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA, Phase: tc.at}, tokens[stale])
						if err != nil {
							return err
						}
						if (got != nil) != (pr.Number == newHead.Number) {
							t.Errorf("reused claim %s received %v for #%d; want only live #%d", tokens[stale], got, pr.Number, newHead.Number)
						}
					}
					return nil
				})
			}
		})
	}
}

// TestMergeQueueReadDoneJudgesTheIssuesMergingPhase pins the merge-queue rule of MergingAt, which
// the producer (mergeQueueReadDone) and the outbox consumer both read: the issue works its merge
// while it stands in merging, at the pull request the merge run names, ended or not
// (record.Store.MergeRunPullRequestRow), or at a pull request the issue links. No task's run is
// read: a merge beside another task's implementation is not worked, because the issue stands in
// implementing; a merge whose run ended still is, because the issue still stands in merging; and
// a linked pull request counts on any task's branch.
func TestMergeQueueReadDoneJudgesTheIssuesMergingPhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                                     string
		otherTaskWorks, endMerge, runEnds, otherPull, wantNotice bool
	}{
		{name: "own open merge", wantNotice: true},
		{name: "own open merge beside another task's implementation", otherTaskWorks: true},
		{name: "same pull request after its run ended", endMerge: true, wantNotice: true},
		{name: "same pull request after its run ended with b still at its merge", runEnds: true, wantNotice: true},
		{name: "linked pull request on another task's branch", otherPull: true, wantNotice: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mergingTasks(t)
			const key = "LEGION-209"
			var run record.Run
			// Seeded before the daemon's boot, as TestAMergeForwardMessageIsJudgedWithoutItsMergeRunsClaim
			// seeds it: a fact's boot pass would open an uncounted run at B's merge first.
			seedRecord(t, m.pool, func(tx pgx.Tx) error {
				task := storedTaskID(t, tx, m.engine.store, key, 3, "b")
				worker, err := claim.AgentToken("legion", key, "merger-b")
				if err != nil {
					return err
				}
				run, err = sameRoleNoticeRun(t.Context(), tx, m.engine.store, task, record.TaskPlace{Kind: record.PlaceMerge}, claim.RoleMerger, worker, 7, &m.b)
				return err
			})
			if tc.otherTaskWorks {
				m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
					task := storedTaskID(t, tx, m.engine.store, key, child.Generation, "a")
					if err := m.engine.store.MoveTask(ctx, tx, task, stepPlace(1), record.TaskRunning); err != nil {
						return err
					}
					worker := wakeTokenOf(t, key, claim.RoleImplementer)
					_, err := sameRoleNoticeRun(ctx, tx, m.engine.store, task, stepPlace(1), claim.RoleImplementer, worker, 5, nil)
					return err
				})
				standAsRows(t, m.pool, key)
				issueStandsIn(t, m.pool, key, phase.Implementing)
			}
			pr := m.b
			if tc.otherPull {
				// A pull request the issue links, open at #45's head, on a's branch, the issue's own: a
				// new number, since a write onto #43, a's merged pull request, writes nothing
				// (record.Store.PutPullRequest), and the link is the issue's (pull_request_links), never a
				// field of the row's write.
				pr = record.PullRequest{Issue: key, Repo: m.b.Repo, Number: 47, Branch: claim.IssueBranch(key),
					State: record.PullRequestOpen, HeadSHA: m.b.HeadSHA, Failing: []string{}}
				seedRecord(t, m.pool, func(tx pgx.Tx) error {
					return m.engine.store.ReplacePullRequestLinks(t.Context(), tx, key, []record.PullRequestLink{{Repo: pr.Repo, Number: pr.Number}})
				})
				seedPR(t, m.pool, pr)
			}
			if tc.endMerge {
				m.on(t, func(ctx context.Context, tx pgx.Tx, _, _ record.Issue) error {
					if _, _, err := m.engine.store.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
					return m.engine.store.StopTask(ctx, tx, run.Ref.Task(), "cancelled while the merge-queue read was pending")
				})
				// The stop leaves the issue's phase as it was: the issue still stands in merging.
				issueStandsIn(t, m.pool, key, phase.Merging)
			}
			if tc.runEnds {
				// b's merge run ends with no stop, written as the store held it before the daemon booted
				// (seedRecord, no fact's settle, which could owe the merger again): b still stands
				// running at its merge, on no open run of it, and the run that names #45 is over.
				seedRecord(t, m.pool, func(tx pgx.Tx) error {
					_, ended, err := m.engine.store.EndRun(t.Context(), tx, run.Ref, "")
					if err == nil && !ended {
						t.Fatalf("premise: b's merge run %+v was not open to end", run.Ref)
					}
					return err
				})
				seedRecord(t, m.pool, func(tx pgx.Tx) error {
					child, err := m.engine.store.Issue(t.Context(), tx, key)
					if err != nil {
						return err
					}
					runs, err := m.engine.store.OpenRuns(t.Context(), tx, []string{key})
					if err != nil {
						return err
					}
					atMerge := false
					for _, step := range child.Running {
						atMerge = atMerge || step.Task == "b" && step.Place.Kind == record.PlaceMerge && !step.Held
					}
					for _, open := range runs {
						if open.Ref.Kind() == record.PlaceMerge {
							t.Fatalf("premise: %s has the open merge run %+v after b's ended; want none", key, open.Ref)
						}
					}
					if !atMerge {
						t.Fatalf("premise: %s runs %+v; want task b still running at its merge", key, child.Running)
					}
					return nil
				})
			}
			m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
				if tc.otherPull {
					otherPullPremises(t, tx, m, child, pr, run)
				}
				// Judge the same record the outbox rereads, independently of whether the producer queues a row.
				_, _, left, err := MergingAt(ctx, m.engine.store, tx, key, func(string) string { return pr.Repo }, pr.Number, pr.HeadSHA)
				if err != nil {
					return err
				}
				if (left == "") != tc.wantNotice {
					t.Errorf("consumer judges #%d with merge run %s/%s on %s at entry %d: %q; want delivery %t",
						pr.Number, run.Ref.Task().String(), run.Ref.Kind(), run.Claim, run.Entry.Entry, left, tc.wantNotice)
				}
				_, err = m.engine.mergeQueueReadDone(ctx, tx, intake.MergeQueueReadDone{Issue: key, Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA})
				return err
			})
			var rows int
			if err := m.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2 and (payload->>'number')::int = $3`,
				key, record.OutboxKindMergeQueueRemoval, pr.Number).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if (tc.wantNotice && rows != 1) || (!tc.wantNotice && rows != 0) {
				t.Errorf("producer queued %d merge-queue removal rows of #%d; want one row: %t", rows, pr.Number, tc.wantNotice)
			}
		})
	}
}

// otherPullPremises fails unless pr, the pull request the linked arm judges, is what that arm needs
// for MergingAt's read of a pull request the merging task's run does not name to decide the arm, read
// in tx on child: the row of pr's number (record.Store.PullRequestRowByNumber) is the child's, linked,
// open and at the head of b's own #45; its branch is task a's (record.StoredPlan.TaskOfBranch); and
// the one open merge run of the child is merge, task b's. A premise that does not hold leaves the arm
// judging no linked pull request at all.
func otherPullPremises(t *testing.T, tx pgx.Tx, m mergingIssue, child record.Issue, pr record.PullRequest, merge record.Run) {
	t.Helper()
	row, err := m.engine.store.PullRequestRowByNumber(t.Context(), tx, pr.Repo, pr.Number)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil || row.Issue != child.Key || !row.Linked || row.State != record.PullRequestOpen || row.HeadSHA != m.b.HeadSHA {
		t.Fatalf("premise: the row of #%d = %+v; want %s's, linked, open at #%d's head %s", pr.Number, row, child.Key, m.b.Number, m.b.HeadSHA)
	}
	stored, err := m.engine.store.Plan(t.Context(), tx, child.Key, child.Generation)
	if err != nil || stored == nil {
		t.Fatalf("premise: the plan of %s at generation %d = %v, %v", child.Key, child.Generation, stored, err)
	}
	if task, ok := stored.TaskOfBranch(child, row.Repo, row.Branch); !ok || task != "a" {
		t.Fatalf("premise: #%d's branch %s is task %q's (%t); want task a's", pr.Number, row.Branch, task, ok)
	}
	runs, err := m.engine.store.OpenRuns(t.Context(), tx, []string{child.Key})
	if err != nil {
		t.Fatal(err)
	}
	var merges []record.StepRef
	for _, open := range runs {
		if open.Ref.Kind() == record.PlaceMerge {
			merges = append(merges, open.Ref)
		}
	}
	if len(merges) != 1 || merges[0] != merge.Ref || merge.Ref.Task().String() != "b" {
		t.Fatalf("premise: the open merge runs of %s = %+v; want task b's run %+v alone", child.Key, merges, merge.Ref)
	}
}

// TestAMergeForwardMessageIsJudgedWithoutItsMergeRunsClaim pins main's rule of MergeForwardAt for
// a message to the merger: the message goes while the issue is in the workflow, its tree does not
// linger and the pull request holds the merge forward it is about (leftMergeForwardAt). The claim
// the message names is not compared with the claim of the task's open merge run, so a message
// for the merger's own claim (record.ClaimOrOwn: a message that names no claim) goes as one for
// the claim of that run does.
func TestAMergeForwardMessageIsJudgedWithoutItsMergeRunsClaim(t *testing.T) {
	t.Parallel()
	m := mergingTasks(t)
	pr := m.b
	pr.Base, pr.ConflictingHead = "main", pr.HeadSHA
	seedPR(t, m.pool, pr)
	worker, err := claim.AgentToken("legion", pr.Issue, "merger-b")
	if err != nil {
		t.Fatal(err)
	}
	// B's merge run is seeded as the store held it before the daemon booted (seedRecord, no boot
	// pass): a fact's boot pass (applyInTx) would first open an uncounted run at B's merge, which
	// stands with no run, and a second open run of that place is refused (step_starts_open_run).
	seedRecord(t, m.pool, func(tx pgx.Tx) error {
		id := storedTaskID(t, tx, m.engine.store, pr.Issue, 3, "b")
		_, err := sameRoleNoticeRun(t.Context(), tx, m.engine.store, id, record.TaskPlace{Kind: record.PlaceMerge}, claim.RoleMerger, worker, 7, &pr)
		return err
	})
	onTask(t, m.pool, m.engine, pr.Issue, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return m.engine.mergeForward(ctx, tx, s, &pr, record.ConflictMergeNext, nil)
	})
	rows := mergeForwardMessages(t, m.pool)
	if len(rows) != 1 || rows[0].Claim != worker || rows[0].PullRequest != pr.Number || rows[0].Step != record.MergeForwardAsk {
		t.Fatalf("B's open merge forward queued %+v; want one ask of %s #%d for its run's own claim %s", rows, pr.Repo, pr.Number, worker)
	}
	for _, tc := range []struct {
		name   string
		target claim.Token
		want   bool
	}{
		{name: "the recorded current merger", target: worker, want: true},
		{name: "the merger's own claim", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := rows[0]
			msg.Claim = tc.target
			m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
				_, got, why, err := MergeForwardAt(ctx, m.engine.store, tx, m.engine.Deployment(), child.Key, msg)
				if err != nil {
					return err
				}
				if (got != nil && why == "") != tc.want {
					t.Errorf("merge-forward delivery to %q for #%d: %+v, %q; want delivery %t", msg.Claim, pr.Number, got, why, tc.want)
				}
				return nil
			})
		})
	}
}
