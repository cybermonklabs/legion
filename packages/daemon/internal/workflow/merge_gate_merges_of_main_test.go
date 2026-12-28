package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAPassCarriesAcrossAMergeOfMainToTheMergesGate(t *testing.T) {
	t.Parallel()
	const pushed = "h3"
	for _, tc := range []struct {
		name            string
		push, pushFirst bool
		mergesMain      bool
	}{
		{name: "a merge of main lands after the sign-off", push: true, mergesMain: true},
		{name: "a merge of main lands before the sign-off", push: true, pushFirst: true, mergesMain: true},
		{name: "control: nothing lands after the approval"},
		{name: "a commit that is no merge of main lands after the sign-off", push: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := approvedAcceptanceFixture(t)
			if tc.push && tc.pushFirst {
				f.push(pushed)
			}
			f.signOff()
			if tc.push && !tc.pushFirst {
				f.push(pushed)
			}
			f.answerOwnRead()
			if read, queued := f.queuedForwardRead("d"); queued {
				f.answerForwardRead(read, tc.mergesMain)
			}
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
			})
			d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
			at := issueAt(t, f.pool, f.issue.Key)
			t.Logf("D with its pull request at %s: issue in %s; state %s, place %+v, wait %q, passes %d, passed head %q, joined head %q",
				f.head, at, d.State, d.Place, d.StepWait, d.Counts.Pass, d.PassedHead, d.JoinedHead)
			if tc.push && !tc.mergesMain {
				if d.State != record.TaskRunning || d.Place != stepPlace(1) || d.StepWait != record.StepWaitNone || d.Counts.Pass != 1 {
					t.Fatalf("D after a commit that is no merge of main = %+v in %s, want it running at its implementation step, one pass counted", d, at)
				}
				if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "d"); len(starts) != 1 || !strings.Contains(starts[0].Task, pushed) {
					t.Fatalf("D's implementer starts after its pass went stale = %+v, want one naming %s", starts, pushed)
				}
				return
			}
			assertTask(t, map[string]record.PlanTask{"d": d}, "d", record.TaskRunning, record.TaskPlace{Kind: record.PlaceMerge})
			if at != phase.Merging || d.StepWait != record.StepWaitNone || d.Counts.Pass != 0 {
				t.Fatalf("D with its pull request at %s = %+v in %s, want it at its merge with the issue in merging, no wait, no return", f.head, d, at)
			}
		})
	}
}

func TestAPendingMergingReadOfThePairDoesNotStopTheCarryRead(t *testing.T) {
	t.Parallel()
	f := approvedAcceptanceFixture(t)
	f.signOff()
	merging := record.ForwardMergeRead{ID: "merging-read", Generation: 1, Task: "d", Repo: f.pulls["d"].Repo,
		Number: f.pulls["d"].Number, From: "head-d", Head: "h3"}
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := f.engine.store.PullRequestByNumber(ctx, tx, merging.Repo, merging.Number)
		if err != nil || pr == nil {
			return fmt.Errorf("read D's pull request: %v", err)
		}
		merging.BaseBranch = pr.Base
		pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: merging}
		if err := f.engine.store.PutPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
		return f.engine.enqueue(ctx, tx, f.issue.Key, merging)
	})
	f.push("h3")
	f.answerOwnRead()
	var carried []record.ForwardMergeRead
	for _, row := range issueOutboxOf(t, f.pool, f.issue.Key, string(record.OutboxKindForwardMergeRead)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindForwardMergeRead, Issue: f.issue.Key, Payload: row.payload})
		if err != nil {
			t.Fatal(err)
		}
		if read := payload.(record.ForwardMergeRead); read.Carry && read.From == "head-d" && read.Head == "h3" {
			carried = append(carried, read)
		}
	}
	if len(carried) != 1 {
		t.Fatalf("Carry reads of head-d to h3 queued beside the pending merging read = %+v, want one", carried)
	}
}

func TestACloseAndSameHeadReopenAsksTheCarryReadAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		finished bool
	}{
		{name: "the row finished while closed", finished: true},
		{name: "control: the row is still queued at the reopen"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := approvedAcceptanceFixture(t)
			f.signOff()
			f.push("h3")
			f.answerOwnRead()
			first, queued := f.queuedForwardRead("d")
			if !queued || !first.Carry {
				t.Fatalf("no Carry read of D queued after the push: %+v", first)
			}
			pr := f.pulls["d"]
			mustTake(t, "the close", applyFactsRaw(t, f.pool, f.engine)("close-1", intake.PullRequestClosed{
				Repo: pr.Repo, Number: pr.Number, HeadSHA: "h3", UpdatedAt: stepClock.Add(10 * time.Minute)}))
			var owed *record.PullRequest
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) (err error) {
				owed, err = ForwardMergeReadAt(ctx, f.engine.store, tx, f.issue.Key, first)
				return err
			})
			if owed != nil {
				t.Fatal("the fence still owes the Carry read while the pull request is closed")
			}
			if tc.finished {
				applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `delete from outbox where issue = $1 and kind = $2 and payload->>'id' = $3`,
						f.issue.Key, string(record.OutboxKindForwardMergeRead), first.ID)
					return err
				})
			}
			mustTake(t, "the reopen", applyFactsRaw(t, f.pool, f.engine)("reopen-1", intake.PullRequestOpened{
				Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: "main", HeadSHA: "h3", Reopened: true,
				UpdatedAt: stepClock.Add(11 * time.Minute)}))
			again, queued := f.queuedForwardRead("d")
			if !tc.finished {
				if !queued || again.ID != first.ID {
					t.Fatalf("the read after a same-head reopen with its row still queued = %+v, want the first, %s, and no second read", again, first.ID)
				}
				return
			}
			if !queued || again.ID == first.ID || !again.Carry || again.From != "head-d" || again.Head != "h3" {
				t.Fatalf("the read after a same-head reopen = %+v, want a new Carry read of head-d to h3 (the first, %s, finished while closed)", again, first.ID)
			}
		})
	}
}

func TestRepeatedSettleKeepsOneQueuedForwardRead(t *testing.T) {
	t.Parallel()
	f := approvedAcceptanceFixture(t)
	f.signOff()
	f.push("h3")
	f.answerOwnRead()

	first, queued := f.queuedForwardRead("d")
	if !queued || !first.Carry || first.From != "head-d" || first.Head != "h3" {
		t.Fatalf("first forward read = %+v, queued %v; want the head-d to h3 carry read", first, queued)
	}
	before := issueOutboxOf(t, f.pool, f.issue.Key, string(record.OutboxKindForwardMergeRead))
	for i := range 2 {
		applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
		})
		after := issueOutboxOf(t, f.pool, f.issue.Key, string(record.OutboxKindForwardMergeRead))
		got, stillQueued := f.queuedForwardRead("d")
		if len(after) != len(before) || !stillQueued || got.ID != first.ID {
			t.Fatalf("settle %d left %d forward-read rows and %+v (queued %v); want the same %d rows and id %q",
				i+1, len(after), got, stillQueued, len(before), first.ID)
		}
	}
}

func TestVerifyingKeepsOnePendingForwardReadAcrossSettles(t *testing.T) {
	t.Parallel()
	const joined, moved = "head-d", "head-d-forward"

	rig, _, gen := walkedMergeBesideTasks(t, nil, nil)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		stored, err := store.Plan(ctx, tx, waitRoot, gen)
		if err != nil {
			return err
		}
		if stored == nil {
			return fmt.Errorf("no plan for %s at generation %d", waitRoot, gen)
		}
		version := stored.Version
		version.Version++
		var rows []record.PlanTask
		var steps []record.PlanStep
		foundM := false
		for _, task := range stored.Tasks {
			if task.Task == "m" {
				task.Needs = []string{"d"}
				foundM = true
			}
			task.PlanVersion = version.Version
			rows = append(rows, task)
			steps = append(steps, stored.Steps[task.Task]...)
		}
		if !foundM {
			return fmt.Errorf("the plan of %s has no merging task m", waitRoot)
		}
		rows = append(rows, record.PlanTask{Issue: waitRoot, Generation: gen, Task: "d", PlanVersion: version.Version,
			BlockText: "Do d.", State: record.TaskPassed})
		if err := store.PutPlan(ctx, tx, version, rows, steps); err != nil {
			return err
		}
		if err := store.SetPassedHead(ctx, tx, waitRoot, gen, "d", joined); err != nil {
			return err
		}
		return store.SetJoinedHeads(ctx, tx, waitRoot, gen, "d", joined, nil)
	})
	branch := claim.IssueBranch(waitRoot) + ".d"
	seedTaskBranch(t, rig.pool, waitRoot, "d", branch)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo,
		Number: 44, Branch: branch, Base: "main", HeadSHA: joined, Failing: []string{}})

	mergeOwnPullRequest(rig)
	if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying {
		t.Fatalf("after m's merge the issue's own state = %q, want verifying", issue.OwnState)
	}
	pr := pullRequestsOf(t, rig.pool, waitRoot)[44]
	pr.HeadSHA = moved
	seedPR(t, rig.pool, pr)

	state := committedCoreState(t, rig.pool, rig.engine, waitRoot)
	var d, m coreworkflow.Task
	for _, task := range state.Tasks {
		switch task.ID {
		case "d":
			d = task
		case "m":
			m = task
		}
	}
	if !state.Attests || state.Lingers || m.State != coreworkflow.TaskVerifying ||
		d.State != coreworkflow.TaskPassed || len(d.Line) != 0 || d.At != 0 || len(d.Needs) != 0 || d.Wait != "" ||
		d.JoinedHead != joined || d.PullState != coreworkflow.PullRequestOpen || d.PullHead != moved ||
		d.ReadComparedKnown || d.Forward.From != "" {
		t.Fatalf("before the first settle: attests %t, lingers %t, m = %+v, d = %+v; want m verifying and d passed, unreadable, with no line and its pull request at %s",
			state.Attests, state.Lingers, m, d, moved)
	}
	for _, run := range state.Runs {
		if run.Task == "d" && run.Place == d.At {
			t.Fatalf("d has a run at its empty line's place: %+v", run)
		}
	}

	kind := string(record.OutboxKindForwardMergeRead)
	before := issueOutboxOf(t, rig.pool, waitRoot, kind)
	for _, row := range before {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindForwardMergeRead, Issue: waitRoot, Payload: row.payload})
		if err != nil {
			t.Fatal(err)
		}
		if read := payload.(record.ForwardMergeRead); read.Task == "d" {
			t.Fatalf("before the first settle d already has a forward read: %+v", read)
		}
	}

	var first record.ForwardMergeRead
	var firstRow int64
	for settle := 1; settle <= 2; settle++ {
		applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
			return rig.engine.coreEvents.Settle(ctx, tx, waitRoot, "settle:"+waitRoot)
		})
		rows := issueOutboxOf(t, rig.pool, waitRoot, kind)
		if len(rows) != len(before)+1 {
			t.Fatalf("settle %d left %d forward-read rows, want %d: the original %d and one Carry read",
				settle, len(rows), len(before)+1, len(before))
		}
		for i := range before {
			if rows[i].id != before[i].id {
				t.Fatalf("settle %d replaced existing forward-read row %d with %d", settle, before[i].id, rows[i].id)
			}
		}
		row := rows[len(rows)-1]
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindForwardMergeRead, Issue: waitRoot, Payload: row.payload})
		if err != nil {
			t.Fatal(err)
		}
		read := payload.(record.ForwardMergeRead)
		want := record.ForwardMergeRead{ID: read.ID, Generation: gen, Task: "d", Repo: waitRepo, Number: 44,
			BaseBranch: "main", From: joined, Head: moved, Carry: true}
		if read.ID == "" || read != want {
			t.Fatalf("settle %d queued %+v, want a Carry read %+v with a nonempty id", settle, read, want)
		}
		if settle == 1 {
			first, firstRow = read, row.id
		} else if read != first || row.id != firstRow {
			t.Fatalf("second settle left row %d with %+v, want the first row %d with %+v", row.id, read, firstRow, first)
		}
		var keyed int
		if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'id' = $3`,
			waitRoot, kind, first.ID).Scan(&keyed); err != nil {
			t.Fatal(err)
		}
		if keyed != 1 {
			t.Fatalf("after settle %d the outbox has %d rows for issue %s, kind %s, payload id %s; want one",
				settle, keyed, waitRoot, kind, first.ID)
		}
		pr := pullRequestsOf(t, rig.pool, waitRoot)[44]
		if pr.ForwardRead == nil || pr.ForwardRead.ForwardMergeRead != first || pr.ForwardRead.Answer != nil {
			t.Fatalf("after settle %d d's stored forward read = %+v, want %+v pending", settle, pr.ForwardRead, first)
		}
		loaded := loadedTasks(t, rig)
		if loaded["m"].State != coreworkflow.TaskVerifying || loaded["d"].State != coreworkflow.TaskPassed || loaded["d"].Wait != "" {
			t.Fatalf("after settle %d m = %+v and d = %+v, want m still verifying and d still passed without a verifying hold",
				settle, loaded["m"], loaded["d"])
		}
	}
}

func TestAnObservedMergeOfAReviewOnlyPullKeepsItsInputsOwedUntilItsReadStands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		carry bool
	}{
		{name: "uncarried_head"},
		{name: "standing_read_carried_to_delivered_head", carry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-a", "test-a"},
					state: record.TaskDone, place: stepPlace(2)},
				planTask{id: "join", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-join"}, needs: []string{"a"},
					state: record.TaskRunning, place: stepPlace(1)})
			f.engine.cfg.ProductionCheckRole = ""
			key, pr := f.issue.Key, f.pulls["join"]
			layout := fixturegit.NewIssueLayout(t, claim.IssueBranch(key), strings.ToLower(key))
			a := layout.Push(layout.Commit(pr.Base, map[string]string{"work.txt": "implementation\n"}, "implementation A"), pr.Branch)
			layout.Push(layout.Commit(pr.Base, map[string]string{"main.txt": "change on main\n"}, "base moves"), pr.Base)
			layout.Do(layout.Seed, "git", "checkout", "--quiet", "--detach", a)
			layout.Do(layout.Seed, "git", "fetch", "--quiet", "origin", pr.Base)
			layout.Do(layout.Seed, "git", "merge", "--no-edit", "--no-ff", "FETCH_HEAD")
			b := layout.Push(layout.Do(layout.Seed, "git", "rev-parse", "HEAD"), pr.Branch)
			merge := layout.SquashMerge(pr.Branch, pr.Base)
			t.Logf("Git fixture pins implementation A %s, moved pull head B %s and merge %s", a, b, merge)

			pr.HeadSHA = a
			seedPR(t, f.pool, pr)
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), record.NewStore()
				input := f.pulls["a"]
				if err := records.DeletePullRequest(ctx, tx, input.Repo, input.Number); err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, key, 1, "a", a); err != nil {
					return err
				}
				if err := records.SetJoinedHeads(ctx, tx, key, 1, "a", a, nil); err != nil {
					return err
				}
				if err := records.SetJoinedHeads(ctx, tx, key, 1, "join", a, map[string]string{"a": a}); err != nil {
					return err
				}
				if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "a", Attester: "a",
					Position: 2, Entry: 1, SourceHead: a, ReadHead: a, Verdict: "pass", Report: "test-a"}); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into flow_runs (project, issue, began_at, began_by) values ($1, $2, $3, 'admission')`,
					f.issue.Project, key, stepClock.Add(-time.Hour))
				return err
			})
			apply := applyFactsRaw(t, f.pool, f.engine)
			mustTake(t, "the approval at A", apply("join-approved", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
				State: "approved", CommitID: a, HeadSHA: a, Author: "maintainer", AuthorCanWrite: true}))
			f.completionHead = a
			mustTake(t, "the reviewer's completion at A", f.complete("join", claim.RoleReviewer, "rev-join", "", "review-at-a"))
			proveTaskHead(t, f.pool, f.engine, key, "join")

			gateAt := func(head string, release bool) {
				t.Helper()
				onTask(t, f.pool, f.engine, key, "join", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					join, _ := s.plan.TaskOf("join")
					input, _ := s.plan.TaskOf("a")
					pull, err := f.engine.scopePullRequestRow(ctx, tx, s)
					if err != nil {
						return err
					}
					evidence, err := f.engine.store.Attestations(ctx, tx, key, 1)
					if err != nil {
						return err
					}
					if s.plan.Implements("join") || !slices.Equal(s.plan.MergeImplementations("join", nil), []string{"a"}) ||
						input.PassedHead != a || !s.plan.IndependentPassStands("a", evidence) ||
						join.JoinedHead != a || !s.plan.ReadStands(join, evidence) ||
						pull == nil || pull.Task != "join" || pull.Number != pr.Number || pull.HeadSHA != head ||
						pull.State != record.PullRequestOpen {
						t.Fatalf("before the merge gate at %s, want review-only join owning the pull, a's independent pass and join's standing read at A; got input %+v, join %+v, pull %+v, evidence %+v",
							head, input, join, pull, evidence)
					}
					got, err := f.engine.mergeAttested(ctx, tx, &s)
					if err == nil && got != release {
						t.Fatalf("native join merge gate at %s = %t, want %t with a's independent pass at %s", head, got, release, a)
					}
					t.Logf("native join merge gate at %s released %t with a's independent pass at %s", head, got, a)
					return err
				})
			}
			gateAt(a, true)
			mustTake(t, "the pull moving to B", apply("join-moved", intake.PullRequestSynchronized{Repo: pr.Repo, Number: pr.Number,
				Branch: pr.Branch, Base: pr.Base, Before: a, HeadSHA: b, UpdatedAt: stepClock.Add(time.Minute)}))
			gateAt(b, false)
			if tc.carry {
				onTask(t, f.pool, f.engine, key, "join", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					return f.engine.ReadForward(ctx, tx, s.issue, s.taskID, a, b)
				})
				gate := &mergesOfMainGate{attestationFixture: f}
				read, queued := gate.queuedForwardRead("join")
				if !queued || !read.Carry || read.From != a || read.Head != b {
					t.Fatalf("forward read = %+v, queued %t, want carry from %s to %s", read, queued, a, b)
				}
				gate.answerForwardRead(read, true)
				gateAt(b, true)
			}

			before := tasksOf(t, f.pool, f.engine, key)
			var evidenceBefore []record.Attestation
			seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
				evidenceBefore, err = f.engine.store.Attestations(t.Context(), tx, key, 1)
				return err
			})
			fact := intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, Base: pr.Base, HeadSHA: b, MergeSHA: merge,
				MergedAt: stepClock.Add(20 * time.Minute)}
			mustTake(t, "the external merge at B", apply("join-merged", fact))
			mustTake(t, "the same merge under a new delivery ID", apply("join-merged-replayed", fact))
			delivered := issueOf(t, f.pool, f.engine, key)
			pull := pullRequestsOf(t, f.pool, key)[pr.Number]
			if delivered.Phase != phase.Verifying || delivered.Merge.Number != pr.Number || delivered.Merge.Head != b ||
				delivered.Merge.SHA != merge || pull.State != record.PullRequestMerged || !pull.MergedAsOwn || pull.Task != "join" {
				t.Fatalf("external merge: issue %s, merge %+v, pull %+v; want join's pull delivered at B and verifying",
					delivered.Phase, delivered.Merge, pull)
			}
			var deliveries int
			if err := f.pool.QueryRow(t.Context(), `select count(*) from flow_runs where project = $1 and issue = $2
				and delivered_at is not null and delivery_pr_repo = $3 and delivery_pr_number = $4`,
				f.issue.Project, key, pr.Repo, pr.Number).Scan(&deliveries); err != nil || deliveries != 1 {
				t.Fatalf("flow deliveries of join's pull after replay = %d, error %v; want one", deliveries, err)
			}
			t.Logf("recorded %d delivery for join's pull #%d after replay", deliveries, pr.Number)

			answer := answerOf(key, nil, passing("goal", merge))
			mustTake(t, "the passing goal checks at the merge", apply("join-goal-passed", intake.CloseChecksRead{
				Issue: key, Generation: 1, ReadAt: stepClock.Add(21 * time.Minute), Answer: &answer}))
			checked := issueOf(t, f.pool, f.engine, key)
			wait, err := storedWaitOf(checked)
			if err != nil {
				t.Fatal(err)
			}
			after := tasksOf(t, f.pool, f.engine, key)
			if input, prior := after["a"], before["a"]; input.State != prior.State || input.Place != prior.Place ||
				input.PassedHead != a || input.Counts.Pass != prior.Counts.Pass || len(taskStarts(t, f.pool, key, "a")) != 0 {
				t.Errorf("a changed after the merge and check read: before %+v, after %+v", prior, input)
			}
			if join, prior := after["join"], before["join"]; join.Place.Kind != record.PlaceMerge ||
				join.JoinAttempt != prior.JoinAttempt || join.Counts.Pass != prior.Counts.Pass {
				t.Errorf("join started another review after the merge: before %+v, after %+v", prior, join)
			}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				evidence, err := f.engine.store.Attestations(t.Context(), tx, key, 1)
				if err == nil && !slices.Equal(evidenceBefore, evidence) {
					t.Errorf("merge and check read changed the attestations: before %+v, after %+v", evidenceBefore, evidence)
				}
				return err
			})
			if tc.carry {
				if checked.Phase != phase.Done || checked.ClosedOnChecksAt == nil || len(wait.IndependentPassesOwed) != 0 {
					t.Fatalf("with join's read carried to B: phase %s, closed %v, debt %v; want checked close with no debt",
						checked.Phase, checked.ClosedOnChecksAt, wait.IndependentPassesOwed)
				}
			} else if checked.Phase != phase.Verifying || checked.ClosedOnChecksAt != nil || wait.Unread != nil ||
				!slices.Equal(wait.IndependentPassesOwed, []string{"a"}) || wait.IndependentPassHeads["a"] != a {
				t.Fatalf("checked close with join's native read held at B: phase %s, closed %v, unread %+v, debt %v at %v; want verifying after a passing goal read with only a owed at %s",
					checked.Phase, checked.ClosedOnChecksAt, wait.Unread, wait.IndependentPassesOwed, wait.IndependentPassHeads, a)
			}
		})
	}
}

func approvedAcceptanceFixture(t *testing.T) *mergesOfMainGate {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "d", steps: []string{"implementer", "reviewer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "rev-d", "owner"},
			state: record.TaskRunning, place: stepPlace(3)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.SetPassedHead(ctx, tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key, Role: claim.RoleReviewer, Claim: agentClaim(t, f.issue.Key, "rev-d"),
			StepTask: "d", StepPlace: 2, Entry: 1, HandoffCommit: "head-d", HandoffRecord: "rev-d-d", HandoffVersion: 1, Verdict: "pass",
			CompletedAt: stepClock, Decision: &record.ReviewDecision{State: "approved", Head: "head-d"}}); err != nil {
			return err
		}
		return records.PutAttestation(ctx, tx, record.Attestation{Issue: f.issue.Key, Generation: 1, Task: "d", Attester: "d", Position: 2,
			Entry: 1, SourceHead: "head-d", ReadHead: "head-d", Verdict: "pass", Report: "rev-d-d"})
	})
	seedRunAt(t, f.pool, f.issue.Key, 1, record.StepPlace{Task: "d", Kind: record.PlaceStep, Place: 2}, agentClaim(t, f.issue.Key, "rev-d"),
		record.RunEntry{Entry: 1, Task: "the completed review of d"}, stepClock, false)
	return &mergesOfMainGate{attestationFixture: f, head: "head-d"}
}

type mergesOfMainGate struct {
	*attestationFixture
	head  string
	moved int
}

func (f *mergesOfMainGate) signOff() {
	f.t.Helper()
	onTask(f.t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := f.engine.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		report, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		place, _ := s.walk.PlaceOf(phase.Accepting)
		if err := f.engine.store.MarkSignedOff(ctx, tx, s.taskID, place, f.engine.now()); err != nil {
			return err
		}
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, report, pr, "")
	})
}

func (f *mergesOfMainGate) push(head string) {
	f.t.Helper()
	pr := f.pulls["d"]
	f.moved++
	mustTake(f.t, "the push of "+head, applyFactsRaw(f.t, f.pool, f.engine)(fmt.Sprintf("push-%d", f.moved), intake.PullRequestSynchronized{
		Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: "main", HeadSHA: head, Before: f.head, Sender: "legion-implementer[bot]",
		UpdatedAt: stepClock.Add(time.Duration(f.moved) * time.Minute)}))
	f.head = head
}

func (f *mergesOfMainGate) answerOwnRead() {
	f.t.Helper()
	read, queued := f.queuedRead("d")
	if !queued {
		f.t.Fatal("no ancestry read of D's head was queued at the merge's gate")
	}
	joined := tasksOf(f.t, f.pool, f.engine, f.issue.Key)["d"].JoinedHead
	f.answerRead(read, joined, map[string]string{}, map[string]string{"head:d": joined})
}

func (f *mergesOfMainGate) queuedForwardRead(id string) (record.ForwardMergeRead, bool) {
	f.t.Helper()
	var found record.ForwardMergeRead
	queued := false
	for _, row := range issueOutboxOf(f.t, f.pool, f.issue.Key, string(record.OutboxKindForwardMergeRead)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindForwardMergeRead, Issue: f.issue.Key, Payload: row.payload})
		if err != nil {
			f.t.Fatal(err)
		}
		if read := payload.(record.ForwardMergeRead); read.Task == id {
			found, queued = read, true
		}
	}
	return found, queued
}

func (f *mergesOfMainGate) answerForwardRead(read record.ForwardMergeRead, mergesMain bool) {
	f.t.Helper()
	conflicts := "[]"
	if mergesMain {
		conflicts = fmt.Sprintf("[%q]", read.Head)
	}
	var answer dispatch.ForwardMergeAnswer
	body := fmt.Sprintf(`{"read":true,"base":"base-main","from":%q,"to":%q,"forward_merge_only":false,"base_merges_only":%t,"conflict_merges":%s}`,
		read.From, read.Head, mergesMain, conflicts)
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		f.t.Fatal(err)
	}
	mustTake(f.t, "the forward-merge read of "+read.Head, applyFactsRaw(f.t, f.pool, f.engine)("forward-"+read.ID,
		intake.ForwardMergeComputed{Issue: f.issue.Key, Read: read, Answer: answer}))
}
