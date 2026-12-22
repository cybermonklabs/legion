package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// D implements, its reviewer approves its head h2 (head-d), and the owner's acceptance is its last
// step before its merge. A merge of main lands on D's pull request at h3 with a
// conflict-resolution edit in it, after or before the owner signs off. The pass of D's steps and
// the owner's acceptance stand at h2 and at each later head to which only merges of main lead from
// it, whatever such a merge changes, so the merge's gate takes D on once the forward-merge read of
// h2 and h3 (Dispatch's base_merges_only) says so: D runs at its merge, the issue in merging, and
// nothing returns it.
//
//   - The control: nothing lands after the approval, so D's pull request stays at h2, and the gate
//     takes D on at its joined head.
//   - An ordinary commit after sign-off makes D owe a fresh review and acceptance at its merge.
//     Staleness is not a failed report and counts no return to implementation.
//
// The fault it catches: a gate that needs the pull request at D's joined head, with a push that
// moves the pull request and leaves the joined head alone, keeps D waiting at the gate for good.
func TestAPassCarriesAcrossAMergeOfMainToTheMergesGate(t *testing.T) {
	t.Parallel()
	const pushed = "h3"
	for _, tc := range []struct {
		name string
		// push lands h3 on D's pull request; pushFirst lands it before the owner's sign-off, and
		// otherwise after the sign-off.
		push, pushFirst bool
		// mergesMain is the forward-merge read's answer for the commits from D's joined head to h3.
		mergesMain bool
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
			// A later fact's settle reads the record again: the gate does not wait for one more.
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
			})
			d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
			at := issueAt(t, f.pool, f.issue.Key)
			t.Logf("D with its pull request at %s: issue in %s; state %s, place %+v, wait %q, passes %d, passed head %q, joined head %q",
				f.head, at, d.State, d.Place, d.StepWait, d.Counts.Pass, d.PassedHead, d.JoinedHead)
			if tc.push && !tc.mergesMain {
				if d.State != record.TaskRunning || d.Place.Kind != record.PlaceMerge || d.StepWait != record.StepWaitNone || d.Counts.Pass != 0 {
					t.Fatalf("D after new work at its gate = %+v in %s, want D at its merge without a return", d, at)
				}
				for _, start := range startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "d") {
					if start.RetroRun == 0 {
						t.Fatalf("D queued a new implementation after its pass went stale: %+v", start)
					}
				}
				if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "d"); len(starts) != 1 || !strings.Contains(starts[0].Task, pushed) {
					t.Fatalf("D's reviewer starts = %+v, want one new review of %s", starts, pushed)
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

func TestAStaleReviewAndAcceptanceRunAgainAtAnOpenMerge(t *testing.T) {
	t.Parallel()
	f := approvedAcceptanceFixture(t)
	f.signOff()
	f.answerOwnRead()
	deliverStart(t, f.pool, f.issue.Key, "d", claim.RoleMerger)
	apply := applyFactsRaw(t, f.pool, f.engine)
	w := &returnWalk{attestationFixture: f.attestationFixture, apply: apply}
	pr := f.pulls["d"]
	checkStanding := func() {
		t.Helper()
		d := w.tasks()["d"]
		if d.State != record.TaskRunning || d.Place.Kind != record.PlaceMerge || d.Counts.Pass != 0 {
			t.Fatalf("task after head change = %s at %+v with %d returns; want its open merge with no return", d.State, d.Place, d.Counts.Pass)
		}
	}
	checkStanding()
	const pushed = "new-work"
	f.push(pushed)
	checkStanding()
	if got := w.signOff("early-signoff", "d", pushed); got.Refusal == nil {
		t.Fatal("owner's sign-off was taken before the review of the new head")
	}
	rerun := w.take("d", claim.RoleReviewer, 2)
	if want := agentClaim(t, f.issue.Key, "rev-d"); rerun.StartCommit != pushed || rerun.Claim != want || rerun.Entry.Entry == 1 {
		t.Fatalf("review rerun = %+v; want a new entry for %s at %s", rerun, want, pushed)
	}
	mustTake(t, "read the clean new head", apply("review-head-clean", intake.PullRequestMergeability{
		Repo: pr.Repo, Number: pr.Number, Base: "main", HeadSHA: pushed,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, HeadChecks: record.HeadChecksConcluded,
		ReadAt: stepClock.Add(2 * time.Minute),
	}))
	report := intake.HandoffComplete{
		Issue: f.issue.Key, Generation: f.issue.Generation, Task: "d", Role: rerun.Role, Claim: rerun.Claim, Entry: rerun.Entry.Entry,
		Commit: pushed, Verdict: "pass", Summary: "rerun-passes", HandoffRecord: "rerun-passes", HandoffVersion: 1,
		Report: `{"finding":"rerun-passes"}`, AttestationRead: &intake.AttestationRead{
			Task: "d", Position: 2, Entry: rerun.Entry.Entry, Attempt: w.tasks()["d"].JoinAttempt, Head: pushed,
			Inputs: map[string]string{"d": "head-d"},
		},
	}
	if got := apply("rerun-proof-of-replaced-head", report); got.Refusal == nil || got.Refusal.Code != "ATTESTATION_STALE_READ" {
		t.Fatalf("review carried a proof of the replaced head: %+v, want ATTESTATION_STALE_READ", got)
	}
	report.AttestationRead.Inputs = map[string]string{"d": pushed}
	mustTake(t, "reviewer reports at the new head", apply("rerun-passes", report))
	checkStanding()
	if queue := w.tasks()["d"].Reruns; len(queue) != 1 || queue[0] != 3 {
		t.Fatalf("reruns after review = %v, want only the owner's acceptance", queue)
	}
	owner := claim.Token(treeRoleToken(t, f.issue.Key, claim.RoleArchitect))
	if acceptance := w.run("d", 3); acceptance.Mark != record.RunOpen ||
		acceptance.Claim != owner || acceptance.Role != claim.RoleArchitect {
		t.Fatalf("renewed acceptance = %+v, want an open acceptance of owner %s, not a reviewer run", acceptance, owner)
	}
	mustTake(t, "owner accepts the new head", w.signOff("renewed-signoff", "d", pushed))
	checkStanding()
	mustTake(t, "merger merges the reaccepted head", apply("merged-new-work", intake.PullRequestMerged{
		Repo: pr.Repo, Number: pr.Number, HeadSHA: pushed, Base: "main", MergeSHA: "merged-new-work",
		MergedAt: stepClock.Add(2 * time.Minute),
	}))
	if got := issueAt(t, f.pool, f.issue.Key); got == phase.Merging {
		t.Fatal("task did not take the merge after its reviewer and owner passed the new head")
	}
}

// A merging observation of the same pair, queued and not yet run, does not stop the read D's pass
// waits for. The merge's own read of a push in merging (From the reviewer's approved head) is fenced
// out once the issue leaves merging, as when a merger moves the task back to accepting after merging
// main forward; its row then finishes with no answer, and no fact follows to settle again. The pass
// of D at its joined head waits for the read of the same pair, so the engine asks it at once as a
// Carry read, which is retried until Dispatch reads it. The fault it catches: the engine skips a
// pending observation of the pair while its row is queued, so D waits at its gate for good once the
// fence drops that row.
func TestAPendingMergingReadOfThePairDoesNotStopTheCarryRead(t *testing.T) {
	t.Parallel()
	f := approvedAcceptanceFixture(t)
	f.signOff()
	// The pending merging observation of head-d to h3, its outbox row queued, stands before the push
	// lands h3, so the first settle that sees D's pull request at h3 meets it.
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

// A close and a same-head reopen while D's Carry read is owed ask that read again once its row
// finished with no answer. The fence owes no read of a closed pull request, so the outbox finishes
// the read's row with no answer when it runs while the pull request is closed; the settle after the
// reopen then asks the read of head-d to h3 again. The control: where the row is still queued at the
// reopen (it runs after it and is answered), the settle asks no second read. The fault it catches:
// the engine skips any pending Carry read of the pair, so D waits at its gate until another push.
func TestACloseAndSameHeadReopenAsksTheCarryReadAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// finished drops the read's row while the pull request is closed, as the outbox does when the
		// fence owes it nothing.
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

// A passed task with no steps and an unreadable joined head falls through to its forward read even
// while m verifies. The next settle asks again, but the pending Carry read keeps its identity and
// one outbox row. The fault it catches is holding every forward read during verifying, or queuing
// another row for a read that is already pending.
func TestVerifyingKeepsOnePendingForwardReadAcrossSettles(t *testing.T) {
	t.Parallel()
	const joined, moved = "head-d", "head-d-forward"

	// Walk m to its merge, then add d to the stored plan with no steps. m needs d, so m remains
	// the merging task. d's joined head has no ancestry read or run in this generation.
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

// approvedAcceptanceFixture is D of TestAPassCarriesAcrossAMergeOfMainToTheMergesGate at its
// acceptance: its passed head h2 (head-d), its reviewer's approval of h2 and its pass of D there
// (the attestation the merge's gate reads), and its own pull request #44 open at h2.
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
			CompletedAt: stepClock, Decision: &record.ReviewDecision{State: "approved", Head: "head-d", Entry: 1}}); err != nil {
			return err
		}
		return records.PutAttestation(ctx, tx, record.Attestation{Issue: f.issue.Key, Generation: 1, Task: "d", Attester: "d", Position: 2,
			Entry: 1, SourceHead: "head-d", ReadHead: "head-d", Verdict: "pass", Report: "rev-d-d"})
	})
	seedRunAt(t, f.pool, f.issue.Key, 1, record.StepPlace{Task: "d", Kind: record.PlaceStep, Place: 2}, agentClaim(t, f.issue.Key, "rev-d"),
		record.RunEntry{Entry: 1, Task: "the completed review of d"}, stepClock, false)
	return &mergesOfMainGate{attestationFixture: f, head: "head-d"}
}

// mergesOfMainGate is the fixture of TestAPassCarriesAcrossAMergeOfMainToTheMergesGate: D's
// attestation fixture and the head its pull request stands at.
type mergesOfMainGate struct {
	*attestationFixture
	head  string
	moved int
}

// signOff is the owner's acceptance of D as the engine's signOff makes it: the sign-off's mark,
// then the move its trigger takes, on the reviewer's row the owner read.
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

// push lands head on D's pull request #44, a synchronize from the head it stood at.
func (f *mergesOfMainGate) push(head string) {
	f.t.Helper()
	pr := f.pulls["d"]
	f.moved++
	mustTake(f.t, "the push of "+head, applyFactsRaw(f.t, f.pool, f.engine)(fmt.Sprintf("push-%d", f.moved), intake.PullRequestSynchronized{
		Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: "main", HeadSHA: head, Before: f.head, Sender: "legion-implementer[bot]",
		UpdatedAt: stepClock.Add(time.Duration(f.moved) * time.Minute)}))
	f.head = head
}

// answerOwnRead answers the ancestry read of D's own head, queued at the merge's gate, as the
// outbox reads it: at the head D joined, which holds every input D needs (it needs none).
func (f *mergesOfMainGate) answerOwnRead() {
	f.t.Helper()
	read, queued := f.queuedRead("d")
	if !queued {
		f.t.Fatal("no ancestry read of D's head was queued at the merge's gate")
	}
	joined := tasksOf(f.t, f.pool, f.engine, f.issue.Key)["d"].JoinedHead
	f.answerRead(read, joined, map[string]string{}, map[string]string{"head:d": joined})
}

// queuedForwardRead is the forward-merge read queued of task id's pull request, and whether one is.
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

// answerForwardRead delivers Dispatch's answer to read as its forward-merge route sends it: where
// mergesMain, every commit from read.From to read.Head is a two-parent merge of main, the one at
// read.Head a conflict's resolution whose tree no clean re-merge writes (base_merges_only, not
// forward_merge_only); otherwise one of them is no merge of main.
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
