package workflow

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// sent is what a merge-forward message asks and of whom: its step, the role it is addressed to,
// the claim it reaches, and the step of the message it stands in for (record.MergeForwardMessage).
type sent struct {
	step   record.MergeForwardStep
	role   claim.Role
	claim  claim.Token
	covers record.MergeForwardStep
}

// sentOf is each message as sent, in the order written. A row names no claim where the claim is its
// role's own (record.SuperviseClaimNamed), so the claim is read as the row's reader reads it
// (claimReached): the claim it names, else the role's own token.
func sentOf(t *testing.T, messages []record.MergeForwardMessage) []sent {
	t.Helper()
	out := make([]sent, len(messages))
	for i, message := range messages {
		out[i] = sent{step: message.Step, role: message.Role, claim: claimReached(t, message.Role, message.Claim), covers: message.Covers}
	}
	return out
}

// sortedSent is sent by claim and then by step: what each claim gets, whatever order the rows of
// two claims were written in.
func sortedSent(messages []sent) []sent {
	sorted := slices.Clone(messages)
	slices.SortFunc(sorted, func(a, b sent) int {
		return cmp.Or(cmp.Compare(a.claim, b.claim), cmp.Compare(a.step, b.step))
	})
	return sorted
}

// standingSteps is the role of each step of words.
func standingSteps(words []string) []claim.Role {
	roles := make([]claim.Role, len(words))
	for i, word := range words {
		role, _, _ := strings.Cut(word, ":")
		roles[i] = claim.Role(role)
	}
	return roles
}

// agentToken is the claim token of agent on LEGION-208.
func agentToken(t *testing.T, agent claim.Agent) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", "LEGION-208", agent)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// standsWithNoAsk is LEGION-208, a tree root, standing in at at step place of the plan whose steps
// are words, each step's agent named as register_plan names it (seedNamedStepsPlan: the steps of
// one key are one agent, named for its first step's role), each step's phases row naming the claim
// agents gives its place and each step up to place run under that claim, the runs before place
// ended and the run at place open (seedRun), and its pull request #42 open at conflictHead with no
// merge forward asked: the place where path A begins at an acceptance:owner that a step follows
// (conflictsAtTheStep), and where path R begins at the step of an ordinary reviewer
// (reviewedAtTheConflict). A step a fact starts later runs on the agent the plan names it.
func standsWithNoAsk(t *testing.T, at phase.Phase, place int, words []string, agents []claim.Token) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: at, Generation: 4, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
	seedNamedStepsPlan(t, pool, "LEGION-208", 4, words...)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 4, "a"), stepPlace(place), record.TaskRunning)
	})
	standAsRows(t, pool, "LEGION-208")
	for i, role := range standingSteps(words) {
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: agents[i], StepTask: "a", StepPlace: i + 1, Entry: 1})
		if i+1 <= place {
			seedRun(t, pool, "LEGION-208", 4, "a", i+1, agents[i], i+1 == place)
		}
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: conflictHead, Failing: []string{}})
	return pool
}

// confirmedConflicting is GitHub's two reads of the head key's pull request stands at, a
// conflictConfirmWait apart, that confirm it conflicting with main, on a base that requires ci,
// which has no result on the head (workflow's mergeability). It answers the read, to read again.
func confirmedConflicting(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) intake.PullRequestMergeability {
	t.Helper()
	pr := recordedPR(t, pool, key)
	read := intake.PullRequestMergeability{Repo: pr.Repo, Number: pr.Number, Base: "main", HeadSHA: pr.HeadSHA,
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, Rules: &record.BaseRules{Required: []string{"ci"}}}
	applyRefusingNothing(t, pool, engine, read)
	read.ReadAt = engine.now().Add(conflictConfirmWait)
	applyRefusingNothing(t, pool, engine, read)
	if held := recordedPR(t, pool, key); held.ConflictingHead != pr.HeadSHA {
		t.Fatalf("the two reads left %s's pull request holding %q conflicting, want %s: this case proves nothing", key, held.ConflictingHead, pr.HeadSHA)
	}
	return read
}

// conflictsAtTheStep is path A on key: GitHub's two reads confirm the head of its pull request
// conflicting with main at a step whose conflict the base's rules decide, an acceptance that a step
// follows, and the base requires ci, which has no pass on the head, so the second read asks the
// agent of the task's implementation step to merge main forward where the issue stands
// (classify.ConflictNeedsMerge, mergeForward).
func conflictsAtTheStep(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	confirmedConflicting(t, pool, engine, key)
	if asked, open := record.OpenMergeForward(recordedPR(t, pool, key)); !open || asked.Phase != issueAt(t, pool, key) {
		t.Fatalf("the conflicting reads left %s's merge forward %+v (open %t), want an ask made where it stands: this case proves nothing", key, asked, open)
	}
}

// reviewedAtTheConflict is the first half of path R on key, standing at the step place of an
// ordinary reviewer of its task a: GitHub's two reads confirm the head of its pull request
// conflicting with main, which in the reviewer's round asks nothing (classify.ConflictDefersForRound);
// the reviewer reports at that head with no decision, a technical handoff (a handoff record and no
// verdict); and the read after it, the head's checks concluded and the base requiring ci, which has
// no result on the head, asks the agent of the task's implementation step to merge main forward in
// reviewing (classify.ReviewedConflictingHead, mergeForward). The issue stays in reviewing.
func reviewedAtTheConflict(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, place int) {
	t.Helper()
	read := confirmedConflicting(t, pool, engine, key)
	if asked := recordedPR(t, pool, key).MergeForward; asked != nil {
		t.Fatalf("the reads in the reviewer's round left %s's merge forward %+v, want nothing asked: this case proves nothing", key, asked)
	}
	run := stepRunOf(t, pool, key, place)
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: storedIssue(t, pool, key).Generation, Issue: key, Task: "a",
		Role: claim.RoleReviewer, Claim: run.Claim, Summary: "the change holds; ci has no result on the conflicting head", Commit: read.HeadSHA,
		HandoffRecord: "review-1", HandoffVersion: 1, Entry: run.Entry.Entry})
	read.HeadChecks, read.ReadAt = record.HeadChecksConcluded, engine.now().Add(2*conflictConfirmWait)
	applyRefusingNothing(t, pool, engine, read)
	if asked, open := record.OpenMergeForward(recordedPR(t, pool, key)); !open || asked.Phase != phase.Reviewing || issueAt(t, pool, key) != phase.Reviewing {
		t.Fatalf("the reviewer's report and the read after it left %s in %s with the merge forward %+v (open %t), want an ask made in reviewing: this case proves nothing",
			key, issueAt(t, pool, key), asked, open)
	}
}

// approvesTheConflictingHead is the second half of path R on key: the reviewer of the step place
// approves the conflicting head it reported at, a review of the review App whose Legion footer
// names that head and the session the reviewer's claim records (seedClaimSession). It decides the
// round, and the task moves into next with the ask made in reviewing still open and owed
// (settleReview, mergeForwardOnEntry).
func approvesTheConflictingHead(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, place int, next phase.Phase) {
	t.Helper()
	pr := recordedPR(t, pool, key)
	seedClaimSession(t, pool, stepRunOf(t, pool, key, place).Claim, "ses-reviewer")
	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: 1, State: "approved", CommitID: pr.HeadSHA,
		HeadSHA: pr.HeadSHA, Author: testReviewApp, Body: reviewBody("ship it", pr.HeadSHA), SubmittedAt: engine.now().Add(time.Minute)})
	if at := issueAt(t, pool, key); at != next {
		t.Fatalf("after the reviewer's approval %s stands in %s, want %s", key, at, next)
	}
	if asked, open := record.OpenMergeForward(recordedPR(t, pool, key)); !open || asked.Phase != phase.Reviewing ||
		!record.MergeForwardOwedAt(asked, storedIssue(t, pool, key), next) {
		t.Fatalf("after the reviewer's approval %s's merge forward is %+v (open %t), want the ask made in reviewing open and owed in %s: this case proves nothing",
			key, asked, open, next)
	}
}

// landsForward lands the merge forward of key's pull request: the synchronize that moves it from
// the head it stands at to forwardHead, pushed as the implement App.
func landsForward(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	pr := recordedPR(t, pool, key)
	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: pr.Repo, Number: pr.Number, Branch: claim.IssueBranch(key), Base: "main",
		HeadSHA: forwardHead, Before: pr.HeadSHA, Sender: "legion-implementer[bot]"})
	if landed := recordedPR(t, pool, key).MergeForward; landed == nil || landed.Landed != forwardHead {
		t.Fatalf("the synchronize left %s's merge forward %+v, want it landed at %s: this case proves nothing", key, landed, forwardHead)
	}
}

// mergeForwardDelivered deletes every merge-forward message of key the outbox holds but those of
// step kept ("" keeps none), as the runner deletes a row it delivered.
func mergeForwardDelivered(t *testing.T, pool *pgxpool.Pool, key string, kept record.MergeForwardStep) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), "delete from outbox where issue = $1 and kind = $2 and payload->>'step' <> $3",
		key, string(record.OutboxKindMergeForward), string(kept)); err != nil {
		t.Fatalf("deliver the merge-forward messages of %s: %v", key, err)
	}
}

// standsAtStep is LEGION-208, a tree root, standing in at at step place of the plan whose steps
// are words (seedStepsAt), with each step's phases row naming the claim agents gives its place
// (agents[0] for step 1, and so on), and its pull request #42 at head-42, whose merge forward was
// asked in at of pusher (record.MergeForward.Agent) and has not landed: the record of an ask the
// release before wrote, which its test reshapes as that release left it, or the values a function
// under test reads. A step's agent is the claim its run was started under, so each step up to place
// has a run under the claim agents gives it: the runs before place ended, the run at place open
// (seedRun).
func standsAtStep(t *testing.T, at phase.Phase, place int, words []string, agents []claim.Token, pusher claim.Token) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: at, Generation: 4, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
	seedStepsAt(t, pool, "LEGION-208", 4, place, nil, words...)
	steps := standingSteps(words)
	for i, role := range steps {
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: agents[i], StepTask: "a", StepPlace: i + 1, Entry: 1})
		if i+1 <= place {
			seedRun(t, pool, "LEGION-208", 4, "a", i+1, agents[i], i+1 == place)
		}
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: "head-42", Failing: []string{},
		MergeForward: &record.MergeForward{Head: "head-42", Base: "main", Phase: at, Agent: pusher, Role: steps[0], Why: record.ConflictCheckNotGreen, AskedAt: stepClock}})
	return pool
}

// assertOwnerStepsAtLanding fails unless key holds exactly one owner-step naming the landed head
// landed where told is true, and none where it is false.
func assertOwnerStepsAtLanding(t *testing.T, pool *pgxpool.Pool, key, landed string, told bool) {
	t.Helper()
	steps := ownerSteps(t, pool, key)
	switch {
	case told && (len(steps) != 1 || !strings.Contains(steps[0].Reason, landed)):
		t.Fatalf("the landing told the owner of %s the owner-steps %+v, want exactly one naming the landed head %s", key, steps, landed)
	case !told && len(steps) != 0:
		t.Fatalf("the landing told the owner of %s the owner-steps %+v, want none: the acceptance is not the owner's", key, steps)
	}
}

// The landing of a merge forward in accepting asks no review of the merge (cybermonklabs/legion#6192,
// a forward merge after the reviewer's approval needs none) and tells the worker of the step the issue
// stands at that the merge landed, in one plain landing whose Covers is empty, since only a review
// covers a landing and nothing writes a review; a worker whose claim pushed the merge is sent no
// landing (mergeForwardLanded). Apart from the merge-forward messages, the owner whose acceptance
// the issue stands at and waits when the merge lands is told that acceptance again, in exactly one
// owner-step naming the landed head, whoever pushed the merge (ownerMergeWritten); where the
// acceptance is not the owner's, nobody is. Each row walks path R: at the ordinary reviewer's step
// the reviewer reports at the conflicting head with no decision, and GitHub's read then asks the
// agent of the implementation step in reviewing (reviewedAtTheConflict); the reviewer's approval
// moves the task into its acceptance with that ask still owed, made in reviewing
// (approvesTheConflictingHead); and the merge lands there. Each row is a pair of the recipients one
// claim can hold:
//   - one keyed agent reviews and accepts, and the implementer pushed: one plain landing to the
//     agent of the acceptance, and no owner-step;
//   - the owner implements and accepts, and pushed: no merge-forward message, and one owner-step,
//     from which the owner goes on with its acceptance.
//
// The control: every recipient another agent, one plain landing to the agent of acceptance, and no
// owner-step.
func TestOneClaimGetsTheReviewOfAMergeThatLandedPastReviewAndItCoversTheLanded(t *testing.T) {
	t.Parallel()
	owner := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
	implementer := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleImplementer))
	reviewer := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleReviewer))
	acceptance := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleAcceptance))
	// keyed is the one agent of the key x, named for its first step's role (record.NameAgents).
	keyed := agentToken(t, "reviewer")
	for _, tc := range []struct {
		name      string
		words     []string
		agents    []claim.Token
		want      []sent
		ownerStep bool
		// runAt is the place of the step whose run's claim the landing goes to, read from that run
		// once the move into accepting started it; 0 where want names the claim.
		runAt int
	}{
		// The landing goes to the agent of the acceptance: the claim the acceptance step's run runs
		// on, read from that run. A key on two roles' steps runs each step on its own role's claim
		// (record.PlaceAgents, record.StepRunClaim), so that claim is the acceptance's run's, not the
		// keyed reviewer's that the phases rows name.
		{name: "one keyed agent reviews and accepts", words: []string{"implementer", "reviewer:x", "acceptance:x"},
			agents: []claim.Token{implementer, keyed, keyed}, runAt: 3,
			want: []sent{{step: record.MergeForwardLanded, role: claim.RoleAcceptance}}},
		{name: "the owner implements and accepts", words: []string{"implementer:owner", "reviewer", "acceptance:owner"},
			agents: []claim.Token{owner, reviewer, owner}, ownerStep: true, want: []sent{}},
		{name: "control: every recipient another agent", words: []string{"implementer", "reviewer", "acceptance"},
			agents: []claim.Token{implementer, reviewer, acceptance},
			want:   []sent{{step: record.MergeForwardLanded, role: claim.RoleAcceptance, claim: acceptance}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := standsWithNoAsk(t, phase.Reviewing, 2, tc.words, tc.agents)
			engine := returnEngine()
			reviewedAtTheConflict(t, pool, engine, "LEGION-208", 2)
			approvesTheConflictingHead(t, pool, engine, "LEGION-208", 2, phase.Accepting)
			before := len(mergeForwardMessages(t, pool))
			landsForward(t, pool, engine, "LEGION-208")
			want := slices.Clone(tc.want)
			if tc.runAt > 0 {
				want[0].claim = stepRunOf(t, pool, "LEGION-208", tc.runAt).Claim
			}
			if got := sentOf(t, mergeForwardMessages(t, pool)[before:]); !reflect.DeepEqual(sortedSent(got), sortedSent(want)) {
				t.Fatalf("the landing sent %+v, want %+v", got, want)
			}
			assertOwnerStepsAtLanding(t, pool, "LEGION-208", forwardHead, tc.ownerStep)
		})
	}
}

// A merge forward asked by the release before keeps no agent and no role (record.MergeForward.Agent
// and Role), and its landing still sends no landed to the agent that pushed the merge: that agent is
// the one mergeForward asks by its rule, the agent of the task's step of the type implementation
// where the ask was made (pushedMerge, implementationAgent at record.MergeForward.Phase). Each row
// stands for such a record on a plan of the shape of path R, an ordinary reviewer before the
// acceptance: the record the release before wrote, which the test leaves with no agent and no role
// (standsAtStep). On `implementer:x reviewer acceptance:x` in accepting, the keyed agent x
// implemented and accepts, and the record names no agent: the landing sends nothing, since no
// review is asked of the merge (cybermonklabs/legion#6192) and x pushed it. No acceptance is the
// owner's, so no owner-step is told.
//
// The controls: `implementer reviewer acceptance:x`, whose implementation step is a fresh
// implementer's, with the same record: the landing sends x, which did not push the merge, one plain
// landing; and `implementer:x reviewer acceptance:y`, where another keyed agent y accepts: one plain
// landing to y, which did not push it, and no owner-step.
func TestALandingOfAnAskTheReleaseBeforeRecordedSendsNoLandedToTheAgentThatPushedIt(t *testing.T) {
	t.Parallel()
	implementer := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleImplementer))
	reviewer := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleReviewer))
	// Each key's agent is named for its first step's role (record.NameAgents).
	pushedAndAccepts := agentToken(t, "implementer")
	accepts := agentToken(t, "acceptance")
	for _, tc := range []struct {
		name   string
		words  []string
		agents []claim.Token
		want   []sent
	}{
		{name: "the keyed agent implements and accepts", words: []string{"implementer:x", "reviewer", "acceptance:x"},
			agents: []claim.Token{pushedAndAccepts, reviewer, pushedAndAccepts}, want: []sent{}},
		{name: "control: a fresh implementer", words: []string{"implementer", "reviewer", "acceptance:x"},
			agents: []claim.Token{implementer, reviewer, accepts},
			want:   []sent{{step: record.MergeForwardLanded, role: claim.RoleAcceptance, claim: accepts}}},
		{name: "control: another keyed agent accepts", words: []string{"implementer:x", "reviewer", "acceptance:y"},
			agents: []claim.Token{pushedAndAccepts, reviewer, accepts},
			want:   []sent{{step: record.MergeForwardLanded, role: claim.RoleAcceptance, claim: accepts}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := standsAtStep(t, phase.Accepting, 3, tc.words, tc.agents, "")
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), "update pull_requests set merge_forward = merge_forward - 'agent' - 'role' where issue = 'LEGION-208'")
				return err
			})
			if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || asked.Agent != "" || asked.Role != "" {
				t.Fatalf("the record holds the merge forward %+v, want one with no agent and no role: this case proves nothing", asked)
			}
			applyRefusingNothing(t, pool, returnEngine(), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
				Base: "main", HeadSHA: "head-forward", Before: "head-42", Sender: "legion-implementer[bot]"})
			if got := sentOf(t, mergeForwardMessages(t, pool)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the landing sent %+v, want %+v", got, tc.want)
			}
			assertOwnerStepsAtLanding(t, pool, "LEGION-208", "head-forward", false)
		})
	}
}

// The agent asked to merge that also works the step the issue stands at gets the ask alone, which
// covers the hold: on `implementer:owner acceptance:owner tester` at the owner's acceptance,
// GitHub's read of the conflicting head asks the owner, the agent of the implementation step (path
// A, conflictsAtTheStep), and the ask carries that its step waits for the merge and goes on at the
// head the merge leaves. It is asked once: mergeForward queues the ask before it writes the record,
// and the write of the pull request asks nobody again (ownerMergeWritten acts only on an end of the
// ask). The control: on `implementer acceptance:owner tester` the fresh implementer is asked, and
// the owner held.
func TestTheAgentAskedToMergeThatWorksTheStepGetsTheAskAndItCoversTheHold(t *testing.T) {
	t.Parallel()
	owner := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
	implementer := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleImplementer))
	tester := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleTester))
	for _, tc := range []struct {
		name   string
		words  []string
		agents []claim.Token
		want   []sent
	}{
		{name: "the owner implements and accepts", words: []string{"implementer:owner", "acceptance:owner", "tester"}, agents: []claim.Token{owner, owner, tester},
			want: []sent{{step: record.MergeForwardAsk, role: claim.RoleImplementer, claim: owner, covers: record.MergeForwardHold}}},
		{name: "control: a fresh implementer", words: []string{"implementer", "acceptance:owner", "tester"}, agents: []claim.Token{implementer, owner, tester},
			want: []sent{{step: record.MergeForwardAsk, role: claim.RoleImplementer, claim: implementer},
				{step: record.MergeForwardHold, role: claim.RoleAcceptance, claim: owner}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := standsWithNoAsk(t, phase.Accepting, 2, tc.words, tc.agents)
			conflictsAtTheStep(t, pool, returnEngine(), "LEGION-208")
			if got := sentOf(t, mergeForwardMessages(t, pool)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the merge forward sent %+v, want %+v", got, tc.want)
			}
		})
	}
}

// An ask stands in for the hold it covers whichever message is addressed first
// (addressMergeForward): a later ask replaces the hold in place, while an earlier ask
// suppresses it. askAgain sends this cover where one agent also works the held step.
// Each message keeps the event's template, including its checks. A hold to another claim
// is sent whole beside the ask.
func TestACoveringMessageStandsInForTheOneItCoversInEitherOrder(t *testing.T) {
	t.Parallel()
	owner := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
	tester := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleTester))
	hold := func(to claim.Token) mergeForwardSend {
		return mergeForwardSend{step: record.MergeForwardHold, to: roleRecipient{issue: "LEGION-208", role: claim.RoleTester, row: "LEGION-208", worker: to}}
	}
	ask := mergeForwardSend{step: record.MergeForwardAsk, to: roleRecipient{issue: "LEGION-208", role: claim.RoleImplementer, row: "LEGION-208", worker: owner}}
	covering := []sent{{step: record.MergeForwardAsk, role: claim.RoleImplementer, claim: owner, covers: record.MergeForwardHold}}
	for _, tc := range []struct {
		name  string
		sends []mergeForwardSend
		want  []sent
	}{
		{name: "the ask first", sends: []mergeForwardSend{ask, hold(owner)}, want: covering},
		{name: "the hold first", sends: []mergeForwardSend{hold(owner), ask}, want: covering},
		{name: "control: the hold to another claim", sends: []mergeForwardSend{hold(tester), ask},
			want: []sent{{step: record.MergeForwardHold, role: claim.RoleTester, claim: tester},
				{step: record.MergeForwardAsk, role: claim.RoleImplementer, claim: owner}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			template := record.MergeForwardMessage{Head: "head-42", Base: "main", Phase: phase.Testing, PullRequest: 42, Why: record.ConflictCheckNotGreen, Checks: []string{"ci"}}
			var got []record.MergeForwardMessage
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				got, err = engine.addressMergeForward(ctx, tx, "LEGION", template, tc.sends, nil, nil)
				return err
			})
			if !reflect.DeepEqual(sentOf(t, got), tc.want) {
				t.Fatalf("the event sent %+v, want %+v", sentOf(t, got), tc.want)
			}
			for _, message := range got {
				completed := template
				completed.Role, completed.Claim, completed.Step, completed.Covers = message.Role, message.Claim, message.Step, message.Covers
				if !reflect.DeepEqual(message, completed) {
					t.Fatalf("the event sent %+v, want the template %+v completed with its recipient and step", message, template)
				}
			}
		})
	}
}

// The ask again of the owner (askOwnerAgain) is the record's ask alone, and it covers the hold as
// the first ask did where the owner is the worker of the step the task stands at (askAgainCover): on
// `implementer:owner acceptance:owner tester` at the owner's acceptance, the merge forward asked of
// the owner there (path A, conflictsAtTheStep), once its first ask and the messages beside it were
// delivered, is asked again of the owner with the cover of the hold, which no hold message stands
// beside. It addresses no hold to find that out. The control: on `implementer:owner reviewer`, the
// merge forward asked of the owner in reviewing (path R, reviewedAtTheConflict), whose fresh
// reviewer is the worker of the step, is asked again of the owner with no cover, and no hold is
// sent again either.
func TestTheAskAgainOfTheOwnerCoversTheHoldWhereTheOwnerWorksTheStep(t *testing.T) {
	t.Parallel()
	owner := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
	reviewer := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleReviewer))
	tester := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleTester))
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		words  []string
		agents []claim.Token
		asked  func(t *testing.T, pool *pgxpool.Pool, engine *Engine)
		want   []sent
	}{
		{name: "the owner implements and accepts", at: phase.Accepting, words: []string{"implementer:owner", "acceptance:owner", "tester"},
			agents: []claim.Token{owner, owner, tester},
			asked: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
				conflictsAtTheStep(t, pool, engine, "LEGION-208")
			},
			want: []sent{{step: record.MergeForwardAsk, role: claim.RoleImplementer, claim: owner, covers: record.MergeForwardHold}}},
		{name: "control: a fresh reviewer", at: phase.Reviewing, words: []string{"implementer:owner", "reviewer"}, agents: []claim.Token{owner, reviewer},
			asked: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
				reviewedAtTheConflict(t, pool, engine, "LEGION-208", 2)
			},
			want: []sent{{step: record.MergeForwardAsk, role: claim.RoleImplementer, claim: owner}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := standsWithNoAsk(t, tc.at, 2, tc.words, tc.agents)
			engine := returnEngine()
			tc.asked(t, pool, engine)
			mergeForwardDelivered(t, pool, "LEGION-208", "")
			onStored(t, pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				stored, err := engine.store.PullRequestOnBranch(ctx, tx, issue.Key, claim.IssueBranch(issue.Key))
				if err != nil || stored == nil {
					return err
				}
				return engine.askOwnerAgain(ctx, tx, issue, *stored)
			})
			if got := sentOf(t, mergeForwardMessages(t, pool)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the ask again sent %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A completion at the head a merge forward replaced, while the merge forward of the head that merge
// left is asked and has not landed, is told to wait for the landing only where its claim was sent
// the ask's hold as a message of its own (mergedForwardRefusalOf): the worker of the step the task
// stands at, whose hold the ask did not cover. Where the claim the ask reached works that step
// (askedClaimWorks), the merge is its own to make. Each row hands mergedForwardRefusalOf the pull
// request it reads, LEGION-208 in reviewing at step 2, its pull request at h2, the merge of h1
// forward landed at h2 and the merge of h2 asked, and the reviewer's completion at h1:
//   - the owner at its own reviewer step, held by the ask of a fresh implementer: it waits;
//   - a fresh reviewer, held the same way: it waits;
//   - the owner that was asked the merge itself, whose ask covered its hold: it does not wait, since
//     it pushes the merge and is sent no landed;
//   - one keyed agent asked the merge and at the reviewer's step, whose ask covered its hold: the
//     same.
//
// The first two are the controls of the last two: the same completion where the hold went as a
// message of its own is told to wait. The reviewer's step runs under the claim each row gives it
// (standsAtStep), which the fence reads from the issue's open runs.
func TestARefusedCompletionWaitsForTheLandingOnlyWhereItsClaimWasSentTheHold(t *testing.T) {
	t.Parallel()
	owner := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
	implementer := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleImplementer))
	reviewer := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleReviewer))
	keyed := agentToken(t, "implementer")
	for _, tc := range []struct {
		name   string
		words  []string
		agents []claim.Token
		asked  claim.Token
		wait   bool
	}{
		{name: "the owner at its step, held by the ask of a fresh implementer", words: []string{"implementer", "reviewer:owner"},
			agents: []claim.Token{implementer, owner}, asked: implementer, wait: true},
		{name: "a fresh reviewer, held by the ask of a fresh implementer", words: []string{"implementer", "reviewer"},
			agents: []claim.Token{implementer, reviewer}, asked: implementer, wait: true},
		{name: "the owner at its step, asked the merge itself", words: []string{"implementer:owner", "reviewer:owner"},
			agents: []claim.Token{owner, owner}, asked: owner},
		{name: "one keyed agent asked the merge and at the reviewer's step", words: []string{"implementer:x", "reviewer:x"},
			agents: []claim.Token{keyed, keyed}, asked: keyed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := standsAtStep(t, phase.Reviewing, 2, tc.words, tc.agents, tc.asked)
			pr := &record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
				Base: "main", HeadSHA: "h2", Failing: []string{},
				MergeForward: &record.MergeForward{Head: "h2", Base: "main", Phase: phase.Reviewing, Agent: tc.asked, Why: record.ConflictCheckNotGreen,
					Earlier: []record.LandedMergeForward{{Head: "h1", Landed: "h2"}}}}
			seedPR(t, pool, *pr)
			engine := returnEngine()
			var fence mergedForwardFence
			var fenced bool
			onStored(t, pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) (err error) {
				fence, fenced, err = engine.mergedForwardRefusalOf(ctx, tx, issue, claim.RoleReviewer, phase.Reviewing, "h1", pr)
				return err
			})
			result := fence.Result()
			if !fenced || result.Refusal == nil {
				t.Fatalf("the completion at h1 was taken (%+v), want it refused: this case proves nothing", result)
			}
			awaits := "the merge of main forward onto head h2 is asked and has not landed"
			if got := strings.Contains(result.Refusal.Message, awaits); got != tc.wait {
				t.Fatalf("the refusal reads %q; want it to tell the role to wait for the landing: %t", result.Refusal.Message, tc.wait)
			}
		})
	}
}
