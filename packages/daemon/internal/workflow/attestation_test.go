package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnAttestationKeepsEachPullRequestsLaunchHead(t *testing.T) {
	t.Parallel()
	t.Run("first run", func(t *testing.T) {
		t.Parallel()
		checkAttestationLaunchHeads(t, false)
	})
	t.Run("after a profile split", func(t *testing.T) {
		t.Parallel()
		checkAttestationLaunchHeads(t, true)
	})
}

func checkAttestationLaunchHeads(t *testing.T, split bool) {
	t.Helper()
	const (
		task       = "c"
		ownHead    = "1111111111111111111111111111111111111111"
		oldOwnHead = "5555555555555555555555555555555555555555"
		linkedHead = "2222222222222222222222222222222222222222"
		movedHead  = "3333333333333333333333333333333333333333"
	)
	f := newAttestationFixture(t, planTask{id: task, steps: []string{"implementer", "tester", "reviewer"},
		agents: []claim.Agent{"impl-c", "test-c", "rev-c"}, state: record.TaskRunning, place: stepPlace(1)})
	key := f.issue.Key
	own := f.pulls[task]
	own.HeadSHA = oldOwnHead
	seedPR(t, f.pool, own)

	linked := intake.PullRequestLink{Repo: "acme/widgets", Number: own.Number}
	apply := applyFactsRaw(t, f.pool, f.engine)
	draft := intake.PullRequestLink{Repo: "acme/infra", Number: linked.Number + 1}
	unread := intake.PullRequestLink{Repo: linked.Repo, Number: linked.Number + 2}
	mustTake(t, "link the ready, draft and unread pull requests", apply("link", linkEvent(t, f.pool, key, "", 2, linked, draft, unread)))
	read := linkRead(key, linked.Repo, linked.Number, record.PullRequestOpen, own.Branch)
	read.HeadSHA, read.HeadRepo, read.UpdatedAt = linkedHead, "Acme/Widgets", stepClock.Add(-time.Second)
	mustTake(t, "read the linked pull request", apply("link-read", read))
	draftRead := linkRead(key, draft.Repo, draft.Number, record.PullRequestOpen, own.Branch)
	draftRead.HeadSHA, draftRead.Draft, draftRead.UpdatedAt = "4444444444444444444444444444444444444444", true, read.UpdatedAt
	mustTake(t, "read the draft for information only", apply("draft-read", draftRead))

	deliverStart(t, f.pool, key, task, claim.RoleImplementer)
	implemented := completedBy(t, key, claim.RoleImplementer, "impl-c", task, "")
	implemented.Commit = ownHead
	mustTake(t, "complete implementation", apply("implemented", implemented))
	start := deliverStart(t, f.pool, key, task, claim.RoleTester)
	if pr := storedPullRequest(t, f.pool, own.Repo, own.Number); pr == nil || pr.HeadSHA != oldOwnHead {
		t.Fatalf("recorded own pull request = %+v, want the old head %s with no synchronize", pr, oldOwnHead)
	}
	run := taskRoleRun(t, f.pool, f.engine, key, task, claim.RoleTester)
	if run.Entry.Entry == 0 || run.Kept.ID == "" {
		t.Fatalf("tester launch has no entry or step record: entry %d, record %q", run.Entry.Entry, run.Kept.ID)
	}
	launchPulls := []record.AttestationPull{
		{Repo: own.Repo, Number: own.Number, Head: ownHead},
		{Repo: linked.Repo, Number: linked.Number, Head: linkedHead},
	}
	if !slices.Equal(run.AttestationPulls, launchPulls) {
		t.Errorf("tester launch snapshot = %+v, want %+v", run.AttestationPulls, launchPulls)
	}
	for _, pr := range launchPulls {
		if read := fmt.Sprintf("%s#%d at %s", pr.Repo, pr.Number, pr.Head); !strings.Contains(start.Task, read) {
			t.Errorf("tester work does not name the launch head %q: %q", read, start.Task)
		}
	}

	mustTake(t, "move the linked pull request after launch", apply("linked-synchronized", intake.PullRequestSynchronized{
		Repo: linked.Repo, Number: linked.Number, Branch: read.Branch,
		Before: linkedHead, HeadSHA: movedHead, UpdatedAt: stepClock.Add(time.Second),
	}))
	if pr := storedPullRequest(t, f.pool, linked.Repo, linked.Number); pr == nil || pr.HeadSHA != movedHead {
		t.Fatalf("live linked pull request = %+v, want head %s", pr, movedHead)
	}
	if split {
		var ref record.StepRef
		onTask(t, f.pool, f.engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
			var err error
			ref, err = f.engine.startAgainAt(ctx, tx, s.issue, run, StepEnd{Result: ResultStopped})
			return err
		})
		next := taskRoleRun(t, f.pool, f.engine, key, task, claim.RoleTester)
		if next.Ref != ref || next.Ref == run.Ref || next.Entry.Entry != run.Entry.Entry || !slices.Equal(next.AttestationPulls, run.AttestationPulls) {
			t.Fatalf("tester profile split = run %v, entry %d, snapshot %+v; want new run %v at entry %d keeping %+v",
				next.Ref, next.Entry.Entry, next.AttestationPulls, ref, run.Entry.Entry, run.AttestationPulls)
		}
		run = next
	}
	tested := completedBy(t, key, claim.RoleTester, "test-c", task, "pass")
	tested.Commit, tested.Entry = ownHead, run.Entry.Entry
	mustTake(t, "complete testing", apply("tested", tested))

	type payload struct {
		Repo        string `json:"repo"`
		PullRequest int    `json:"pull_request"`
		ReadHead    string `json:"read_head"`
		Step        string `json:"step"`
		Entry       int64  `json:"entry"`
	}
	rows := issueOutboxOf(t, f.pool, key, string(record.OutboxKindAttestationRecord))
	got := make([]payload, len(rows))
	for i, row := range rows {
		if err := json.Unmarshal(row.payload, &got[i]); err != nil {
			t.Fatalf("decode attestation payload %s: %v", row.payload, err)
		}
	}
	want := []payload{
		{Repo: own.Repo, PullRequest: own.Number, ReadHead: ownHead, Step: run.Kept.ID, Entry: run.Entry.Entry},
		{Repo: linked.Repo, PullRequest: linked.Number, ReadHead: linkedHead, Step: run.Kept.ID, Entry: run.Entry.Entry},
	}
	if len(got) != len(want) || !slices.Contains(got, want[0]) || !slices.Contains(got, want[1]) {
		t.Fatalf("attestation_record outbox has %d payloads %+v; want two with their launch heads: %+v", len(got), got, want)
	}
}

func TestAnAttestationPublishesTheRunTheCoreAdjudicated(t *testing.T) {
	t.Parallel()
	const task, firstHead, nextHead = "c", "2222222222222222222222222222222222222222", "3333333333333333333333333333333333333333"
	f := newAttestationFixture(t, planTask{id: task, steps: []string{"implementer", "tester", "reviewer"},
		agents: []claim.Agent{"impl-c", "test-c", "rev-c"}, state: record.TaskRunning, place: stepPlace(1)})
	key := f.issue.Key
	linked := intake.PullRequestLink{Repo: "acme/widgets", Number: 44}
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "link the pull request", apply("link", linkEvent(t, f.pool, key, "", 2, linked)))
	read := linkRead(key, linked.Repo, linked.Number, record.PullRequestOpen, f.pulls[task].Branch)
	read.HeadSHA, read.UpdatedAt = firstHead, stepClock.Add(-time.Second)
	mustTake(t, "read the linked pull request", apply("link-read", read))
	deliverStart(t, f.pool, key, task, claim.RoleImplementer)
	mustTake(t, "complete implementation", apply("implemented", completedBy(t, key, claim.RoleImplementer, "impl-c", task, "")))
	deliveredToCore(t, f.pool, f.engine, key)
	deliverStart(t, f.pool, key, task, claim.RoleTester)
	first := taskRoleRun(t, f.pool, f.engine, key, task, claim.RoleTester)
	if want := (record.AttestationPull{Repo: linked.Repo, Number: linked.Number, Head: firstHead}); first.Kept.ID == "" ||
		first.Entry.Entry == 0 || !slices.Contains(first.AttestationPulls, want) {
		t.Fatalf("first tester run has step %q, entry %d and snapshot %+v, want a counted step with %+v",
			first.Kept.ID, first.Entry.Entry, first.AttestationPulls, want)
	}
	mustTake(t, "move the linked pull request", apply("linked-synchronized", intake.PullRequestSynchronized{
		Repo: linked.Repo, Number: linked.Number, Branch: read.Branch,
		Before: firstHead, HeadSHA: nextHead, UpdatedAt: stepClock.Add(time.Second),
	}))

	onTask(t, f.pool, f.engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		adapter := workflowcore.New(adapterStore(f.engine), f.engine)
		report := completedBy(t, key, claim.RoleTester, "test-c", task, "pass")
		report.Entry = first.Entry.Entry
		event := coreworkflow.NewReport(workflowcore.TimeOf(f.engine.Now()), workflowcore.ReportOf("tested", routed(report, &s.issue, s.plan)))
		before, err := adapter.Load(ctx, tx, key, event, corerun.Kept[coreworkflow.Effect]{})
		if err != nil {
			return err
		}
		after, effects := coreworkflow.Step(before, event)
		if len(after.Evidence) != 1 || after.Evidence[0].Verdict != coreworkflow.VerdictPass {
			t.Fatalf("the first run's report kept evidence %+v with effects %+v, want one passing attestation", after.Evidence, effects)
		}

		// Put a newer start at this entry before saving the core's decision. The adapter must
		// write the step of the run the core adjudicated, not re-derive the newest start in SQL.
		place := first.Ref.Place()
		step := standing{place: place, role: stepRole(first.Kept.Role), typ: plan.Type(first.Kept.Type)}
		if err := f.engine.startStep(ctx, tx, &s, step, agentClaim(t, key, "test-c-respawn"), first.Entry, taskPull{}); err != nil {
			return err
		}
		next, found, err := f.engine.store.LatestRun(ctx, tx, key, place)
		if err != nil {
			return err
		}
		if want := (record.AttestationPull{Repo: linked.Repo, Number: linked.Number, Head: nextHead}); !found ||
			next.Ref.Starts() <= first.Ref.Starts() || next.Kept.ID == "" || next.Kept.ID == first.Kept.ID ||
			next.Entry.Entry != first.Entry.Entry || !slices.Contains(next.AttestationPulls, want) {
			t.Fatalf("newer tester run = %+v (found %t), want a new step at entry %d with %+v", next, found, first.Entry.Entry, want)
		}
		return adapter.Save(ctx, tx, key, before, after)
	})

	var stepID string
	if err := f.pool.QueryRow(t.Context(), `select step_id from task_attestations where issue = $1 and task = $2 and attester = $2`,
		key, task).Scan(&stepID); err != nil {
		t.Fatalf("read the stored attestation of %s: %v", task, err)
	}
	if stepID != first.Kept.ID {
		t.Errorf("stored attestation step = %q, want the reporting run's step %q", stepID, first.Kept.ID)
	}
	var published []record.AttestationRecord
	for _, row := range issueOutboxOf(t, f.pool, key, string(record.OutboxKindAttestationRecord)) {
		var payload record.AttestationRecord
		if err := json.Unmarshal(row.payload, &payload); err != nil {
			t.Fatalf("decode attestation payload %s: %v", row.payload, err)
		}
		if payload.Repo == linked.Repo && payload.PullRequest == linked.Number {
			published = append(published, payload)
		}
	}
	if len(published) != 1 || published[0].ReadHead != firstHead || published[0].Step != first.Kept.ID || published[0].Verdict != "pass" {
		t.Errorf("queued attestations for %s#%d = %+v, want one pass at %s from the reporting run's step %q",
			linked.Repo, linked.Number, published, firstHead, first.Kept.ID)
	}
}

func TestARecordedAttesterStartKeepsThePlannedReadHead(t *testing.T) {
	t.Parallel()
	const task, passed = "c", "1111111111111111111111111111111111111111"
	f := newAttestationFixture(t, planTask{id: task, steps: []string{"implementer", "tester"},
		agents: []claim.Agent{"impl-c", "test-c"}, state: record.TaskWaiting})
	key, gen := f.issue.Key, f.issue.Generation
	// Apply the move and record the start in one fact, as admission does. If the boot
	// ran between them, it would supply an uncounted run and leave no start to record.
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.SetPassedHead(ctx, tx, key, gen, task, passed); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, key, gen, task, "", nil); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, gen, task), stepPlace(2), record.TaskRunning); err != nil {
			return err
		}
		return f.engine.StartStepRecord(ctx, tx, f.issue)
	})
	var run record.Run
	var found bool
	ctx := t.Context()
	seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
		run, found, err = record.NewStore().LatestRun(ctx, tx, key, stepPlace(2).StepPlace(task))
		return err
	})
	own := f.pulls[task]
	want := []record.AttestationPull{{Repo: own.Repo, Number: own.Number, Head: passed}}
	if !found || run.Ref.Starts() == 0 {
		t.Fatalf("record-only tester start = %v (found %t), want a counted start", run.Ref, found)
	}
	if !slices.Equal(run.AttestationPulls, want) {
		t.Fatalf("record-only tester start snapshot = %+v, want %+v", run.AttestationPulls, want)
	}
}

func TestABootRestoredAttesterCannotCreditAnUnrecordedLinkedHead(t *testing.T) {
	t.Parallel()
	const (
		source = "1111111111111111111111111111111111111111"
		joined = "2222222222222222222222222222222222222222"
		before = "3333333333333333333333333333333333333333"
		after  = "4444444444444444444444444444444444444444"
	)
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{"test-c", "rev-c"},
			needs: []string{"a"}, state: record.TaskWaiting})
	key, gen := f.issue.Key, f.issue.Generation
	input, own := f.pulls["a"], f.pulls["c"]
	linked := intake.PullRequestLink{Repo: "acme/widgets", Number: 42}
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "link the pull request", apply("link", linkEvent(t, f.pool, key, "", 2, linked)))
	read := linkRead(key, linked.Repo, linked.Number, record.PullRequestOpen, own.Branch)
	read.HeadSHA, read.UpdatedAt = before, stepClock.Add(-time.Second)
	mustTake(t, "record the linked head", apply("link-read", read))
	mustTake(t, "record the later linked head before reconstructing the tester's run", apply("linked-sync", intake.PullRequestSynchronized{
		Repo: linked.Repo, Number: linked.Number, Branch: read.Branch,
		Before: before, HeadSHA: after, UpdatedAt: stepClock.Add(time.Second),
	}))
	if pr := storedPullRequest(t, f.pool, linked.Repo, linked.Number); pr == nil || !pr.Linked || pr.Draft || pr.HeadSHA != after {
		t.Fatalf("linked pull request = %+v, want a ready linked pull request at the later head %s", pr, after)
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		a := storedTaskID(t, tx, records, key, gen, "a")
		run, err := records.StartRun(ctx, tx, a, stepPlace(1), record.RunStart{
			Claim: agentClaim(t, key, "impl-a"), StartedAt: read.UpdatedAt, Entry: record.RunEntry{Entry: 1},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: StepID(key, gen, ref.Place(), ref.Starts()), Role: "implementer", Type: string(plan.TypeImplementation)}
			},
			PullRequestRead: true, PullRequest: &input,
		})
		if err != nil {
			return err
		}
		if _, ended, err := records.EndRun(ctx, tx, run.Ref, source); err != nil {
			return err
		} else if !ended {
			return fmt.Errorf("the input's implementation run did not end")
		}
		if err := records.MoveTask(ctx, tx, a, stepPlace(1), record.TaskPassed); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, key, gen, "a", source); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, key, gen, "a", source, nil); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, key, gen, "c", joined, map[string]string{"a": source}); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, gen, "c"), stepPlace(1), record.TaskRunning)
	})
	seedPhase(t, f.pool, record.PhaseRow{Issue: key, Role: claim.RoleTester, StepTask: "c", StepPlace: 1})
	releaseBeforeEntry(t, f.pool, key, claim.RoleTester, 7, stepClock)
	if opened := openUncountedRuns(t, f.pool, f.engine); opened != 1 {
		t.Fatalf("boot opened %d runs, want the tester's uncounted run", opened)
	}
	run := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleTester)
	if run.Ref.Starts() != 0 || run.Entry.Entry != 7 || run.AttestationPulls != nil {
		t.Fatalf("boot restored the wrong tester run: %+v", run)
	}
	report := completedBy(t, key, claim.RoleTester, "test-c", "c", "pass")
	report.Entry, report.Commit = run.Entry.Entry, joined
	mustTake(t, "complete the restored tester entry", apply("restored-tester", report))

	var got []record.AttestationPull
	for _, row := range issueOutboxOf(t, f.pool, key, string(record.OutboxKindAttestationRecord)) {
		var a record.AttestationRecord
		if err := json.Unmarshal(row.payload, &a); err != nil {
			t.Fatal(err)
		}
		if a.Step != run.Kept.ID || a.Entry != run.Entry.Entry || a.Verdict != "pass" || a.Task != "a" || a.SourceHead != source {
			t.Errorf("unexpected attestation from the restored run: %+v", a)
		}
		got = append(got, record.AttestationPull{Repo: a.Repo, Number: a.PullRequest, Head: a.ReadHead})
	}
	want := []record.AttestationPull{
		{Repo: input.Repo, Number: input.Number, Head: source},
		{Repo: own.Repo, Number: own.Number, Head: joined},
	}
	if len(got) != len(want) || !slices.Contains(got, want[0]) || !slices.Contains(got, want[1]) {
		t.Fatalf("restored run published %+v, want %+v and no endorsement of the linked pull request", got, want)
	}
}

func TestAFailedAttestationRevokesThePassForALinkedPullRequestLeftOutAsDraft(t *testing.T) {
	t.Parallel()
	const (
		task       = "c"
		firstHead  = "1111111111111111111111111111111111111111"
		linkedHead = "2222222222222222222222222222222222222222"
	)
	f := newAttestationFixture(t, planTask{id: task, steps: []string{"implementer", "tester", "reviewer"},
		agents: []claim.Agent{"impl-c", "test-c", "rev-c"}, state: record.TaskRunning, place: stepPlace(1)})
	key, own := f.issue.Key, f.pulls[task]
	linked := intake.PullRequestLink{Repo: "acme/widgets", Number: 42}
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "link the pull request", apply("link", linkEvent(t, f.pool, key, "", 2, linked)))
	read := linkRead(key, linked.Repo, linked.Number, record.PullRequestOpen, own.Branch)
	read.HeadSHA, read.UpdatedAt = firstHead, stepClock.Add(-time.Second)
	mustTake(t, "read the linked pull request", apply("link-read", read))
	deliverStart(t, f.pool, key, task, claim.RoleImplementer)
	mustTake(t, "complete implementation", f.complete(task, claim.RoleImplementer, "impl-c", "", "implemented"))

	returnToTesting := func(id string) {
		t.Helper()
		start := deliverStart(t, f.pool, key, task, claim.RoleReviewer)
		mustTake(t, "request another test", apply(id, intake.BackwardMove{
			Issue: key, Task: task, Requester: claim.RoleReviewer, To: phase.Testing,
			By: start.Claim, Reason: "Run the tests again.",
		}))
	}
	deliverStart(t, f.pool, key, task, claim.RoleTester)
	mustTake(t, "pass the first test", f.complete(task, claim.RoleTester, "test-c", "pass", "first-pass"))
	mustTake(t, "move the linked pull request", apply("linked-synchronized", intake.PullRequestSynchronized{
		Repo: linked.Repo, Number: linked.Number, Branch: read.Branch,
		Before: firstHead, HeadSHA: linkedHead, UpdatedAt: stepClock.Add(time.Second),
	}))
	returnToTesting("first-return")
	deliverStart(t, f.pool, key, task, claim.RoleTester)
	mustTake(t, "pass the second test", f.complete(task, claim.RoleTester, "test-c", "pass", "second-pass"))
	var sawPass bool
	for _, row := range issueOutboxOf(t, f.pool, key, string(record.OutboxKindAttestationRecord)) {
		var a record.AttestationRecord
		if err := json.Unmarshal(row.payload, &a); err != nil {
			t.Fatal(err)
		}
		sawPass = sawPass || a.Repo == linked.Repo && a.PullRequest == linked.Number && a.ReadHead == linkedHead && a.Verdict == "pass"
	}
	if !sawPass {
		t.Fatalf("no pass for %s#%d at its latest tested head %s", linked.Repo, linked.Number, linkedHead)
	}

	draft := intake.PullRequestDraft{Repo: linked.Repo, Number: linked.Number, HeadSHA: linkedHead, Draft: true, UpdatedAt: stepClock.Add(2 * time.Second)}
	mustTake(t, "mark the linked pull request as draft", apply("draft", draft))
	returnToTesting("second-return")
	deliverStart(t, f.pool, key, task, claim.RoleTester)
	run := taskRoleRun(t, f.pool, f.engine, key, task, claim.RoleTester)
	if want := []record.AttestationPull{{Repo: own.Repo, Number: own.Number, Head: own.HeadSHA}}; !slices.Equal(run.AttestationPulls, want) {
		t.Fatalf("failing tester launch snapshot = %+v, want %+v", run.AttestationPulls, want)
	}
	mustTake(t, "fail the third test", f.complete(task, claim.RoleTester, "test-c", "fail", "failed"))
	draft.Draft, draft.UpdatedAt = false, stepClock.Add(3*time.Second)
	mustTake(t, "mark the same linked head ready again", apply("ready", draft))
	if pr := storedPullRequest(t, f.pool, linked.Repo, linked.Number); pr == nil || pr.Draft || pr.HeadSHA != linkedHead {
		t.Fatalf("linked pull request = %+v, want a ready pull request at %s", pr, linkedHead)
	}

	want := []record.AttestationPull{
		{Repo: own.Repo, Number: own.Number, Head: own.HeadSHA},
		{Repo: linked.Repo, Number: linked.Number, Head: linkedHead},
	}
	assertFailures := func(source string, generation uint64) {
		t.Helper()
		var failed []record.AttestationPull
		for _, row := range issueOutboxOf(t, f.pool, key, string(record.OutboxKindAttestationRecord)) {
			var a record.AttestationRecord
			if err := json.Unmarshal(row.payload, &a); err != nil {
				t.Fatal(err)
			}
			if a.Generation == generation && a.Step == run.Kept.ID && a.Entry == run.Entry.Entry && a.Verdict == "fail" {
				failed = append(failed, record.AttestationPull{Repo: a.Repo, Number: a.PullRequest, Head: a.ReadHead})
			}
		}
		if len(failed) != len(want) || !slices.Contains(failed, want[0]) || !slices.Contains(failed, want[1]) {
			t.Errorf("%s queued fails for %+v, want one fail for each of %+v", source, failed, want)
		}
	}
	drain := func() {
		t.Helper()
		_, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`, key, string(record.OutboxKindAttestationRecord))
		if err != nil {
			t.Fatal(err)
		}
	}
	assertFailures("completion", f.issue.Generation)
	drain()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().QueueOpenAttestations(t.Context(), tx, f.issue.Project)
		return err
	})
	assertFailures("boot", f.issue.Generation)
	drain()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().CarryPlan(t.Context(), tx, key, f.issue.Generation, f.issue.Generation+1, true)
	})
	assertFailures("carry", f.issue.Generation+1)
}

func TestReviewerChangesRevokesBothLinkedPassesEvenWhenOneLinkWasNotReadAgain(t *testing.T) {
	t.Parallel()
	const task = "c"
	f := newAttestationFixture(t, planTask{id: task, steps: []string{"implementer", "reviewer", "tester"},
		agents: []claim.Agent{"impl-c", "rev-c", "test-c"}, state: record.TaskRunning, place: stepPlace(1)})
	key, own := f.issue.Key, f.pulls[task]
	first := intake.PullRequestLink{Repo: "acme/widgets", Number: 51}
	second := intake.PullRequestLink{Repo: "acme/worker", Number: 52}
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "link both pull requests", apply("link", linkEvent(t, f.pool, key, "", 2, first, second)))
	for i, link := range []intake.PullRequestLink{first, second} {
		read := linkRead(key, link.Repo, link.Number, record.PullRequestOpen, own.Branch)
		read.HeadSHA, read.UpdatedAt = []string{headOne, headTwo}[i], stepClock.Add(-time.Second)
		mustTake(t, "read the linked pull request", apply(fmt.Sprintf("read-%d", link.Number), read))
		cleanMergeState(t, f.pool, link.Repo, link.Number)
	}
	deliverStart(t, f.pool, key, task, claim.RoleImplementer)
	mustTake(t, "complete implementation", f.complete(task, claim.RoleImplementer, "impl-c", "", "implemented"))

	linkedFirst := record.AttestationPull{Repo: first.Repo, Number: first.Number, Head: headOne}
	linkedSecond := record.AttestationPull{Repo: second.Repo, Number: second.Number, Head: headTwo}
	want := []record.AttestationPull{{Repo: own.Repo, Number: own.Number, Head: own.HeadSHA}, linkedFirst, linkedSecond}
	publications := func(run record.Run, verdict string) {
		t.Helper()
		var pulls []record.AttestationPull
		for _, row := range issueOutboxOf(t, f.pool, key, string(record.OutboxKindAttestationRecord)) {
			var a record.AttestationRecord
			if err := json.Unmarshal(row.payload, &a); err != nil {
				t.Fatal(err)
			}
			if a.Step == run.Kept.ID && a.Entry == run.Entry.Entry && a.Verdict == verdict {
				pulls = append(pulls, record.AttestationPull{Repo: a.Repo, Number: a.PullRequest, Head: a.ReadHead})
			}
		}
		if len(pulls) != len(want) || !slices.Contains(pulls, want[0]) || !slices.Contains(pulls, linkedFirst) || !slices.Contains(pulls, linkedSecond) {
			t.Fatalf("review entry %d published %s for %+v, want one %s for each of %+v", run.Entry.Entry, verdict, pulls, verdict, want)
		}
	}

	deliverStart(t, f.pool, key, task, claim.RoleReviewer)
	approved := taskRoleRun(t, f.pool, f.engine, key, task, claim.RoleReviewer)
	if !slices.Equal(approved.AttestationPulls, want) {
		t.Fatalf("the first review was given %+v, want %+v", approved.AttestationPulls, want)
	}
	mustTake(t, "approve both linked heads", f.complete(task, claim.RoleReviewer, "rev-c", "pass", "approved"))
	publications(approved, "pass")

	mustTake(t, "mark the second linked pull request as draft", apply("draft", intake.PullRequestDraft{
		Repo: second.Repo, Number: second.Number, HeadSHA: headTwo, Draft: true, UpdatedAt: stepClock.Add(time.Second),
	}))
	tester := deliverStart(t, f.pool, key, task, claim.RoleTester)
	mustTake(t, "ask for a fresh review", apply("another-review", intake.BackwardMove{Issue: key, Task: task,
		Requester: claim.RoleTester, To: phase.Reviewing, By: tester.Claim, Reason: "Review after the draft change."}))
	deliverStart(t, f.pool, key, task, claim.RoleReviewer)
	rejected := taskRoleRun(t, f.pool, f.engine, key, task, claim.RoleReviewer)
	if rejected.Entry.Entry <= approved.Entry.Entry || !slices.Equal(rejected.AttestationPulls, want[:2]) {
		t.Fatalf("the second review entry %d was given %+v, want a new entry given only %+v", rejected.Entry.Entry, rejected.AttestationPulls, want[:2])
	}
	mustTake(t, "request changes", f.complete(task, claim.RoleReviewer, "rev-c", "fail", "rejected"))
	publications(rejected, "fail")
	decisionOf(t, f.pool, first.Repo, first.Number, "changes_requested", headOne, "the reviewer requests changes")
	decisionOf(t, f.pool, second.Repo, second.Number, "", "", "the draft was not decided in this round")
	assertWalksAt(t, f.pool, f.engine, key, phase.Implementing, stepPlace(1))
}

func TestOwnerAcceptanceDoesNotChangeAttestations(t *testing.T) {
	t.Parallel()
	for _, reject := range []bool{true, false} {
		name := "sign off"
		if reject {
			name = "send back"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const task = "c"
			f := newAttestationFixture(t, planTask{id: task, steps: []string{"implementer", "reviewer", "acceptance:owner"},
				agents: []claim.Agent{"impl-c", "rev-c", "owner"}, state: record.TaskRunning, place: stepPlace(1)})
			key, own := f.issue.Key, f.pulls[task]
			linked := intake.PullRequestLink{Repo: "acme/widgets", Number: 51}
			apply := applyFactsRaw(t, f.pool, f.engine)
			mustTake(t, "link the pull request", apply("link", linkEvent(t, f.pool, key, "", 2, linked)))
			read := linkRead(key, linked.Repo, linked.Number, record.PullRequestOpen, "fix/widgets")
			read.HeadSHA, read.UpdatedAt = headOne, stepClock.Add(-time.Second)
			mustTake(t, "read the linked pull request", apply("linked-read", read))
			cleanMergeState(t, f.pool, linked.Repo, linked.Number)
			deliverStart(t, f.pool, key, task, claim.RoleImplementer)
			mustTake(t, "complete implementation", f.complete(task, claim.RoleImplementer, "impl-c", "", "implemented"))
			deliverStart(t, f.pool, key, task, claim.RoleReviewer)
			mustTake(t, "approve the work", f.complete(task, claim.RoleReviewer, "rev-c", "pass", "approved"))
			assertWalksAt(t, f.pool, f.engine, key, phase.Accepting, stepPlace(3))

			assertOnlyReviewPass := func() {
				t.Helper()
				var evidence []record.Attestation
				seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
					evidence, err = f.engine.store.Attestations(t.Context(), tx, key, f.issue.Generation)
					return err
				})
				if len(evidence) != 1 || evidence[0].Position != 2 || evidence[0].Verdict != "pass" || evidence[0].Report != "approved" {
					t.Fatalf("stored attestations = %+v, want only the reviewer's pass", evidence)
				}
				var pulls []record.AttestationPull
				for _, row := range issueOutboxOf(t, f.pool, key, string(record.OutboxKindAttestationRecord)) {
					var a record.AttestationRecord
					if err := json.Unmarshal(row.payload, &a); err != nil {
						t.Fatal(err)
					}
					if a.Place != 2 || a.Verdict != "pass" || a.Report != "approved" {
						t.Fatalf("queued attestation = %+v, want only passes from the reviewer", a)
					}
					pulls = append(pulls, record.AttestationPull{Repo: a.Repo, Number: a.PullRequest, Head: a.ReadHead})
				}
				ownPass := record.AttestationPull{Repo: own.Repo, Number: own.Number, Head: own.HeadSHA}
				linkedPass := record.AttestationPull{Repo: linked.Repo, Number: linked.Number, Head: headOne}
				if len(pulls) != 2 || !slices.Contains(pulls, ownPass) || !slices.Contains(pulls, linkedPass) {
					t.Fatalf("queued passes for %+v, want one each for %+v and %+v", pulls, ownPass, linkedPass)
				}
			}
			assertOnlyReviewPass()
			if reject {
				back := rootsMoveBack(t, f.pool, f.engine, key, phase.Implementing, "The change misses a case.")
				mustTake(t, "send the work back", apply("owner-return", back))
				assertWalksAt(t, f.pool, f.engine, key, phase.Implementing, stepPlace(1))
			} else {
				mustTake(t, "sign off", apply("owner-sign-off", rootsSignOff(t, f.pool, f.engine, key)))
				proveTaskHead(t, f.pool, f.engine, key, task)
				assertWalksAt(t, f.pool, f.engine, key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
			}
			assertOnlyReviewPass()
		})
	}
}

func TestFailedAttestedInputReturnsOnceToItsLastImplementationAndRejoins(t *testing.T) {
	t.Parallel()
	pool, engine := attestationPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"planner", "implementer"}, agents: []claim.Agent{"planner", "implementer"}, state: record.TaskPassed, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{"tester", "reviewer"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)})
	records := record.NewStore()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		if err := records.MarkRunStarted(ctx, tx, root.Key, 1, root.Key, stepClock, true); err != nil {
			return err
		}
		for _, id := range []string{"a", "b", "c"} {
			if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, root.Key, 1, id)); err != nil {
				return err
			}
		}
		stored, err := records.Plan(ctx, tx, root.Key, 1)
		if err != nil {
			return err
		}
		inputs, _ := stored.JoinInputs("c")
		if err := records.SetJoinedHeads(ctx, tx, root.Key, 1, "c", "joined-1", inputs); err != nil {
			return err
		}
		if _, err := records.WaitForJoin(ctx, tx, root.Key, 1, "c", stepClock); err != nil {
			return err
		}
		return records.SetStepWait(ctx, tx, root.Key, 1, "c", record.StepWaitNone, nil)
	})
	assertAttestationRun(t, pool, root.Key, root.Generation)
	// The issue branch must hold only the task's pull request, not the generic root #42.
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
	})
	seedTaskPRs(t, pool, root.Key, "a", "b", "c")
	pulls := pullRequestsOf(t, pool, root.Key)
	cPull := pulls[46]
	cPull.HeadSHA = "joined-1"
	seedPR(t, pool, cPull)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
		agentClaim(t, root.Key, "implementer"), record.RunEntry{Entry: 1, Task: "the original implementation"}, stepClock, false)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, root.Key, "implementer-2"), record.RunEntry{Entry: 1, Task: "the original implementation"}, stepClock, false)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, started := range []struct {
			task  string
			role  claim.Role
			place int
		}{{"a", claim.RoleImplementer, 2}, {"b", claim.RoleImplementer, 1}} {
			if err := records.PutPhase(t.Context(), tx, record.PhaseRow{Issue: root.Key, Role: started.role,
				StepTask: started.task, StepPlace: started.place,
				HandoffCommit: "head-" + started.task, HandoffRecord: "original-" + started.task,
				HandoffVersion: 1, CompletedAt: stepClock}); err != nil {
				return err
			}
		}
		return nil
	})
	onTask(t, pool, engine, root.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.start(ctx, tx, s, claim.RoleTester, record.WaitedStart{}, taskPull{})
	})
	deliverStart(t, pool, root.Key, "c", claim.RoleTester)
	apply := applyFactsRaw(t, pool, engine)
	failed := completedBy(t, root.Key, claim.RoleTester, "tester", "c", "fail")
	failed.Commit, failed.FailedTasks = "joined-1", []string{"a"}
	mustTake(t, "C's failed read", completeRaw(t, pool, engine, "failed-c", failed))
	if !strings.Contains(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")[0].Task, "head-a") {
		t.Fatal("A's return omitted the rejected input head")
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
	assertTask(t, tasks, "b", record.TaskPassed, stepPlace(1))
	if tasks["c"].StepWait != record.StepWaitAttestation || tasks["a"].Counts.Pass != 1 || tasks["a"].PassedHead != "head-a" {
		t.Fatalf("the return lost the pass or wait: %+v", tasks)
	}
	returned := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")
	if len(returned) != 1 || returned[0].FreshSession || startClaim(t, root.Key, returned[0]) != agentClaim(t, root.Key, "implementer") {
		t.Fatalf("A's failed-input return queued %+v, want one start in its implementation agent's session", returned)
	}
	if result := completeRaw(t, pool, engine, "failed-c", failed); !result.Duplicate {
		t.Fatalf("a replay was not deduplicated: %+v", result)
	}
	// Rebuild the engine on the same store. No in-memory failure list is needed to resume C.
	engine = returnEngine()
	apply = applyFactsRaw(t, pool, engine)
	deliverStart(t, pool, root.Key, "a", claim.RoleImplementer)
	fix := completedBy(t, root.Key, claim.RoleImplementer, "implementer", "a", "")
	fix.Commit, fix.HandoffRecord = "fixed-a", "fixed-a-report"
	fix.Entry = taskRoleRun(t, pool, engine, root.Key, "a", claim.RoleImplementer).Entry.Entry
	aPull := pulls[44]
	mustTake(t, "A's corrected pull request", apply("fixed-a-push", intake.PullRequestSynchronized{
		Repo: aPull.Repo, Number: aPull.Number, Branch: aPull.Branch, Before: aPull.HeadSHA, HeadSHA: fix.Commit}))
	mustTake(t, "A's fix", completeRaw(t, pool, engine, "fixed-a", fix))
	tasks = tasksOf(t, pool, engine, root.Key)
	if tasks["a"].PassedHead != "fixed-a" || tasks["b"].PassedHead != "head-b" || tasks["c"].StepWait != record.StepWaitJoin || tasks["c"].JoinAttempt != 2 {
		t.Fatalf("C did not wait for a new join of the fixed input: %+v", tasks)
	}
	if len(startsOfTask(t, pool, root.Key, claim.RoleTester, "c")) != 0 || len(startsOfTask(t, pool, root.Key, claim.RoleReviewer, "c")) != 0 {
		t.Fatal("C restarted its tester before the join, or started its reviewer before the test")
	}
	joined := intake.TaskJoined{Issue: root.Key, Generation: 1, Task: "c", Branch: tasks["c"].BranchOf(root.Key), Needs: []string{"a", "b"}, Attempt: 1, Head: "joined-1"}
	mustTake(t, "the stale join", apply("old-join", joined))
	if tasksOf(t, pool, engine, root.Key)["c"].StepWait != record.StepWaitJoin || len(startsOfTask(t, pool, root.Key, claim.RoleTester, "c")) != 0 {
		t.Fatal("a stale join released C")
	}
	var stored *record.StoredPlan
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		stored, err = records.Plan(t.Context(), tx, root.Key, 1)
		return err
	})
	joined.Attempt, joined.Head = tasks["c"].JoinAttempt, "joined-2"
	joined.SourceHeads, _ = stored.JoinInputs("c")
	joined.Inputs = maps.Clone(joined.SourceHeads)
	cPull.HeadSHA = "joined-2"
	seedPR(t, pool, cPull)
	mustTake(t, "the corrected join", apply("new-join", joined))
	resumed := startsOfTask(t, pool, root.Key, claim.RoleTester, "c")
	if len(resumed) != 1 || resumed[0].FreshSession || startClaim(t, root.Key, resumed[0]) != agentClaim(t, root.Key, "tester") {
		t.Fatalf("C's tester was not resumed once in its own session: %+v", resumed)
	}
	deliverStart(t, pool, root.Key, "c", claim.RoleTester)
	var evidence []record.Attestation
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		evidence, err = records.Attestations(t.Context(), tx, root.Key, 1)
		return err
	})
	if b, ok := evidenceOf(evidence, "b", "c", 1); !ok || b.Verdict != "pass" || b.ReadHead != "joined-1" {
		t.Fatalf("B's original pass was erased by the re-entry: %+v", evidence)
	}
	passed := completedBy(t, root.Key, claim.RoleTester, "tester", "c", "pass")
	passed.Commit, passed.HandoffRecord = "joined-2", "fixed-test-report"
	mustTake(t, "the corrected test", completeRaw(t, pool, engine, "passed-c", passed))
	if tasksOf(t, pool, engine, root.Key)["c"].Place != stepPlace(2) || len(startsOfTask(t, pool, root.Key, claim.RoleReviewer, "c")) != 1 {
		t.Fatal("the passing test did not start C's sequential reviewer")
	}
	deliverStart(t, pool, root.Key, "c", claim.RoleReviewer)
	if len(startsOfTask(t, pool, root.Key, claim.RoleMerger, "c")) != 0 {
		t.Fatal("merge started before the reviewer attested both inputs")
	}
	reviewRun := taskRoleRun(t, pool, engine, root.Key, "c", claim.RoleReviewer)
	reviewed := reviewCompletionOfRun(root.Key, reviewRun, "joined-2", "pass")
	reviewed.HandoffRecord = "fixed-review-report"
	cPull.MergeState, cPull.Mergeability, cPull.StateReadAt, cPull.EvidenceReadAt = record.MergeStateBehind, record.MergeabilityMergeable, engine.Now(), engine.Now()
	seedPR(t, pool, cPull)
	mustTake(t, "C's completed review", completeRaw(t, pool, engine, "reviewed-c", reviewed))

	checkEvidence := func(tx pgx.Tx, verdict string) error {
		attestations, err := records.Attestations(t.Context(), tx, root.Key, 1)
		if err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			a, ok := evidenceOf(attestations, id, "c", 2)
			if !ok || a.Verdict != verdict || a.Step == "" || a.Step != reviewRun.Kept.ID {
				t.Fatalf("review of %s = %+v (found %t), want %s from the original step %q", id, a, ok, verdict, reviewRun.Kept.ID)
			}
		}
		return nil
	}
	onTask(t, pool, engine, root.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		if err := checkEvidence(tx, "read"); err != nil {
			return err
		}
		_, err := engine.startAgainAt(ctx, tx, s.issue, reviewRun, StepEnd{Result: ResultStopped})
		return err
	})
	if split := taskRoleRun(t, pool, engine, root.Key, "c", claim.RoleReviewer); split.Kept.ID == "" ||
		split.Kept.ID == reviewRun.Kept.ID || split.Entry.Entry != reviewRun.Entry.Entry {
		t.Fatalf("review split gave step %q at entry %d, want a new step at entry %d", split.Kept.ID, split.Entry.Entry, reviewRun.Entry.Entry)
	}
	mustSpend(t, "C's merge state clears", apply("clean-c", intake.PullRequestMergeability{
		Repo: cPull.Repo, Number: cPull.Number, HeadSHA: reviewed.Commit, Base: cPull.Base, Mergeable: record.MergeabilityMergeable,
		MergeState: record.MergeStateClean, ReadAt: engine.Now().Add(time.Second),
	}))
	seedRecord(t, pool, func(tx pgx.Tx) error { return checkEvidence(tx, "pass") })
	for _, id := range []string{"a", "b", "c"} {
		proveTaskHead(t, pool, engine, root.Key, id)
	}
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
	assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
	if len(startsOfTask(t, pool, root.Key, claim.RoleMerger, "c")) != 1 {
		t.Fatal("the fully attested sink did not start its merger")
	}
}

func TestJoinedReviewUsesItsOwnRunAfterAnEarlierReviewStep(t *testing.T) {
	t.Parallel()
	steps := []record.PlanStep{
		{Task: "c", Position: 1, Role: "reviewer", Type: plan.TypeReview},
		{Task: "c", Position: 2, Role: "tester", Type: plan.TypeTesting},
		{Task: "c", Position: 3, Role: "reviewer", Type: plan.TypeReview, Together: true},
	}
	w := Walk{Stored: true, Task: "c", State: record.TaskRunning, Place: stepPlace(2), Steps: steps,
		Line: record.Line(steps, false)}
	place, ok := w.runPlace(claim.RoleReviewer)
	if !ok || place.Place != 3 || place.Task != "c" {
		t.Fatalf("joined review run = %+v, %t; want c step 3", place, ok)
	}
	rows := []record.PhaseRow{
		{Role: claim.RoleReviewer, StepTask: "c", StepPlace: 1, HandoffRecord: "old"},
		{Role: claim.RoleReviewer, StepTask: "c", StepPlace: 3, HandoffRecord: "joined"},
	}
	row, position, _ := roleRowIn(rows, w, claim.RoleReviewer)
	if position != 3 || row.HandoffRecord != "joined" {
		t.Fatalf("joined review row = %+v at %d, want step 3", row, position)
	}
}
func TestEveryAttesterAndEveryCoReadInputMustPassBeforeDone(t *testing.T) {
	t.Parallel()
	stored := &record.StoredPlan{TaskAttestations: true, Tasks: []record.PlanTask{
		{Task: "a", State: record.TaskPassed, PassedHead: "a"},
		{Task: "b", State: record.TaskPassed, PassedHead: "b"},
		{Task: "c", Needs: []string{"a", "b"}},
		{Task: "d", Needs: []string{"a"}},
	}, Steps: map[string][]record.PlanStep{
		"a": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"b": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"c": {{Position: 1, Role: "tester", Type: "testing"}, {Position: 2, Role: "reviewer", Type: "review"}},
		"d": {{Position: 1, Role: "reviewer", Type: "review"}},
	}}
	var evidence []record.Attestation
	for _, id := range []string{"a", "b"} {
		for _, position := range []int{1, 2} {
			evidence = append(evidence, record.Attestation{Task: id, Attester: "c", Position: position, SourceHead: id, ReadHead: "joined-c", Verdict: "pass"})
		}
	}
	if taskAttested(stored, "b", evidence) {
		t.Fatal("B became final while D could still return A and require C to re-read both inputs")
	}
	evidence = append(evidence, record.Attestation{Task: "a", Attester: "d", Position: 1, SourceHead: "a", ReadHead: "joined-d", Verdict: "pass"})
	if !taskAttested(stored, "a", evidence) || !taskAttested(stored, "b", evidence) {
		t.Fatal("complete per-step coverage did not satisfy attestation")
	}
	for missing := range evidence {
		without := append([]record.Attestation{}, evidence[:missing]...)
		without = append(without, evidence[missing+1:]...)
		if taskAttested(stored, "b", without) {
			t.Fatalf("omitting required evidence %+v still released B", evidence[missing])
		}
	}
	stored.Tasks[0].PassedHead = "fixed-a"
	if taskAttested(stored, "a", evidence) || taskAttested(stored, "b", evidence) {
		t.Fatal("an old-head pass attested a later implementation commit")
	}
}

func taskRoleRow(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, role claim.Role) record.PhaseRow {
	t.Helper()
	var row record.PhaseRow
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		var err error
		row, err = engine.phaseRowOn(ctx, tx, s.issue, s.walk, role)
		return err
	})
	return row
}

func taskRoleRun(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, role claim.Role) record.Run {
	t.Helper()
	var run record.Run
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		var err error
		run, err = engine.entryRunOn(ctx, tx, s.issue, s.walk, role)
		return err
	})
	return run
}

// proveTaskHead delivers the read-only outbox's verified fact. Real-Git tests exercise the
// producer; these workflow tests keep its entry, attempt, source-head and current-PR fences.
func proveTaskHead(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, id string) {
	t.Helper()
	var fact intake.TaskJoined
	onTask(t, pool, engine, key, id, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		task, _ := s.plan.TaskOf(id)
		inputs, ready := s.plan.JoinInputs(id)
		if !ready {
			t.Fatalf("task %s has no ready input snapshot", id)
		}
		evidence, err := engine.store.Attestations(ctx, tx, key, s.issue.Generation)
		if err != nil {
			return err
		}
		maps.Copy(inputs, s.plan.NeededAttestationHeads(id, evidence))
		run, err := engine.entryRunOn(ctx, tx, s.issue, s.walk, record.StepRoleAt(s.walk.Steps, task.Place))
		if err != nil {
			return err
		}
		fact = intake.TaskJoined{Issue: key, Generation: s.issue.Generation, Task: id, Branch: task.BranchOf(key),
			Needs: task.Needs, Attempt: task.JoinAttempt, Head: task.JoinedHead, Inputs: maps.Clone(inputs), SourceHeads: inputs,
			ReadAttestations: true, AttestationPosition: task.Place.Position, AttestationEntry: run.Entry.Entry}
		fact.Inputs["head:"+id] = task.JoinedHead
		return nil
	})
	mustTake(t, "verified final head of "+id, applyFactsRaw(t, pool, engine)("verified-head-"+id, fact))
}

type attestationFixture struct {
	t      *testing.T
	pool   *pgxpool.Pool
	engine *Engine
	issue  record.Issue
	pulls  map[string]record.PullRequest
}

func newAttestationFixture(t *testing.T, tasks ...planTask) *attestationFixture {
	t.Helper()
	f := &attestationFixture{t: t, pool: attestationPool(t), engine: returnEngine(), pulls: map[string]record.PullRequest{}}
	f.issue = stepRoot(t, f.pool, phase.Testing)
	seedTasks(t, f.pool, f.issue.Key, 1, tasks...)
	// The issue branch must hold only the task's pull request, not the generic root #42.
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
	})
	ids := make([]string, len(tasks))
	for i, task := range tasks {
		ids[i] = task.id
	}
	seedTaskPRs(t, f.pool, f.issue.Key, ids...)
	pulls := pullRequestsOf(t, f.pool, f.issue.Key)
	for i, id := range ids {
		f.pulls[id] = pulls[44+i]
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.MarkRunStarted(ctx, tx, f.issue.Key, 1, f.issue.Key, stepClock, true); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		for _, task := range tasks {
			inputs, _ := stored.JoinInputs(task.id)
			if err := records.SetJoinedHeads(ctx, tx, f.issue.Key, 1, task.id, "head-"+task.id, inputs); err != nil {
				return err
			}
			if task.state == record.TaskPassed {
				for _, step := range stored.Steps[task.id] {
					if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key, Role: claim.Role(step.Role),
						StepTask: task.id, StepPlace: step.Position,
						HandoffCommit: "head-" + task.id, HandoffRecord: "original-" + task.id + "-" + step.Role,
						HandoffVersion: 1, CompletedAt: stepClock}); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	for _, task := range tasks {
		if task.state != record.TaskPassed {
			continue
		}
		for i, word := range task.steps {
			role, _, _ := strings.Cut(word, ":")
			seedRunAt(t, f.pool, f.issue.Key, 1, record.StepPlace{Task: task.id, Kind: record.PlaceStep, Place: i + 1},
				agentClaim(t, f.issue.Key, task.agents[i]), record.RunEntry{Entry: 1, Task: "the completed own " + role + " step"}, stepClock, false)
		}
	}
	assertAttestationRun(t, f.pool, f.issue.Key, 1)
	for _, task := range tasks {
		if task.state == record.TaskRunning {
			onTask(t, f.pool, f.engine, f.issue.Key, task.id, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				return f.engine.start(ctx, tx, s, s.walk.endingRole(s.workPhase()), record.WaitedStart{}, taskPull{})
			})
		}
	}
	return f
}

// assertAttestationRun fails unless run generation of key selects task attestation
// (record.RunRetro.TaskAttestations), so a test on attestationPool cannot walk a legacy-mode run
// unseen.
func assertAttestationRun(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	var run *record.RunRetro
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		run, err = record.NewStore().RunRetro(t.Context(), tx, key, generation)
		return err
	})
	if run == nil || !run.TaskAttestations {
		t.Fatalf("run %d of %s is a legacy-mode run (%+v), want one that selects task attestation", generation, key, run)
	}
}

func (f *attestationFixture) complete(id string, role claim.Role, agent claim.Agent, verdict, report string, failed ...string) intake.Result {
	f.t.Helper()
	fact := completedBy(f.t, f.issue.Key, role, agent, id, verdict)
	fact.HandoffRecord, fact.FailedTasks = report, failed
	fact.Entry = taskRoleRun(f.t, f.pool, f.engine, f.issue.Key, id, role).Entry.Entry
	key := report
	if len(failed) > 0 {
		ordered := slices.Clone(failed)
		slices.Sort(ordered)
		key += ":failed:" + strings.Join(ordered, ",")
	}
	return completeRaw(f.t, f.pool, f.engine, key, fact)
}

func attestationMessages(t *testing.T, pool *pgxpool.Pool, issue string) []record.CapPrompt {
	t.Helper()
	var messages []record.CapPrompt
	for _, row := range issueOutboxOf(t, pool, issue, string(record.OutboxKindCapPrompt)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindCapPrompt, Issue: issue, Payload: row.payload})
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, payload.(record.CapPrompt))
	}
	return messages
}

// deliverStart stands for the outbox running the one queued start of role's step of task, after
// which that step's agent works it and completes it: the outbox deletes a row it ran, as
// deliverRetro stands for the run of a retro's start. A start still queued is one no agent took,
// and a later start of the same plan task is written in its place (record.Postgres.EnqueueStart),
// so a walk that leaves its starts queued cannot tell the starts a transition makes. It fails
// unless exactly one such start is queued, and answers it.
func deliverStart(t *testing.T, pool *pgxpool.Pool, key, task string, role claim.Role) record.SuperviseRequest {
	t.Helper()
	var delivered []record.SuperviseRequest
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindSupervise)) {
		start := decodeSupervise(t, row)
		if start.Op != "start" || start.PlanTask != task || start.Role != role {
			continue
		}
		if _, err := pool.Exec(t.Context(), `delete from outbox where id = $1`, row.id); err != nil {
			t.Fatalf("deliver the start of task %s's %s: %v", task, role, err)
		}
		delivered = append(delivered, start)
	}
	if len(delivered) != 1 {
		t.Fatalf("task %s's %s had %d queued starts to take, want one: %+v", task, role, len(delivered), delivered)
	}
	return delivered[0]
}

// taskStarts is each queued start of task's steps, of any role, oldest first.
func taskStarts(t *testing.T, pool *pgxpool.Pool, key, task string) []record.SuperviseRequest {
	t.Helper()
	return slices.DeleteFunc(superviseRowsOf(t, pool, key, "start"), func(start record.SuperviseRequest) bool { return start.PlanTask != task })
}

func TestAnImplementingDependentContinuesItsOwnStepsDuringAnInputRepair(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-d", "test-d"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"test-e"}, needs: []string{"c", "d"}, state: record.TaskWaiting})
	// C's tester and D's implementer each took the start of the step it works.
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
	deliverStart(t, f.pool, f.issue.Key, "d", claim.RoleImplementer)
	before := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "d", claim.RoleImplementer)
	mustTake(t, "C failing A", f.complete("c", claim.RoleTester, "test-c", "fail", "failed-a", "a"))
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	after := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "d", claim.RoleImplementer)
	if d.State != record.TaskRunning || d.Place != stepPlace(1) || d.Counts.Pass != 0 || after.Ref != before.Ref || after.Entry != before.Entry ||
		len(taskStarts(t, f.pool, f.issue.Key, "d")) != 0 {
		t.Fatal("the failure message restarted D or changed its active entry")
	}
	messages := attestationMessages(t, f.pool, f.issue.Key)
	if len(messages) != 1 || messages[0].Claim != agentClaim(t, f.issue.Key, "impl-d") ||
		!strings.Contains(messages[0].Body, "head-a") || !strings.Contains(messages[0].Body, "head-c") {
		t.Fatalf("D did not receive the exact failed input/read heads: %+v", messages)
	}
	mustTake(t, "D completing its own implementation during A's repair", f.complete("d", claim.RoleImplementer, "impl-d", "", "d-implemented"))
	if starts := taskStarts(t, f.pool, f.issue.Key, "d"); len(starts) != 1 || starts[0].Role != claim.RoleTester ||
		starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "test-d") {
		t.Fatalf("D's own implementation did not start only its own next step: %+v", starts)
	}
	deliverStart(t, f.pool, f.issue.Key, "d", claim.RoleTester)
	mustTake(t, "D testing its own work during A's repair", f.complete("d", claim.RoleTester, "test-d", "pass", "d-tested"))
	d = tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskPassed || d.Counts.Pass != 0 || d.JoinedHead != "head-d" ||
		len(taskStarts(t, f.pool, f.issue.Key, "d")) != 0 {
		t.Fatalf("D's own work was blocked or restarted during A's repair: %+v", d)
	}
	// A later upstream pass still cannot restart a D that has passed its own steps. A's
	// implementer took its return's start before it completed the repair.
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	fixed := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
	fixed.Commit, fixed.HandoffRecord = "fixed-a", "a-repaired"
	fixed.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
	pr := f.pulls["a"]
	pr.HeadSHA = fixed.Commit
	seedPR(t, f.pool, pr)
	mustTake(t, "A's repaired implementation", completeRaw(t, f.pool, f.engine, "a-repaired", fixed))
	d = tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskPassed || d.Counts.Pass != 0 || len(taskStarts(t, f.pool, f.issue.Key, "d")) != 0 {
		t.Fatalf("A's pass automatically returned D: %+v", d)
	}
}

func TestReviewCompletionReturnsOnlyTheFailedInputWithItsReport(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	key := f.issue.Key
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	report := reviewCompletion(t, f.pool, key, "head-c", "fail")
	report.HandoffRecord = "review-report"
	report.Report = "Full rejection body.\nKeep the second paragraph."
	report.FailedTasks = []string{"a"}
	apply := applyFactsRaw(t, f.pool, f.engine)

	wrong := report
	wrong.Commit = "another-head"
	if result := apply("wrong-review-head", wrong); result.Refusal == nil || reviewerRowOf(t, f.pool, key, "c").Completed() {
		t.Fatalf("the wrong review head was not refused without recording a completion: %+v", result)
	}
	mustTake(t, "the reviewer's failure of A", apply("review-failed-a", report))
	tasks := tasksOf(t, f.pool, f.engine, key)
	if tasks["a"].State != record.TaskRunning || tasks["a"].Counts.Pass != 1 || tasks["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("the completion did not return A once and preserve C's wait: %+v", tasks)
	}
	starts := startsOfTask(t, f.pool, key, claim.RoleImplementer, "a")
	if len(starts) != 1 || startClaim(t, key, starts[0]) != agentClaim(t, key, "impl-a") ||
		!strings.Contains(starts[0].Task, report.Report) || !strings.Contains(starts[0].Task, report.Commit) {
		t.Fatalf("A's implementation did not receive the review report and its head: %+v", starts)
	}
	if !strings.Contains(starts[0].Task, " Reviewer's verdict: changes.") {
		t.Fatalf("A's implementation did not receive the reviewer's changes verdict: %q", starts[0].Task)
	}
	row := reviewerRowOf(t, f.pool, key, "c")
	if row.HandoffRecord != report.HandoffRecord || row.HandoffVersion != 1 || row.HandoffCommit != "head-c" {
		t.Fatalf("the valid report was not preserved: %+v", row)
	}
	if writes := stepWrites(t, f.pool, key); !slices.ContainsFunc(writes, func(write record.StepRecord) bool {
		return write.Task == "c" && write.Role == string(report.Role) && write.Report != nil &&
			*write.Report == report.HandoffRecord && isEnd(write)
	}) {
		t.Fatal("the review's ended step lost its handoff report")
	}
	if result := apply("review-failed-a", report); !result.Duplicate {
		t.Fatalf("replay did not preserve the report's recorded outcome: %+v", result)
	}
	if got := tasksOf(t, f.pool, f.engine, key)["a"].Counts.Pass; got != 1 {
		t.Fatalf("replay returned A again: %d passes, want 1", got)
	}
}

func TestAMultiInputReviewFailureRequiresValidFailedTasks(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)})
	key := f.issue.Key
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	report := reviewCompletion(t, f.pool, key, "head-c", "fail")
	report.Report = "A failed. B passed."
	apply := applyFactsRaw(t, f.pool, f.engine)
	for _, tc := range []struct {
		code   string
		failed []string
	}{
		{code: "FAILED_TASKS_REQUIRED"},
		{code: "FAILED_TASK_INVALID", failed: []string{"c"}},
	} {
		report.FailedTasks = tc.failed
		result := apply(tc.code, report)
		if result.Refusal == nil || result.Refusal.Code != tc.code || !result.Unspent {
			t.Fatalf("review naming %v returned %+v (refusal %+v), want %s, unspent", tc.failed, result, result.Refusal, tc.code)
		}
		tasks := tasksOf(t, f.pool, f.engine, key)
		if tasks["a"].State != record.TaskPassed || tasks["b"].State != record.TaskPassed ||
			tasks["c"].StepWait != record.StepWaitNone || reviewerRowOf(t, f.pool, key, "c").Completed() {
			t.Fatalf("refused review recorded a completion, wait, or return: %+v", tasks)
		}
	}

	report.FailedTasks = []string{"a"}
	mustTake(t, "the corrected completion with the same report", apply("review-failed-a", report))
	tasks := tasksOf(t, f.pool, f.engine, key)
	if tasks["a"].Counts.Pass != 1 || tasks["a"].State != record.TaskRunning || tasks["b"].State != record.TaskPassed ||
		tasks["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("the corrected completion did not return only A once: %+v", tasks)
	}
}

// An unbound open Dispatch child of an issue whose plan holds several tasks holds no start of
// them (root R29: only affected tasks wait, and an open child stops no unrelated parent task):
// the attestation return of the failed input a, and the reread of its attester c after a's fix,
// each start at once while the child is open, and the wait holds neither start
// (record.StartHeldByChildren). Each starts exactly once, in its agent's own session, and the
// child's close starts neither again.
func TestAnUnboundOpenChildHoldsNoAttestationReturnOrReread(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"return", "reread"} {
		t.Run(boundary, func(t *testing.T) {
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			// C's tester took the start of its step before it failed A.
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
			if boundary == "return" {
				mirrorChild(t, f.pool, cwChild, f.issue.Key, "todo", 1)
			}
			mustTake(t, "the failed attestation", f.complete("c", claim.RoleTester, "test-c", "fail", "failed-a", "a"))
			started, role, agent := "a", claim.RoleImplementer, claim.Agent("impl-a")
			if boundary == "reread" {
				mirrorChild(t, f.pool, cwChild, f.issue.Key, "todo", 1)
				// The implementation was already active when the child opened: its agent took the
				// return's start and completes its entry.
				deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
				pr := f.pulls["a"]
				pr.HeadSHA = "fixed-a"
				seedPR(t, f.pool, pr)
				fact := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
				fact.Commit, fact.HandoffRecord = "fixed-a", "fixed-a-report"
				fact.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
				mustTake(t, "the already-running fix", completeRaw(t, f.pool, f.engine, "fixed-a", fact))
				// C's join of the fixed work ends while the child is open.
				c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
				cPull := f.pulls["c"]
				cPull.HeadSHA = "rejoined-c"
				seedPR(t, f.pool, cPull)
				joined := intake.TaskJoined{Issue: f.issue.Key, Generation: 1, Task: "c", Branch: c.BranchOf(f.issue.Key), Needs: c.Needs,
					Attempt: c.JoinAttempt, Head: "rejoined-c", SourceHeads: map[string]string{"a": "fixed-a"}, Inputs: map[string]string{"a": "fixed-a"}}
				mustTake(t, "the join while the child is open", applyFactsRaw(t, f.pool, f.engine)("open-child-join", joined))
				started, role, agent = "c", claim.RoleTester, "test-c"
			}
			startedOnce := func(when string) {
				t.Helper()
				tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
				starts := startsOfTask(t, f.pool, f.issue.Key, role, started)
				if tasks[started].Counts.Pass != 1 || len(starts) != 1 || starts[0].FreshSession ||
					startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, agent) {
					t.Fatalf("%s, the %s of %s stands %+v with the starts %+v, want one start in its agent's own session",
						when, boundary, started, tasks[started], starts)
				}
			}
			onTask(t, f.pool, f.engine, f.issue.Key, started, func(_ context.Context, _ pgx.Tx, s TaskScope) error {
				if record.StartHeldByChildren(s.issue, s.plan, started, s.walk.placePhase()) {
					t.Fatalf("the %s of %s is held by the unbound open child: issue %+v", boundary, started, s.issue.ChildrenWait)
				}
				return nil
			})
			startedOnce("while the child is open")
			mirrorChild(t, f.pool, cwChild, f.issue.Key, "done", 2)
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := f.engine.store.Issue(ctx, tx, f.issue.Key)
				if err != nil {
					return err
				}
				return f.engine.ReturnFromChildren(ctx, tx, *issue)
			})
			startedOnce("after the child's close")
			if waiting := issueOf(t, f.pool, f.engine, f.issue.Key); waiting.ChildrenWait != nil {
				t.Fatalf("%s after the child's close holds the wait %+v, want none", f.issue.Key, waiting.ChildrenWait)
			}
		})
	}
}

func TestANonImplementingChainWaitsForItsResolvedImplementationInputs(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"test-e"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "e", record.StepWaitAttestation, &since)
	})
	f.engine = returnEngine()
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	e := tasksOf(t, f.pool, f.engine, f.issue.Key)["e"]
	if e.StepWait != record.StepWaitAttestation || e.JoinAttempt != 0 ||
		len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "e")) != 1 {
		t.Fatalf("E joined through passed C while the resolved A was still being fixed: %+v", e)
	}
}

func TestOwnerCanStopPassedWorkWithoutStoppingItsReusedAgent(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer:shared"}, agents: []claim.Agent{"shared"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer:shared"}, agents: []claim.Agent{"shared"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"test-e"}, needs: []string{"a", "d"}, state: record.TaskWaiting})
	before := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "d", claim.RoleImplementer)
	mustTake(t, "the owner's stop of passed A", applyFactsRaw(t, f.pool, f.engine)("stop-a", ownersStop(t, f.issue, "a")))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	after := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "d", claim.RoleImplementer)
	if tasks["a"].State != record.TaskStopped || tasks["a"].Place != stepPlace(1) ||
		tasks["d"].State != record.TaskRunning || before.Ref != after.Ref || before.Entry != after.Entry {
		t.Fatalf("the stop lost A's place or changed D's active shared agent: %+v", tasks)
	}
	if len(superviseRowsOf(t, f.pool, f.issue.Key, "step_stop")) != 0 {
		t.Fatal("stopping passed work stopped the agent now serving D")
	}
}

func TestPassedWorkKeepsTheRunningTasksTextOnlyPlanRule(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester:c"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)})
	apply := applyFactsRaw(t, f.pool, f.engine)
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	starts := len(superviseRowsOf(t, f.pool, f.issue.Key, "start"))
	mustTake(t, "a text-only version of passed work", apply("text-version", laterVersion(t, f.issue.Key, 1, 2,
		keyed(t, "a", "Describe the existing implementation more clearly.", []string{"implementer:a"}),
		keyed(t, "b", "Do b.", []string{"implementer:b"}),
		keyed(t, "c", "Do c.", []string{"tester:c"}, "a", "b"))))
	after := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if after.State != record.TaskPassed || after.Place != before.Place || after.PassedHead != before.PassedHead ||
		after.JoinedHead != before.JoinedHead || after.Counts.Pass != before.Counts.Pass ||
		len(superviseRowsOf(t, f.pool, f.issue.Key, "start")) != starts {
		t.Fatal("the text-only version changed passed work's lifecycle or evidence")
	}
	for _, mutation := range []struct {
		name  string
		tasks []plan.Task
	}{
		{"steps", []plan.Task{keyed(t, "a", after.BlockText, []string{"implementer:a", "reviewer:r"}), keyed(t, "b", "Do b.", []string{"implementer:b"}), keyed(t, "c", "Do c.", []string{"tester:c"}, "a", "b")}},
		{"deletion", []plan.Task{keyed(t, "b", "Do b.", []string{"implementer:b"}), keyed(t, "c", "Do c.", []string{"tester:c"}, "b")}},
	} {
		result := apply("changed-"+mutation.name, laterVersion(t, f.issue.Key, 1, 3, mutation.tasks...))
		if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" ||
			!slices.ContainsFunc(result.Refusal.Reasons, func(reason plan.Refusal) bool { return reason.Task == "a" }) {
			t.Fatalf("a version changing passed work's %s was accepted: %+v", mutation.name, result)
		}
		if tasksOf(t, f.pool, f.engine, f.issue.Key)["a"].State != record.TaskPassed {
			t.Fatal("the refused version changed passed work")
		}
	}
}

func TestStartedDependentsReceiveEachHeadOnceAcrossReplayAndRestart(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "f", steps: []string{"implementer"}, agents: []claim.Agent{"impl-f"}, needs: []string{"d"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"tester"}, agents: []claim.Agent{"test-z"}, needs: []string{"c", "f"}, state: record.TaskWaiting})
	mustTake(t, "the failed input", f.complete("c", claim.RoleTester, "test-c", "fail", "failed-a", "a"))
	if len(attestationMessages(t, f.pool, f.issue.Key)) != 2 {
		t.Fatal("the direct and transitive started dependents did not each receive the failed head")
	}
	pr := f.pulls["a"]
	pr.HeadSHA = "fixed-a"
	seedPR(t, f.pool, pr)
	fix := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
	fix.Commit, fix.HandoffRecord = "fixed-a", "a-fixed"
	mustTake(t, "the input's fix", completeRaw(t, f.pool, f.engine, "a-fixed", fix))
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	pr = f.pulls["c"]
	pr.HeadSHA = "corrected-c"
	seedPR(t, f.pool, pr)
	joined := intake.TaskJoined{Issue: f.issue.Key, Generation: 1, Task: "c", Branch: c.BranchOf(f.issue.Key), Needs: c.Needs,
		Attempt: c.JoinAttempt, Head: "corrected-c", SourceHeads: map[string]string{"a": "fixed-a"}, Inputs: map[string]string{"a": "fixed-a"}}
	mustTake(t, "the corrected joined read", applyFactsRaw(t, f.pool, f.engine)("corrected-join", joined))
	passed := completedBy(t, f.issue.Key, claim.RoleTester, "test-c", "c", "pass")
	passed.Commit, passed.HandoffRecord = "corrected-c", "c-passed"
	mustTake(t, "the first attestation of the corrected input", completeRaw(t, f.pool, f.engine, "c-passed", passed))
	messages := attestationMessages(t, f.pool, f.issue.Key)
	for _, agent := range []claim.Agent{"impl-d", "impl-f"} {
		claim := agentClaim(t, f.issue.Key, agent)
		failed, passed := 0, 0
		for _, message := range messages {
			if message.Claim != claim {
				continue
			}
			if strings.Contains(message.Body, "failed attestation at head head-c") {
				failed++
			}
			if strings.Contains(message.Body, "passed attestation at head corrected-c") {
				passed++
			}
		}
		if failed != 1 || passed != 1 {
			t.Fatalf("%s did not receive each exact input-head notification once: %+v", agent, messages)
		}
	}
	for _, id := range []string{"d", "f"} {
		task := tasksOf(t, f.pool, f.engine, f.issue.Key)[id]
		if task.State != record.TaskPassed || task.Counts.Pass != 0 || task.JoinedHead != "head-"+id {
			t.Fatalf("notification restarted passed dependent %s: %+v", id, task)
		}
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `delete from outbox where issue = $1 and kind = 'cap_prompt'`, f.issue.Key)
		return err
	})
	f.engine = returnEngine()
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	if len(attestationMessages(t, f.pool, f.issue.Key)) != 0 {
		t.Fatal("restart recreated notifications whose durable delivery rows already finished")
	}
}

func TestAnAttestationWaitKeepsTheHeadOfItsLastOwnStepPass(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	pr.HeadSHA = "a-newer-unpassed-tip"
	seedPR(t, f.pool, pr)
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		// Acceptance reports no commit. Rechecking its existing gate must not read a new
		// branch tip as a new acceptance or implementation pass.
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.JoinedHead != "head-d" || d.PassedHead != "head-d" || d.State == record.TaskDone ||
		len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "d")) != 0 {
		t.Fatalf("a gate recheck manufactured an own-step pass at the branch tip: %+v", d)
	}
}

func TestTheArchitectCanReturnAnAcceptanceWaitingForAttestation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		sibling   bool
		merged    bool
		otherTree bool
		want      string
	}{
		{name: "only the waiting task"},
		{name: "an open sibling run", sibling: true},
		{name: "already merged", merged: true, want: "BACKWARD_REFUSED"},
		{name: "architect outside the tree", otherTree: true, want: "ISSUE_OUTSIDE_TREE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := planTask{id: "d", steps: []string{"implementer", "tester", "reviewer", "acceptance:owner"},
				agents: []claim.Agent{"impl-d", "test-d", "review-d", "owner"}, state: record.TaskRunning, place: stepPlace(4)}
			tasks := []planTask{target}
			if tc.sibling {
				tasks[0].needs = []string{"a"}
				tasks = append(tasks, planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"},
					state: record.TaskRunning, place: stepPlace(1)})
			}
			f := newAttestationFixture(t, tasks...)
			key, generation := f.issue.Key, f.issue.Generation
			accepting := record.StepPlace{Task: "d", Kind: record.PlaceStep, Place: 4}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), f.engine.store
				run, found, err := records.LatestRun(ctx, tx, key, accepting)
				if err != nil {
					return err
				}
				if !found || run.Mark != record.RunOpen {
					t.Fatalf("fixture has no open acceptance to close: %+v", run)
				}
				if _, _, err := records.EndRun(ctx, tx, run.Ref, "head-d"); err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, key, generation, "d", "head-d"); err != nil {
					return err
				}
				since := stepClock
				return records.SetStepWait(ctx, tx, key, generation, "d", record.StepWaitAttestation, &since)
			})
			const movedHead = "a-newer-unpassed-tip"
			pr := f.pulls["d"]
			pr.HeadSHA = movedHead
			if tc.merged {
				pr.State = record.PullRequestMerged
			}
			seedPR(t, f.pool, pr)
			before := tasksOf(t, f.pool, f.engine, key)
			openStep := func(task string) record.StepEntry {
				var entry record.StepEntry
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					var err error
					entry, err = f.engine.store.OpenStep(t.Context(), tx, key, generation, task)
					return err
				})
				return entry
			}
			entry, sibling := openStep("d"), openStep("a")
			if entry != (record.StepEntry{}) || tc.sibling && sibling.Place.Task != "a" {
				t.Fatalf("fixture open runs = target %+v, sibling %+v; want only the sibling run when present", entry, sibling)
			}
			var siblingStarts []record.SuperviseRequest
			if tc.sibling {
				siblingStarts = startsOfTask(t, f.pool, key, claim.RoleImplementer, "a")
			}
			tree := f.issue.Tree
			if tc.otherTree {
				tree = otherRoot(t, f.pool).Key
			}
			move := intake.BackwardMove{Issue: key, Task: "d", Requester: claim.RoleArchitect, To: phase.Testing,
				Reason: "Test the new pull request head.", By: claim.Token(treeRoleToken(t, tree, claim.RoleArchitect)),
				Generation: generation, Entry: entry}
			result := applyFactsRaw(t, f.pool, f.engine)("return-to-testing", move)
			starts := startsOfTask(t, f.pool, key, claim.RoleTester, "d")
			after := tasksOf(t, f.pool, f.engine, key)
			if tc.want != "" {
				if result.Refusal == nil || result.Refusal.Code != tc.want ||
					tc.merged && !strings.Contains(result.Refusal.Message, "its pull request has merged") {
					t.Fatalf("backward move = %+v, want %s for %s", result.Refusal, tc.want, tc.name)
				}
				if len(starts) != 0 || after["d"].Place != stepPlace(4) || after["d"].StepWait != record.StepWaitAttestation {
					t.Fatalf("refused move changed the waiting task: %+v, starts: %+v", after["d"], starts)
				}
				return
			}
			if result.Refusal != nil {
				t.Fatalf("backward move = %s: %s, want testing", result.Refusal.Code, result.Refusal.Message)
			}
			if d := after["d"]; d.Place != stepPlace(2) || d.StepWait != record.StepWaitNone || d.State != record.TaskRunning ||
				d.BranchOf(key) != before["d"].BranchOf(key) || d.PlanVersion != before["d"].PlanVersion {
				t.Fatalf("return left the task at %+v; want testing with no wait, same branch and plan", d)
			}
			run := taskRoleRun(t, f.pool, f.engine, key, "d", claim.RoleTester)
			if len(starts) != 1 || run.Mark != record.RunOpen || run.StartCommit != movedHead ||
				run.PullRequest == nil || !run.PullRequest.Names(pr.Repo, pr.Number) {
				t.Fatalf("tester starts = %d, run = %+v; want one open run on pull request %d at %s",
					len(starts), run, pr.Number, movedHead)
			}
			if len(startsOfTask(t, f.pool, key, claim.RoleMerger, "d")) != 0 {
				t.Fatal("the old evidence started a merger")
			}
			if tc.sibling && (openStep("a") != sibling || !reflect.DeepEqual(after["a"], before["a"]) ||
				!reflect.DeepEqual(startsOfTask(t, f.pool, key, claim.RoleImplementer, "a"), siblingStarts)) {
				t.Fatal("return changed the sibling's task, open run, or queued starts")
			}
		})
	}
}

// C's pass carries its join's input, A at head-a, to C's passed head head-c, and C's pull request
// merged at head-c. Neither proves that head-c contains A: C stays passed with a read of head-c
// queued, and the read's answer alone is C's coverage at head-c.
func TestAPassedHeadCountsOnlyTheInputsItsOwnReadFound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		contains bool
	}{
		{name: "the head lacks the input"},
		{name: "the head contains the input", contains: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// E keeps the issue in the workflow once C is done.
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
			pr := f.pulls["c"]
			pr.State = record.PullRequestMerged
			seedPR(t, f.pool, pr)
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
			})
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if c.State != record.TaskPassed {
				t.Fatalf("C was finalized at its merged head on coverage no read of that head found: %+v", c)
			}
			read, queued := f.queuedRead("c")
			if !queued {
				t.Fatal("no ancestry read of C's merged head was queued")
			}
			found := map[string]string{"head:c": "head-c"}
			if tc.contains {
				found["a"] = "head-a"
			}
			f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, found)
			want := record.TaskPassed
			if tc.contains {
				want = record.TaskDone
			}
			kept := maps.Clone(found)
			kept[record.ReadInputsKey("c")] = record.ReadInputsDigest(map[string]string{"a": "head-a"})
			kept[record.ReadComparedKey("c")] = record.ReadComparedValue(map[string]string{"a": "head-a"})
			if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != want || !maps.Equal(c.JoinedInputs, kept) {
				t.Fatalf("C after its read = %+v, want state %s and the read's coverage %v", c, want, kept)
			}
		})
	}
}

// C's implementer passes C's last step at head-c, C's join head, where C's pull request stands
// open. The pass records head-c and reads nothing there: C stays passed with a read of head-c
// queued, and only that read's answer finishes C.
//
// The fault it catches is a pass that marks its own head as read (its control: the pass writes
// head:c = head-c beside the inputs it carries, and C is done at its pass with no read queued).
func TestAPassFinishesNoTaskBeforeTheReadOfItsHead(t *testing.T) {
	t.Parallel()
	// E keeps the issue in the workflow once C is done.
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleImplementer)
	mustTake(t, "C's implementation", f.complete("c", claim.RoleImplementer, "impl-c", "", "c-implemented"))
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.State != record.TaskPassed || c.PassedHead != "head-c" || c.JoinedHead != "head-c" {
		t.Fatalf("C after its implementer's pass = %+v, want it passed at head-c and not done", c)
	}
	read, queued := f.queuedRead("c")
	if !queued {
		t.Fatal("C's pass queued no ancestry read of its head")
	}
	f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:c": "head-c"})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskDone {
		t.Fatalf("C after its read found its input at head-c = %+v, want done", c)
	}
}

// C implements, passed at head-c, and the read of head-c found that head lacks A. The head cannot
// change, so C goes back to its last implementation step through the ordinary start, one pass
// counted, and the start names the input head-c lacks. C's own pull request did not merge. The move
// is counted from the step C passed, testing, and a return into the step C stands at, its one
// implementation step, counts the pass under no move pair, since no hook can name such a move.
//
// The faults it catches are a read that lacks an input leaving C passed, not done and not returned
// with nothing that can change the answer, and a return counted from C's done standing, under a
// pair no hook's move can name and the outbox refuses.
func TestAPassedTaskWhoseReadLacksAnInputReturnsToItsImplementation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []string
		agent []claim.Agent
		place record.TaskPlace
		moves map[string]int
	}{
		{name: "from its tester", steps: []string{"implementer", "tester"}, agent: []claim.Agent{"impl-c", "test-c"}, place: stepPlace(2),
			moves: map[string]int{phase.Pair(phase.Testing, phase.Implementing): 1}},
		{name: "from its one implementation step", steps: []string{"implementer"}, agent: []claim.Agent{"impl-c"}, place: stepPlace(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "c", steps: tc.steps, agents: tc.agent, needs: []string{"a"}, state: record.TaskPassed, place: tc.place},
				planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
			})
			read, queued := f.queuedRead("c")
			if !queued {
				t.Fatal("no ancestry read of C's passed head was queued")
			}
			f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"head:c": "head-c"})
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if c.State != record.TaskRunning || c.Place != stepPlace(1) || c.Counts.Pass != 1 || !maps.Equal(c.Counts.BackwardMoves, tc.moves) {
				t.Fatalf("C after its read lacked A = %+v, want it running at its implementation step, one pass counted under the moves %v",
					c, tc.moves)
			}
			if starts := taskStarts(t, f.pool, f.issue.Key, "c"); len(starts) != 1 || starts[0].Role != claim.RoleImplementer ||
				!strings.Contains(starts[0].Task, "a=head-a") || !strings.Contains(starts[0].Task, "head-c") {
				t.Fatalf("C's starts after its return = %+v, want one implementer start naming head-c and the input it lacks", starts)
			}
		})
	}
}

// D merges and waits at the merge's gate at head-d, its passed head, and the read of head-d found
// that head lacks A. The gate cannot open on that read, so D leaves the gate for its last
// implementation step through the ordinary start, one pass counted, and the start names the input
// head-d lacks.
//
// The fault it catches is a task that merges waiting at the gate on a read no later read of the
// same head can change.
func TestATaskThatMergesWhoseReadLacksAnInputLeavesTheGateForItsImplementation(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	read, queued := f.queuedRead("d")
	if !queued {
		t.Fatal("no ancestry read of D's head was queued at the merge's gate")
	}
	f.answerRead(read, "head-d", map[string]string{"a": "head-a"}, map[string]string{"head:d": "head-d"})
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskRunning || d.Place != stepPlace(1) || d.StepWait != record.StepWaitNone || d.Counts.Pass != 1 {
		t.Fatalf("D after its read lacked A = %+v, want it running at its implementation step, one pass counted", d)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "d"); len(starts) != 1 ||
		!strings.Contains(starts[0].Task, "a=head-a") || !strings.Contains(starts[0].Task, "head-d") {
		t.Fatalf("D's implementer starts after its return = %+v, want one naming head-d and the input it lacks", starts)
	}
}

func TestTheMergeGateReadsOnlyAttestationsNamedByTheReplan(t *testing.T) {
	t.Parallel()
	t.Run("keeps the attesting step", func(t *testing.T) {
		readMergeGateAfterAttesterReplan(t, true, true)
	})
	t.Run("drops the attesting step", func(t *testing.T) {
		readMergeGateAfterAttesterReplan(t, false, true)
	})
}

func TestTheMergeGateAfterAReplanDropsTheLastAttester(t *testing.T) {
	t.Parallel()
	readMergeGateAfterAttesterReplan(t, false, false)
}

func readMergeGateAfterAttesterReplan(t *testing.T, keep, second bool) {
	t.Helper()
	// M needs B's finished work, not the current state of B's own needs C and K.
	// The gate reads M's head even while the stopped and replanned C is not done.
	needs := []string{"c"}
	tasks := []planTask{
		{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		{id: "c", steps: []string{"tester:c"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
	}
	if second {
		tasks = append(tasks, planTask{id: "k", steps: []string{"tester:k"}, agents: []claim.Agent{"test-k"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
		needs = append(needs, "k")
	}
	bSteps := []string{"implementer:b", "tester:b"}
	mSteps := []string{"implementer:m", "tester:m", "acceptance:owner"}
	tasks = append(tasks,
		planTask{id: "b", steps: bSteps, agents: []claim.Agent{"impl-b", "test-b"}, needs: needs, state: record.TaskDone, place: stepPlace(2)},
		planTask{id: "m", steps: mSteps, agents: []claim.Agent{"impl-m", "test-m", "owner"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(3)},
	)
	f := newAttestationFixture(t, tasks...)
	apply := applyFactsRaw(t, f.pool, f.engine)
	key := f.issue.Key
	mustTake(t, "C's attestation pass", f.complete("c", claim.RoleTester, "test-c", "pass", "c-passed-a"))
	if second {
		mustTake(t, "K's attestation pass", f.complete("k", claim.RoleTester, "test-k", "pass", "k-passed-a"))
	}
	assertTask(t, tasksOf(t, f.pool, f.engine, key), "c", record.TaskPassed, stepPlace(1))
	mustTake(t, "the owner's stop of C", apply("stop-c", ownersStop(t, f.issue, "c")))
	assertTask(t, tasksOf(t, f.pool, f.engine, key), "c", record.TaskStopped, stepPlace(1))

	cSteps := []string{"acceptance:owner"}
	if keep {
		cSteps = []string{"tester:c"}
	}
	replanned := []plan.Task{
		block("a", ""),
		keyed(t, "c", " Again.", cSteps, "a"),
		keyed(t, "b", "", bSteps, needs...),
		keyed(t, "m", "", mSteps, "a", "b"),
	}
	if second {
		replanned = append(replanned, keyed(t, "k", "", []string{"tester:k"}, "a"))
	}
	result := apply("plan-2", laterVersion(t, key, 1, 2, replanned...))
	if !second && result.Refusal != nil && result.Refusal.Code == "PLAN_REFUSED" &&
		slices.ContainsFunc(result.Refusal.Reasons, func(r plan.Refusal) bool {
			return r.Task == "a" && strings.Contains(r.Reason, "no step that attests")
		}) {
		t.Log("the plan route refused dropping A's last attester")
		return
	}
	mustTake(t, "the owner's replan of C", result)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		evidence, err := f.engine.store.Attestations(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		if a, ok := evidenceOf(evidence, "a", "c", 1); !ok || a.Verdict != "pass" || a.SourceHead != "head-a" || a.ReadHead != "head-c" {
			t.Fatalf("replan did not preserve C's pass of A: %+v", evidence)
		}
		if err := f.engine.store.SetPassedHead(ctx, tx, key, 1, "m", "head-m"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(ctx, tx, key, 1, "m", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["m"]
	onTask(t, f.pool, f.engine, key, "m", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	read, queued := f.queuedRead("m")
	if !queued {
		t.Fatal("the merge gate did not queue M's head read")
	}
	m := tasksOf(t, f.pool, f.engine, key)["m"]
	sources := map[string]string{"a": "head-a", "b": "head-b"}
	if second {
		sources["attestation:a:k:1"] = "head-k"
	}
	answer := intake.TaskJoined{Issue: key, Generation: read.Generation, Task: "m", Branch: m.BranchOf(key), Needs: m.Needs,
		Attempt: read.Attempt, Head: "head-m", SourceHeads: sources, Inputs: map[string]string{"head:m": "head-m", "a": "head-a", "b": "head-b"},
		ReadAttestations: true, AttestationPosition: read.AttestationPosition, AttestationEntry: read.AttestationEntry}
	if second {
		answer.Inputs["attestation:a:k:1"] = "head-k"
	}
	result = apply("gate-read-without-c", answer)
	if keep {
		if result.Refusal == nil || result.Refusal.Code != "ATTESTATION_STALE_READ" {
			t.Fatalf("the gate accepted a read that did not compare the still-required head-c: %+v", result)
		}
		sources["attestation:a:c:1"] = "head-c"
		answer.Inputs["attestation:a:c:1"] = "head-c"
		result = apply("gate-read-with-c", answer)
	}
	mustTake(t, "the gate's ancestry read comparing only the heads named by version 2", result)
	if m := tasksOf(t, f.pool, f.engine, key)["m"]; m.JoinedInputs["head:m"] != "head-m" {
		t.Fatalf("the accepted read did not record the coverage of head-m: %+v", m.JoinedInputs)
	}
	t.Logf("the merge gate accepted the read of head-m with sources %v", sources)
}

// M merges and reaches the merge's gate at head-m while X, a task M needs through Y, runs again
// after Y was done. M's own needs are done, so the read of head-m is asked at once: a read that
// lacks an input sends M back while X still runs, rather than after X is done.
//
// The fault it catches is a gate that asks the read of M's head only once every other task is done.
func TestTheTaskThatMergesHasItsHeadReadAtTheGateWhileAnotherTaskRuns(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "y", steps: []string{"implementer"}, agents: []claim.Agent{"impl-y"}, needs: []string{"x"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-m", "owner"}, needs: []string{"y"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "m", "head-m"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "m", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["m"]
	onTask(t, f.pool, f.engine, f.issue.Key, "m", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	if _, queued := f.queuedRead("m"); !queued {
		t.Fatal("no ancestry read of M's head was queued at the merge's gate while X runs")
	}
	if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.State != record.TaskRunning || m.StepWait != record.StepWaitAttestation {
		t.Fatalf("M at the gate while X runs = %+v, want it waiting for attestation", m)
	}
}

// C's own pull request merged at head-c, its passed head, and the read of head-c found that head
// lacks A. C's work is merged, so no return can bring A in: C stands as merged. It is not
// returned and not done, its head is not read again, and it holds no task that needs it: E, which
// needs C, has its own head read and is done on that read.
//
// The faults it catches are a return of merged work, a read of C's head asked again after the one
// that stands, and a C that holds E because C is not done.
func TestATaskWhoseOwnPullRequestMergedStandsAndHoldsNoDependent(t *testing.T) {
	t.Parallel()
	// Z keeps the issue in the workflow once E is done.
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"e"}, state: record.TaskWaiting})
	pr := f.pulls["c"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	settle := func() {
		t.Helper()
		applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
		})
	}
	settle()
	read, queued := f.queuedRead("c")
	if !queued {
		t.Fatal("no ancestry read of C's merged head was queued")
	}
	f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"head:c": "head-c"})
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.State != record.TaskPassed || c.Place != stepPlace(1) || c.Counts.Pass != 0 || len(taskStarts(t, f.pool, f.issue.Key, "c")) != 0 {
		t.Fatalf("C, merged at a head that lacks A, = %+v, want it standing passed and not returned", c)
	}
	if _, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`, f.issue.Key, string(record.OutboxKindTaskBranch)); err != nil {
		t.Fatal(err)
	}
	settle()
	if again, queued := f.queuedRead("c"); queued {
		t.Fatalf("C's head was asked a second read after the one that stands: %+v", again)
	}
	readE, queued := f.queuedRead("e")
	if !queued {
		t.Fatal("no ancestry read of E's head was queued: C, which stands as merged, holds E")
	}
	f.answerRead(readE, "head-e", map[string]string{"c": "head-c"}, map[string]string{"c": "head-c", "head:e": "head-e"})
	if e := tasksOf(t, f.pool, f.engine, f.issue.Key)["e"]; e.State != record.TaskDone {
		t.Fatalf("E after its read found C at head-e = %+v, want done though C is not", e)
	}
}

// D merges and waits at the merge's gate at head-d, and D's own pull request merged at head-d. Its
// work is merged, so no read of head-d can send it back: D stands as merged at its gate, and the
// gate opens on the other tasks alone, so D goes on to its merge whatever a read of head-d finds,
// and the merge that took its work moves the issue to verifying.
//
// The fault it catches is a task that merges, merged at its gate, waiting there for ever on a read
// that lacks an input: not returned, since its work is merged, and its gate shut.
func TestATaskThatMergesWhoseOwnPullRequestMergedStandsAtTheGateAndGoesOn(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	if d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]; d.Place == stepPlace(2) && d.StepWait == record.StepWaitAttestation {
		if read, queued := f.queuedRead("d"); queued {
			f.answerRead(read, "head-d", map[string]string{"a": "head-a"}, map[string]string{"head:d": "head-d"})
		}
	}
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.Place == stepPlace(2) || d.Place == stepPlace(1) || d.Counts.Pass != 0 {
		t.Fatalf("D, whose own pull request merged at head-d, = %+v, want it past the merge's gate, not returned", d)
	}
	issueStandsIn(t, f.pool, f.issue.Key, phase.Verifying)
}

// D merges and waits at the merge's gate, and D's own pull request merged, so D stands as merged at
// its gate. X, a task D needs, runs again after it passed: D's gate stays shut until X is done, so
// the merge does not move the issue on while work of its plan runs.
//
// The fault it catches is a gate that opens for a merged D before it checks the other tasks.
func TestTheGateOfATaskThatMergesMergedStaysShutWhileAnotherTaskRuns(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a", "x"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	if d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]; d.Place != stepPlace(2) || d.StepWait != record.StepWaitAttestation {
		t.Fatalf("D, merged, while X runs = %+v, want it waiting at the merge's gate", d)
	}
	if at := issueAt(t, f.pool, f.issue.Key); at == phase.Verifying {
		t.Fatalf("%s stands in verifying while X runs", f.issue.Key)
	}
}

// C implements, and its own pull request merged into the issue's base. C's own tester fails C: the
// failure names only merged work, which no return can take back, so it is refused as the failure
// of main (FAILED_INPUTS_ON_MAIN), unspent, and C is not returned.
//
// The fault it catches is the refusal reaching only a task with no implementation step, so the
// own tester of merged work sends that work back.
func TestAnOwnTestersFailureOfMergedWorkIsTheFailureOfMain(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "c", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-c", "test-c"}, state: record.TaskRunning, place: stepPlace(2)})
	pr := f.pulls["c"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", "head-c")
	})
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
	result := f.complete("c", claim.RoleTester, "test-c", "fail", "c-failed")
	if result.Refusal == nil || result.Refusal.Code != "FAILED_INPUTS_ON_MAIN" || !result.Unspent {
		t.Fatalf("C's own tester's failure of merged C = %+v (refusal %+v), want FAILED_INPUTS_ON_MAIN, unspent", result, result.Refusal)
	}
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.Place != stepPlace(2) || c.Counts.Pass != 0 {
		t.Fatalf("C after its own tester's refused failure = %+v, want it at its tester step, not returned", c)
	}
}

// C's pull request merged, but into another issue's branch (record.PullRequest.MergedIntoIssueBase),
// so C's work is not merged as its own (record.IssueMerged): C does not stand as merged, and a read
// of its head that lacks A sends it back to its implementation step.
//
// The fault it catches is a merge into another issue's branch read as C's own merge, under which C
// stands and holds nothing while its work is not on main.
func TestATaskMergedIntoAnotherIssuesBranchDoesNotStandAsMerged(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	pr := f.pulls["c"]
	pr.State, pr.MergedIntoIssueBase = record.PullRequestMerged, true
	seedPR(t, f.pool, pr)
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	read, queued := f.queuedRead("c")
	if !queued {
		t.Fatal("no ancestry read of C's head was queued")
	}
	f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"head:c": "head-c"})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.Counts.Pass != 1 {
		t.Fatalf("C, merged into another issue's branch at a head that lacks A, = %+v, want it returned to its implementation step", c)
	}
}

// C tests A and B. A's own pull request merged, so A's work is merged and no return can take it
// back. A failure that names A alone is refused as the failure of main (FAILED_INPUTS_ON_MAIN),
// unspent, and nothing changes; a failure that names A and B returns B alone, and D, which builds
// on A, is told nothing of A's failure, since A stands and will not change. Task z, needing C and D
// and not started, is the plan's one task that no task needs, as intake requires
// (record.HoldPlanSinks).
//
// The faults it catches are a failure that sends back merged work, after that work released the
// tasks that need it, and a notice to A's dependents that A failed and has a head to decide on.
func TestAFailureOfMergedWorkSendsNothingBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		failed []string
	}{
		{name: "it names only merged work", failed: []string{"a"}},
		{name: "it names merged work and other work", failed: []string{"a", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c", "d"}, state: record.TaskWaiting})
			pr := f.pulls["a"]
			pr.State = record.PullRequestMerged
			seedPR(t, f.pool, pr)
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
			result := f.complete("c", claim.RoleTester, "test-c", "fail", "failed-"+strings.Join(tc.failed, "-"), tc.failed...)
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			if a := tasks["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
				t.Fatalf("A, whose own pull request merged, after a failure naming it = %+v, want it passed and not returned", a)
			}
			if len(tc.failed) == 1 {
				if result.Refusal == nil || result.Refusal.Code != "FAILED_INPUTS_ON_MAIN" || !result.Unspent {
					t.Fatalf("a failure naming only merged work = %+v (refusal %+v), want FAILED_INPUTS_ON_MAIN, unspent", result, result.Refusal)
				}
				return
			}
			mustTake(t, "a failure naming merged work and other work", result)
			if b := tasks["b"]; b.State != record.TaskRunning || b.Counts.Pass != 1 {
				t.Fatalf("B after a failure naming it beside merged A = %+v, want it returned once", b)
			}
			for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
				if message.Claim == agentClaim(t, f.issue.Key, "impl-d") {
					t.Fatalf("D, which builds on merged A, was told of A's failure: %+v", message)
				}
			}
		})
	}
}

func TestAReviewFailureOfMergedInputsIsRefusedWithoutReturningWork(t *testing.T) {
	t.Parallel()
	for _, afterTest := range []bool{false, true} {
		name, steps, agents, place := "review alone", []string{"reviewer"}, []claim.Agent{"rev-c"}, 1
		if afterTest {
			name, steps, agents, place = "review after testing", []string{"tester", "reviewer"}, []claim.Agent{"test-c", "rev-c"}, 2
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: steps, agents: agents, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			key := f.issue.Key
			merged := f.pulls["a"]
			merged.State = record.PullRequestMerged
			seedPR(t, f.pool, merged)
			if afterTest {
				deliverStart(t, f.pool, key, "c", claim.RoleTester)
				mustTake(t, "C's test of merged A", f.complete("c", claim.RoleTester, "test-c", "pass", "passed-testing"))
			}
			deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
			before := tasksOf(t, f.pool, f.engine, key)["c"]
			report := reviewCompletion(t, f.pool, key, "head-c", "fail")
			report.FailedTasks = []string{"a"}
			report.Report = "A fails."
			result := completeRaw(t, f.pool, f.engine, "review-failed-merged-a", report)
			if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "FAILED_INPUTS_ON_MAIN" || !result.Unspent {
				t.Fatalf("the review of merged A = %+v (refusal %+v), want 409 FAILED_INPUTS_ON_MAIN, unspent", result, result.Refusal)
			}
			tasks := tasksOf(t, f.pool, f.engine, key)
			if a := tasks["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
				t.Fatalf("A, whose own pull request merged, after the refusal = %+v, want it passed and not returned", a)
			}
			if c := tasks["c"]; c.Place != stepPlace(place) || c.StepWait != record.StepWaitNone || c.JoinAttempt != before.JoinAttempt {
				t.Fatalf("C after the refusal = %+v, want it still reviewing at join attempt %d with no wait", c, before.JoinAttempt)
			}
			if row := reviewerRowOf(t, f.pool, key, "c"); row.Completed() || row.Decision != nil {
				t.Fatalf("refused review changed C's review row: %+v", row)
			}
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, key, "settle:"+key)
			})
			if again := startsOfTask(t, f.pool, key, claim.RoleReviewer, "c"); len(again) != 0 {
				t.Fatalf("the refused review started C's reviewer again: %+v", again)
			}
			for _, message := range attestationMessages(t, f.pool, key) {
				if message.Claim == agentClaim(t, key, "impl-a") {
					t.Fatalf("A's implementer received a return notice for merged work: %+v", message)
				}
			}
		})
	}
}

// C passed, and the read of head-c found head-c holds A at head-a. E, which attests C, has not
// passed, so C waits. Then the input C needs is A at head-a2: the read that stands compared head-a,
// not head-a2, so it answers nothing of head-a2. C is read again, not sent back on an answer the
// read never gave.
//
// The fault it catches is a read taken to answer for inputs it never compared, under which C goes
// back to its implementer though head-c may hold head-a2.
func TestATaskIsReadAgainWhenTheInputsItNeedsChangeAfterItsRead(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"test-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	settle := func() {
		t.Helper()
		applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
		})
	}
	settle()
	read, queued := f.queuedRead("c")
	if !queued {
		t.Fatal("no ancestry read of C's head was queued")
	}
	f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:c": "head-c"})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "head-a2")
	})
	if _, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`, f.issue.Key, string(record.OutboxKindTaskBranch)); err != nil {
		t.Fatal(err)
	}
	settle()
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskPassed || c.Counts.Pass != 0 {
		t.Fatalf("C after the input it needs moved to head-a2 = %+v, want it passed and not returned", c)
	}
	if _, queued := f.queuedRead("c"); !queued {
		t.Fatal("C's head was not read again for the input it now needs, A at head-a2")
	}
}

// C passed, but the record holds no run of its place (a plan carried into a generation that ran
// none of it). No read of its head can be fenced on a run's entry, so no read can ever finish it:
// C goes back to its implementation step through the ordinary start, as a task whose read lacks an
// input does, and the implementer's next run gives it a head and a read. The settle, and so the
// fact that ran it, goes on.
//
// The faults it catches are the missing run failing the settle, which refuses every fact of the
// issue, and C waiting passed for a read nothing can ask.
func TestAPassedTaskWithNoStoredRunReturnsToItsImplementation(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'c'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	if _, queued := f.queuedRead("c"); queued {
		t.Fatal("a read of C's head was queued with no run to fence it")
	}
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.Counts.Pass != 1 {
		t.Fatalf("C with no stored run = %+v, want it running at its implementation step, one pass counted", c)
	}
	if starts := taskStarts(t, f.pool, f.issue.Key, "c"); len(starts) != 1 || starts[0].Role != claim.RoleImplementer ||
		!strings.Contains(starts[0].Task, "head-c") || !strings.Contains(starts[0].Task, "no run") {
		t.Fatalf("C's starts after its return = %+v, want one implementer start naming head-c and its missing run", starts)
	}
}

// D merges and waits at the merge's gate at head-d, its own pull request open, but the record holds
// no run of its place, so no read of head-d can be fenced on a run's entry and the gate can never
// open. D leaves the gate for its last implementation step through the ordinary start, as a gate
// task whose read lacks an input does, one pass counted, and the start names head-d.
//
// The fault it catches is a task that merges waiting at its gate for a read nothing can ask.
func TestATaskThatMergesWithNoStoredRunLeavesTheGateForItsImplementation(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'd'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskRunning || d.Place != stepPlace(1) || d.StepWait != record.StepWaitNone || d.Counts.Pass != 1 {
		t.Fatalf("D at its gate with no stored run = %+v, want it running at its implementation step, one pass counted", d)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "d"); len(starts) != 1 ||
		!strings.Contains(starts[0].Task, "head-d") || !strings.Contains(starts[0].Task, "no run") {
		t.Fatalf("D's implementer starts after its return = %+v, want one naming head-d and its missing run", starts)
	}
}

// C tests A and merges: it implements nothing, and it waits at the merge's gate, its own pull
// request open, but the record holds no run of its place, so no read of its head can be fenced on a
// run's entry and the gate can never open. C has no implementation step to return to: it is joined
// again, so its own step runs again and gives it a run and a read.
//
// The fault it catches is a task that merges and implements nothing waiting at its gate for a read
// nothing can ask.
func TestATaskThatMergesWithNoImplementationAndNoStoredRunJoinsAgain(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "c", record.StepWaitAttestation, &since)
	})
	if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'c'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"].JoinAttempt
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.StepWait == record.StepWaitAttestation || c.Place != stepPlace(1) ||
		c.Counts.Pass != 1 || c.JoinAttempt <= before {
		t.Fatalf("C, a task that merges and implements nothing, at its gate with no stored run, after a settle = %+v, want it joined again at its step, one pass counted", c)
	}
}

// C tests A and passed, but the record holds no run of its place, so no read of its head can be
// fenced on a run's entry and C can never be done. C implements nothing, so it has no
// implementation step to return to: it is joined again, so its own step runs again and gives it a
// run and a read.
//
// The fault it catches is an attester waiting passed for a read nothing can ask.
func TestAPassedAttesterWithNoStoredRunJoinsAgain(t *testing.T) {
	t.Parallel()
	// E keeps the issue in the workflow once C is done.
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'c'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"].JoinAttempt
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State == record.TaskPassed || c.State == record.TaskDone ||
		c.Place != stepPlace(1) || c.Counts.Pass != 1 || c.JoinAttempt <= before {
		t.Fatalf("C, an attester with no stored run, after a settle = %+v, want it joined again at its step, one pass counted", c)
	}
}

// queuedRead is the ancestry read the engine queued for task id, and whether it queued one.
func (f *attestationFixture) queuedRead(id string) (record.TaskBranch, bool) {
	f.t.Helper()
	for _, row := range issueOutboxOf(f.t, f.pool, f.issue.Key, string(record.OutboxKindTaskBranch)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindTaskBranch, Issue: f.issue.Key, Payload: row.payload})
		if err != nil {
			f.t.Fatal(err)
		}
		if read := payload.(record.TaskBranch); read.ReadAttestations && read.Task == id {
			return read, true
		}
	}
	return record.TaskBranch{}, false
}

// answerRead delivers the answer to read: its task's head holds found of the inputs it compared,
// whose source heads are sources.
func (f *attestationFixture) answerRead(read record.TaskBranch, head string, sources, found map[string]string) {
	f.t.Helper()
	task := tasksOf(f.t, f.pool, f.engine, f.issue.Key)[read.Task]
	fact := intake.TaskJoined{Issue: f.issue.Key, Generation: read.Generation, Task: read.Task, Branch: task.BranchOf(f.issue.Key), Needs: task.Needs,
		Attempt: read.Attempt, Head: head, Inputs: found, SourceHeads: sources,
		ReadAttestations: true, AttestationPosition: read.AttestationPosition, AttestationEntry: read.AttestationEntry}
	mustTake(f.t, "the ancestry read of "+read.Task, applyFactsRaw(f.t, f.pool, f.engine)("read-"+read.Task, fact))
}

// coderHead is the commit the coder of these tests pushes, spelled as GitHub spells a head.
const coderHead = "c0dec0dec0dec0dec0dec0dec0dec0dec0dec0de"

// coderBeforeImplementer is the root LEGION-208, with no pull request yet, whose one task a, which
// needs none, walks `coder implementer` under a plan that defines the coder as a role of the type
// implementation, on a run that selects task attestation, once the coder's pass at coderHead was
// taken.
func coderBeforeImplementer(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := attestationPool(t)
	engine := returnEngine()
	// stepRoot records pull request #42 at once; the task's pull request here is the coder's to open.
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Step, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"coder": string(plan.TypeImplementation)}, "coder", "implementer")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, stepClock, true)
	})
	assertAttestationRun(t, pool, root.Key, root.Generation)
	coded := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "coder", Claim: wakeTokenOf(t, root.Key, "coder"),
		Summary: "The parts are in place.", Verdict: "pass", Commit: coderHead, HandoffVersion: 1}
	mustTake(t, "the coder's pass before the task's pull request", complete(t, pool, engine, "coder-pass", coded))
	return pool, engine, root
}

// The first step of the type implementation opens the task's pull request, whatever its role, and
// each pass of a step of that type moves the task on only once the task's own pull request, as the
// record holds it, stands at the pass's commit. The pass of the task's last step of the type
// implementation alone records the task's passed head.
//
// The coder's pass at coderHead, before any pull request, holds task a at the coder's step and
// starts nobody. The pull request the coder opens at coderHead moves task a to the implementer's
// step and starts the implementer, and records no passed head: the coder's step is not the task's
// last step of the type implementation. The implementer's pass at stepHead, applied with GitHub
// read (api/handoff.go saw the pull request there) while the record still holds the pull request
// at coderHead, holds task a at the implementer's step with no passed head; the synchronize that
// brings the record to stepHead releases it, and stepHead becomes the passed head.
//
// The faults it catches: a step of the type implementation other than the built-in implementer
// moving on with no pull request (its control: implementationCompletion in
// core/workflow/step.go answering false at StepPhase); the coder's pass read as the task's
// implementation pass (its control: core/workflow/attest.go passAttested recording the head of
// every step whose LineStep implements); and a pass moving on at a pull request the record holds
// at another head (its control: `r.GitHubUnread &&` put back on the open-at-another-head case of
// core/workflow/step.go's report).
func TestAnImplementationTypeStepBeforeTheImplementerPassesOnItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	pool, engine, root := coderBeforeImplementer(t)
	branch := claim.IssueBranch(root.Key)
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("the coder's pass before any pull request started the implementer %+v, want nobody started", starts)
	}

	applyRefusingNothing(t, pool, engine, intake.PullRequestOpened{Repo: root.GitHubRepo, Number: 42, Branch: branch, Base: "main",
		HeadSHA: coderHead, UpdatedAt: stepClock})
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(2))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("the implementer's starts after the coder's pull request reached its commit = %+v, want one", starts)
	}
	if passed := taskOf(t, pool, engine, root.Key).PassedHead; passed != "" {
		t.Fatalf("the coder's pass recorded the passed head %q, want none", passed)
	}

	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(2))
	if passed := taskOf(t, pool, engine, root.Key).PassedHead; passed != "" {
		t.Fatalf("the implementer's pass at %s while the record holds the pull request at %s recorded the passed head %q, want none yet",
			stepHead, coderHead, passed)
	}
	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: root.GitHubRepo, Number: 42, Branch: branch, Base: "main",
		Before: coderHead, HeadSHA: stepHead, UpdatedAt: stepClock.Add(time.Minute)})
	if passed := taskOf(t, pool, engine, root.Key).PassedHead; passed != stepHead {
		t.Fatalf("the implementer's pass recorded the passed head %q once the pull request reached it, want its commit %s", passed, stepHead)
	}
}

// The architect is told of a missing pull request of a step of the type implementation as of the
// implementer's. The coder's pass at coderHead waits for the task's pull request; GitHub's list of
// the task's branch, read after it, shows none (intake.PullRequestMissing at coderHead), so the
// architect is told pull-request-missing once, naming the commit, the branch and the topic of the
// coder to tell. A list read for a pass at another commit tells nothing.
//
// The fault it catches is the notice kept to the built-in implementer standing in implementing
// (its control: workflow/pullrequest.go's pullRequestMissing returning unless s.at() is
// phase.Implementing, and reading the row of claim.RoleImplementer), so a coder's held pass waits
// for a pull request with nobody told.
func TestAMissingPullRequestOfAStepOfTheTypeImplementationIsTold(t *testing.T) {
	t.Parallel()
	pool, engine, root := coderBeforeImplementer(t)
	branch := claim.IssueBranch(root.Key)
	applyRefusingNothing(t, pool, engine, intake.PullRequestMissing{Issue: root.Key, Repo: root.GitHubRepo, Branch: branch, HandoffCommit: coderHead})
	told := noticesOf(t, pool, root.Key, "pull-request-missing")
	if len(told) != 1 {
		t.Fatalf("the architect was told pull-request-missing %d times after the coder's held pass, want once: %+v", len(told), told)
	}
	coder := wakeTokenOf(t, root.Key, "coder")
	for _, want := range []string{coderHead, branch, "`" + notify.RoleTopicPrefix + string(coder) + "`"} {
		if !strings.Contains(told[0].Reason, want) {
			t.Fatalf("the pull-request-missing notice says %q, want it to name %q", told[0].Reason, want)
		}
	}
	applyRefusingNothing(t, pool, engine, intake.PullRequestMissing{Issue: root.Key, Repo: root.GitHubRepo, Branch: branch, HandoffCommit: "other"})
	if again := noticesOf(t, pool, root.Key, "pull-request-missing"); len(again) != 1 {
		t.Fatalf("a missing pull request at a commit no pass reported told the architect again: %+v", again)
	}
}

// A stored join must not turn a GitHub review into a return or a failure notice.
func TestAGitHubReviewOfMergedInputsDoesNotDecideAStoredJoin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		byApp, comment bool
		author         string
	}{
		{name: "writer under comment reviews", author: "maintainer", comment: true},
		{name: "App under approve mode", author: testReviewApp, byApp: true},
		{name: "App under comment reviews", author: testReviewApp, byApp: true, comment: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester", plan.JoinMark + "reviewer"}, agents: []claim.Agent{"test-c", "rev-c"}, needs: []string{"a"},
					state: record.TaskRunning, place: stepPlace(1)})
			f.engine.cfg.CommentReviews, f.engine.cfg.ReviewAppLogin = tc.comment, testReviewApp
			merged := f.pulls["a"]
			merged.State = record.PullRequestMerged
			seedPR(t, f.pool, merged)
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			pr := f.pulls["c"]
			rejection := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
				CommitID: "head-c", HeadSHA: "head-c", Author: tc.author, AuthorCanWrite: !tc.byApp, Body: "A fails."}
			if tc.byApp {
				run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer)
				rejection.Submitted = submittedAt(run.Claim, "head-c", run.Entry.Entry)
			}
			mustTake(t, "the GitHub review of merged work", applyFactsRaw(t, f.pool, f.engine)("rejection", rejection))
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
			})
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			if a := tasks["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
				t.Fatalf("A after the joined rejection = %+v, want it passed and not returned", a)
			}
			if c := tasks["c"]; c.Place != before.Place || c.StepWait != before.StepWait || c.JoinAttempt != before.JoinAttempt || c.Counts.Pass != before.Counts.Pass {
				t.Fatalf("C after the joined rejection = %+v, want no attestation wait and no join again", c)
			}
			if row := taskRoleRow(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer); row.Decision != nil || row.Completed() {
				t.Fatalf("GitHub review changed the joined reviewer's row: %+v", row)
			}
			if messages := attestationMessages(t, f.pool, f.issue.Key); len(messages) != 0 {
				t.Fatalf("GitHub review of merged work sent %+v, want no failure notice", messages)
			}
		})
	}
}

func TestAReviewFailureDoesNotReturnItsOwnMergedImplementation(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		name := "its pull request open"
		if merged {
			name = "its pull request merged"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "c", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-c", "rev-c"}, state: record.TaskRunning, place: stepPlace(2)})
			key := f.issue.Key
			pr := f.pulls["c"]
			if merged {
				pr.State = record.PullRequestMerged
				seedPR(t, f.pool, pr)
			}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.SetPassedHead(t.Context(), tx, key, 1, "c", pr.HeadSHA)
			})
			deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
			report := reviewCompletion(t, f.pool, key, pr.HeadSHA, "fail")
			report.Report = "C fails."
			kind := string(record.OutboxKindRoleMessage)
			before := len(issueOutboxOf(t, f.pool, key, kind))
			result := completeRaw(t, f.pool, f.engine, "review-failed-c", report)
			c := tasksOf(t, f.pool, f.engine, key)["c"]
			var told []string
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				var err error
				told, err = record.ProcessedUnder(t.Context(), tx, coreworkflow.ToldFailureOnMain, fmt.Sprintf("%s:%d:", key, f.issue.Generation))
				return err
			})
			if !merged {
				mustTake(t, "the failure of C's open pull request", result)
				if c.Place != stepPlace(1) || c.Counts.Pass != 1 {
					t.Fatalf("C after review of its open pull request = %+v, want one return to implementation", c)
				}
				if len(told) != 0 {
					t.Fatalf("the open pull request recorded on-main notices: %v", told)
				}
				return
			}
			mustTake(t, "the review failure of merged C", result)
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, key, "settle:"+key)
			})
			c = tasksOf(t, f.pool, f.engine, key)["c"]
			if c.Place == stepPlace(1) || c.Counts.Pass != 0 {
				t.Fatalf("C after the merged work's review and settle = %+v, want no return to implementation", c)
			}
			if starts := startsOfTask(t, f.pool, key, claim.RoleImplementer, "c"); len(starts) != 1 ||
				starts[0].Phase != "" || starts[0].RetroRun != f.issue.Generation {
				t.Fatalf("the implementer's starts for merged C = %+v, want only the retro for generation %d", starts, f.issue.Generation)
			}
			messages := issueOutboxOf(t, f.pool, key, kind)
			if len(messages) != before+1 {
				t.Fatalf("review of merged C queued %d role messages, want one", len(messages)-before)
			}
			var message record.RoleMessage
			if err := json.Unmarshal(messages[before].payload, &message); err != nil {
				t.Fatalf("decode the reviewer's role message: %v", err)
			}
			if message.Role != string(report.Claim) || message.Conflict != nil {
				t.Fatalf("the role message targets %q with conflict %+v, want %s and no conflict", message.Role, message.Conflict, report.Claim)
			}
			if len(told) != 1 {
				t.Fatalf("got on-main notice keys %v, want exactly one", told)
			}
			fields := strings.Split(told[0], ":")
			if len(fields) != 7 || fields[2] != "c" || fields[3] != fmt.Sprint(report.Entry) || fields[4] != "0" || fields[6] != pr.HeadSHA {
				t.Fatalf("on-main notice key = %q, want task c, entry %d, no join, head %s", told[0], report.Entry, pr.HeadSHA)
			}
			if writes := stepWrites(t, f.pool, key); !slices.ContainsFunc(writes, func(write record.StepRecord) bool {
				return write.Task == "c" && write.Role == string(claim.RoleReviewer) &&
					write.Report != nil && *write.Report == report.HandoffRecord &&
					write.Result != nil && *write.Result == string(ResultPassed)
			}) {
				t.Fatalf("the completed review of merged C did not end its step as passed: %+v", writes)
			}
		})
	}
}
