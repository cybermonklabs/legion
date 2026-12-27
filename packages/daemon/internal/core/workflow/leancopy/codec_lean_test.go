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

// codecList draws nil first and an empty list second: the two encode the same.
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
		MergerOwed: g.flag(), Receipts: codecList(g, (*codecGen).mergerReceipt), Attests: g.flag(),
		Evidence: codecList(g, (*codecGen).attestation), Told: codecList(g, (*codecGen).told),
		PullRequest: g.pullRequest(), Implementer: g.text(), MovedAt: core.Time(g.num()),
		Tasks: codecList(g, (*codecGen).task), Runs: codecList(g, (*codecGen).run),
		Rows: codecList(g, (*codecGen).row), Applied: codecList(g, (*codecGen).applied),
		Owed: codecList(g, (*codecGen).owed), LastEffect: core.EffectID(g.num()),
		OutOfWorkflow: g.flag(), OwnArchitect: g.text(),
		ChildrenWait: g.childrenWait(), ChildrenWaitedAt: core.Time(g.num()),
		OpenChildren: codecList(g, (*codecGen).openChild), Beneath: codecList(g, (*codecGen).text),
		Resting: codecList(g, (*codecGen).restingRoot),
		Linked:  codecList(g, (*codecGen).pullRequest), CloseHeld: g.flag(),
		Entries: codecList(g, func(g *codecGen) workflow.RoleEntry {
			return workflow.RoleEntry{Role: g.text(), Entry: g.num()}
		}), AgentWaiters: codecList(g, (*codecGen).agentWaiter), RunningAgentsKnown: g.flag(),
		RunningAgents: codecList(g, (*codecGen).agentOccupant), AwaitingPerson: g.flag(), OwnState: g.text(),
		OpenStep: g.stepEntry(), LostWorkers: codecList(g, (*codecGen).lostWorker), AttestationRun: g.run()}
}

func (g *codecGen) stepEntry() workflow.StepEntry {
	return workflow.StepEntry{Task: g.text(), Kind: g.text(), Place: g.num(), Starts: g.num()}
}

func (g *codecGen) lostWorker() workflow.LostWorker {
	return workflow.LostWorker{Claim: g.text(), Task: g.text(), Place: g.num(), Entry: g.num(),
		At: core.Time(g.num()), N: g.num()}
}

func (g *codecGen) mergerReceipt() workflow.MergerReceipt {
	return workflow.MergerReceipt{Claim: g.text(), Commit: g.text(), Generation: g.num(), Entry: g.num()}
}

func (g *codecGen) attestation() workflow.Attestation {
	return workflow.Attestation{Task: g.text(), Attester: g.text(), Position: g.num(), Entry: g.num(),
		StepID: g.text(), Attempt: g.num(), SourceHead: g.text(), ReadHead: g.text(), Verdict: g.text(), Report: g.text()}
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
		Decision: g.reviewDecision(), Base: g.text(), SeenAt: core.Time(g.num()), SeenID: g.num(), Approval: g.approval(),
		ResetWhy: g.text(), MergerTold: g.text(), CommentReviews: g.flag()}
}

func (g *codecGen) approval() workflow.Approval {
	return workflow.Approval{Yes: g.flag(), Head: g.text()}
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
		Told: codecList(g, (*codecGen).stuckTold), Review: g.num(), Entry: g.num(), Base: g.text(),
		Stuck: codecList(g, (*codecGen).text)}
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
		PullMergeForward: g.mergeForward(), PullMergedIntoIssueBase: g.flag(), AgentHeldByChildren: g.flag(),
<<<<<<< HEAD
		RetroHeldMovedBack: g.flag(), PassedHeadOnMain: g.flag(), Reruns: codecList(g, (*codecGen).num),
		RerunWhy: g.text(), MergePull: g.num(), MergePullHead: g.text(), Round: g.num(),
		ReadCompared: codecList(g, (*codecGen).input), ReadComparedKnown: g.flag(), PullRepo: g.text(), PullNumber: g.num(),
		Forward: g.forward()}
||||||| merged common ancestors
<<<<<<<<< Temporary merge branch 1
		RetroHeldMovedBack: g.flag(), PassedHeadOnMain: g.flag(), ReadCompared: codecList(g, (*codecGen).input),
		ReadComparedKnown: g.flag()}
||||||||| a159b46f0b1d2
		PassedHeadOnMain: g.flag(), ReadCompared: codecList(g, (*codecGen).input), ReadComparedKnown: g.flag()}
=========
		PassedHeadOnMain: g.flag(), ReadCompared: codecList(g, (*codecGen).input), ReadComparedKnown: g.flag(),
		Forward: g.forward()}
=======
		RetroHeldMovedBack: g.flag(), PassedHeadOnMain: g.flag(), ReadCompared: codecList(g, (*codecGen).input),
		ReadComparedKnown: g.flag(), Forward: g.forward(), PullRequestWork: g.flag(),
		ForwardHistory: codecList(g, (*codecGen).forward)}
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
		StepID: g.text(), MovedBack: g.flag(), Given: g.flag(), Reviewed: g.text(), Phase: workflow.Phase(g.text()),
		ReviewType: g.flag(), BeforeWait: g.flag(), RaisedAt: core.Time(g.num()), PullRequest: g.num(),
		LinkedPulls: codecList(g, func(g *codecGen) workflow.PullRead {
			return workflow.PullRead{Repo: g.text(), Number: g.num(), Head: g.text()}
		})}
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
		Role: g.text(), Entry: g.num()}
}

func (g *codecGen) agentOccupant() workflow.AgentOccupant {
	return workflow.AgentOccupant{Task: g.text(), Agent: g.text(), ClaimAgent: g.text(), ChildrenHeld: g.flag()}
}

func (g *codecGen) agentWaiter() workflow.AgentWaiter {
	return workflow.AgentWaiter{Generation: g.num(), Task: g.text(), Place: g.num(), Role: g.text(),
		Claim: g.text(), Agent: g.text(), ClaimAgent: g.text(), Since: core.Time(g.num()),
		Episode: core.EffectID(g.num()), ChildrenHeld: g.flag(), Start: g.owe()}
}

func (g *codecGen) agentWaitIdentity() workflow.AgentWaitIdentity {
	return workflow.AgentWaitIdentity{Generation: g.num(), Since: core.Time(g.num()),
		Agent: g.text(), ClaimAgent: g.text()}
}

func (g *codecGen) event() workflow.Event {
	return workflow.Event{Kind: workflow.EventKind(g.text()), At: core.Time(g.num()), Report: g.report(),
		Effect: core.EffectID(g.num()), Point: g.workPoint(), PullRequest: g.pullRequestEvent(),
		AgentGeneration: g.num(), SignOffTask: g.text(), Backward: g.backward(), Retry: g.retry(),
		WorkerLost: g.workerLost()}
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

// pullRequestEvent draws the fields the copy's wire carries: Task, PullRequest, Tells, Cause, Review and NewWork.
func (g *codecGen) pullRequestEvent() workflow.PullRequestEvent {
	return workflow.PullRequestEvent{Task: g.text(), PullRequest: g.pullRequest(), Tells: g.flag(), Cause: g.text(),
		Review: g.review(), NewWork: g.flag()}
}

func (g *codecGen) review() workflow.Review {
	return workflow.Review{Repo: g.text(), Number: g.num(), ID: g.num(), State: g.text(), Head: g.text(), Base: g.text(),
		Author: g.text(), CanWrite: g.flag(), ByApp: g.flag(), Claim: g.text(), Entry: g.num(),
		Submitted: core.Time(g.num()), Body: g.text()}
}

func (g *codecGen) report() workflow.Report {
	return workflow.Report{Key: g.text(), Claim: g.text(), Role: g.text(), Task: g.text(), Generation: g.num(),
		Serving: g.num(), ClaimHolds: g.text(), Entry: g.num(), Commit: g.text(), Verdict: g.text(),
		Summary: g.text(), ReturnTo: g.num(), FailedTasks: codecList(g, (*codecGen).text), Body: g.text(),
		Record: g.text(), Version: g.num(), Session: g.text(),
		GitHubUnread: g.flag(), Rating: g.num(), Reason: g.text(), MustRate: g.flag(), OwnClaim: g.flag(),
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
		Bind: workflow.ApprovalBinding{Task: g.text(), Head: g.text(), Entry: g.num(), PullRequest: g.num()},
		Forward: g.readForward()}
}

func (g *codecGen) stepRecord() workflow.StepRecord {
	return workflow.StepRecord{Task: g.text(), Place: g.num(), Role: g.text(), Claim: g.text(), Entry: g.num(),
		Result: g.text(), ReturnedTo: g.num(), Record: g.text(), Commit: g.text(), Rating: g.num(),
		Reason: g.text()}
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
		Fresh: g.flag()}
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
		{"Approval", codecRoundTrip(leancopy.KindApproval, (*codecGen).approval, leancopy.PutApproval,
			leancopy.GetApproval, leancopy.MarkApproval)},
		{"Review", codecRoundTrip(leancopy.KindReview, (*codecGen).review, leancopy.PutReview,
			leancopy.GetReview, leancopy.MarkReview)},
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

func TestCodecKeepsRerunAndReviewBasis(t *testing.T) {
	t.Parallel()
	t.Run("Task", func(t *testing.T) {
		want := workflow.Task{Reruns: []int64{2}, RerunWhy: "replacement", MergePull: 31, MergePullHead: "tested", Round: 4}
		var w leancodec.Writer
		leancopy.PutTask(&w, want)
		got, err := leancopy.DecodeTask(w.Bytes())
		if err != nil || got.RerunWhy != want.RerunWhy || got.MergePull != want.MergePull ||
			got.MergePullHead != want.MergePullHead || got.Round != want.Round {
			t.Fatalf("decoded task: %+v, %v; want rerun reason %q, pull %d at %q, round %d",
				got, err, want.RerunWhy, want.MergePull, want.MergePullHead, want.Round)
		}
		b := w.Bytes()
		if _, err := leancopy.DecodeTask(b[:len(b)-1]); err == nil {
			t.Fatal("decoded a truncated task")
		}
	})
	t.Run("Run", func(t *testing.T) {
		want := workflow.Run{StepID: "step-id", PullRequest: 31, LinkedPulls: []workflow.PullRead{
			{Repo: "o/linked", Number: 42, Head: "reviewed"},
		}}
		var w leancodec.Writer
		leancopy.PutRun(&w, want)
		r := leancodec.NewReader(w.Bytes())
		got := leancopy.GetRun(r)
		if err := r.Done(); err != nil || got.StepID != want.StepID || got.PullRequest != want.PullRequest ||
			len(got.LinkedPulls) != 1 || got.LinkedPulls[0] != want.LinkedPulls[0] {
			t.Fatalf("decoded run: %+v, %v; want step ID %q, pull %d, and linked pulls %+v",
				got, err, want.StepID, want.PullRequest, want.LinkedPulls)
		}
	})
}

func TestCodecRejectsDroppedStepID(t *testing.T) {
	t.Parallel()
	requireLean(t)

	t.Run("Run", func(t *testing.T) {
		put := func(w *leancodec.Writer, run workflow.Run) {
			run.StepID = ""
			leancopy.PutRun(w, run)
		}
		runs := []workflow.Run{{Task: "c", Entry: 1, StepID: "run-c"}}
		err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindRun, runs, put, leancopy.GetRun, leancopy.MarkRun)
		if err == nil || !strings.Contains(err.Error(), "StepID:#7") || !strings.Contains(err.Error(), "StepID:run-c#7") {
			t.Fatalf("dropped Run.StepID: want a decoded empty ID instead of run-c, got %v", err)
		}
	})
	t.Run("Attestation", func(t *testing.T) {
		put := func(w *leancodec.Writer, a workflow.Attestation) {
			a.StepID = ""
			leancopy.PutAttestation(w, a)
		}
		evidence := []workflow.Attestation{{Task: "a", Attester: "c", Entry: 1, StepID: "run-c", Attempt: 1}}
		err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindAttestation, evidence, put,
			leancopy.GetAttestation, leancopy.MarkAttestation)
		if err == nil || !strings.Contains(err.Error(), "StepID:#6") || !strings.Contains(err.Error(), "StepID:run-c#6") {
			t.Fatalf("dropped Attestation.StepID: want a decoded empty ID instead of run-c, got %v", err)
		}
	})
}

func TestCodecRejectsDroppedAttestationRun(t *testing.T) {
	t.Parallel()
	requireLean(t)

	states := []workflow.State{{AttestationRun: workflow.Run{
		Task: "c", Place: 1, Role: workflow.Tester, Claim: "LEG-7/tester", Entry: 1, StepID: "reporting-run",
	}}}
	if err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindState, states,
		leancopy.PutState, leancopy.GetState, leancopy.MarkState); err != nil {
		t.Fatal(err)
	}
	putWithoutRun := func(w *leancodec.Writer, s workflow.State) {
		s.AttestationRun = workflow.Run{}
		leancopy.PutState(w, s)
	}
	err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindState, states,
		putWithoutRun, leancopy.GetState, leancopy.MarkState)
	if err == nil || !strings.Contains(err.Error(), "StepID:#48") || !strings.Contains(err.Error(), "StepID:reporting-run#48") {
		t.Fatalf("dropped State.AttestationRun: want a decoded empty step ID at 1+41+6 instead of reporting-run, got %v", err)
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
