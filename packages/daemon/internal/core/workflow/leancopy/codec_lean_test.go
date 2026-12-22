//go:build leancopy

package leancopy_test

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

const codecSeed = 6532

// codecGen draws values of the workflow types from a fixed seed. The first draws of each primitive
// walk its edges in order, so the values of every type hold each edge its fields can take.
type codecGen struct {
	r                  *rand.Rand
	nums, texts, lists int
}

var codecInt64Edges = []int64{0, 1, -1, 127, 128, math.MaxInt64, math.MinInt64}

// A count of 128 or more takes two varint bytes, and one of 16384 or more three.
var codecStringEdges = []string{"", "a", "step", "LEG-7/tester", "é", "日本語", "#1", strings.Repeat("x", 127),
	strings.Repeat("é", 64), strings.Repeat("日本", 50), strings.Repeat("ü", 8200)}

func (g *codecGen) num() int64 {
	if g.nums < len(codecInt64Edges) {
		g.nums++
		return codecInt64Edges[g.nums-1]
	}
	if g.r.IntN(2) == 0 {
		return codecInt64Edges[g.r.IntN(len(codecInt64Edges))]
	}
	return int64(g.r.Uint64())
}

// text's walk draws the 16400-byte string once; its random draws leave it out, so that a State of a
// few hundred strings stays a few kilobytes.
func (g *codecGen) text() string {
	if g.texts < len(codecStringEdges) {
		g.texts++
		return codecStringEdges[g.texts-1]
	}
	return codecStringEdges[g.r.IntN(len(codecStringEdges)-1)]
}

func (g *codecGen) flag() bool { return g.r.IntN(2) == 0 }

// codecList draws nil first and an empty list second. A plain list encodes both alike.
func codecList[T any](g *codecGen, some func(*codecGen) T) []T {
	shape := g.r.IntN(5)
	if g.lists < 2 {
		shape = g.lists
	}
	g.lists++
	switch shape {
	case 0:
		return nil
	case 1:
		return []T{}
	}
	xs := make([]T, shape-1)
	for i := range xs {
		xs[i] = some(g)
	}
	return xs
}

func (g *codecGen) state() workflow.State {
	return workflow.State{Issue: g.text(), Tree: g.text(), Generation: g.num(), Owner: g.text(), Lingers: g.flag(),
		MergerOwed: codecList(g, (*codecGen).mergerDebt), Receipts: codecList(g, (*codecGen).mergerReceipt), Attests: g.flag(),
		Evidence: codecList(g, (*codecGen).attestation), Told: codecList(g, (*codecGen).told),
		PullRequest: g.pullRequest(), Implementer: g.text(), MovedAt: core.Time(g.num()),
		Tasks: codecList(g, (*codecGen).task), Runs: codecList(g, (*codecGen).run),
		Rows: codecList(g, (*codecGen).row), Applied: codecList(g, (*codecGen).applied),
		Owed: codecList(g, (*codecGen).owed), LastEffect: core.EffectID(g.num()),
		OutOfWorkflow: g.flag(), OwnArchitect: g.text(),
		ChildrenWait: g.childrenWait(), ChildrenWaitedAt: core.Time(g.num()), ExplicitPlan: g.flag(),
		OpenChildren: codecList(g, (*codecGen).openChild), Beneath: codecList(g, (*codecGen).text),
		Resting: codecList(g, (*codecGen).restingRoot),
		Linked:  codecList(g, (*codecGen).pullRequest), CloseHeld: g.flag(),
		Entries: codecList(g, func(g *codecGen) workflow.RoleEntry {
			return workflow.RoleEntry{Role: g.text(), Entry: g.num()}
		}), AgentWaiters: codecList(g, (*codecGen).agentWaiter), RunningAgentsKnown: g.flag(),
		RunningAgents: codecList(g, (*codecGen).agentOccupant), AwaitingPerson: g.flag(), OwnState: g.text(),
		OpenStep: g.stepEntry(), LostWorkers: codecList(g, (*codecGen).lostWorker), OpenRuns: codecList(g, func(g *codecGen) workflow.OpenRun {
			return workflow.OpenRun{Task: g.text(), Entry: g.num(), Auxiliary: g.flag()}
		}), SignOffs: codecList(g, func(g *codecGen) workflow.SignOffMark {
			return workflow.SignOffMark{Task: g.text(), Place: g.num(), Generation: g.num(), SignedAt: core.Time(g.num()), Unproved: g.text()}
		}), EntryPullRequest: g.pullRequest(), EntryForwardReadPresent: g.flag(),
		EntryCurrentPhase: workflow.Phase(g.text()), EntryEffectivePhase: workflow.Phase(g.text()),
		EntryWorkers: workflow.EntryWorkers{RunningRole: g.text(), LatestRunRole: g.text(), HoldRole: g.text(),
			ImplementationRole: g.text(), HoldClaim: g.text(), AskedClaim: g.text(), ImplementationClaim: g.text(), MergerClaim: g.text()},
		EntryReask: workflow.EntryReask{Known: g.flag(), Task: g.text(), Left: g.flag(), Effective: workflow.Phase(g.text()),
			Row: g.pullRequest(), RunningRole: g.text(), Recipient: g.text(), AskedClaim: g.text()}}
}

func (g *codecGen) stepEntry() workflow.StepEntry {
	return workflow.StepEntry{Task: g.text(), Kind: g.text(), Place: g.num(), Starts: g.num()}
}

func (g *codecGen) lostWorker() workflow.LostWorker {
	return workflow.LostWorker{Claim: g.text(), Task: g.text(), Place: g.num(), Entry: g.num(),
		At: core.Time(g.num()), N: g.num()}
}

func (g *codecGen) mergerReceipt() workflow.MergerReceipt {
	return workflow.MergerReceipt{Claim: g.text(), Commit: g.text(), Generation: g.num(), Entry: g.num(), Task: g.text()}
}

func (g *codecGen) mergerDebt() workflow.MergerDebt {
	return workflow.MergerDebt{Task: g.text(), Entry: g.num()}
}

func (g *codecGen) attestation() workflow.Attestation {
	return workflow.Attestation{Task: g.text(), Attester: g.text(), Position: g.num(), Entry: g.num(),
		Attempt: g.num(), SourceHead: g.text(), ReadHead: g.text(), Verdict: g.text(), Report: g.text()}
}

func (g *codecGen) told() workflow.Told {
	return workflow.Told{Kind: g.text(), Key: g.text()}
}

func (g *codecGen) pullRequest() workflow.PullRequest {
	return workflow.PullRequest{State: g.text(), Head: g.text(), Draft: g.flag(), Repo: g.text(), Number: g.num(), Task: g.text(),
		Branch: g.text(), MergedIntoIssueBase: g.flag(), WorkingCopy: g.text(), MergeForward: g.mergeForward(),
		Pushes: codecList(g, (*codecGen).push), MergeState: g.text(), Mergeability: g.text(),
		HeadChecks: g.text(), Checks: g.text(), ReviewRequests: g.num(), ReviewRequestsRead: g.flag(),
		NullMergeableReads: g.num(), NullMergeableSince: core.Time(g.num()), StateReadAt: core.Time(g.num()),
		EvidenceReadAt: core.Time(g.num()), ConflictRead: g.text(), ConflictingHead: g.text(),
		Decision: g.reviewDecision(), CommentReviews: g.flag()}
}

func (g *codecGen) mergeForward() workflow.MergeForward {
	return workflow.MergeForward{Head: g.text(), Base: g.text(), Role: g.text(), Phase: workflow.Phase(g.text()),
		Own: g.flag(), Landed: g.text(), Earlier: codecList(g, (*codecGen).landedMergeForward),
		Withdrawn: g.flag()}
}

func (g *codecGen) landedMergeForward() workflow.LandedMergeForward {
	return workflow.LandedMergeForward{Head: g.text(), Landed: g.text()}
}

func (g *codecGen) push() workflow.Push {
	return workflow.Push{Before: g.text(), SHA: g.text()}
}

func (g *codecGen) reviewDecision() workflow.ReviewDecision {
	return workflow.ReviewDecision{State: g.text(), Head: g.text(), Body: g.text(), Person: g.flag(),
		Refused: g.text(), Deferred: g.deferredStuck(), ToldHead: g.text(), ToldState: g.text(),
		Told: codecList(g, (*codecGen).stuckTold)}
}

func (g *codecGen) deferredStuck() workflow.DeferredStuck {
	return workflow.DeferredStuck{Repo: g.text(), Number: g.num(), Head: g.text(), Record: g.text(),
		Version: g.num()}
}

func (g *codecGen) stuckTold() workflow.StuckTold {
	return workflow.StuckTold{State: g.text(), Hold: g.text()}
}

func (g *codecGen) childrenWait() workflow.ChildrenWait {
	return workflow.ChildrenWait{Owner: g.text(), Start: workflow.Phase(g.text()), Reason: g.text(),
		Since: core.Time(g.num()), Children: codecList(g, (*codecGen).text)}
}

func (g *codecGen) openChild() workflow.OpenChild {
	return workflow.OpenChild{Key: g.text(), Status: g.text(), Cycle: g.text()}
}

func (g *codecGen) restingRoot() workflow.RestingRoot {
	return workflow.RestingRoot{Key: g.text(), Steps: codecList(g, (*codecGen).text),
		Phase: workflow.Phase(g.text())}
}

func (g *codecGen) task() workflow.Task {
	return workflow.Task{ID: g.text(), Line: codecList(g, (*codecGen).lineStep), At: g.num(),
		State: workflow.TaskState(g.text()), Pass: g.num(), OwnersRetro: g.flag(),
		RetroHeldTold: codecList(g, (*codecGen).text), Needs: codecList(g, (*codecGen).text),
		PassedHead: g.text(), JoinedHead: g.text(), JoinedInputs: codecList(g, (*codecGen).input),
		JoinAttempt: g.num(), Wait: g.text(), JoinBlocked: g.flag(), PullState: g.text(), PullHead: g.text(),
		PullMergeForward: g.mergeForward(), PullMergedIntoIssueBase: g.flag(),
		RetroHeldMovedBack: g.flag(), PassedHeadOnMain: g.flag(),
		ReadCompared: codecList(g, (*codecGen).input), ReadComparedKnown: g.flag(),
		PullRepo: g.text(), PullNumber: g.num(), Forward: g.forward(),
		AttestationTargets: codecList(g, (*codecGen).text), EndedUnmerged: g.flag(),
		WaitingForNeeds: g.flag(), RecordLeft: g.flag(), FirstStepAvailability: g.text(),
		OnIssueBranch: g.flag(), MergeMoved: g.flag(), RetroOpened: g.flag()}
}

func (g *codecGen) forward() workflow.Forward {
	return workflow.Forward{From: g.text(), To: g.text(), Carries: g.flag()}
}

func (g *codecGen) readForward() workflow.ReadForward {
	return workflow.ReadForward{Task: g.text(), From: g.text(), To: g.text()}
}

func (g *codecGen) input() workflow.Input {
	return workflow.Input{Key: g.text(), Head: g.text()}
}

func (g *codecGen) lineStep() workflow.LineStep {
	return workflow.LineStep{Phase: workflow.Phase(g.text()), Role: g.text(), Claim: g.text(), Implements: g.flag(),
		Attests: g.flag(), Type: g.text(), Owner: g.flag(), Agent: g.text(), ClaimAgent: g.text(), Key: g.text()}
}

func (g *codecGen) run() workflow.Run {
	return workflow.Run{Task: g.text(), Place: g.num(), Role: g.text(), Claim: g.text(), Entry: g.num(),
		MovedBack: g.flag(), Given: g.flag(), Reviewed: g.text(), Phase: workflow.Phase(g.text()), ReviewType: g.flag(),
		BeforeWait: g.flag(), AuxiliaryRead: g.auxiliaryRead()}
}

func (g *codecGen) auxiliaryRead() *workflow.AuxiliaryRead {
	if g.flag() {
		return nil
	}
	return &workflow.AuxiliaryRead{Head: "h" + g.text(), Inputs: codecList(g, (*codecGen).input)}
}

func (g *codecGen) row() workflow.Row {
	return workflow.Row{Task: g.text(), Place: g.num(), Role: g.text(), Claim: g.text(), Commit: g.text(),
		Verdict: g.text(), Summary: g.text(), Record: g.text(), Version: g.num(), Report: g.text(),
		Session: g.text(), Completed: core.Time(g.num()), FailedTasks: codecList(g, (*codecGen).text),
		Decision: g.reviewDecision(), Rating: g.num(), Reason: g.text(), ReviewedHead: g.text(),
		Reviews: codecList(g, (*codecGen).reviewRead)}
}

func (g *codecGen) reviewRead() workflow.ReviewRead {
	return workflow.ReviewRead{Claim: g.text(), Head: g.text(), Entry: g.num()}
}

func (g *codecGen) applied() workflow.Applied {
	return workflow.Applied{Key: g.text(), Report: g.text()}
}

func (g *codecGen) owed() workflow.Owed {
	return workflow.Owed{Effect: core.EffectID(g.num()), Claim: g.text(), Task: g.text(), Place: g.num(),
		Role: g.text(), Entry: g.num(), Auxiliary: g.flag()}
}

func (g *codecGen) agentOccupant() workflow.AgentOccupant {
	return workflow.AgentOccupant{Task: g.text(), Agent: g.text(), ClaimAgent: g.text()}
}

func (g *codecGen) agentWaiter() workflow.AgentWaiter {
	return workflow.AgentWaiter{Generation: g.num(), Task: g.text(), Place: g.num(), Role: g.text(),
		Claim: g.text(), Agent: g.text(), ClaimAgent: g.text(), Since: core.Time(g.num()),
		Episode: core.EffectID(g.num()), Start: g.owe()}
}

func (g *codecGen) agentWaitIdentity() workflow.AgentWaitIdentity {
	return workflow.AgentWaitIdentity{Generation: g.num(), Since: core.Time(g.num()),
		Agent: g.text(), ClaimAgent: g.text()}
}

func (g *codecGen) event() workflow.Event {
	return workflow.Event{Kind: workflow.EventKind(g.text()), At: core.Time(g.num()), Report: g.report(),
		Effect: core.EffectID(g.num()), Point: g.workPoint(), PullRequest: g.pullRequestEvent(),
		AgentGeneration: g.num(), SignOffTask: g.text(), Backward: g.backward(), Retry: g.retry(),
		WorkerLost: g.workerLost(),
		Ready: workflow.Ready{Generation: g.num(), Source: workflow.ReadySource(g.text()),
			CompletedTask: g.text(), CompletedRole: g.text(), Trigger: g.text(), Cause: g.text()},
		FirstStart: workflow.ReadyFirstStart{Generation: g.num(), Task: g.text(),
			Origin: workflow.ReadyOrigin(g.text()), Source: workflow.ReadySource(g.text()), Trigger: g.text(),
			CompletedRole: g.text(), Cause: g.text(), Opening: g.flag(), StoppedAt: g.num(), Waiting: g.flag(), Pass: g.num()},
		Entry: workflow.EntryApplied{Generation: g.num(), Task: g.text(), Place: g.num(), Kind: workflow.EntryKind(g.text())}}
}

func (g *codecGen) backward() workflow.Backward {
	return workflow.Backward{Task: g.text(), Role: g.text(), To: workflow.Phase(g.text()), ReturnTo: g.num(),
		Reason: g.text(), By: g.text(), Entry: g.num(), Generation: g.num(), Run: g.stepEntry()}
}

func (g *codecGen) retry() workflow.Retry {
	return workflow.Retry{Task: g.text(), Role: g.text(), Claim: g.text(), Fresh: g.flag(), Reason: g.text()}
}

func (g *codecGen) workerLost() workflow.WorkerLost {
	return workflow.WorkerLost{Claim: g.text(), Role: g.text(), Limit: g.num()}
}

func (g *codecGen) workPoint() workflow.WorkPoint {
	return workflow.WorkPoint{Kind: g.text(), Subject: g.text(), Episode: g.num()}
}

// pullRequestEvent draws the fields the copy's wire carries: Task, PullRequest and Tells.
func (g *codecGen) pullRequestEvent() workflow.PullRequestEvent {
	return workflow.PullRequestEvent{Task: g.text(), PullRequest: g.pullRequest(), Tells: g.flag()}
}

func (g *codecGen) report() workflow.Report {
	return workflow.Report{Key: g.text(), Claim: g.text(), Role: g.text(), Task: g.text(), Generation: g.num(),
		Serving: g.num(), ClaimHolds: g.text(), Entry: g.num(), Commit: g.text(), Verdict: g.text(),
		Summary: g.text(), ReturnTo: g.num(), FailedTasks: codecList(g, (*codecGen).text), Body: g.text(),
		Record: g.text(), Version: g.num(), Session: g.text(),
		GitHubUnread: g.flag(), Rating: g.num(), Reason: g.text(), OwnClaim: g.flag(),
		Read: g.attestationRead()}
}

func (g *codecGen) attestationRead() workflow.AttestationRead {
	return workflow.AttestationRead{Task: g.text(), Position: g.num(), Entry: g.num(), Attempt: g.num(),
		Head: g.text(), Inputs: codecList(g, (*codecGen).input)}
}

func (g *codecGen) effect() workflow.Effect {
	return workflow.Effect{ID: core.EffectID(g.num()), Kind: workflow.EffectKind(g.text()), Owe: g.owe(),
		Notice: g.notice(), Refuse: g.refusal(),
		Open: core.Open{Kind: g.text(), Subject: g.text(), Episode: g.num(), Owner: g.text(),
			WorkLimit: core.Bound(g.text()), Until: core.Time(g.num())},
		Close: core.Close{Kind: g.text(), Subject: g.text(), Episode: g.num(), Outcome: core.Outcome(g.text())},
		Moot:  core.Moot{Kind: g.text(), Subject: g.text(), Episode: g.num(), By: core.Withdrawal(g.text())},
		Step:  g.stepRecord(), Read: g.pullRequestKey(), Merge: g.pullRequestKey(), Tell: g.tell(), Late: g.lateReview(),
		Inputs: g.readInputs(), Join: g.join(), AgentWait: g.agentWaitIdentity(), Message: g.message(),
		Forward: g.readForward(), Children: codecList(g, (*codecGen).openChild),
		Ready: workflow.ReadyOp{Act: workflow.ReadyAct(g.text()), Task: g.text(), Origin: workflow.ReadyOrigin(g.text()),
			Source: workflow.ReadySource(g.text()), Trigger: g.text(), CompletedTask: g.text(), CompletedRole: g.text(),
			Cause: g.text(), Opening: g.flag(), StoppedAt: g.num(), Waiting: g.flag(), Pass: g.num(), Join: g.flag(),
			Children: codecList(g, (*codecGen).openChild)},
		Retro:  workflow.RetroBesideMerge{Task: g.text(), Place: g.num(), Generation: g.num()},
		Credit: workflow.SignOffCredit{Proved: g.flag(), Unproved: g.text()},
		ForwardOps: codecList(g, func(g *codecGen) workflow.MergeForwardOp {
			return workflow.MergeForwardOp{Kind: workflow.MergeForwardOpKind(g.text()), Row: g.pullRequestKey(), Head: g.text(),
				Role: g.text(), Phase: workflow.Phase(g.text()), Own: g.flag(), Why: g.text(), Recipient: g.text(), ReplacedRole: g.text()}
		})}
}

func (g *codecGen) stepRecord() workflow.StepRecord {
	return workflow.StepRecord{Task: g.text(), Place: g.num(), Role: g.text(), Claim: g.text(), Entry: g.num(),
		Result: g.text(), ReturnedTo: g.num(), Record: g.text(), Commit: g.text(), Rating: g.num(),
		Reason: g.text(), Generation: g.num(), Auxiliary: g.flag()}
}

func (g *codecGen) pullRequestKey() workflow.PullRequestKey {
	return workflow.PullRequestKey{Repo: g.text(), Number: g.num()}
}

func (g *codecGen) tell() workflow.Tell {
	return workflow.Tell{Claim: g.text(), Role: g.text(), Task: g.text(), Why: g.text()}
}

func (g *codecGen) lateReview() workflow.LateReview {
	return workflow.LateReview{Claim: g.text(), Role: g.text(), Task: g.text(), Reviewed: g.text(),
		Report: g.handoff(), ReviewHead: g.text(), ReviewBody: g.text()}
}

func (g *codecGen) readInputs() workflow.ReadInputs {
	return workflow.ReadInputs{Task: g.text(), Attempt: g.num(), Position: g.num(), Entry: g.num()}
}

func (g *codecGen) join() workflow.Join {
	return workflow.Join{Task: g.text(), Attempt: g.num(), Role: g.text(), Place: g.num(),
		Phase: workflow.Phase(g.text()), From: workflow.Phase(g.text()), Reason: g.text()}
}

func (g *codecGen) message() workflow.Message {
	return workflow.Message{To: g.text(), Role: g.text(), Body: g.text()}
}

func (g *codecGen) owe() workflow.Owe {
	return workflow.Owe{Claim: g.text(), Role: g.text(), Task: g.text(), Place: g.num(),
		Phase: workflow.Phase(g.text()), Entry: g.num(), MovedBack: g.flag(), Report: g.handoff(),
		Reason: g.text(), Failed: g.failedInput(), Resent: g.flag(), FromAgentWait: g.flag(), Accepted: g.num(),
		Fresh: g.flag(), AuxiliaryRead: g.auxiliaryRead()}
}

func (g *codecGen) failedInput() workflow.FailedInput {
	return workflow.FailedInput{Task: g.text(), Place: g.num(), Input: g.text(), Head: g.text(),
		ReviewHead: g.text(), ReviewBody: g.text(), Lacking: codecList(g, (*codecGen).input), Unread: g.flag(), Moved: g.text()}
}

func (g *codecGen) handoff() workflow.Handoff {
	return workflow.Handoff{Word: g.text(), Version: g.num(), Role: g.text(), Session: g.text(), Head: g.text(),
		Verdict: g.text(), Summary: g.text(), Body: g.text(), Record: g.text()}
}

func (g *codecGen) notice() workflow.Notice {
	return workflow.Notice{To: g.text(), Kind: g.text(), Task: g.text(), Place: g.num(), Why: g.text(),
		Role: g.text(), Phase: workflow.Phase(g.text()), Summary: g.text(), Verdict: g.text(), Topic: g.text()}
}

func (g *codecGen) refusal() workflow.Refusal {
	return workflow.Refusal{Status: g.num(), Code: g.text(), Words: g.text(), Unspent: g.flag()}
}

// codecValues is the zero value and then values drawn from the fixed seed.
func codecValues[T any](some func(*codecGen) T) []T {
	g := &codecGen{r: rand.New(rand.NewPCG(codecSeed, 0))}
	values := make([]T, 200)
	for i := 1; i < len(values); i++ {
		values[i] = some(g)
	}
	return values
}

func codecRoundTrip[T any](kind uint32, some func(*codecGen) T, put func(*leancodec.Writer, T),
	get func(*leancodec.Reader) T, mark func(int64, T) T) func() error {
	return func() error { return leancodec.RoundTrip(leancopy.Copy, kind, codecValues(some), put, get, mark) }
}

func TestCodecAgreesWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	for _, c := range []struct {
		name  string
		check func() error
	}{
		{"State", codecRoundTrip(leancopy.KindState, (*codecGen).state, leancopy.PutState, leancopy.GetState,
			leancopy.MarkState)},
		{"PullRequest", codecRoundTrip(leancopy.KindPullRequest, (*codecGen).pullRequest, leancopy.PutPullRequest,
			leancopy.GetPullRequest, leancopy.MarkPullRequest)},
		{"Task", codecRoundTrip(leancopy.KindTask, (*codecGen).task, leancopy.PutTask, leancopy.GetTask,
			leancopy.MarkTask)},
		{"LineStep", codecRoundTrip(leancopy.KindLineStep, (*codecGen).lineStep, leancopy.PutLineStep,
			leancopy.GetLineStep, leancopy.MarkLineStep)},
		{"Run", codecRoundTrip(leancopy.KindRun, (*codecGen).run, leancopy.PutRun, leancopy.GetRun, leancopy.MarkRun)},
		{"Row", codecRoundTrip(leancopy.KindRow, (*codecGen).row, leancopy.PutRow, leancopy.GetRow, leancopy.MarkRow)},
		{"Applied", codecRoundTrip(leancopy.KindApplied, (*codecGen).applied, leancopy.PutApplied,
			leancopy.GetApplied, leancopy.MarkApplied)},
		{"Owed", codecRoundTrip(leancopy.KindOwed, (*codecGen).owed, leancopy.PutOwed, leancopy.GetOwed,
			leancopy.MarkOwed)},
		{"Event", codecRoundTrip(leancopy.KindEvent, (*codecGen).event, leancopy.PutEvent, leancopy.GetEvent,
			leancopy.MarkEvent)},
		{"Report", codecRoundTrip(leancopy.KindReport, (*codecGen).report, leancopy.PutReport, leancopy.GetReport,
			leancopy.MarkReport)},
		{"Effect", codecRoundTrip(leancopy.KindEffect, (*codecGen).effect, leancopy.PutEffect, leancopy.GetEffect,
			leancopy.MarkEffect)},
		{"Owe", codecRoundTrip(leancopy.KindOwe, (*codecGen).owe, leancopy.PutOwe, leancopy.GetOwe, leancopy.MarkOwe)},
		{"Handoff", codecRoundTrip(leancopy.KindHandoff, (*codecGen).handoff, leancopy.PutHandoff,
			leancopy.GetHandoff, leancopy.MarkHandoff)},
		{"Notice", codecRoundTrip(leancopy.KindNotice, (*codecGen).notice, leancopy.PutNotice, leancopy.GetNotice,
			leancopy.MarkNotice)},
		{"Refusal", codecRoundTrip(leancopy.KindRefusal, (*codecGen).refusal, leancopy.PutRefusal,
			leancopy.GetRefusal, leancopy.MarkRefusal)},
		{"WorkPoint", codecRoundTrip(leancopy.KindWorkPoint, (*codecGen).workPoint, leancopy.PutWorkPoint,
			leancopy.GetWorkPoint, leancopy.MarkWorkPoint)},
		{"MergerReceipt", codecRoundTrip(leancopy.KindMergerReceipt, (*codecGen).mergerReceipt,
			leancopy.PutMergerReceipt, leancopy.GetMergerReceipt, leancopy.MarkMergerReceipt)},
		{"Attestation", codecRoundTrip(leancopy.KindAttestation, (*codecGen).attestation, leancopy.PutAttestation,
			leancopy.GetAttestation, leancopy.MarkAttestation)},
		{"Told", codecRoundTrip(leancopy.KindTold, (*codecGen).told, leancopy.PutTold, leancopy.GetTold,
			leancopy.MarkTold)},
		{"MergeForward", codecRoundTrip(leancopy.KindMergeForward, (*codecGen).mergeForward,
			leancopy.PutMergeForward, leancopy.GetMergeForward, leancopy.MarkMergeForward)},
		{"LandedMergeForward", codecRoundTrip(leancopy.KindLandedMergeForward, (*codecGen).landedMergeForward,
			leancopy.PutLandedMergeForward, leancopy.GetLandedMergeForward, leancopy.MarkLandedMergeForward)},
		{"Push", codecRoundTrip(leancopy.KindPush, (*codecGen).push, leancopy.PutPush, leancopy.GetPush,
			leancopy.MarkPush)},
		{"ReviewDecision", codecRoundTrip(leancopy.KindReviewDecision, (*codecGen).reviewDecision,
			leancopy.PutReviewDecision, leancopy.GetReviewDecision, leancopy.MarkReviewDecision)},
		{"DeferredStuck", codecRoundTrip(leancopy.KindDeferredStuck, (*codecGen).deferredStuck,
			leancopy.PutDeferredStuck, leancopy.GetDeferredStuck, leancopy.MarkDeferredStuck)},
		{"StuckTold", codecRoundTrip(leancopy.KindStuckTold, (*codecGen).stuckTold, leancopy.PutStuckTold,
			leancopy.GetStuckTold, leancopy.MarkStuckTold)},
		{"ChildrenWait", codecRoundTrip(leancopy.KindChildrenWait, (*codecGen).childrenWait,
			leancopy.PutChildrenWait, leancopy.GetChildrenWait, leancopy.MarkChildrenWait)},
		{"OpenChild", codecRoundTrip(leancopy.KindOpenChild, (*codecGen).openChild, leancopy.PutOpenChild,
			leancopy.GetOpenChild, leancopy.MarkOpenChild)},
		{"RestingRoot", codecRoundTrip(leancopy.KindRestingRoot, (*codecGen).restingRoot, leancopy.PutRestingRoot,
			leancopy.GetRestingRoot, leancopy.MarkRestingRoot)},
		{"Input", codecRoundTrip(leancopy.KindInput, (*codecGen).input, leancopy.PutInput, leancopy.GetInput,
			leancopy.MarkInput)},
		{"ReviewRead", codecRoundTrip(leancopy.KindReviewRead, (*codecGen).reviewRead, leancopy.PutReviewRead,
			leancopy.GetReviewRead, leancopy.MarkReviewRead)},
		{"AttestationRead", codecRoundTrip(leancopy.KindAttestationRead, (*codecGen).attestationRead,
			leancopy.PutAttestationRead, leancopy.GetAttestationRead, leancopy.MarkAttestationRead)},
		{"PullRequestEvent", codecRoundTrip(leancopy.KindPullRequestEvent, (*codecGen).pullRequestEvent,
			leancopy.PutPullRequestEvent, leancopy.GetPullRequestEvent, leancopy.MarkPullRequestEvent)},
		{"StepRecord", codecRoundTrip(leancopy.KindStepRecord, (*codecGen).stepRecord, leancopy.PutStepRecord,
			leancopy.GetStepRecord, leancopy.MarkStepRecord)},
		{"PullRequestKey", codecRoundTrip(leancopy.KindPullRequestKey, (*codecGen).pullRequestKey,
			leancopy.PutPullRequestKey, leancopy.GetPullRequestKey, leancopy.MarkPullRequestKey)},
		{"Tell", codecRoundTrip(leancopy.KindTell, (*codecGen).tell, leancopy.PutTell, leancopy.GetTell,
			leancopy.MarkTell)},
		{"LateReview", codecRoundTrip(leancopy.KindLateReview, (*codecGen).lateReview, leancopy.PutLateReview,
			leancopy.GetLateReview, leancopy.MarkLateReview)},
		{"ReadInputs", codecRoundTrip(leancopy.KindReadInputs, (*codecGen).readInputs, leancopy.PutReadInputs,
			leancopy.GetReadInputs, leancopy.MarkReadInputs)},
		{"Join", codecRoundTrip(leancopy.KindJoin, (*codecGen).join, leancopy.PutJoin, leancopy.GetJoin,
			leancopy.MarkJoin)},
		{"Message", codecRoundTrip(leancopy.KindMessage, (*codecGen).message, leancopy.PutMessage,
			leancopy.GetMessage, leancopy.MarkMessage)},
		{"FailedInput", codecRoundTrip(leancopy.KindFailedInput, (*codecGen).failedInput, leancopy.PutFailedInput,
			leancopy.GetFailedInput, leancopy.MarkFailedInput)},
		{"AgentOccupant", codecRoundTrip(leancopy.KindAgentOccupant, (*codecGen).agentOccupant, leancopy.PutAgentOccupant,
			leancopy.GetAgentOccupant, leancopy.MarkAgentOccupant)},
		{"AgentWaiter", codecRoundTrip(leancopy.KindAgentWaiter, (*codecGen).agentWaiter, leancopy.PutAgentWaiter,
			leancopy.GetAgentWaiter, leancopy.MarkAgentWaiter)},
		{"AgentWaitIdentity", codecRoundTrip(leancopy.KindAgentWaitIdentity, (*codecGen).agentWaitIdentity, leancopy.PutAgentWaitIdentity,
			leancopy.GetAgentWaitIdentity, leancopy.MarkAgentWaitIdentity)},
		{"MergerDebt", codecRoundTrip(leancopy.KindMergerDebt, (*codecGen).mergerDebt, leancopy.PutMergerDebt,
			leancopy.GetMergerDebt, leancopy.MarkMergerDebt)},
		{"Forward", codecRoundTrip(leancopy.KindForward, (*codecGen).forward, leancopy.PutForward,
			leancopy.GetForward, leancopy.MarkForward)},
		{"ReadForward", codecRoundTrip(leancopy.KindReadForward, (*codecGen).readForward, leancopy.PutReadForward,
			leancopy.GetReadForward, leancopy.MarkReadForward)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if err := c.check(); err != nil {
				t.Error(err)
			}
		})
	}
	t.Run("AuxiliaryRead", func(t *testing.T) {
		for _, c := range []struct {
			name string
			read *workflow.AuxiliaryRead
		}{
			{"absent", nil},
			{"nil inputs", &workflow.AuxiliaryRead{Head: "ht"}},
			{"empty inputs", &workflow.AuxiliaryRead{Head: "ht", Inputs: []workflow.Input{}}},
			{"with inputs", &workflow.AuxiliaryRead{Head: "ht", Inputs: []workflow.Input{{Key: "b", Head: "hb"}}}},
		} {
			t.Run(c.name, func(t *testing.T) {
				if err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindRun, []workflow.Run{{AuxiliaryRead: c.read}},
					leancopy.PutRun, leancopy.GetRun, leancopy.MarkRun); err != nil {
					t.Errorf("Run: %v", err)
				}
				if err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindOwe, []workflow.Owe{{AuxiliaryRead: c.read}},
					leancopy.PutOwe, leancopy.GetOwe, leancopy.MarkOwe); err != nil {
					t.Errorf("Owe: %v", err)
				}
			})
		}
		t.Run("empty head is refused", func(t *testing.T) {
			read := &workflow.AuxiliaryRead{}
			var run, owe leancodec.Writer
			leancopy.PutRun(&run, workflow.Run{AuxiliaryRead: read})
			leancopy.PutOwe(&owe, workflow.Owe{AuxiliaryRead: read})
			if _, err := leancopy.Copy.RoundTrip(leancopy.KindRun, run.Bytes()); err == nil {
				t.Error("Run accepted a present auxiliary read with an empty head")
			}
			if _, err := leancopy.Copy.RoundTrip(leancopy.KindOwe, owe.Bytes()); err == nil {
				t.Error("Owe accepted a present auxiliary read with an empty head")
			}
		})
	})
	t.Run("AttestationTargets", func(t *testing.T) {
		forward := workflow.Forward{From: "before-main", To: "after-main", Carries: true}
		values := []workflow.Task{
			{ID: "t", EndedUnmerged: true, Forward: forward},
			{ID: "t", EndedUnmerged: true, AttestationTargets: []string{}, Forward: forward},
			{ID: "t", EndedUnmerged: true, AttestationTargets: []string{"b", "c"}, Forward: forward},
		}
		if err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindTask, values,
			leancopy.PutTask, leancopy.GetTask, leancopy.MarkTask); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("MergeMoved", func(t *testing.T) {
		values := []workflow.Task{
			{ID: "moved", MergeMoved: true},
			{ID: "retained", OnIssueBranch: true},
		}
		if err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindTask, values,
			leancopy.PutTask, leancopy.GetTask, leancopy.MarkTask); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("TaskMergerDebtAndReceipts", func(t *testing.T) {
		values := []workflow.State{
			{},
			{
				MergerOwed: []workflow.MergerDebt{{Task: "a", Entry: 1}, {Task: "z", Entry: 14}},
				Receipts: []workflow.MergerReceipt{
					{Claim: "merger-a", Commit: "done-a", Generation: 3, Entry: 1, Task: "a"},
					{Claim: "merger-z", Commit: "done-z", Generation: 3, Entry: 14, Task: "z"},
				},
			},
		}
		if err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindState, values,
			leancopy.PutState, leancopy.GetState, leancopy.MarkState); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("AuxiliaryHandoff", func(t *testing.T) {
		values := []workflow.Handoff{
			{Role: workflow.Tester},
			{Role: workflow.Tester, Auxiliary: &workflow.AuxiliaryHandoff{}},
			{Role: workflow.Tester, Auxiliary: &workflow.AuxiliaryHandoff{Phase: workflow.Testing, Record: "extra-report"}},
		}
		if err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindHandoff, values,
			leancopy.PutHandoff, leancopy.GetHandoff, leancopy.MarkHandoff); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("Load", func(t *testing.T) {
		t.Parallel()
		for i, s := range codecValues((*codecGen).state) {
			b := leancopy.EncodeState(s)
			h, err := leancopy.Copy.Load(b)
			if err != nil {
				t.Fatalf("state %d, %+v: %v", i, s, err)
			}
			h.Close()
			if h, err := leancopy.Copy.Load(append(b, 0)); err == nil {
				h.Close()
				t.Fatalf("the copy loaded state %d with a byte after it", i)
			}
		}
	})
}

// A Go writer and reader of State that agree with each other and swap Issue and Tree: only the
// marks tell them from the copy, and the round trip names the first value.
func TestCodecAgreesWithLean_PlantedFault(t *testing.T) {
	t.Parallel()
	requireLean(t)
	put := func(w *leancodec.Writer, s workflow.State) {
		s.Issue, s.Tree = s.Tree, s.Issue
		leancopy.PutState(w, s)
	}
	get := func(r *leancodec.Reader) workflow.State {
		s := leancopy.GetState(r)
		s.Issue, s.Tree = s.Tree, s.Issue
		return s
	}
	states := []workflow.State{{Issue: "LEG-7", Tree: "LEG-1", Generation: 2}}
	err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindState, states, put, get, leancopy.MarkState)
	if err == nil {
		t.Fatal("the round trip passed a State writer and reader that swap Issue and Tree")
	}
	if want := "value 0 of type 0"; !strings.Contains(err.Error(), want) ||
		!strings.Contains(err.Error(), "Issue:LEG-7#3") {
		t.Fatalf("the round trip failed as %q, want it to name %q and the swapped field", err, want)
	}
}

func TestAgentWaitIdentityCodecRejectsSwappedAgents(t *testing.T) {
	requireLean(t)
	put := func(w *leancodec.Writer, a workflow.AgentWaitIdentity) {
		a.Agent, a.ClaimAgent = a.ClaimAgent, a.Agent
		leancopy.PutAgentWaitIdentity(w, a)
	}
	get := func(r *leancodec.Reader) workflow.AgentWaitIdentity {
		a := leancopy.GetAgentWaitIdentity(r)
		a.Agent, a.ClaimAgent = a.ClaimAgent, a.Agent
		return a
	}
	values := []workflow.AgentWaitIdentity{{Generation: 3, Since: 200, Agent: "planned", ClaimAgent: "actual"}}
	if err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindAgentWaitIdentity, values, put, get, leancopy.MarkAgentWaitIdentity); err == nil {
		t.Fatal("the round trip accepted a writer and reader that swap agent identities")
	}
}
