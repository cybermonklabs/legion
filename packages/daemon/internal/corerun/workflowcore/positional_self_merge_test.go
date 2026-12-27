package workflowcore_test

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
)

// soleReviewHead is the head a passes at, the head b joins on, and the head b's review reads: both
// arms stand on the same commit, so the agent key of b's reviewer is the only difference between them.
const soleReviewHead = "ha"

type soleReviewArm struct {
	name     string
	key      string
	state    workflow.State
	b        workflow.Task
	ran      bool
	reported bool
	pulls    int
	closed   bool
}

// released reads whether b stands at the merge its line ends with.
func (arm soleReviewArm) released() bool {
	b := arm.b
	return b.At >= 1 && b.At <= int64(len(b.Line)) && b.Line[b.At-1].Phase == workflow.Merging
}

// heldAtGate reads whether b reached its merge decision and the gate refused it, as opposed to
// never having reached it at all. The product's own predicate names that stand.
func (arm soleReviewArm) heldAtGate() bool {
	return workflow.WaitsAtMergeGate(arm.b)
}

func (arm soleReviewArm) describe() string {
	b := arm.b
	at := "no place"
	if b.At >= 1 && b.At <= int64(len(b.Line)) {
		at = fmt.Sprintf("%s (place %d of %d)", b.Line[b.At-1].Phase, b.At, len(b.Line))
	}
	return fmt.Sprintf("b at %s, %s, waiting for %q; released %t, held at its merge gate %t; evidence %s",
		at, b.State, b.Wait, arm.released(), arm.heldAtGate(), describeEvidence(arm.state.Evidence))
}

func describeEvidence(evidence []workflow.Attestation) string {
	if len(evidence) == 0 {
		return "none"
	}
	var read []string
	for _, a := range evidence {
		read = append(read, fmt.Sprintf("%s by %s at %d: %s of %s read at %s", a.Task, a.Attester, a.Position, a.Verdict, a.SourceHead, a.ReadHead))
	}
	return strings.Join(read, "; ")
}

// TestTheSoleAttestingReviewerReachesTheMergeDecision drives the shape the release before refuses
// at registration — a task whose only step is a review, which attests over the input it merges — to
// its merge decision through the real runner, and reads where it stands afterwards. Every conjunct
// of the gate is computed from the records the runner loads: the test writes no state into the
// stepping, holds no gate open, and reads no gate probe for its answer.
//
// The author arm's reviewer is the agent that implemented the input it attests, and it must wait
// at its merge gate; the new-session arm is that same author reporting from a later run and
// another session, which launders no authorship and must wait too. The independent arm's reviewer
// is an agent of its own: it must reach its merge on its one standing pass, with no second
// reviewer asked for. The stale-read arm must wait. The last two are the live controls: one proves
// this test can see a merge released, the other that it can see the gate refuse.
func TestTheSoleAttestingReviewerReachesTheMergeDecision(t *testing.T) {
	t.Parallel()
	author := soleReviewerArm(t, soleReviewCase{name: "author arm", key: "k", readStands: true})
	fresh := soleReviewerArm(t, soleReviewCase{name: "author arm, a new session", key: "k", readStands: true,
		session: "ses-another-session", entry: 2})
	independent := soleReviewerArm(t, soleReviewCase{name: "independent arm", key: "j", readStands: true})
	refused := soleReviewerArm(t, soleReviewCase{name: "control: the joiner's read does not stand", key: "j"})
	taken := soleReviewerArm(t, soleReviewCase{name: "measurement: b's own pull request is already merged", key: "k",
		readStands: true, pullMerged: true})
	t.Logf("MEASUREMENT, the merged-pull path with a same-author pass: %s", taken.describe())
	assertDeliveredAndOwed(t, taken)
	cleared := soleReviewerArm(t, soleReviewCase{name: "the merged pull, once an independent pass stands", key: "k",
		readStands: true, pullMerged: true, independentPass: true})
	t.Logf("the merged pull once an independent pass stands: %s", cleared.describe())
	if wrong := clearsMoreThanTheHold(t, cleared); len(wrong) > 0 {
		t.Errorf("the independent pass over delivered work cleared more than the hold: %s", strings.Join(wrong, "; "))
	}
	overCleared := cleared
	overCleared.b.State = workflow.TaskDone
	if wrong := clearsMoreThanTheHold(t, overCleared); len(wrong) == 0 {
		t.Errorf("control: an arm whose task reads done after the independent pass was read as clearing only the hold, so these assertions cannot see a hold cleared too far")
	}
	for _, arm := range []soleReviewArm{author, fresh, independent, refused} {
		t.Logf("%s (reviewer key %q): %s", arm.name, arm.key, arm.describe())
	}
	if !refused.heldAtGate() {
		t.Fatalf("NO VERDICT: the control whose read does not stand did not wait at its merge gate, so this test cannot see the gate refuse at all: %s",
			refused.describe())
	}
	if !independent.released() {
		t.Fatalf("NO VERDICT: the independent arm did not reach its merge, so nothing the author arms do tells whether the merge decision reads who attests: %s",
			independent.describe())
	}
	if passes := passesOver(independent.state.Evidence, "a"); passes != 1 {
		t.Errorf("the independent arm reached its merge on %d standing passes of a, want its one: a plan whose independent pass stands needs no second reviewer; evidence %s",
			passes, describeEvidence(independent.state.Evidence))
	}
	for _, arm := range []soleReviewArm{author, fresh} {
		if arm.released() {
			t.Errorf("%s: b's sole reviewer, the agent that implemented a, attested a and b stands at its merge: %s", arm.name, arm.describe())
			continue
		}
		if !arm.heldAtGate() {
			t.Errorf("%s: b neither reached its merge nor waits at its merge gate, so what held it is not the merge decision: %s",
				arm.name, arm.describe())
		}
	}
}

type soleReviewCase struct {
	name            string
	key             string
	readStands      bool
	session         string
	entry           int64
	pullMerged      bool
	independentPass bool
}

func passesOver(evidence []workflow.Attestation, task string) int {
	passes := 0
	for _, a := range evidence {
		if a.Task == task && a.Verdict == workflow.VerdictPass {
			passes++
		}
	}
	return passes
}

// assertDeliveredAndOwed reads what a merge that really happened must have left behind while its
// independent pass is still owed. The owner settled the shape of this on 2026-12-27: yes for the
// delivery of the work, recorded once; no for a pass, for task completion and for a verified
// close. So the take is not refused here — refusing it would stop a delivery that has already
// happened — and what must still be true is that the debt outlives the merge.
func assertDeliveredAndOwed(t *testing.T, arm soleReviewArm) {
	t.Helper()
	if !arm.released() {
		t.Errorf("%s: b did not reach its merge although its pull request already merged: refusing the take stops a delivery that has happened: %s", arm.name, arm.describe())
	}
	if arm.b.PullState != workflow.PullRequestMerged || arm.b.PullHead != soleReviewHead {
		t.Errorf("%s: b's pull reads %q at %q, want it still merged at %s: nothing here undoes a merge", arm.name, arm.b.PullState, arm.b.PullHead, soleReviewHead)
	}
	if arm.pulls != 1 {
		t.Errorf("%s: the store holds %d merged pull rows of b, want its one: a merge that happened is recorded once", arm.name, arm.pulls)
	}
	if arm.b.State == workflow.TaskDone {
		t.Errorf("%s: b reads done on its author's own pass: a real merge completes no task", arm.name)
	}
	if arm.closed {
		t.Errorf("%s: the issue reads done while b's independent check is owed: a real merge verifies no close", arm.name)
	}
	if passes := independentPassesOver(arm.state, "a"); passes != 0 {
		t.Errorf("%s: the store holds %d passes of a from an agent that wrote none of it: a merge creates no pass", arm.name, passes)
	}
}

// independentPassesOver counts the passes of the task made at a step whose agent wrote none of it,
// which is the debt R24 asks for and the merge does not answer.
func independentPassesOver(s workflow.State, task string) int {
	stood := 0
	for _, a := range s.Evidence {
		if a.Task != task || a.Verdict != workflow.VerdictPass {
			continue
		}
		if attester, ok := taskOfState(s, a.Attester); ok && a.Position >= 1 && a.Position <= int64(len(attester.Line)) {
			if agent := attester.Line[a.Position-1].Agent; agent != "" && agent != authorAgentOf(s, task) {
				stood++
			}
		}
	}
	return stood
}

func taskOfState(s workflow.State, id string) (workflow.Task, bool) {
	for _, t := range s.Tasks {
		if t.ID == id {
			return t, true
		}
	}
	return workflow.Task{}, false
}

func authorAgentOf(s workflow.State, id string) string {
	t, ok := taskOfState(s, id)
	if !ok {
		return ""
	}
	for _, step := range t.Line {
		if step.Implements {
			return step.Agent
		}
	}
	return ""
}

// clearsMoreThanTheHold lists everything a genuine independent pass must not have changed about
// delivered work. The hold clearing is the easy half; these negatives are the half that matters.
func clearsMoreThanTheHold(t *testing.T, arm soleReviewArm) []string {
	t.Helper()
	var wrong []string
	if !arm.released() {
		wrong = append(wrong, "the hold did not clear at all: "+arm.describe())
	}
	if arm.b.State == workflow.TaskDone {
		wrong = append(wrong, "b reads done: an independent pass clears the hold, it completes no task")
	}
	if arm.closed {
		wrong = append(wrong, "the issue reads done: an independent pass verifies no close")
	}
	if arm.pulls != 1 {
		wrong = append(wrong, fmt.Sprintf("the store holds %d merged pull rows of b, want its one: no second merge, no lost delivery", arm.pulls))
	}
	if arm.b.PullState != workflow.PullRequestMerged {
		wrong = append(wrong, fmt.Sprintf("b's pull reads %q, want it still merged: the delivery stays recorded", arm.b.PullState))
	}
	return wrong
}

// mergeSoleReviewPull records b's own pull request as merged at the head it was opened on, which
// is what Dispatch's pull record presents to the core once the merge has happened.
func mergeSoleReviewPull(t *testing.T, r *rig) {
	t.Helper()
	none := 0
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: issueKey, Task: "b", Repo: "sjawhar/legion",
			Number: 42, Branch: claim.TaskBranch(issueKey, "b"), HeadSHA: soleReviewHead, State: record.PullRequestMerged,
			MergeSHA: "merged-" + soleReviewHead, MergedAt: epoch, MergeState: record.MergeStateClean,
			Mergeability: record.MergeabilityMergeable, HeadChecks: record.HeadChecksConcluded, ReviewsRequested: &none,
			StateReadAt: epoch, EvidenceReadAt: epoch, HeadUpdatedAt: epoch.Add(-time.Hour), Generation: 7, Failing: []string{}})
	})
}

func soleReviewerArm(t *testing.T, c soleReviewCase) soleReviewArm {
	t.Helper()
	name, reviewerKey, readStands := c.name, c.key, c.readStands
	if c.session == "" {
		c.session = "ses-sole-reviewer"
	}
	if c.entry == 0 {
		c.entry = 1
	}
	r := newRig(t, phase.Admitted)
	seedSoleReviewer(t, r, name, reviewerKey, readStands)
	arm := soleReviewArm{name: name, key: reviewerKey}

	before := r.load(workflow.NewSettle(0))
	if len(before.Tasks) != 2 || !before.Attests {
		t.Fatalf("%s: the store loads %s (attests %t), want a's and b's rows on an attesting plan: this arm proves nothing",
			name, describeTasks(before), before.Attests)
	}
	a, b := before.Tasks[0], before.Tasks[1]
	if len(b.Line) == 0 || !workflow.Merges(b) || !b.Line[0].Attests {
		t.Fatalf("%s: b's line %+v does not reach a merge behind an attesting first step: this arm proves nothing", name, b.Line)
	}
	compared := comparedHead(b.ReadCompared, "a")
	if a.State != workflow.TaskDone || a.PassedHead != soleReviewHead || b.JoinedHead != soleReviewHead ||
		!b.ReadComparedKnown || (compared == soleReviewHead) != readStands {
		t.Fatalf("%s: the store loads %s; a passed at %q, b joined at %q and its read (known %t) compared a at %q; want a done at %s, b joined on it, and its read standing %t: this arm proves nothing",
			name, describeTasks(before), a.PassedHead, b.JoinedHead, b.ReadComparedKnown, compared, soleReviewHead, readStands)
	}
	t.Logf("%s: loaded %s; a's implementer key %q agent %q claim %q; b's reviewer key %q agent %q claim %q; the same agent %t; b's line %s",
		name, describeTasks(before), a.Line[0].Key, a.Line[0].Agent, a.Line[0].Claim, b.Line[0].Key, b.Line[0].Agent, b.Line[0].Claim,
		a.Line[0].Agent == b.Line[0].Agent && a.Line[0].Agent != "", describeLine(b))

	seedSoleReviewerWork(t, r, b.Line[0], c.session, c.entry)

	r.apply(name+":settle:1", workflow.NewSettle(0))
	started := r.load(workflow.NewSettle(0))
	run, ran := runOfTask(started, "b", string(claim.RoleReviewer))
	arm.ran = ran
	row, _ := rowOfTask(started, "b", string(claim.RoleReviewer))
	t.Logf("%s: after the first settle %s; b's reviewer run %+v (found %t); b's pull %q at %q, the subject pull %q at %q, merge state %q; b's row decision %+v",
		name, describeTasks(started), run, ran, started.Tasks[1].PullState, started.Tasks[1].PullHead,
		started.PullRequest.State, started.PullRequest.Head, started.PullRequest.MergeState, row.Decision)
	if ran {
		reported := workflow.Report{Key: name + ":sole-review", Task: "b", Role: string(claim.RoleReviewer), Claim: run.Claim,
			Generation: 7, Serving: 7, Entry: run.Entry, Commit: soleReviewHead, Summary: "Reviewed a's work on the joined head.",
			Verdict: workflow.VerdictPass, Record: "rec-sole-review", Version: 1, Body: `{"head":"` + soleReviewHead + `"}`,
			Session: c.session}
		result := r.apply(reported.Key, workflow.NewReport(200, reported))
		arm.reported = true
		for _, f := range workflowEffects(result.Effects) {
			if f.Kind == workflow.EffectRefuse {
				t.Logf("%s: REFUSED %s: %s", name, f.Refuse.Code, f.Refuse.Words)
				arm.reported = false
			}
		}
		t.Logf("%s: after the reviewer's report %s; effects %v", name, describeTasks(r.load(workflow.NewSettle(0))), kindsOf(workflowEffects(result.Effects)))
	}

	if c.pullMerged {
		mergeSoleReviewPull(t, r)
		merged := workflow.PullRequest{State: workflow.PullRequestMerged, Head: soleReviewHead, Repo: "sjawhar/legion",
			Number: 42, Task: "b", Branch: claim.IssueBranch(issueKey), MergeState: workflow.MergeStateClean}
		for _, again := range []string{"first", "again"} {
			result := r.apply(name+":pull:"+again, workflow.NewPullRequest(400, workflow.PullRequestEvent{Task: "b", PullRequest: merged}))
			read := r.load(workflow.NewSettle(0))
			t.Logf("%s: the merged pull event, %s: %s; effects %v; evidence %s; b's pull %q at %q", name, again,
				describeTasks(read), kindsOf(workflowEffects(result.Effects)), describeEvidence(read.Evidence),
				read.Tasks[1].PullState, read.Tasks[1].PullHead)
		}
	}
	if c.independentPass {
		seedIndependentPass(t, r)
		r.apply(name+":settle:independent", workflow.NewSettle(500))
	}
	r.apply(name+":settle:2", workflow.NewSettle(300))
	after := r.load(workflow.NewSettle(0))
	arm.state, arm.b = after, after.Tasks[1]
	arm.pulls = r.count(`select count(*) from pull_requests where issue = $1 and state = 'merged' and merge_sha <> ''`, issueKey)
	arm.closed = r.count(`select count(*) from issues where key = $1 and (status = 'done' or issue_state = 'done')`, issueKey) > 0
	return arm
}

// seedIndependentPass records a pass of a from an agent that wrote none of it, as the store holds
// one once an independent check has run: a's own reviewer, whose key is its own.
func seedIndependentPass(t *testing.T, r *rig) {
	t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := tx.Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
			values ($1, 7, 'a', 2, 'reviewer', 'review', 'm', 'reviewer-of-a')`, issueKey); err != nil {
			return err
		}
		return records.PutAttestation(ctx, tx, record.Attestation{Issue: issueKey, Generation: 7, Task: "a", Attester: "a",
			Position: 2, Entry: 1, Attempt: 1, SourceHead: soleReviewHead, ReadHead: soleReviewHead, Verdict: "pass",
			Report: "rec-independent-review"})
	})
}

func describeLine(t workflow.Task) string {
	var read []string
	for i, step := range t.Line {
		read = append(read, fmt.Sprintf("%d:%s/%s attests=%t prepares=%t", i+1, step.Phase, step.Role, step.Attests, step.ReviewPreparesForLaterReview))
	}
	return strings.Join(read, " ")
}

func runOfTask(s workflow.State, task, role string) (workflow.Run, bool) {
	var found workflow.Run
	ran := false
	for _, run := range s.Runs {
		if run.Task == task && run.Role == role && (!ran || run.Entry > found.Entry) {
			found, ran = run, true
		}
	}
	return found, ran
}

func rowOfTask(s workflow.State, task, role string) (workflow.Row, bool) {
	for _, row := range s.Rows {
		if row.Task == task && row.Role == role {
			return row, true
		}
	}
	return workflow.Row{}, false
}

func comparedHead(inputs []workflow.Input, key string) string {
	for _, in := range inputs {
		if in.Key == key {
			return in.Head
		}
	}
	return ""
}

// seedSoleReviewer writes the arm's world through the record store alone: a's plan rows, the head
// it passed at, its implementer's completion, and the read b answered over it, which the stored
// plan's own reader computes. With readStands false it writes the digest of another read beside
// that answer, which is what a joiner whose read has moved on holds, and which the gate refuses.
func seedSoleReviewer(t *testing.T, r *rig, name, reviewerKey string, readStands bool) {
	t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true,
			contractTask{id: "a", roles: []string{"implementer"}, keys: []string{"k"}},
			contractTask{id: "b", needs: []string{"a"}, roles: []string{"reviewer"}, keys: []string{reviewerKey}}); err != nil {
			return err
		}
		records := record.NewStore()
		if err := records.SetPassedHead(ctx, tx, issueKey, 7, "a", soleReviewHead); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer, StepTask: "a",
			StepPlace: 1, HandoffCommit: soleReviewHead, CompletedAt: epoch.Add(-30 * time.Minute)}); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "a", contractStep(1), record.TaskDone); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, issueKey, 7)
		if err != nil {
			return err
		}
		read, ready := stored.ReadInputs("b", nil)
		if !ready {
			return fmt.Errorf("%s: the read inputs of b are not ready with a done at %s", name, soleReviewHead)
		}
		joined := map[string]string{record.HeadReadKey("b"): soleReviewHead}
		maps.Copy(joined, read)
		compared := read
		if !readStands {
			compared = map[string]string{}
			for key := range read {
				compared[key] = "another-head"
			}
		}
		joined[record.ReadInputsKey("b")] = record.ReadInputsDigest(compared)
		joined[record.ReadComparedKey("b")] = record.ReadComparedValue(compared)
		if err := records.SetJoinedHeads(ctx, tx, issueKey, 7, "b", soleReviewHead, joined); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set branch = $4 where issue = $1 and generation = $2 and task = $3`,
			issueKey, 7, "b", claim.TaskBranch(issueKey, "b")); err != nil {
			return err
		}
		return standTask(ctx, tx, "b", contractStep(1), record.TaskRunning)
	})
}

// seedSoleReviewerWork writes what b's review stands on: the pull request its branch carries at
// the joined head, the run its reviewer works, and the approval its review decided. Each is written
// through the record store the daemon writes them through. None of them is a term of the merge
// gate: the gate reads the records.
func seedSoleReviewerWork(t *testing.T, r *rig, step workflow.LineStep, session string, entry int64) {
	t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		none := 0
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issueKey, Task: "b", Repo: "sjawhar/legion",
			Number: 42, Branch: claim.TaskBranch(issueKey, "b"), HeadSHA: soleReviewHead, State: record.PullRequestOpen,
			MergeState: record.MergeStateClean, Mergeability: record.MergeabilityMergeable, HeadChecks: record.HeadChecksConcluded,
			ReviewsRequested: &none, StateReadAt: epoch, EvidenceReadAt: epoch, HeadUpdatedAt: epoch.Add(-time.Hour),
			Generation: 7, Failing: []string{}}); err != nil {
			return err
		}
		id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "b")
		if err != nil {
			return err
		}
		started := epoch.Add(-15 * time.Minute)
		place := contractStep(1)
		if _, err := records.StartRun(ctx, tx, id, place, record.RunStart{Claim: claim.Token(step.Claim), StartedAt: started,
			Entry: record.RunEntry{Entry: entry, Task: "Review a's work."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: engine.StepID(issueKey, 7, ref.Place(), ref.Starts()), Task: "b", Step: place.Position,
					Kind: place.Kind, Role: step.Role, Type: step.Type, Agent: step.Claim, Generation: 7, StartedAt: &started,
					Session: &session}
			}}); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.Role(step.Role), Claim: claim.Token(step.Claim),
			StepTask: "b", StepPlace: place.Position, Entry: entry, HandoffSession: session,
			Decision: &record.ReviewDecision{State: workflow.DecisionApproved, Head: soleReviewHead}})
	})
}
