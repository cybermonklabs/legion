package workflow

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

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

// standsAtStep is LEGION-208, a tree root, standing in at at step place of the plan whose steps
// are words (seedStepsAt), with each step's phases row naming the claim agents gives its place
// (agents[0] for step 1, and so on), and its pull request #42 at head-42, whose merge forward was
// asked in at of pusher (record.MergeForward.Agent) and has not landed. A step's agent is the claim
// its run was started under, so each step up to place has a run under the claim agents gives it:
// the runs before place ended, the run at place open (seedRun).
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
// head-forward where told is true, and none where it is false.
func assertOwnerStepsAtLanding(t *testing.T, pool *pgxpool.Pool, key string, told bool) {
	t.Helper()
	steps := ownerSteps(t, pool, key)
	switch {
	case told && (len(steps) != 1 || !strings.Contains(steps[0].Reason, "head-forward")):
		t.Fatalf("the landing told the owner of %s the owner-steps %+v, want exactly one naming the landed head head-forward", key, steps)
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
// acceptance is not the owner's, nobody is. Each row is a pair of the recipients one claim can hold:
//   - the owner reviews and accepts, and the implementer pushed: one plain landing to the owner and
//     one owner-step;
//   - one keyed agent reviews and accepts: one plain landing to it, and no owner-step;
//   - the owner implements, reviews and accepts, or implements and accepts, and pushed: no
//     merge-forward message, and one owner-step, from which the owner goes on with its acceptance;
//   - the owner implements and reviews, and pushed: one plain landing to the fresh agent of
//     acceptance, and no owner-step.
//
// The controls: every recipient another agent, one
// plain landing to the agent of acceptance; and a task with no reviewer step, one plain landing to
// the owner and one owner-step.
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
		pusher    claim.Token
		want      []sent
		ownerStep bool
	}{
		{name: "the owner reviews and accepts", words: []string{"implementer", "reviewer:owner", "acceptance:owner"},
			agents: []claim.Token{implementer, owner, owner}, pusher: implementer, ownerStep: true,
			want: []sent{{step: record.MergeForwardLanded, role: claim.RoleAcceptance, claim: owner}}},
		{name: "one keyed agent reviews and accepts", words: []string{"implementer", "reviewer:x", "acceptance:x"},
			agents: []claim.Token{implementer, keyed, keyed}, pusher: implementer,
			want: []sent{{step: record.MergeForwardLanded, role: claim.RoleAcceptance, claim: keyed}}},
		{name: "the owner implements, reviews and accepts", words: []string{"implementer:owner", "reviewer:owner", "acceptance:owner"},
			agents: []claim.Token{owner, owner, owner}, pusher: owner, ownerStep: true, want: []sent{}},
		{name: "the owner implements and accepts", words: []string{"implementer:owner", "reviewer", "acceptance:owner"},
			agents: []claim.Token{owner, reviewer, owner}, pusher: owner, ownerStep: true, want: []sent{}},
		{name: "the owner implements and reviews", words: []string{"implementer:owner", "reviewer:owner", "acceptance"},
			agents: []claim.Token{owner, owner, acceptance}, pusher: owner,
			want: []sent{{step: record.MergeForwardLanded, role: claim.RoleAcceptance, claim: acceptance}}},
		{name: "control: every recipient another agent", words: []string{"implementer", "reviewer", "acceptance"},
			agents: []claim.Token{implementer, reviewer, acceptance}, pusher: implementer,
			want: []sent{{step: record.MergeForwardLanded, role: claim.RoleAcceptance, claim: acceptance}}},
		{name: "control: no reviewer step", words: []string{"implementer", "acceptance:owner"},
			agents: []claim.Token{implementer, owner}, pusher: implementer, ownerStep: true,
			want: []sent{{step: record.MergeForwardLanded, role: claim.RoleAcceptance, claim: owner}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := standsAtStep(t, phase.Accepting, len(tc.words), tc.words, tc.agents, tc.pusher)
			engine := returnEngine()
			applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
				Base: "main", HeadSHA: "head-forward", Before: "head-42", Sender: "legion-implementer[bot]"})
			if got := sentOf(t, mergeForwardMessages(t, pool)); !reflect.DeepEqual(sortedSent(got), sortedSent(tc.want)) {
				t.Fatalf("the landing sent %+v, want %+v", got, tc.want)
			}
			landed := recordedPR(t, pool, "LEGION-208").MergeForward
			if landed == nil || landed.Landed != "head-forward" {
				t.Fatalf("the record holds the merge forward %+v, want it landed at head-forward", landed)
			}
			assertOwnerStepsAtLanding(t, pool, "LEGION-208", tc.ownerStep)
		})
	}
}

// A merge forward asked by the release before keeps no agent and no role (record.MergeForward.Agent
// and Role), and its landing still sends no landed to the agent that pushed the merge: that agent is
// the one mergeForward asks by its rule, the agent of the task's step of the type implementation
// where the ask was made (pushedMerge, implementationAgent at record.MergeForward.Phase). On
// `implementer:x reviewer acceptance:x` in accepting, the keyed agent x implemented and accepts,
// and the record names no agent: the landing sends nothing, since no review is asked of the merge
// (cybermonklabs/legion#6192) and x pushed it. No acceptance is the owner's, so no owner-step is told.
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
			assertOwnerStepsAtLanding(t, pool, "LEGION-208", false)
		})
	}
}

// The agent asked to merge that also works the step the issue stands at gets the ask alone, which
// covers the hold: on `implementer:owner reviewer:owner` in reviewing, the owner is asked, and the
// ask carries that its step waits for the merge and goes on at the head the merge leaves. It is
// asked once: mergeForward queues the ask before it writes the record, and the write of the pull
// request asks nobody again (ownerMergeWritten acts only on an end of the ask). The control: on
// `implementer reviewer:owner` the fresh implementer is asked, and the owner held.
func TestTheAgentAskedToMergeThatWorksTheStepGetsTheAskAndItCoversTheHold(t *testing.T) {
	t.Parallel()
	owner := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
	implementer := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleImplementer))
	for _, tc := range []struct {
		name   string
		words  []string
		agents []claim.Token
		want   []sent
	}{
		{name: "the owner implements and reviews", words: []string{"implementer:owner", "reviewer:owner"}, agents: []claim.Token{owner, owner},
			want: []sent{{step: record.MergeForwardAsk, role: claim.RoleImplementer, claim: owner, covers: record.MergeForwardHold}}},
		{name: "control: a fresh implementer", words: []string{"implementer", "reviewer:owner"}, agents: []claim.Token{implementer, owner},
			want: []sent{{step: record.MergeForwardAsk, role: claim.RoleImplementer, claim: implementer},
				{step: record.MergeForwardHold, role: claim.RoleReviewer, claim: owner}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := standsAtStep(t, phase.Reviewing, 2, tc.words, tc.agents, "")
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), "update pull_requests set merge_forward = null where issue = 'LEGION-208'")
				return err
			})
			engine := returnEngine()
			onStored(t, pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				pr, err := engine.store.PullRequestOnBranch(ctx, tx, issue.Key, claim.IssueBranch(issue.Key))
				if err != nil || pr == nil {
					return err
				}
				s, err := engine.standingScope(ctx, tx, issue)
				if err != nil {
					return err
				}
				return engine.mergeForward(ctx, tx, s, pr, record.ConflictCheckNotGreen, nil)
			})
			if got := sentOf(t, mergeForwardMessages(t, pool)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the merge forward sent %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A covering message stands in for the one it covers whichever of the two its sender addresses
// first (addressMergeForward): a review addressed after a landed to the same claim replaces that
// landed, in its place, and carries it in Covers, as a review addressed before the landed does. The
// workflow's senders address the covering message first, so only this test drives the other order.
// Each message is the event's template completed with its recipient and step; the message holds a
// list of checks, so it is compared whole by reflect.DeepEqual. The landed is addressed as the
// merger, since the role of the landed is not what this test tests, and each recipient names its
// claim (roleRecipient.worker), so nothing reads a run. The control is a landed to another claim,
// which is sent whole, in the order given, beside the review.
func TestACoveringMessageStandsInForTheOneItCoversInEitherOrder(t *testing.T) {
	t.Parallel()
	owner := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
	reviewer := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleReviewer))
	landed := func(to claim.Token) mergeForwardSend {
		return mergeForwardSend{step: record.MergeForwardLanded, to: roleRecipient{issue: "LEGION-208", role: claim.RoleMerger, row: "LEGION-208", worker: to}}
	}
	review := mergeForwardSend{step: record.MergeForwardReview, to: roleRecipient{issue: "LEGION-208", role: claim.RoleReviewer, row: "LEGION-208", worker: owner}}
	covering := []sent{{step: record.MergeForwardReview, role: claim.RoleReviewer, claim: owner, covers: record.MergeForwardLanded}}
	for _, tc := range []struct {
		name  string
		sends []mergeForwardSend
		want  []sent
	}{
		{name: "the review first", sends: []mergeForwardSend{review, landed(owner)}, want: covering},
		{name: "the landed first", sends: []mergeForwardSend{landed(owner), review}, want: covering},
		{name: "control: the landed to another claim", sends: []mergeForwardSend{landed(reviewer), review},
			want: []sent{{step: record.MergeForwardLanded, role: claim.RoleMerger, claim: reviewer},
				{step: record.MergeForwardReview, role: claim.RoleReviewer, claim: owner}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			template := record.MergeForwardMessage{Head: "head-42", Landed: "head-forward", Base: "main", Phase: phase.Accepting, PullRequest: 42}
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
// `implementer:owner reviewer:owner` in reviewing, the owner asked is asked again with the cover of
// the hold, which no hold message stands beside. It addresses no hold to find that out. The control:
// on `implementer:owner reviewer`, whose fresh reviewer is that worker, the owner is asked again
// with no cover, and no hold is sent again either.
func TestTheAskAgainOfTheOwnerCoversTheHoldWhereTheOwnerWorksTheStep(t *testing.T) {
	t.Parallel()
	owner := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
	reviewer := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleReviewer))
	for _, tc := range []struct {
		name   string
		words  []string
		agents []claim.Token
		want   []sent
	}{
		{name: "the owner implements and reviews", words: []string{"implementer:owner", "reviewer:owner"}, agents: []claim.Token{owner, owner},
			want: []sent{{step: record.MergeForwardAsk, role: claim.RoleImplementer, claim: owner, covers: record.MergeForwardHold}}},
		{name: "control: a fresh reviewer", words: []string{"implementer:owner", "reviewer"}, agents: []claim.Token{owner, reviewer},
			want: []sent{{step: record.MergeForwardAsk, role: claim.RoleImplementer, claim: owner}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := standsAtStep(t, phase.Reviewing, 2, tc.words, tc.agents, owner)
			engine := returnEngine()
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
// (askedClaimWorks), the merge is its own to make. LEGION-208 in reviewing at step 2, its pull
// request at h2, the merge of h1 forward landed at h2 and the merge of h2 asked, and the reviewer's
// completion at h1:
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
