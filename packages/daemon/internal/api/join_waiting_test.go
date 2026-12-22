package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// joinWaitingKey is the issue joinWaitingFixture records.
const joinWaitingKey = "LEGION-211"

// A line of task c in joinWaitingFixture: whose step's worker completes, and where c stands.
type joinWaitingLine string

const (
	// joinWaitingPlanner: c's planner's step, its only step, which attests nothing; the issue in
	// planning. A report the workflow judges current.
	joinWaitingPlanner joinWaitingLine = "planner"
	// joinWaitingReviewer: c's reviewer's step, its only step, which attests c's needs where the plan
	// attests; the issue in reviewing. A report the workflow judges current.
	joinWaitingReviewer joinWaitingLine = "reviewer"
	// joinWaitingLeft: the tester's step of c's line `reviewer tester`, at place 2, while c stands at
	// its reviewer's step with the issue in reviewing, as the rejoin that sends a task back to its
	// first attesting place leaves it. A report of a step c left, which the workflow judges not current.
	joinWaitingLeft joinWaitingLine = "left"
	// joinWaitingImplementer: c's implementer's step, its only step, whose completion the route holds
	// to the pull request GitHub shows on c's branch (implementationPullRequest); the issue in
	// implementing. A report the workflow judges current.
	joinWaitingImplementer joinWaitingLine = "implementer"
	// joinWaitingPlannerSibling: c's planner's step, as joinWaitingPlanner, beside task b, which
	// stands at a planner's step of its own: the same claim can start b's run while c waits for its
	// join (startSiblingRun).
	joinWaitingPlannerSibling joinWaitingLine = "planner-sibling"
)

// dispatchHandoffs is a stand-in of Dispatch's handoff route, POST
// /api/v1/issues/{key}/handoffs/{phase}, which the real Dispatch client (dispatch.HTTPClient) writes
// to. It answers each write as Dispatch's keyed layer does, with the next version of the phase,
// authored by the issue's daemon session for the step session the write names and the key named
// back, and keeps every request it takes, whatever its path, as "<method> <path>".
type dispatchHandoffs struct {
	mu       sync.Mutex
	requests []string
	versions map[string]int
}

func (d *dispatchHandoffs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.requests = append(d.requests, r.Method+" "+r.URL.Path)
	key, rest, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/issues/"), "/handoffs/")
	var write struct {
		StepSession string `json:"step_session"`
	}
	if r.Method != http.MethodPost || !ok || strings.Contains(rest, "/") || json.NewDecoder(r.Body).Decode(&write) != nil {
		http.Error(w, `{"code":"NOT_FOUND","error":"no such route"}`, http.StatusNotFound)
		return
	}
	d.versions[key+"/"+rest]++
	version := d.versions[key+"/"+rest]
	w.Header().Set(dispatch.IdempotencyKeyHeader, r.Header.Get(dispatch.IdempotencyKeyHeader))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"id": fmt.Sprintf("handoff-%s-%s-v%d", key, rest, version), "issue_key": key,
		"phase": rest, "version": version, "author": map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)},
		"step_session": write.StepSession})
}

// taken is every request the stand-in took.
func (d *dispatchHandoffs) taken() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.requests)
}

// realHandoffWriter is the harness's Dispatch with its handoff writes sent through the real Dispatch
// client to a stand-in of Dispatch's handoff route (dispatchHandoffs).
type realHandoffWriter struct {
	*statusRecorder
	client *dispatch.HTTPClient
}

func (w realHandoffWriter) WriteHandoff(ctx context.Context, write dispatch.HandoffWrite) (dispatch.Handoff, error) {
	return w.client.WriteHandoff(ctx, write)
}

// joinWaitingRig is what joinWaitingFixture answers: the harness, whose server logs to logged, reads
// GitHub from github and writes its handoff records through the real Dispatch client to handoffs,
// the facts it records (nil where the workflow decides them), the worker, and its completion.
type joinWaitingRig struct {
	h        *harness
	logged   *lockedLog
	github   *handoffGitHub
	handoffs *dispatchHandoffs
	facts    *factRecorder
	worker   liveClaim
	req      HandoffCompleteRequest
}

// joinWaitingFixture is joinWaitingFixtureOn joinWaitingKey, with a stand-in for the workflow core
// that records each fact and answers what the test sets.
func joinWaitingFixture(t *testing.T, attests, waits bool, line joinWaitingLine) joinWaitingRig {
	t.Helper()
	return joinWaitingFixtureOn(t, joinWaitingKey, false, attests, waits, line)
}

// joinWaitingFixtureOn records key on a plan that attests where attests holds and on one that does
// not otherwise: task a implements and passed at source-a, and task c, which needs a, stands at its
// first step. A worker's live claim runs the step of c that line names, on entry 1. Where waits
// holds, that run ended and c's step waits for its join (record.Store.WaitForJoin), as a rejoin, or
// a stopped, removed and re-added task, leaves it, and the claim runs no other run, the open run the
// issue's seed gave it ended too: the run its completion reports (record.Store.RunOfClaim) is c's
// ended run, which the fixture checks. Otherwise the run is open and the step waits for nothing.
// Where workflow holds, the workflow decides every fact the route applies, the completion through
// the workflow core's runner (newWorkflowHandoffHarness); otherwise a stand-in records each fact
// (newHandoffHarnessWith). Each adjust then changes the server's Options. It answers the rig, the
// worker's completion of that run among it, its grant minted.
func joinWaitingFixtureOn(t *testing.T, key string, workflowDecides, attests, waits bool, line joinWaitingLine, adjust ...func(*Options)) joinWaitingRig {
	t.Helper()
	logged, handoffs, github := &lockedLog{}, &dispatchHandoffs{versions: map[string]int{}}, newHandoffGitHub(t)
	stand := httptest.NewServer(handoffs)
	t.Cleanup(stand.Close)
	writer := func(o *Options) {
		o.Dispatch = realHandoffWriter{statusRecorder: o.Dispatch.(*statusRecorder), client: dispatch.New(stand.URL, http.DefaultTransport)}
		for _, change := range adjust {
			change(o)
		}
	}
	var h *harness
	var facts *factRecorder
	if workflowDecides {
		h = newWorkflowHandoffHarness(t, github, logged, writer)
	} else {
		h, facts = newHandoffHarnessWith(t, github, nil, nil, func(o *Options) {
			o.Log = slog.New(slog.NewTextHandler(logged, nil))
			// The stand-in decides each fact, and the route asks the workflow core's own rule 9b
			// condition of the completion (Options.JoinWaits), as a daemon's route asks it.
			judge := coreRunner(o.Pool, o.Record, handoffEngine())
			o.JoinWaits = func(ctx context.Context, tx pgx.Tx, key string, f intake.HandoffComplete) (bool, error) {
				return workflowcore.JoinWaits(ctx, tx, judge, key, f)
			}
			writer(o)
		})
	}
	role, place, ran, stands, word, verdict := claim.RolePlanner, 1, phase.Planning, phase.Planning, "plan", ""
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer-a"},
	}
	switch line {
	case joinWaitingLeft:
		role, place, ran, stands, word, verdict = claim.RoleTester, 2, phase.Testing, phase.Reviewing, "test", "pass"
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: string(claim.RoleReviewer), Type: plan.TypeReview, Agent: claim.Agent(claim.RoleReviewer)},
			record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 2, Role: string(claim.RoleTester), Type: plan.TypeTesting, Agent: claim.Agent(claim.RoleTester)})
	case joinWaitingReviewer:
		role, ran, stands, word = claim.RoleReviewer, phase.Reviewing, phase.Reviewing, "review"
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: string(claim.RoleReviewer), Type: plan.TypeReview, Agent: claim.Agent(claim.RoleReviewer)})
	case joinWaitingImplementer:
		role, ran, stands, word = claim.RoleImplementer, phase.Implementing, phase.Implementing, "implement"
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: string(claim.RoleImplementer), Type: plan.TypeImplementation, Agent: claim.Agent(claim.RoleImplementer)})
	case joinWaitingPlannerSibling:
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: string(claim.RolePlanner), Type: plan.TypePlanning, Agent: claim.Agent(claim.RolePlanner)},
			record.PlanStep{Issue: key, Generation: 1, Task: "b", Position: 1, Role: string(claim.RolePlanner), Type: plan.TypePlanning, Agent: claim.Agent(claim.RolePlanner)})
	default:
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: string(claim.RolePlanner), Type: plan.TypePlanning, Agent: claim.Agent(claim.RolePlanner)})
	}
	seedIssueAt(t, h, key, stands)
	records := record.NewStore()
	ctx := context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: time.Now()}
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, State: record.TaskPassed, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
			{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, Needs: []string{"a"}, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		}
		if line == joinWaitingPlannerSibling {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, key, 1, key, time.Now(), attests); err != nil {
			return err
		}
		return records.SetPassedHead(ctx, tx, key, 1, "a", "source-a")
	}); err != nil {
		t.Fatal(err)
	}
	worker := newLiveClaim(t, h, key, role)
	var run record.Run
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		started := time.Now()
		var err error
		run, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"), record.TaskPlace{Kind: record.PlaceStep, Position: place}, record.RunStart{
			Claim: worker.token, StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: "Work step " + fmt.Sprint(place) + " of c."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
					Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(role),
					Agent: string(worker.token), Generation: ref.Generation(), StartedAt: &started}
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	worker.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: ran,
		Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: run.Ref.Task().String()})
	if waits {
		if err := beginJoinWait(h, key, worker.token); err != nil {
			t.Fatal(err)
		}
		if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			reported, found, err := records.RunOfClaim(ctx, tx, key, 1, worker.token)
			if err != nil {
				return err
			}
			if !found || reported.Ref != run.Ref || reported.Mark == record.RunOpen {
				return fmt.Errorf("the run the %s's completion reports is %+v (found %t), mark %s; want c's ended run %+v", role, reported.Ref, found, reported.Mark, run.Ref)
			}
			return nil
		}); err != nil {
			t.Fatalf("setup: %v", err)
		}
	}
	req := HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "Worked c.", Verdict: verdict, Commit: "head-c",
		Report: worker.report(word, 1)}
	return joinWaitingRig{h: h, logged: logged, github: github, handoffs: handoffs, facts: facts, worker: worker, req: req}
}

// beginJoinWait ends each open run of the claim token on key and writes that the step of task c
// at generation 1 waits for its join (record.Store.WaitForJoin), in one transaction under the fact
// lock every writer of the workflow's tables takes, as a rejoin of c commits it.
func beginJoinWait(h *harness, key string, token claim.Token) error {
	records := record.NewStore()
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.apply_fact'))`); err != nil {
			return err
		}
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, other := range open {
			if other.Claim != token {
				continue
			}
			if _, _, err := records.EndRun(ctx, tx, other.Ref, ""); err != nil {
				return err
			}
		}
		_, err = records.WaitForJoin(ctx, tx, key, 1, "c", time.Now())
		return err
	})
	if err != nil {
		return fmt.Errorf("end the runs of %s and wait for c's join: %w", token, err)
	}
	return nil
}

// endJoinWait writes that the step of task c of key at generation 1 waits for nothing
// (record.Store.SetStepWait), in one transaction under the fact lock, as the end of c's join
// commits it.
func endJoinWait(h *harness, key string) error {
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.apply_fact'))`); err != nil {
			return err
		}
		return record.NewStore().SetStepWait(ctx, tx, key, 1, "c", record.StepWaitNone, nil)
	})
	if err != nil {
		return fmt.Errorf("end c's join wait: %w", err)
	}
	return nil
}

// waitForJoinLeavingTheRun writes that the step of task c of key at generation 1 waits for its join
// (record.Store.WaitForJoin), in one transaction under the fact lock, and leaves every run
// standing: the run of c's step is still the claim's open run once the join ends (endJoinWait).
func waitForJoinLeavingTheRun(h *harness, key string) error {
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.apply_fact'))`); err != nil {
			return err
		}
		_, err := record.NewStore().WaitForJoin(ctx, tx, key, 1, "c", time.Now())
		return err
	})
	if err != nil {
		return fmt.Errorf("wait for c's join, its run standing: %w", err)
	}
	return nil
}

// pullRequestRow is what the record holds of pull request number: how many rows name it, and the
// state and head of the one it holds ("" for none).
func pullRequestRow(ctx context.Context, h *harness, number int) (rows int, state, head string, err error) {
	err = h.store.Pool().QueryRow(ctx,
		`select count(*), coalesce(min(state), ''), coalesce(min(head_sha), '') from pull_requests where number = $1`, number).
		Scan(&rows, &state, &head)
	return rows, state, head, err
}

// startSiblingRun starts the run of task b's planner's step of key at generation 1 by the claim
// token, at entry 2, in one transaction under the fact lock, as the workflow's start of a run
// commits it: the claim's newest run is then b's, while the completion it sends is of c's run at
// entry 1.
func startSiblingRun(h *harness, key string, token claim.Token) error {
	records := record.NewStore()
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.apply_fact'))`); err != nil {
			return err
		}
		b, err := recordtest.TaskOf(ctx, tx, records, key, 1, "b")
		if err != nil {
			return err
		}
		started := time.Now()
		_, err = records.StartRun(ctx, tx, b, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{
			Claim: token, StartedAt: started, Entry: record.RunEntry{Entry: 2, Task: "Work step 1 of b."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
					Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(claim.RolePlanner),
					Agent: string(token), Generation: ref.Generation(), StartedAt: &started}
			},
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("start b's run by %s: %w", token, err)
	}
	return nil
}

// joinWaitingRefusal is the workflow core's answer to a current completion of c while c waits for
// its join (its rule 9b), as the harness's applier stands in for it.
var joinWaitingRefusal = joinWaitingRefusalOf(joinWaitingKey)

// joinWaitingRefusalOf is the workflow core's answer to a current completion of c of key while c
// waits for its join (its rule 9b, words.go's joinWaitingWords).
func joinWaitingRefusalOf(key string) *intake.Refusal {
	return &intake.Refusal{Status: http.StatusConflict, Code: "HANDOFF_JOIN_WAITING",
		Message: "task c of " + key + " waits for its join, so its step has no run until the join ends: " +
			"this completion is of a run from before the join, and it reports no step that stands. Nothing was recorded; " +
			"end this turn without completing"}
}

// The completion route leaves a completion of a task whose step waits for its join to the workflow
// core: the route refuses none of them and reads GitHub for none, and writes no row before the core
// answers. The harness's applier stands in for the core and answers what it answers (workflow's
// TestLateCompletion* tests): a current report refused HANDOFF_JOIN_WAITING, unspent; a report of a
// step the task left refused HANDOFF_NOT_CURRENT_PHASE, spent; the control taken. Every row the
// request changes is then the intake's mark of the fact's key (processed_events), which an unspent
// refusal takes back.
//   - The planner's completion of c's step, which attests nothing, while c waits for its join.
//   - The reviewer's completion of c's step, an attesting step where the plan attests: the route's
//     ATTESTATION_WAITING read (readAttestation) leaves a join wait to the core.
//   - The implementer's completion of c's step, which the route would hold to the pull request on
//     c's branch (implementationPullRequest) were the core to take it.
//   - The tester's completion of c's tester's step, after c went back to its reviewer's step to wait
//     for its join: a report of a step c left, which keeps the core's answer and its spent key.
//
// The control is the planner's completion while its run is open and c's step waits for nothing.
//
// The route writes the handoff record through the real Dispatch client before the fact, so a record
// Dispatch keeps would outlive a refusal. The workflow core refuses every current report of a task
// that waits for its join (its rule 9b, or a rule before it), so no current report of a waiting task
// sends Dispatch any request or GitHub any read; the control sends exactly one handoff write. A
// report of a step the task left is judged by the core as any such report, which the core may take,
// so the route writes its record as before: one handoff write.
//
// Every answer, a refusal or not, writes one line `api: handoff completion answered` (handoffComplete)
// naming the issue, the task the completion was read against and the code it was answered with, so
// each refused report is one log line that names its issue and its task.
//
// The faults it catches: a route that refuses a join wait itself (ATTESTATION_WAITING, where the
// core answers), a route that writes a row before the core judges, a route that writes a Dispatch
// record of, or reads GitHub for, a report the core refuses for its join wait, and an answer line
// without the task.
func TestACompletionOfATaskWaitingForItsJoinIsTheWorkflowsToJudge(t *testing.T) {
	for _, attests := range []bool{true, false} {
		name := "a plan that attests"
		if !attests {
			name = "a plan that does not attest"
		}
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name     string
				line     joinWaitingLine
				role     claim.Role
				waits    bool
				refusal  *intake.Refusal
				unspent  bool
				changed  []string
				writes   []string
				noGitHub bool
			}{
				{"the planner's step waits for its join", joinWaitingPlanner, claim.RolePlanner, true,
					joinWaitingRefusal, true, nil, nil, true},
				{"the reviewer's step waits for its join", joinWaitingReviewer, claim.RoleReviewer, true,
					joinWaitingRefusal, true, nil, nil, true},
				{"the implementer's step waits for its join", joinWaitingImplementer, claim.RoleImplementer, true,
					joinWaitingRefusal, true, nil, nil, true},
				{"a report of the tester's step c left, while c waits for its join", joinWaitingLeft, claim.RoleTester, true,
					&intake.Refusal{Status: http.StatusConflict, Code: "HANDOFF_NOT_CURRENT_PHASE",
						Message: "the tester does not run phase reviewing of " + joinWaitingKey + "; this completion changed nothing"},
					false, []string{"processed_events"}, []string{"POST /api/v1/issues/" + joinWaitingKey + "/handoffs/test"}, false},
				{"control: the run is open and the step waits for nothing", joinWaitingPlanner, claim.RolePlanner, false,
					nil, false, []string{"processed_events"}, []string{"POST /api/v1/issues/" + joinWaitingKey + "/handoffs/plan"}, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					rig := joinWaitingFixture(t, attests, tc.waits, tc.line)
					h, logged, facts, req := rig.h, rig.logged, rig.facts, rig.req
					facts.refusal, facts.unspent = tc.refusal, tc.unspent
					before := testdb.TableRows(t, h.store.Pool())
					answer := h.complete(req)
					changed := testdb.ChangedTables(before, testdb.TableRows(t, h.store.Pool()))
					recorded := facts.recorded()
					t.Logf("the %s's completion: status %d, %d facts applied; tables changed: %v", tc.role, answer.Code, len(recorded), changed)
					if tc.refusal == nil {
						completion(t, answer)
					} else {
						refusedSaying(t, answer, tc.refusal.Status, tc.refusal.Code, tc.refusal.Message)
					}
					if len(recorded) != 1 {
						t.Fatalf("the completion applied %d facts; want its one completion, which the workflow judges", len(recorded))
					}
					if fact, ok := recorded[0].(intake.HandoffComplete); !ok || fact.Task != "c" || fact.Role != tc.role || fact.AttestationRead != nil {
						t.Fatalf("the completion applied %#v; want the %s's completion of task c, with no attestation read", recorded[0], tc.role)
					}
					if !slices.Equal(changed, tc.changed) {
						t.Fatalf("the completion changed the rows of %q; want %q: the route writes nothing before the workflow, and only a taken or spent answer keeps the key's mark", changed, tc.changed)
					}
					code := `code=""`
					if tc.refusal != nil {
						code = "code=" + tc.refusal.Code
					}
					if lines := logged.lines(`msg="api: handoff completion answered"`, "issue="+joinWaitingKey+" ", " task=c ", code); len(lines) != 1 {
						t.Fatalf("the answer lines naming issue %s, task c and %s are %q; want one. The log:\n%s", joinWaitingKey, code, lines, logged.String())
					}
					if taken := rig.handoffs.taken(); !slices.Equal(taken, tc.writes) {
						t.Fatalf("the completion sent Dispatch %q; want %q", taken, tc.writes)
					}
					if served := rig.github.serves(); tc.noGitHub && len(served) != 0 {
						t.Fatalf("the completion read GitHub %q; want no read", served)
					}
				})
			}
		})
	}
}

// The same completions with the workflow deciding them: its core through its runner over the real
// engine (newWorkflowHandoffHarness), on LEGION-208, the issue the GitHub stand-in's pull request
// names. The core answers each current completion of a task that waits for its join 409
// HANDOFF_JOIN_WAITING, and answers it again when the same completion is sent again: the first
// answer left its key unspent, so the second is judged again rather than answered already received.
// Neither call sends Dispatch a request or reads GitHub, and each writes one answer line naming the
// issue, task c and the code. The only rows the two calls change are the core runner's own clock and
// effect allocator (core_subjects, and the project state's time in core_obligation_tables), which
// every apply advances: no record row, no fact, and no row of core_events, where the runner keeps
// each spent key, so the key stays unspent. The completions:
//   - the planner's step, which attests nothing;
//   - the reviewer's step, which attests c's needs where the plan attests;
//   - the implementer's step with no pull request open on c's branch, which the route would refuse
//     HANDOFF_NO_PULL_REQUEST were it to read GitHub;
//   - the implementer's step with its pull request open at the completion's commit against c's
//     recorded base (legion/LEGION-208), which the route would record open and go on with were it
//     to read GitHub, as the open-pull control shows.
//
// The controls: the planner's completion while its run is open and c's step waits for nothing,
// which the workflow takes, spending its key (a row of core_events), with exactly one handoff write
// sent to Dispatch; and, on the plan that does not attest (where the implementer's step reads no
// attestation), the implementer's completion with that same open pull request while its run is
// open, which the route reads GitHub for and the workflow takes, with exactly one handoff write.
//
// The fault it catches is a route that writes a Dispatch record of, reads GitHub for or records a
// fact of a completion before the core refuses it for its join wait.
func TestAJoinWaitingCompletionThroughTheWorkflowWritesNothing(t *testing.T) {
	const key = "LEGION-208"
	for _, attests := range []bool{true, false} {
		name := "a plan that attests"
		if !attests {
			name = "a plan that does not attest"
		}
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				line joinWaitingLine
				// pull is the head of the pull request open on c's branch, "" for none.
				pull string
			}{
				{"the planner's step waits for its join", joinWaitingPlanner, ""},
				{"the reviewer's step waits for its join", joinWaitingReviewer, ""},
				{"the implementer's step waits for its join, no pull request open", joinWaitingImplementer, ""},
				{"the implementer's step waits for its join, its pull request open at the commit", joinWaitingImplementer, "head-c"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					rig := joinWaitingFixtureOn(t, key, true, attests, true, tc.line)
					rig.github.set(func(g *handoffGitHub) {
						if tc.pull == "" {
							g.pullState = "closed"
						} else {
							g.pullState, g.pullHead, g.pullBase = "open", tc.pull, "legion/LEGION-208"
						}
					})
					again := rig.req
					again.GrantID = rig.worker.grant(t)
					refusal := joinWaitingRefusalOf(key)
					before := testdb.TableRows(t, rig.h.store.Pool())
					for _, req := range []HandoffCompleteRequest{rig.req, again} {
						refusedSaying(t, rig.h.complete(req), refusal.Status, refusal.Code, refusal.Message)
					}
					if changed, want := testdb.ChangedTables(before, testdb.TableRows(t, rig.h.store.Pool())), []string{"core_obligation_tables", "core_subjects"}; !slices.Equal(changed, want) {
						t.Fatalf("the two refused completions changed the rows of %q; want only the runner's clock and allocator, %q", changed, want)
					}
					if taken := rig.handoffs.taken(); len(taken) != 0 {
						t.Fatalf("the two refused completions sent Dispatch %q; want nothing", taken)
					}
					if served := rig.github.serves(); len(served) != 0 {
						t.Fatalf("the two refused completions read GitHub %q; want no read", served)
					}
					if lines := rig.logged.lines(`msg="api: handoff completion answered"`, "issue="+key+" ", " task=c ", "code="+refusal.Code); len(lines) != 2 {
						t.Fatalf("the answer lines naming issue %s, task c and %s are %q; want one for each call. The log:\n%s", key, refusal.Code, lines, rig.logged.String())
					}
				})
			}
			t.Run("control: the run is open and the step waits for nothing", func(t *testing.T) {
				rig := joinWaitingFixtureOn(t, key, true, attests, false, joinWaitingPlanner)
				before := testdb.TableRows(t, rig.h.store.Pool())
				completion(t, rig.h.complete(rig.req))
				if changed := testdb.ChangedTables(before, testdb.TableRows(t, rig.h.store.Pool())); !slices.Contains(changed, "core_events") {
					t.Fatalf("the taken completion changed the rows of %q; want core_events among them, its key spent", changed)
				}
				if taken, want := rig.handoffs.taken(), []string{"POST /api/v1/issues/" + key + "/handoffs/plan"}; !slices.Equal(taken, want) {
					t.Fatalf("the taken completion sent Dispatch %q; want %q", taken, want)
				}
			})
			if attests {
				return
			}
			t.Run("control: the implementer's run is open, its pull request open at the commit against c's base", func(t *testing.T) {
				rig := joinWaitingFixtureOn(t, key, true, attests, false, joinWaitingImplementer)
				rig.github.set(func(g *handoffGitHub) { g.pullState, g.pullHead, g.pullBase = "open", "head-c", "legion/LEGION-208" })
				completion(t, rig.h.complete(rig.req))
				if served := rig.github.serves(); !slices.Contains(served, "pulls") {
					t.Fatalf("the taken completion read GitHub %q; want the list of c's open pull requests among them", served)
				}
				if taken, want := rig.handoffs.taken(), []string{"POST /api/v1/issues/" + key + "/handoffs/implement"}; !slices.Equal(taken, want) {
					t.Fatalf("the taken completion sent Dispatch %q; want %q", taken, want)
				}
			})
		})
	}
}

// A join wait that begins or ends between the route's read of the completion's position and the
// workflow core's judgment of it. The route's read sees one state, and a barrier then commits the
// other under the fact lock, as a rejoin or the end of a join commits it, at the route's last step
// before the fact's transaction (Options.AwaitStream, which the route calls there for a requester
// whose step runs). The workflow decides every fact (newWorkflowHandoffHarness); Dispatch's handoff
// route is the stand-in the real Dispatch client writes to.
//   - The wait begins after the read (the planner's step on both plans, the reviewer's on the plan
//     that does not attest, where it reads no attestation): the core refuses the completion 409
//     HANDOFF_JOIN_WAITING, and Dispatch takes no request, the key stays unspent (no core_events
//     row) and one answer line names the issue, task c and the code.
//   - The wait begins after the read, and the same claim then starts task b's run at entry 2 (the
//     planner's step, beside b's): the claim's newest run is b's, while the completion is of c's
//     run at entry 1, and the core still refuses it for c's join wait. The route asks the core's own
//     condition of the completion, not the claim's newest run, so Dispatch takes no request.
//   - The wait ends after the read (the planner's step, its run open, waiting at the read): the core
//     takes the completion and Dispatch takes exactly one handoff write; on the plan that does not
//     attest, c's planner row names the record written (on the plan that attests, the taken pass's
//     settle joins c again and starts its row afresh).
//   - Control: nothing changes after the read: the core takes the planner's completion and Dispatch
//     takes exactly one handoff write.
//
// Every case checks that the barrier ran. The faults it catches are a route that decides from its
// own read whether to write the record: one that writes the record of a completion the core then
// refuses for a wait that began, one that reads the claim's newest run rather than the completion's
// own task and entry, and one that lets the core take a completion with no record because its read
// saw a wait that ended.
func TestAJoinWaitThatChangesAfterTheRoutesReadIsJudgedBeforeTheRecord(t *testing.T) {
	const key = "LEGION-208"
	for _, attests := range []bool{true, false} {
		name := "a plan that attests"
		if !attests {
			name = "a plan that does not attest"
		}
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				line joinWaitingLine
				// begins: the wait begins after the read; ends: it ends after it; neither: control.
				// sibling: the same claim then starts task b's run.
				begins, ends, sibling bool
				word                  string
			}{
				{name: "a wait that begins after the read, the planner's step", line: joinWaitingPlanner, begins: true, word: "plan"},
				{name: "a wait that begins after the read, the reviewer's step", line: joinWaitingReviewer, begins: true, word: "review"},
				{name: "a wait that begins after the read, and the same claim then starts task b", line: joinWaitingPlannerSibling, begins: true, sibling: true, word: "plan"},
				{name: "a wait that ends after the read, the planner's step", line: joinWaitingPlanner, ends: true, word: "plan"},
				{name: "control: nothing changes after the read", line: joinWaitingPlanner, word: "plan"},
			} {
				if attests && tc.line == joinWaitingReviewer {
					continue
				}
				t.Run(tc.name, func(t *testing.T) {
					// The barrier runs on the server's goroutine: it is handed over atomically, and
					// its error is read back once the request is answered.
					var barrier atomic.Pointer[func() error]
					var ran atomic.Bool
					var failed atomic.Pointer[error]
					rig := joinWaitingFixtureOn(t, key, true, attests, false, tc.line, func(o *Options) {
						o.AwaitStream = func(context.Context, claim.Token) {
							if step := barrier.Load(); step != nil && ran.CompareAndSwap(false, true) {
								if err := (*step)(); err != nil {
									failed.Store(&err)
								}
							}
						}
					})
					if tc.ends {
						if err := store.Transact(context.Background(), rig.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
							_, err := record.NewStore().WaitForJoin(ctx, tx, key, 1, "c", time.Now())
							return err
						}); err != nil {
							t.Fatal(err)
						}
					}
					step := func() error {
						switch {
						case tc.begins:
							if err := beginJoinWait(rig.h, key, rig.worker.token); err != nil || !tc.sibling {
								return err
							}
							return startSiblingRun(rig.h, key, rig.worker.token)
						case tc.ends:
							return endJoinWait(rig.h, key)
						}
						return nil
					}
					barrier.Store(&step)
					before := testdb.TableRows(t, rig.h.store.Pool())
					answer := rig.h.complete(rig.req)
					if !ran.Load() {
						t.Fatal("the barrier never ran: the route did not reach its last step before the fact's transaction")
					}
					if err := failed.Load(); err != nil {
						t.Fatalf("the barrier: %v", *err)
					}
					changed := testdb.ChangedTables(before, testdb.TableRows(t, rig.h.store.Pool()))
					if tc.begins {
						refusal := joinWaitingRefusalOf(key)
						refusedSaying(t, answer, refusal.Status, refusal.Code, refusal.Message)
						if taken := rig.handoffs.taken(); len(taken) != 0 {
							t.Fatalf("the completion refused for a wait that began after the read sent Dispatch %q; want nothing", taken)
						}
						if slices.Contains(changed, "core_events") {
							t.Fatalf("the refused completion changed the rows of %q; want no core_events row, its key unspent", changed)
						}
						if lines := rig.logged.lines(`msg="api: handoff completion answered"`, "issue="+key+" ", " task=c ", "code="+refusal.Code); len(lines) != 1 {
							t.Fatalf("the answer lines naming issue %s, task c and %s are %q; want one. The log:\n%s", key, refusal.Code, lines, rig.logged.String())
						}
						return
					}
					completion(t, answer)
					want := []string{"POST /api/v1/issues/" + key + "/handoffs/" + tc.word}
					if taken := rig.handoffs.taken(); !slices.Equal(taken, want) {
						t.Fatalf("the taken completion sent Dispatch %q; want %q", taken, want)
					}
					if !slices.Contains(changed, "core_events") {
						t.Fatalf("the taken completion changed the rows of %q; want core_events among them, its key spent", changed)
					}
					if attests {
						return
					}
					if row := phaseRowOf(t, rig.h, key, claim.RolePlanner); row == nil || row.HandoffRecord != "handoff-"+key+"-"+tc.word+"-v1" || row.HandoffVersion != 1 {
						t.Fatalf("c's planner row after the taken completion is %+v; want it naming the record written, handoff-%s-%s-v1", row, key, tc.word)
					}
				})
			}
		})
	}
}

// A join wait that begins while the route reads GitHub for the implementer's completion: c's
// implementer's step, its run open and waiting for nothing at the route's read before (so the
// route reads GitHub), and the wait committed under the fact lock, as a rejoin commits it, at the
// first request the GitHub stand-in serves (handoffGitHub.onServe). The workflow decides every
// fact (newWorkflowHandoffHarness); Dispatch's handoff route is the stand-in the real Dispatch
// client writes to.
//   - The plan that does not attest, c's pull request open at the completion's commit against c's
//     base: the route would apply the opened its read found; that fact runs through the core's own
//     condition in its own transaction (joinGate), which now holds, so it applies nothing.
//   - The plan that does not attest, no pull request open: the read would refuse
//     HANDOFF_NO_PULL_REQUEST; the route asks the core's condition again before it answers, finds
//     it holds, and gives the completion to the core instead.
//   - The plan that attests, c's pull request open: its implementation step's first read of GitHub
//     is the same list of pull requests, and the opened that read found runs through the same gate.
//
// In each the core refuses the completion 409 HANDOFF_JOIN_WAITING; Dispatch takes no request;
// no fact of GitHub is applied and the key stays unspent (no processed_events and no core_events
// row is left). The controls are the same completions with no wait begun: an open pull request is
// taken, on either plan, with exactly one handoff write; with no pull request the answer is
// HANDOFF_NO_PULL_REQUEST. Each case checks that the stand-in served a request.
func TestAJoinWaitThatBeginsDuringTheImplementersGitHubReadWritesNothing(t *testing.T) {
	const key = "LEGION-208"
	for _, tc := range []struct {
		name    string
		attests bool
		open    bool
		begins  bool
		code    string
	}{
		{"a plan that does not attest, its pull request open, a wait begun during the read", false, true, true, "HANDOFF_JOIN_WAITING"},
		{"a plan that does not attest, no pull request, a wait begun during the read", false, false, true, "HANDOFF_JOIN_WAITING"},
		{"a plan that attests, its pull request open, a wait begun during the read", true, true, true, "HANDOFF_JOIN_WAITING"},
		{"control: a plan that does not attest, its pull request open, no wait", false, true, false, ""},
		{"control: a plan that does not attest, no pull request, no wait", false, false, false, "HANDOFF_NO_PULL_REQUEST"},
		{"control: a plan that attests, its pull request open, no wait", true, true, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := joinWaitingFixtureOn(t, key, true, tc.attests, false, joinWaitingImplementer)
			var ran atomic.Bool
			var failed atomic.Pointer[error]
			rig.github.set(func(g *handoffGitHub) {
				g.pullState, g.pullHead, g.pullBase = "closed", "head-c", "legion/LEGION-208"
				if tc.open {
					g.pullState = "open"
				}
				g.onServe = func(string) {
					if !ran.CompareAndSwap(false, true) || !tc.begins {
						return
					}
					if err := beginJoinWait(rig.h, key, rig.worker.token); err != nil {
						failed.Store(&err)
					}
				}
			})
			before := testdb.TableRows(t, rig.h.store.Pool())
			answer := rig.h.complete(rig.req)
			if !ran.Load() {
				t.Fatal("the GitHub stand-in served no request: the route read nothing of GitHub")
			}
			if err := failed.Load(); err != nil {
				t.Fatalf("begin the wait: %v", *err)
			}
			changed := testdb.ChangedTables(before, testdb.TableRows(t, rig.h.store.Pool()))
			taken := rig.handoffs.taken()
			t.Logf("answer %d %s; Dispatch took %q; GitHub served %q; changed %q", answer.Code, answer.Body.String(), taken, rig.github.serves(), changed)
			switch tc.code {
			case "":
				completion(t, answer)
				if want := []string{"POST /api/v1/issues/" + key + "/handoffs/implement"}; !slices.Equal(taken, want) {
					t.Fatalf("the taken completion sent Dispatch %q; want %q", taken, want)
				}
				return
			case "HANDOFF_JOIN_WAITING":
				refusal := joinWaitingRefusalOf(key)
				refusedSaying(t, answer, refusal.Status, refusal.Code, refusal.Message)
				if slices.Contains(changed, "processed_events") || slices.Contains(changed, "core_events") {
					t.Fatalf("the refused completion changed the rows of %q; want no processed_events and no core_events row: no fact of GitHub applied, the key unspent", changed)
				}
			default:
				if !strings.Contains(answer.Body.String(), `"code":"`+tc.code+`"`) {
					t.Fatalf("the completion answered %d %s; want %s", answer.Code, answer.Body.String(), tc.code)
				}
			}
			if len(taken) != 0 {
				t.Fatalf("the refused completion sent Dispatch %q; want nothing", taken)
			}
		})
	}
}

// The narrowed contract's consequence, in the real workflow (newWorkflowHandoffHarness): a pull
// request the route recorded from GitHub before a join wait began stands, and it does not stall the
// same completion once the join resolves. c's implementer's run is open and c waits for nothing at
// the route's read, and c's pull request #42 is open at the completion's commit against c's base.
// The route records #42 from its read (the opened it applies ahead of the completion,
// intake.PullRequestOpened.ForCompletion). At the route's next step before a fact's transaction
// (Options.AwaitStream), the first after #42's row exists, c's step begins to wait for its join,
// under the fact lock, its run left standing. The core refuses the completion 409
// HANDOFF_JOIN_WAITING, Dispatch takes no request, and #42's row stands.
//
// Then the join resolves (c's step waits for nothing again, under the fact lock) and the same
// completion is sent again, under a fresh grant; its key was left unspent, so it is judged again.
// On the plan that does not attest it is taken (200), its key spent (a core_events row), Dispatch
// takes exactly one handoff write, and #42 is still the one recorded pull request, open at head-c:
// the route's second read finds #42 recorded, and the workflow ignores an opened of a pull request
// it already records. On the plan that attests, the join gives c the base of its join branch
// (legion/LEGION-208.a), so the retry is first refused HANDOFF_PULL_REQUEST_BASE, naming that base,
// with no Dispatch request: the instruction a worker gets after a rejoin, not a stall. Once #42's
// base is set to it (GitHub moves updated_at for the edit), the same completion sent again is taken
// as on the other plan.
//
// The control: the join does not resolve, and the completion sent again is refused
// HANDOFF_JOIN_WAITING again, with no Dispatch request, so the retry is taken because the join
// ended, not because it was sent again.
func TestAPullRequestRecordedBeforeAJoinWaitDoesNotStallTheRetry(t *testing.T) {
	const key = "LEGION-208"
	for _, attests := range []bool{false, true} {
		plan := "a plan that does not attest"
		if attests {
			plan = "a plan that attests"
		}
		for _, resolves := range []bool{true, false} {
			name := plan + ", the join resolves"
			if !resolves {
				name = "control: " + plan + ", the join does not resolve"
			}
			t.Run(name, func(t *testing.T) {
				var rig joinWaitingRig
				var begun atomic.Bool
				var failed atomic.Pointer[error]
				rig = joinWaitingFixtureOn(t, key, true, attests, false, joinWaitingImplementer, func(o *Options) {
					o.AwaitStream = func(ctx context.Context, _ claim.Token) {
						if begun.Load() {
							return
						}
						rows, _, _, err := pullRequestRow(ctx, rig.h, 42)
						if err != nil {
							failed.Store(&err)
							return
						}
						if rows == 0 || !begun.CompareAndSwap(false, true) {
							return
						}
						if err := waitForJoinLeavingTheRun(rig.h, key); err != nil {
							failed.Store(&err)
						}
					}
				})
				rig.github.set(func(g *handoffGitHub) { g.pullState, g.pullHead, g.pullBase = "open", "head-c", "legion/LEGION-208" })
				refusal := joinWaitingRefusalOf(key)
				refusedSaying(t, rig.h.complete(rig.req), refusal.Status, refusal.Code, refusal.Message)
				if err := failed.Load(); err != nil {
					t.Fatalf("begin the wait: %v", *err)
				}
				if !begun.Load() {
					t.Fatal("the wait never began: no step of the route before a fact's transaction found #42 recorded")
				}
				ctx := context.Background()
				if rows, state, head, err := pullRequestRow(ctx, rig.h, 42); err != nil || rows != 1 {
					t.Fatalf("after the refusal the record holds %d rows of #42 (%s at %s, %v); want the one the read recorded before the wait began", rows, state, head, err)
				}
				if taken := rig.handoffs.taken(); len(taken) != 0 {
					t.Fatalf("the refused completion sent Dispatch %q; want nothing", taken)
				}
				if resolves {
					if err := endJoinWait(rig.h, key); err != nil {
						t.Fatal(err)
					}
				}
				again := rig.req
				again.GrantID = rig.worker.grant(t)
				before := testdb.TableRows(t, rig.h.store.Pool())
				answer := rig.h.complete(again)
				if resolves && attests {
					const joinBase = "legion/LEGION-208.a"
					t.Logf("the retry before #42's base is set answered %d %s", answer.Code, answer.Body.String())
					if !strings.Contains(answer.Body.String(), `"code":"HANDOFF_PULL_REQUEST_BASE"`) || !strings.Contains(answer.Body.String(), joinBase) {
						t.Fatalf("the retry answered %d %s; want HANDOFF_PULL_REQUEST_BASE naming c's join base %s", answer.Code, answer.Body.String(), joinBase)
					}
					if taken := rig.handoffs.taken(); len(taken) != 0 {
						t.Fatalf("the retry refused for its base sent Dispatch %q; want nothing", taken)
					}
					rig.github.set(func(g *handoffGitHub) { g.pullBase, g.pullUpdatedAt = joinBase, g.pullUpdatedAt.Add(time.Hour) })
					again.GrantID = rig.worker.grant(t)
					before = testdb.TableRows(t, rig.h.store.Pool())
					answer = rig.h.complete(again)
				}
				changed := testdb.ChangedTables(before, testdb.TableRows(t, rig.h.store.Pool()))
				taken := rig.handoffs.taken()
				rows, state, head, err := pullRequestRow(ctx, rig.h, 42)
				t.Logf("the retry answered %d %s; Dispatch took %q; changed %q; #42: %d rows, %s at %s", answer.Code, answer.Body.String(), taken, changed, rows, state, head)
				if err != nil {
					t.Fatal(err)
				}
				if !resolves {
					refusedSaying(t, answer, refusal.Status, refusal.Code, refusal.Message)
					if len(taken) != 0 {
						t.Fatalf("the retry refused again sent Dispatch %q; want nothing", taken)
					}
					return
				}
				completion(t, answer)
				if !slices.Contains(changed, "core_events") {
					t.Fatalf("the taken retry changed the rows of %q; want core_events among them, its key spent", changed)
				}
				if want := []string{"POST /api/v1/issues/" + key + "/handoffs/implement"}; !slices.Equal(taken, want) {
					t.Fatalf("the taken retry sent Dispatch %q in all; want %q", taken, want)
				}
				if rows != 1 || state != "open" || head != "head-c" {
					t.Fatalf("after the taken retry the record holds %d rows of #42, %q at %q; want the one, open at head-c", rows, state, head)
				}
			})
		}
	}
}
