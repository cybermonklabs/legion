package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/appauth"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAmbiguousAttestationFailureRecordsNothingAndCorrectedReportApplies(t *testing.T) {
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) { testAmbiguousAttestationRole(t, role) })
	}
}

func attestationHandoffFixture(t *testing.T, role claim.Role, adjust func(*Options)) (*harness, *factRecorder, liveClaim, HandoffCompleteRequest) {
	t.Helper()
	return attestationHandoffFixtureWithJoin(t, role, adjust, false)
}

func attestationHandoffFixtureWithJoin(t *testing.T, role claim.Role, adjust func(*Options), joined bool) (*harness, *factRecorder, liveClaim, HandoffCompleteRequest) {
	t.Helper()
	at, stepType, word, verdict := phase.Testing, plan.TypeTesting, "test", "fail"
	if role == claim.RoleReviewer {
		at, stepType, word, verdict = phase.Reviewing, plan.TypeReview, "review", ""
	}
	position := 1
	if joined {
		at, position = phase.Testing, 2
	}
	h, facts := newHandoffHarnessWith(t, newHandoffGitHub(t), nil, nil, adjust)
	const key = "LEGION-211"
	seedIssueAt(t, h, key, at)
	records := record.NewStore()
	ctx := context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: time.Now()}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, id := range []string{"a", "b"} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: id, PlanVersion: 1, State: record.TaskPassed, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: id, Position: 1, Role: "implementer", Type: "implementation", Agent: claim.Agent("implementer-" + id)})
		}
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, Needs: []string{"a", "b"}, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
		if joined {
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "tester", Type: plan.TypeTesting, Agent: "tester"})
		}
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: position, Role: string(role), Type: stepType, Agent: claim.Agent(role), Together: joined})
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, key, 1, key, time.Now(), true); err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			if err := records.SetPassedHead(ctx, tx, key, 1, id, "source-"+id); err != nil {
				return err
			}
		}
		if role == claim.RoleReviewer {
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, StepTask: "c", StepPlace: position,
				Decision: &record.ReviewDecision{State: "changes_requested", Head: "joined-head"}}); err != nil {
				return err
			}
		}
		return records.SetJoinedHeads(ctx, tx, key, 1, "c", "joined-head", map[string]string{"a": "source-a", "b": "source-b"})
	}); err != nil {
		t.Fatal(err)
	}
	tester := newLiveClaim(t, h, key, role)
	// The live claim must serve C's stored run, not the default run the issue seed opened.
	var run record.Run
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		task := storedTaskID(t, tx, records, key, 1, "c")
		started := time.Now()
		var err error
		run, err = records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.RunStart{
			Claim: tester.token, StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: "Attest the work of A and B."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
					Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(role),
					Agent: string(tester.token), Generation: ref.Generation(), StartedAt: &started}
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tester.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: at,
		Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: run.Ref.Task().String()})
	req := HandoffCompleteRequest{Summary: "A failed; B passed", Verdict: verdict, Commit: "joined-head", HandoffID: tester.writeHandoff(word, 1), HandoffVersion: 1}
	return h, facts, tester, req
}

func testAmbiguousAttestationRole(t *testing.T, role claim.Role) {
	const key = "LEGION-211"
	h, facts, tester, req := attestationHandoffFixture(t, role, nil)
	before := len(facts.recorded())
	for _, bad := range [][]string{nil, {"c"}, {"a", "a"}} {
		req.FailedTasks, req.GrantID = bad, tester.grant(t)
		answer := h.complete(req)
		if answer.Code != http.StatusConflict || !(strings.Contains(answer.Body.String(), "FAILED_TASKS_REQUIRED") || strings.Contains(answer.Body.String(), "FAILED_TASK_INVALID")) {
			t.Fatalf("failed inputs %v = %d %s", bad, answer.Code, answer.Body)
		}
		if len(facts.recorded()) != before || len(completionKeys(t, h, key)) != 0 {
			t.Fatal("a refused report spent a fact or completion identity")
		}
	}
	req.FailedTasks, req.GrantID = []string{"a"}, tester.grant(t)
	completion(t, h.complete(req))
	keys := completionKeys(t, h, key)
	if len(facts.recorded()) != before+1 || len(keys) != 1 || !strings.HasSuffix(keys[0], `:failedTasks:["a"]`) {
		t.Fatalf("the corrected report did not get its own completion identity: %v, %v", keys, facts.recorded())
	}
}

// A later joined member attests its own run's step, not the join's leading standing.
func TestJoinedReviewerAttestationNamesItsOwnStep(t *testing.T) {
	h, facts, reviewer, req := attestationHandoffFixtureWithJoin(t, claim.RoleReviewer, nil, true)
	req.GrantID, req.FailedTasks = reviewer.grant(t), []string{"a"}
	completion(t, h.complete(req))
	recorded := facts.recorded()
	if len(recorded) != 1 {
		t.Fatalf("recorded %d facts, want one completion", len(recorded))
	}
	fact, ok := recorded[0].(intake.HandoffComplete)
	if !ok || fact.AttestationRead == nil {
		t.Fatalf("recorded fact = %#v, want a completion with attestation evidence", recorded[0])
	}
	proof := fact.AttestationRead
	if proof.Task != "c" || proof.Position != 2 || proof.Entry != 1 || proof.Head != "joined-head" ||
		proof.Inputs["a"] != "source-a" || proof.Inputs["b"] != "source-b" {
		t.Fatalf("attestation = %+v, want task c's reviewer at step 2 with both inputs", proof)
	}
}

// The reviewer's first handoff can arrive after its rejection put the joined task into
// attestation wait. It records the rejection without asking GitHub to prove the old head again.
func TestLateJoinedReviewerAttestationHandoffDuringInputWait(t *testing.T) {
	tokens := &attestationTokenCalls{}
	h, facts, reviewer, req := attestationHandoffFixtureWithJoin(t, claim.RoleReviewer, func(o *Options) { o.Tokens = tokens }, true)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		since := time.Now()
		return record.NewStore().SetStepWait(ctx, tx, reviewer.issue, 1, "c", record.StepWaitAttestation, &since)
	}); err != nil {
		t.Fatal(err)
	}
	req.GrantID, req.FailedTasks = reviewer.grant(t), []string{"a"}
	completion(t, h.complete(req))
	recorded := facts.recorded()
	if len(recorded) != 1 {
		t.Fatalf("recorded %d facts, want one late completion", len(recorded))
	}
	fact, ok := recorded[0].(intake.HandoffComplete)
	if !ok || fact.AttestationRead != nil || len(fact.FailedTasks) != 1 || fact.FailedTasks[0] != "a" || tokens.mints.Load() != 0 {
		t.Fatalf("late completion = %#v, token mints %d; want failed input a without another ancestry read", recorded[0], tokens.mints.Load())
	}
}

type attestationTokenCalls struct {
	handoffTokens
	mints atomic.Int64
}

func (c *attestationTokenCalls) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	c.mints.Add(1)
	return c.handoffTokens.Token(ctx, role, owner)
}

func TestAttestationFormAndReplayAreDecidedBeforeGitHub(t *testing.T) {
	tokens := &attestationTokenCalls{}
	h, facts, tester, req := attestationHandoffFixture(t, claim.RoleTester, func(o *Options) { o.Tokens = tokens })
	req.Verdict, req.FailedTasks = "pass", nil
	invalid := req
	invalid.Commit, invalid.PlanRating, invalid.PlanReason, invalid.GrantID = "a-head-that-needs-compare", new(0), new("invalid"), tester.grant(t)
	refused(t, h.complete(invalid), http.StatusBadRequest, "PLAN_RATING_INPUT")
	if tokens.mints.Load() != 0 || len(facts.recorded()) != 0 {
		t.Fatal("invalid plan-rating form minted a GitHub token or recorded a fact")
	}
	req.GrantID = tester.grant(t)
	completion(t, h.complete(req))
	before := tokens.mints.Load()
	// The same recorded completion must not be rejudged against a wait or an unavailable
	// comparison. The first accepted identity, not today's input state, answers its replay.
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		since := time.Now()
		if err := record.NewStore().SetStepWait(ctx, tx, tester.issue, 1, "c", record.StepWaitAttestation, &since); err != nil {
			return err
		}
		return record.NewStore().SetJoinedHeads(ctx, tx, tester.issue, 1, "c", "another-joined-head", nil)
	}); err != nil {
		t.Fatal(err)
	}
	req.GrantID = tester.grant(t)
	refused(t, h.complete(req), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	if tokens.mints.Load() != before || len(facts.recorded()) != 1 {
		t.Fatal("a replay minted a token or reapplied the completion")
	}
}

// attestationTokenKinds is a token source that notes the caller kind of each mint's context
// (githubrate.CallerOf), which is the context the attestation's compare reads GitHub on too.
type attestationTokenKinds struct {
	handoffTokens
	mu    sync.Mutex
	kinds []string
}

func (c *attestationTokenKinds) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	c.mu.Lock()
	c.kinds = append(c.kinds, githubrate.CallerOf(ctx))
	c.mu.Unlock()
	return c.handoffTokens.Token(ctx, role, owner)
}

// An attesting completion that names a head the inputs' recorded join does not hold compares each
// input with that head on GitHub, minting the token and comparing under the attestation kind, so
// none of its calls counts under other; the handoff's own pull request read keeps its kind.
func TestAttestationReadsGitHubUnderItsOwnKind(t *testing.T) {
	tokens := &attestationTokenKinds{}
	h, _, tester, req := attestationHandoffFixture(t, claim.RoleTester, func(o *Options) { o.Tokens = tokens })
	req.Verdict, req.FailedTasks = "pass", nil
	req.Commit, req.GrantID = "a-head-that-needs-compare", tester.grant(t)
	_ = h.complete(req)
	tokens.mu.Lock()
	defer tokens.mu.Unlock()
	compared := false
	for _, kind := range tokens.kinds {
		switch kind {
		case "attestation":
			compared = true
		case handoffPullRequestCaller:
		default:
			t.Fatalf("the attesting completion minted under the caller kinds %q, want the compare's under attestation", tokens.kinds)
		}
	}
	if !compared {
		t.Fatalf("the attesting completion minted under the caller kinds %q, want one under attestation for its compare", tokens.kinds)
	}
}
