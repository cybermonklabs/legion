package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	startsRoot  = "LEGION-720"
	startsChild = "LEGION-721"
	startsDoc   = "artifact-720"
)

func startsStanding() dispatch.Approval {
	return dispatch.Approval{IssueKey: startsRoot, State: "approved", Version: new(3), LatestVersion: 4, DigestOwed: new(false),
		CurrentSHA256: new(fixtureDigest), By: dispatch.Actor{Kind: "user", ID: "alice"}}
}

func startsNotStanding() dispatch.Approval {
	return dispatch.Approval{IssueKey: startsRoot, State: "approved", Version: new(3), LatestVersion: 5, DigestOwed: new(true),
		By: dispatch.Actor{Kind: "user", ID: "alice"}}
}

type standingDispatch struct {
	dispatch.Client
	t testing.TB
}

func (standingDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{State: "approved", DigestOwed: new(false), By: dispatch.Actor{Kind: "user", ID: "alice"}}, nil
}

func (d standingDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "standingDispatch", key, id)
}

type startsDispatch struct {
	dispatch.Client
	mu     sync.Mutex
	read   int
	answer func(ctx context.Context, artifactID string) (dispatch.Approval, error)
	t      testing.TB
}

func (d *startsDispatch) Approval(ctx context.Context, artifactID string) (dispatch.Approval, error) {
	d.mu.Lock()
	d.read++
	answer := d.answer
	d.mu.Unlock()
	return answer(ctx, artifactID)
}

func (d *startsDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "startsDispatch", key, id)
}

func (d *startsDispatch) reads() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.read
}

func (d *startsDispatch) answers(approval dispatch.Approval) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answer = func(context.Context, string) (dispatch.Approval, error) { return approval, nil }
}

type startsRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	records record.Store
	client  *startsDispatch
	runner  *outbox
	sup     *supervisor
	rt      *fake.Runtime
	trees   *store.Store
	logs    *syncBuffer
	clock   time.Time
}

func newStartsRig(t *testing.T, steps []record.DesignStep, gate *record.DesignGate) *startsRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	r := &startsRig{t: t, ctx: context.Background(), pool: pool, records: records, client: &startsDispatch{}, sup: sup, rt: rt,
		trees: outboxTreeStore(t, pool, startsRoot), logs: &syncBuffer{}, clock: time.Now().UTC()}
	r.client.answers(startsStanding())
	r.runner = &outbox{log: jsonLogger(r.logs), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, dispatch: r.client,
		trees: r.trees, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), gatedSteps: steps, notices: &holderPublisher{},
		now: func() time.Time { return r.clock },
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return r.clock },
	}
	parent := startsRoot
	for _, issue := range []record.Issue{
		{Key: startsRoot, Tree: startsRoot, Rank: "U"},
		{Key: startsChild, Tree: startsRoot, Parent: &parent, Rank: "V"},
	} {
		issue.Repo, issue.DefaultBranch, issue.GitHubRepo, issue.Project = "acme/widgets", "main", "acme/widgets", "LEGION"
		issue.Title, issue.Phase, issue.Generation, issue.Status = issue.Key, phase.Planning, 1, "in_progress"
		putOutboxIssue(t, pool, records, issue)
	}
	if gate != nil {
		putOutboxGate(t, pool, records, *gate)
	}
	putOutboxTold(t, pool, records, startsRoot, map[record.DesignStep]int{record.DesignStepSpec: 4})
	return r
}

func startsGate() *record.DesignGate {
	return &record.DesignGate{Issue: startsRoot, Step: record.DesignStepSpec, ArtifactID: startsDoc, LatestVersion: 4, ApprovedVersion: new(4),
		ApprovedMark: record.EventMark{Seq: 7, At: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)}}
}

func closedGate() *record.DesignGate {
	gate := startsGate()
	gate.LatestVersion = 5
	return gate
}

func (r *startsRig) moves(key string, at phase.Phase, role claim.Role, from phase.Phase) {
	r.t.Helper()
	issue := *readIssue(r.t, r.pool, key)
	issue.Phase = at
	putOutboxIssue(r.t, r.pool, r.records, issue)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role}); err != nil {
			return err
		}
		_, err := recordtest.SeedEntry(ctx, tx, r.records, key, role, record.RunEntry{Entry: 1, Task: "Work it.", From: from}, r.clock)
		return err
	}); err != nil {
		r.t.Fatalf("record the %s row of %s: %v", role, key, err)
	}
}

func phaseStart(role claim.Role, at phase.Phase) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: startsRoot, Role: role, Generation: 1, Phase: at, Entry: 1, Task: "Work it."}
}

func (r *startsRig) firstPhase(key string) record.SuperviseRequest {
	r.moves(key, phase.Planning, claim.RolePlanner, phase.Admitted)
	return phaseStart(claim.RolePlanner, phase.Planning)
}

func (r *startsRig) merger() record.SuperviseRequest {
	issue := *readIssue(r.t, r.pool, startsRoot)
	issue.Phase, issue.Status = phase.Merging, "retro"
	putOutboxIssue(r.t, r.pool, r.records, issue)
	return record.SuperviseRequest{Op: "start", Tree: startsRoot, Role: claim.RoleMerger, Generation: 1, Phase: phase.Merging, Task: "Merge it."}
}

func (r *startsRig) execute(key string, start record.SuperviseRequest) error {
	r.t.Helper()
	return r.runner.execute(r.ctx, mustOutboxRow(r.t, key, start, r.clock))
}

func (r *startsRig) spawns() int { return len(r.rt.CallsOf("Spawn")) }

func (r *startsRig) seeds() []record.GateSeed {
	r.t.Helper()
	return gateSeedsOf(r.t, r.pool, startsRoot)
}

func (r *startsRig) queuedMerger() *supervise.Machine {
	r.t.Helper()
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: mustClaimToken(r.t, startsRoot, claim.RoleMerger),
		Project: "legion", Tree: startsRoot, Issue: startsRoot, Role: claim.RoleMerger, Generation: 1, ServingGeneration: 1,
		State:   supervise.StateQueued,
		Session: "ses-merger", SessionFile: r.t.TempDir() + "/session.jsonl"})
	if err != nil {
		r.t.Fatalf("create the queued merger's claim: %v", err)
	}
	if _, err := r.trees.PutClaim(r.ctx, machine.Claim()); err != nil {
		r.t.Fatalf("record the queued merger's claim: %v", err)
	}
	return machine
}

func TestHashGateStartsConfirmWithDispatch(t *testing.T) {
	t.Parallel()
	steps := config.DesignGateRootIssues.Steps()
	type kind struct {
		name  string
		run   func(r *startsRig) error
		acted func(r *startsRig) bool
	}
	spawned := func(r *startsRig) bool { return r.spawns() == 1 }
	kinds := []kind{
		{name: "the root's first phase", run: func(r *startsRig) error { return r.execute(startsRoot, r.firstPhase(startsRoot)) }, acted: spawned},
		{name: "a child's first phase", run: func(r *startsRig) error { return r.execute(startsChild, r.firstPhase(startsChild)) }, acted: spawned},
		{name: "a merger's start", run: func(r *startsRig) error { return r.execute(startsRoot, r.merger()) }, acted: spawned},
	}
	for _, k := range kinds {
		t.Run(k.name+" acts once Dispatch shows the approval standing", func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, steps, startsGate())
			err := k.run(r)
			if err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start = %v, want it let through", err)
			}
			if !k.acted(r) || r.client.reads() != 1 || len(r.seeds()) != 0 {
				t.Fatalf("acted = %t, reads = %d, seeds = %v (%v); want it acted on one read and no seed", k.acted(r), r.client.reads(), r.seeds(), err)
			}
		})
		t.Run(k.name+" waits while the approval does not stand, and seeds the step once", func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, steps, startsGate())
			r.client.answers(startsNotStanding())
			want := []record.GateSeed{{ArtifactID: startsDoc, Step: record.DesignStepSpec, Version: 4, Generation: 1}}
			for try := 1; try <= 2; try++ {
				r.clock = r.clock.Add(time.Minute)
				if err := k.run(r); !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), startsDoc) {
					t.Fatalf("try %d: the start = %v, want it held (wait.ErrWaiting) naming the document", try, err)
				}
				if k.acted(r) || r.client.reads() != try {
					t.Fatalf("try %d: acted = %t, reads = %d; want it held after %d reads", try, k.acted(r), r.client.reads(), try)
				}
				if got := r.seeds(); len(got) != 1 || got[0] != want[0] {
					t.Fatalf("try %d: gate seeds = %+v, want the one seed of the step %+v", try, got, want)
				}
			}
			if lines := loggedLines(t, r.logs.String(), "Dispatch does not show the approval of a gated step standing"); len(lines) != 2 || lines[0]["step"] != "spec" {
				t.Fatalf("the hold's log lines = %v, want one per try naming the step", lines)
			}
		})
		for _, tc := range []struct {
			mode      string
			hash      bool
			lag       bool
			retracted bool
		}{
			{mode: "current Dispatch"},
			{mode: "Dispatch with a digest verdict", hash: true},
			{mode: "Dispatch with a digest verdict before intake catches up", hash: true, lag: true},
			{mode: "Dispatch with a digest verdict after the reopened ask was retracted", hash: true, retracted: true},
			{mode: "Dispatch with a digest verdict after retraction before intake catches up", hash: true, lag: true, retracted: true},
		} {
			t.Run(k.name+" after a take-back from "+tc.mode, func(t *testing.T) {
				t.Parallel()
				gate := startsGate()
				gate.EverOpened = true
				if tc.hash {
					gate.Verdict = &record.GateVerdict{Version: gate.LatestVersion, Current: true, Digest: fixtureDigest, Mark: gate.ApprovedMark}
					gate.ToldOpen = new(true)
				}
				r := newStartsRig(t, steps, gate)
				client := newSeedDispatch(t)
				client.issues[startsRoot] = dispatch.Issue{Key: startsRoot, Status: "in_progress", LastSeq: 9}
				r.runner.dispatch = client
				engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps},
					quietLogger(), workflowtest.Core)
				r.runner.handlers = []intake.Handler{engine}

				approval := map[string]any{"state": "awaiting", "latest_version": gate.LatestVersion, "ask_id": "ask-spec", "waiting_on": "human"}
				if tc.hash {
					approval["digest_owed"], approval["current_sha256"] = false, fixtureDigest
				}
				serveApproval := func() {
					t.Helper()
					body, err := json.Marshal(map[string]any{"issue_key": startsRoot, "approval": approval})
					if err != nil {
						t.Fatal(err)
					}
					client.answer(startsDoc, body)
				}
				serveApproval()
				takeBack := approvalTakeBack(startsDoc, gate.ApprovedMark.At, 9)
				takeBack.Key = startsRoot
				if !tc.lag {
					applyFact(t, r.pool, "dispatch", "take-back-before-start", takeBack, engine)
				}
				applyRetraction := func() {
					t.Helper()
					applyFact(t, r.pool, "dispatch", "retract-the-reopened-ask", intake.DispatchAskClosed{
						Key: startsRoot, Ask: takeBack.Ask, Kind: takeBack.Kind, Artifact: startsDoc, State: "retracted",
						Actor: dispatch.Actor{Kind: "user", ID: "alice"},
						Mark:  record.EventMark{Seq: 10, At: takeBack.Mark.At.Add(time.Minute)}}, engine)
				}

				read := func() record.DesignGate {
					t.Helper()
					snapshot, err := r.runner.readGateSnapshot(r.ctx, *readIssue(t, r.pool, startsRoot), true)
					if err != nil {
						t.Fatal(err)
					}
					return snapshot.gates[record.DesignStepSpec]
				}
				before := read()
				if !record.GateOpen(before) {
					t.Fatalf("the gate was closed before the queued seed ran: %+v", before)
				}
				if err := k.run(r); !errors.Is(err, wait.ErrWaiting) || k.acted(r) {
					t.Fatalf("a start after take-back acted = %t, error = %v; want it waiting on Dispatch", k.acted(r), err)
				}
				seeds := r.seeds()
				if len(seeds) != 1 || seeds[0].ArtifactID != startsDoc {
					t.Fatalf("the held start queued %+v, want a seed of %s", seeds, startsDoc)
				}
				if tc.retracted {
					approval["state"] = "draft"
					delete(approval, "ask_id")
					delete(approval, "waiting_on")
					client.issues[startsRoot] = dispatch.Issue{Key: startsRoot, Status: "in_progress", LastSeq: 10}
					serveApproval()
					if !tc.lag {
						applyRetraction()
					}
				}
				if err := r.runner.execute(r.ctx, mustOutboxRow(t, startsRoot, seeds[0], r.clock)); err != nil {
					t.Fatalf("run the queued seed: %v", err)
				}
				if after := read(); !reflect.DeepEqual(after, before) {
					t.Errorf("the seed after take-back changed the recorded gate: before %+v, after %+v", before, after)
				}
				if tc.lag {
					applyFact(t, r.pool, "dispatch", "take-back-after-seed", takeBack, engine)
					if tc.retracted {
						applyRetraction()
					}
					if after := read(); !reflect.DeepEqual(after, before) {
						t.Errorf("applying the delayed take-back changed the recorded gate: before %+v, after %+v", before, after)
					}
				}
			})
		}
		t.Run(k.name+" waits on a closed record with no read", func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, steps, closedGate())
			if err := k.run(r); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start = %v, want it held (wait.ErrWaiting)", err)
			}
			if k.acted(r) || r.client.reads() != 0 || len(r.seeds()) != 0 {
				t.Fatalf("acted = %t, reads = %d, seeds = %v; want it held with no read, though Dispatch shows the approval standing", k.acted(r), r.client.reads(), r.seeds())
			}
		})
	}

	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		closed  bool
		bound   time.Duration
		reason  string
	}{
		{name: "a read that fails", closed: true, reason: "connect"},
		{name: "a read that times out", handler: func(w http.ResponseWriter, req *http.Request) { <-req.Context().Done() },
			bound: 50 * time.Millisecond, reason: "deadline exceeded"},
		{name: "a read answered 5xx", handler: func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
		}, reason: "upstream unavailable"},
		{name: "a read answered 404", handler: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"code":"ARTIFACT_NOT_FOUND","error":"artifact not found"}`)
		}, reason: "ARTIFACT_NOT_FOUND"},
		{name: "a read answered with no document", handler: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html>a sign-in page</html>")
		}, reason: "decode"},
	} {
		t.Run(tc.name+" holds a merger's start on its backoff", func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, steps, startsGate())
			var baseURL string
			if tc.closed {
				baseURL = "http://" + testport.Refused(t)
			} else {
				server := httptest.NewServer(tc.handler)
				t.Cleanup(server.Close)
				baseURL = server.URL
			}
			client := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport("dispatch-token", nil))
			r.client.answer = func(ctx context.Context, artifactID string) (dispatch.Approval, error) {
				if tc.bound > 0 {
					bounded, cancel := context.WithTimeout(ctx, tc.bound)
					defer cancel()
					ctx = bounded
				}
				return client.Approval(ctx, artifactID)
			}
			row := mustOutboxRow(t, startsRoot, r.merger(), r.clock.Add(-time.Minute))
			enqueueOutbox(t, r.pool, r.records, row)
			if err := r.runner.RunOnce(r.ctx); err != nil {
				t.Fatalf("drain the merger's start: %v", err)
			}
			var attempts int
			var next time.Time
			var last string
			if err := r.pool.QueryRow(r.ctx, `select attempts, next_at, last_error from outbox where kind = $1 and issue = $2`,
				string(record.OutboxKindSupervise), startsRoot).Scan(&attempts, &next, &last); err != nil {
				t.Fatalf("read the merger's start after the drain: %v", err)
			}
			if attempts != 1 || !next.After(r.clock) || !strings.Contains(last, tc.reason) {
				t.Fatalf("the start after the drain = %d attempts, next at %s (now %s), last error %q; want it retried on its backoff naming %q",
					attempts, next, r.clock, last, tc.reason)
			}
			failed := loggedLines(t, r.logs.String(), "outbox row failed")
			if len(failed) != 1 || !strings.Contains(fmt.Sprint(failed[0]["error"]), tc.reason) || !strings.Contains(fmt.Sprint(failed[0]["error"]), startsDoc) {
				t.Fatalf("the failure's log lines = %v, want one naming the document and %q", failed, tc.reason)
			}
			if r.spawns() != 0 || r.client.reads() != 1 || len(r.seeds()) != 0 {
				t.Fatalf("spawns = %d, reads = %d, seeds = %v; want nothing spawned or seeded on one read", r.spawns(), r.client.reads(), r.seeds())
			}
		})
	}

	for _, tc := range []struct {
		name string
		gate func() *record.DesignGate
	}{
		{name: "a step open on a basis", gate: func() *record.DesignGate {
			unapproved := startsGate()
			unapproved.ApprovedVersion, unapproved.ApprovedMark = nil, record.EventMark{}
			opened := record.OpenOnBasis(*unapproved, record.GateBasis{Issue: "LEGION-100", ArtifactID: "artifact-100", Version: 5,
				Approval: record.EventMark{Seq: 40, At: time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)}, Approver: "user:alice",
				Serves: []string{"dispatch://LEGION-100/spec#b-p2@v5"}, Reason: "The checks serve P2.", Session: "ses-architect",
				RegisteredAt: time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)})
			return &opened
		}},
		{name: "a carried copy", gate: func() *record.DesignGate {
			copied := startsGate()
			copied.Carried = true
			return copied
		}},
	} {
		t.Run(tc.name+" is not read", func(t *testing.T) {
			t.Parallel()
			gate := tc.gate()
			if !record.GateOpen(*gate) {
				t.Fatalf("the case's gate %+v reads closed, want it open on the record", gate)
			}
			r := newStartsRig(t, steps, gate)
			r.client.answers(startsNotStanding())
			if err := r.execute(startsRoot, r.merger()); err != nil {
				t.Fatalf("the merger's start = %v, want it run", err)
			}
			if r.spawns() != 1 || r.client.reads() != 0 {
				t.Fatalf("spawns = %d, reads = %d; want the merger started with no read", r.spawns(), r.client.reads())
			}
		})
	}

	t.Run("an unflagged carried copy is passed over", func(t *testing.T) {
		t.Parallel()
		r := newStartsRig(t, steps, startsGate())
		old := startsNotStanding()
		old.IssueKey = "LEGION-100"
		r.client.answers(old)
		if err := r.execute(startsRoot, r.firstPhase(startsRoot)); err != nil {
			t.Fatalf("the first phase's start = %v, want it run", err)
		}
		if r.spawns() != 1 || r.client.reads() != 1 || len(r.seeds()) != 0 {
			t.Fatalf("spawns = %d, reads = %d, seeds = %v; want it started on one read and nothing seeded", r.spawns(), r.client.reads(), r.seeds())
		}
		if lines := loggedLines(t, r.logs.String(), "whose document Dispatch names on another issue"); len(lines) != 1 || lines[0]["document_issue"] != "LEGION-100" {
			t.Fatalf("the pass-over's log lines = %v, want one naming LEGION-100", lines)
		}
	})

	for _, tc := range []struct {
		name string
		gate *record.DesignGate
		held bool
	}{
		{name: "open", gate: startsGate()},
		{name: "closed", gate: closedGate(), held: true},
	} {
		t.Run("a merger's news-only start on a record "+tc.name+" reads the record alone", func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, steps, tc.gate)
			r.client.answers(startsNotStanding())
			start := r.merger()
			start.Task, start.News = "", true
			r.queuedMerger()
			err := r.execute(startsRoot, start)
			if held := errors.Is(err, wait.ErrWaiting); held != tc.held || (err != nil && !held) {
				t.Fatalf("the news-only start = %v, want held %t", err, tc.held)
			}
			if r.client.reads() != 0 || len(r.seeds()) != 0 {
				t.Fatalf("reads = %d, seeds = %v; want no read of Dispatch", r.client.reads(), r.seeds())
			}
		})
	}

	for _, tc := range []struct {
		name  string
		key   string
		start func(r *startsRig) record.SuperviseRequest
	}{
		{name: "a later phase's start", key: startsRoot, start: func(r *startsRig) record.SuperviseRequest {
			r.moves(startsRoot, phase.Implementing, claim.RoleImplementer, phase.Planning)
			return phaseStart(claim.RoleImplementer, phase.Implementing)
		}},
		{name: "a held retry of the first phase", key: startsRoot, start: func(r *startsRig) record.SuperviseRequest {
			start := r.firstPhase(startsRoot)
			start.ResendEntry = true
			return start
		}},
		{name: "a re-admitted mid-phase member's start", key: startsChild, start: func(r *startsRig) record.SuperviseRequest {
			r.moves(startsChild, phase.Planning, claim.RolePlanner, "")
			return phaseStart(claim.RolePlanner, phase.Planning)
		}},
		{name: "a return from awaiting_children", key: startsRoot, start: func(r *startsRig) record.SuperviseRequest {
			r.moves(startsRoot, phase.Implementing, claim.RoleImplementer, phase.AwaitingChildren)
			return phaseStart(claim.RoleImplementer, phase.Implementing)
		}},
	} {
		t.Run(tc.name+" reads nothing", func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, steps, startsGate())
			r.client.answers(startsNotStanding())
			if err := r.execute(tc.key, tc.start(r)); err != nil {
				t.Fatalf("the start = %v, want it run", err)
			}
			if r.spawns() != 1 || r.client.reads() != 0 {
				t.Fatalf("spawns = %d, reads = %d; want it started with no read", r.spawns(), r.client.reads())
			}
		})
	}
	for _, tc := range []struct {
		name  string
		steps []record.DesignStep
		gate  *record.DesignGate
	}{
		{name: "a tree with no gate row", steps: steps},
		{name: "a deployment that gates no step", steps: config.DesignGateOff.Steps(), gate: startsGate()},
	} {
		t.Run(tc.name+" reads nothing", func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, tc.steps, tc.gate)
			r.client.answers(startsNotStanding())
			if err := r.execute(startsRoot, r.firstPhase(startsRoot)); err != nil {
				t.Fatalf("the first phase's start = %v, want it run", err)
			}
			if err := r.execute(startsRoot, r.merger()); err != nil {
				t.Fatalf("the merger's start = %v, want it run", err)
			}
			if r.spawns() != 2 || r.client.reads() != 0 {
				t.Fatalf("spawns = %d, reads = %d; want both started with no read", r.spawns(), r.client.reads())
			}
		})
	}
}
