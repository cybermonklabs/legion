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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
