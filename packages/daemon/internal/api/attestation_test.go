package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/appauth"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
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
	at, stepType, word, verdict := phase.Testing, plan.TypeTesting, "test", "fail"
	if role == claim.RoleReviewer {
		at, stepType, word, verdict = phase.Reviewing, plan.TypeReview, "review", ""
	}
	// The workflow core decides the completion (Options.Completions), its failed inputs among it;
	// facts records every fact the route applies.
	h, facts := newHandoffHarnessWith(t, newHandoffGitHub(t), nil, nil, func(o *Options) {
		o.Completions = coreRunner(o.Pool, o.Record, handoffEngine())
		if adjust != nil {
			adjust(o)
		}
	})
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
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: string(role), Type: stepType, Agent: claim.Agent(role)})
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
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, StepTask: "c", StepPlace: 1,
				Decision: &record.ReviewDecision{State: "changes_requested", Head: "joined-head"}}); err != nil {
				return err
			}
		}
		return records.SetJoinedHeads(ctx, tx, key, 1, "c", "joined-head", map[string]string{"a": "source-a", "b": "source-b"})
	}); err != nil {
		t.Fatal(err)
	}
	tester := newLiveClaim(t, h, key, role)
	// The live claim must serve C's stored run, not the default run the issue seed opened, which
	// ends first: the issue's work is its plan's. A and B passed in runs of their own implementers,
	// as every passed task did, which the workflow reads for the attestation of each.
	var run record.Run
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		seeded, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, open := range seeded {
			if _, _, err := records.EndRun(ctx, tx, open.Ref, ""); err != nil {
				return err
			}
		}
		started := time.Now()
		start := func(id string, role claim.Role, token claim.Token, position int, entry string) (record.Run, error) {
			return records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, id), record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.RunStart{
				Claim: token, StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: entry},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
						Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(role),
						Agent: string(token), Generation: ref.Generation(), StartedAt: &started}
				},
			})
		}
		for _, id := range []string{"a", "b"} {
			if _, err := start(id, claim.RoleImplementer, claim.Token("legion-legion-legion-211-implementer-"+id), 1, "Implement "+id+"."); err != nil {
				return err
			}
		}
		run, err = start("c", role, tester.token, 1, "Attest the work of A and B.")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tester.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: at,
		Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: run.Ref.Task().String()})
	req := HandoffCompleteRequest{Summary: "A failed; B passed", Verdict: verdict, Commit: "joined-head", Report: tester.report(word, 1)}
	return h, facts, tester, req
}

// An attester's failure naming its failed inputs wrongly is the workflow core's to refuse,
// FAILED_TASKS_REQUIRED or FAILED_TASK_INVALID, with its key unspent; the corrected report takes
// its own key and applies.
func testAmbiguousAttestationRole(t *testing.T, role claim.Role) {
	const key = "LEGION-211"
	h, facts, tester, req := attestationHandoffFixture(t, role, nil)
	for _, bad := range [][]string{nil, {"c"}, {"a", "a"}} {
		req.FailedTasks, req.GrantID = bad, tester.grant(t)
		answer := h.complete(req)
		if answer.Code != http.StatusConflict || !(strings.Contains(answer.Body.String(), "FAILED_TASKS_REQUIRED") || strings.Contains(answer.Body.String(), "FAILED_TASK_INVALID")) {
			t.Fatalf("failed inputs %v = %d %s", bad, answer.Code, answer.Body)
		}
		if keys := completionKeys(t, h, key); len(keys) != 0 {
			t.Fatalf("a refused report spent the completion identities %v", keys)
		}
	}
	req.FailedTasks, req.GrantID = []string{"a"}, tester.grant(t)
	completion(t, h.complete(req))
	keys := completionKeys(t, h, key)
	if last := lastCompletion(t, facts); len(keys) != 1 || !strings.HasSuffix(keys[0], `:failedTasks:["a"]`) || !slices.Equal(last.FailedTasks, []string{"a"}) {
		t.Fatalf("the corrected report did not get its own completion identity: %v, %+v", keys, last)
	}
}

// An attester's failure that names only inputs whose work is already on main, each one's own pull
// request merged, is the workflow core's to refuse, FAILED_INPUTS_ON_MAIN with its words and its key
// unspent: the failure is main's, and the tester's pass of the same read then applies.
func TestAttestationFailureOfInputsOnMainIsRefused(t *testing.T) {
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) {
			const key = "LEGION-211"
			h, _, attester, req := attestationHandoffFixture(t, role, nil)
			mergeTaskPullRequests(t, h, key, "a", "b")
			req.FailedTasks, req.GrantID = []string{"a", "b"}, attester.grant(t)
			refusedSaying(t, h.complete(req), http.StatusConflict, "FAILED_INPUTS_ON_MAIN",
				"task c fails only implementation inputs [a b], and the own pull request of each is merged, so its work is already on main: "+
					"the failure is main's, and no return can take that work back. Pass this step, and tell the architect what fails on main. "+
					"Nothing was recorded.")
			if keys := completionKeys(t, h, key); len(keys) != 0 {
				t.Fatalf("a refused report spent the completion identities %v", keys)
			}
			if role != claim.RoleTester {
				return
			}
			req.Verdict, req.FailedTasks, req.GrantID = "pass", nil, attester.grant(t)
			completion(t, h.complete(req))
		})
	}
}

// mergeTaskPullRequests records the own pull request of each task of tasks of key, generation 1,
// merged at the task's passed head, source-<task>.
func mergeTaskPullRequests(t *testing.T, h *harness, key string, tasks ...string) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for i, id := range tasks {
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, id))
			if err != nil {
				return err
			}
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 40 + i, Branch: branch,
				HeadSHA: "source-" + id, State: record.PullRequestMerged, Failing: []string{}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type attestationTokenCalls struct {
	handoffTokens
	mints atomic.Int64
}

func (c *attestationTokenCalls) Token(ctx context.Context, role appauth.AppRole, owner string, _ []string) (appauth.Lease, error) {
	c.mints.Add(1)
	return c.handoffTokens.Token(ctx, role, owner, []string{"legion"})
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
	// The same recorded completion must not be rejudged against an unavailable comparison. The
	// first accepted identity, not today's input state, answers its replay. The completion passed
	// task c, so no wait of its step can stand; its joined head moves.
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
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

// A completion's attestation read names the completion's own commit as its head: an attesting
// completion that names no commit is refused before any read (ATTESTATION_HEAD_REQUIRED), and a
// taken one's fact carries the read with the commit as its head (readAttestation's Head: head, called
// with req.Commit). INFRA-6532's progress proof takes this as an input contract: the workflow core
// writes a report's commit as the task's joined head wherever its read names a head. The core also
// refuses a read whose head is not the report's commit (ATTESTATION_STALE_READ,
// core/workflow/attest.go:628). The completion names read-head, not joined-head, the head the
// fixture's join wrote, so a read that named the task's joined head is told from one that names the
// commit. Its read compares each input with GitHub, which answers ahead and records the path it was
// asked, so the test also holds that each compare names the commit as its head (compare/base...head);
// every other read goes to the fixture's GitHub.
func TestACompletionsReadHeadIsItsCommit(t *testing.T) {
	var (
		compares atomic.Int64
		asked    sync.Map
	)
	h, facts, tester, req := attestationHandoffFixture(t, claim.RoleTester, func(o *Options) {
		fixture, err := url.Parse(o.GitHubAPI)
		if err != nil {
			t.Fatal(err)
		}
		rest := httputil.NewSingleHostReverseProxy(fixture)
		o.GitHubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.URL.Path, "/compare/") {
				// githubtest's server writes its Content-Type before Handle, and the proxy adds the
				// fixture's: drop the first so the answer carries one.
				w.Header().Del("Content-Type")
				rest.ServeHTTP(w, r)
				return
			}
			compares.Add(1)
			asked.Store(r.URL.Path, true)
			_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1}`)
		}})
	})
	req.Verdict, req.FailedTasks, req.Commit = "pass", nil, "read-head"
	headless := req
	headless.Commit, headless.GrantID = "", tester.grant(t)
	refused(t, h.complete(headless), http.StatusBadRequest, "ATTESTATION_HEAD_REQUIRED")
	if recorded := len(facts.recorded()); recorded != 0 || compares.Load() != 0 {
		t.Fatalf("a completion that names no commit recorded %d facts after %d compares; want none: it is refused before any read",
			recorded, compares.Load())
	}
	req.GrantID = tester.grant(t)
	completion(t, h.complete(req))
	last := lastCompletion(t, facts)
	if last.AttestationRead == nil || last.Commit != req.Commit || last.AttestationRead.Head != last.Commit {
		t.Fatalf("the completion's read = %+v at commit %q, want a read whose head is the commit %q",
			last.AttestationRead, last.Commit, req.Commit)
	}
	if compares.Load() == 0 {
		t.Fatalf("UNKNOWN: the completion at %q compared no input; want its read of a head other than the joined head", req.Commit)
	}
	asked.Range(func(path, _ any) bool {
		if !strings.HasSuffix(path.(string), "..."+req.Commit) {
			t.Errorf("the completion's read asked GitHub %s; want a compare whose head is the commit %q", path, req.Commit)
		}
		return true
	})
}

// scopedClaim is a live claim of a tester agent and the run of its own task it serves.
type scopedClaim struct {
	live liveClaim
	run  record.Run
}

// newLiveClaimAs is newLiveClaim of token, the claim of an agent of role on issue, with a session of
// its own, so two agents of one role each hold one.
func newLiveClaimAs(t *testing.T, h *harness, issue string, role claim.Role, token claim.Token) liveClaim {
	t.Helper()
	_, boot := h.launchAs(issue, issue, role, token)
	session := "ses_" + string(token)
	registration := h.registered(boot, session)
	c := liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: issue, issue: issue}
	working(t, h, token, issue)
	return c
}

// twoTestersFixture seeds LEGION-211 in testing with a plan of two tasks, c and d, each standing at
// its first step, a tester's, run by an agent of its own (tester and tester-2), with no task
// attestations. A live claim of each serves its own task's run: c's at entry 1, d's at entry 2. facts
// records each fact a completion applies; no workflow core decides it, so a fact is the route's as the
// route built it.
func twoTestersFixture(t *testing.T) (*harness, *factRecorder, map[string]scopedClaim) {
	t.Helper()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-211"
	seedIssueAt(t, h, key, phase.Testing)
	records := record.NewStore()
	ctx := context.Background()
	agents := map[string]claim.Agent{"c": "tester", "d": "tester-2"}
	tokens := map[string]claim.Token{}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: time.Now()}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, id := range []string{"c", "d"} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: id, PlanVersion: 1, State: record.TaskRunning,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
			step := record.PlanStep{Issue: key, Generation: 1, Task: id, Position: 1, Role: "tester", Type: "testing", Agent: agents[id]}
			steps = append(steps, step)
			token, err := record.StepRunClaim(testProject, key, claim.RoleTester, step, true)
			if err != nil {
				return err
			}
			tokens[id] = token
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		return records.MarkRunStarted(ctx, tx, key, 1, key, time.Now(), false)
	}); err != nil {
		t.Fatal(err)
	}
	if tokens["c"] == tokens["d"] {
		t.Fatalf("setup: c and d run under one claim %s; want an agent of its own for each", tokens["c"])
	}
	claims := map[string]scopedClaim{}
	for _, id := range []string{"c", "d"} {
		claims[id] = scopedClaim{live: newLiveClaimAs(t, h, key, claim.RoleTester, tokens[id])}
	}
	// Each claim serves its own task's stored run, not the default run the issue seed opened, which
	// ends first.
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		seeded, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, open := range seeded {
			if _, _, err := records.EndRun(ctx, tx, open.Ref, ""); err != nil {
				return err
			}
		}
		started := time.Now()
		for entry, id := range []string{"c", "d"} {
			c := claims[id]
			c.run, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, id), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{
				Claim: c.live.token, StartedAt: started, Entry: record.RunEntry{Entry: int64(entry + 1), Task: "Test " + id + "."},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
						Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(claim.RoleTester),
						Agent: string(c.live.token), Generation: ref.Generation(), StartedAt: &started}
				},
			})
			if err != nil {
				return err
			}
			claims[id] = c
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"c", "d"} {
		run := claims[id].run
		claims[id].live.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: phase.Testing,
			Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: run.Ref.Task().String()})
	}
	return h, facts, claims
}

// INFRA-6532, an input contract the progress proof reads of the completion route: a report's run is
// its own task's. The route reads the task a completion is of from the completing claim's own run
// (completionStanding's RunOfClaim and completingTask, handoff_position.go:290-302) and names it on the
// fact (Task: position.task, handoff.go:577), which nothing refuses, so this test holds it. Two tasks,
// c and d, stand at their own steps, each run by a tester agent of its own; the claim of d's run
// completes, and its fact names task d and d's run entry, never c's. The control: c's claim's
// completion names c and c's entry, so the reading tells the two tasks apart.
func TestACompletionIsScopedToItsClaimsRun(t *testing.T) {
	h, facts, claims := twoTestersFixture(t)
	// complete has id's claim pass its step, and answers the fact the route recorded with the route's
	// answer.
	complete := func(id string) (intake.HandoffComplete, *httptest.ResponseRecorder) {
		t.Helper()
		c := claims[id].live
		before := len(facts.recorded())
		answer := h.complete(HandoffCompleteRequest{Summary: id + " passes", Verdict: "pass", Report: c.report("test", 1), GrantID: c.grant(t)})
		if len(facts.recorded()) == before {
			t.Fatalf("the completion of %s's claim recorded no fact; answer %d %s", id, answer.Code, answer.Body)
		}
		return lastCompletion(t, facts), answer
	}
	d, answer := complete("d")
	if want := claims["d"].run.Entry.Entry; d.Task != "d" || d.Entry != want {
		t.Errorf("the completion of d's claim names task %q at entry %d; want task d at its run's entry %d, never c's", d.Task, d.Entry, want)
	}
	completion(t, answer)
	c, answer := complete("c")
	if want := claims["c"].run.Entry.Entry; c.Task != "c" || c.Entry != want {
		t.Errorf("control: the completion of c's claim names task %q at entry %d; want task c at its run's entry %d", c.Task, c.Entry, want)
	}
	completion(t, answer)
}

// entriesOfOneTaskFixture seeds LEGION-211 in testing with a plan of one task, c, run by one tester
// agent, with no task attestations, under the workflow core (Options.Completions). Where twice, c's
// line holds two tester steps: its first ran under entry 1 and passed at first-head, which c's tester
// row at that step holds, and c stands at its second step, whose run is entry 2, open. Otherwise c's
// line holds its one tester step, at which c stands, its run entry 1, open, and no row. It answers the
// harness and the tester's live claim, serving c's open run.
func entriesOfOneTaskFixture(t *testing.T, twice bool) (*harness, liveClaim) {
	t.Helper()
	h, _ := newHandoffHarnessWith(t, newHandoffGitHub(t), nil, nil, func(o *Options) {
		o.Completions = coreRunner(o.Pool, o.Record, handoffEngine())
	})
	const key = "LEGION-211"
	seedIssueAt(t, h, key, phase.Testing)
	records := record.NewStore()
	ctx := context.Background()
	at := 1
	if twice {
		at = 2
	}
	var token claim.Token
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: time.Now()}
		tasks := []record.PlanTask{{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: at}}}
		var steps []record.PlanStep
		for position := 1; position <= at; position++ {
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: position, Role: "tester", Type: "testing", Agent: "tester"})
		}
		var err error
		if token, err = record.StepRunClaim(testProject, key, claim.RoleTester, steps[0], true); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		return records.MarkRunStarted(ctx, tx, key, 1, key, time.Now(), false)
	}); err != nil {
		t.Fatal(err)
	}
	tester := newLiveClaimAs(t, h, key, claim.RoleTester, token)
	// The tester serves c's stored runs, not the default run the issue seed opened, which ends first.
	var run record.Run
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		seeded, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, open := range seeded {
			if _, _, err := records.EndRun(ctx, tx, open.Ref, ""); err != nil {
				return err
			}
		}
		started := time.Now()
		task := storedTaskID(t, tx, records, key, 1, "c")
		for position := 1; position <= at; position++ {
			run, err = records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.RunStart{
				Claim: token, StartedAt: started, Entry: record.RunEntry{Entry: int64(position), Task: "Test c."},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
						Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(claim.RoleTester),
						Agent: string(token), Generation: ref.Generation(), StartedAt: &started}
				},
			})
			if err != nil {
				return err
			}
			if position == at {
				break
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: token, StepTask: "c", StepPlace: position,
				HandoffCommit: "first-head", Verdict: "pass", Summary: "c's first test passes"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tester.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: phase.Testing,
		Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: run.Ref.Task().String()})
	return h, tester
}

// testerRowsOfC is each tester row of LEGION-211's task c, by the place of c's step it keeps.
func testerRowsOfC(t *testing.T, h *harness) map[int]record.PhaseRow {
	t.Helper()
	rows := map[int]record.PhaseRow{}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		phases, err := record.NewStore().Phases(ctx, tx, "LEGION-211")
		for _, row := range phases {
			if row.Role == claim.RoleTester && row.StepTask == "c" {
				rows[row.StepPlace] = row
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

// INFRA-6532, the second clause of the input contract whose first clause TestACompletionIsScopedToItsClaimsRun
// holds: the row a report reads is its own run's. The workflow core reads a report's row at the place where its
// task gives the report's role one, with the run there of the role's highest entry (rolePlace, rowAt and
// entryRun, core/workflow/step.go:96-98), and where the task gives the role no place, the row of the role's run
// of the highest entry (roleEntryRun, :99-103); the route names the claim's own run's task, so the role has a
// place on it. Here c ran a tester step twice: entry 1 at its first step, whose row holds that pass at
// first-head, and entry 2, open, at its second step, where c stands. The completion of entry 2 at second-head
// writes its report into the row of its own entry's step, the second, and leaves the first step's row as entry
// 1 left it. Each case reads the rows before the route's answer, so a completion the core refused shows as a
// row it did not write. The control: c with a single tester step and entry, whose completion writes the row at
// that step.
func TestACompletionReadsTheRowOfItsOwnEntry(t *testing.T) {
	complete := func(t *testing.T, twice bool) (map[int]record.PhaseRow, *httptest.ResponseRecorder) {
		t.Helper()
		h, tester := entriesOfOneTaskFixture(t, twice)
		answer := h.complete(HandoffCompleteRequest{Summary: "c passes", Verdict: "pass", Commit: "second-head",
			Report: tester.report("test", 1), GrantID: tester.grant(t)})
		return testerRowsOfC(t, h), answer
	}
	t.Run("two entries", func(t *testing.T) {
		rows, answer := complete(t, true)
		if got := rows[2]; got.HandoffCommit != "second-head" {
			t.Errorf("the completion of entry 2 left the row of c's second step, its own entry's, at %q; want its report there at second-head", got.HandoffCommit)
		}
		if got := rows[1]; got.HandoffCommit != "first-head" {
			t.Errorf("the completion of entry 2 left the row of c's first step, entry 1's, at %q; want first-head, as entry 1's pass left it: a report reads its own entry's row", got.HandoffCommit)
		}
		completion(t, answer)
	})
	t.Run("control: a single entry", func(t *testing.T) {
		rows, answer := complete(t, false)
		if got := rows[1]; got.HandoffCommit != "second-head" {
			t.Errorf("control: the completion of c's one entry left the row of its step at %q; want its report there at second-head", got.HandoffCommit)
		}
		completion(t, answer)
	})
}
