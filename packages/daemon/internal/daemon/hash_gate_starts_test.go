package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The tree of TestHashGateStartsConfirmWithDispatch: a root gated on its spec, which the record
// holds approved at its latest version 4, and a child of it.
const (
	startsRoot  = "LEGION-720"
	startsChild = "LEGION-721"
	startsDoc   = "artifact-720"
)

// startsStanding is Dispatch's approval of the root's spec standing for its latest version with a
// Dispatch that sends the hash gate's fields: a person's approval of version 3, current for
// version 4.
func startsStanding() dispatch.Approval {
	return dispatch.Approval{IssueKey: startsRoot, State: "approved", Version: new(3), LatestVersion: 4, DigestOwed: new(false),
		CurrentSHA256: new(fixtureDigest), By: dispatch.Actor{Kind: "user", ID: "alice"}}
}

// startsNotStanding is that approval once a version 5 is written whose digest Dispatch still owes:
// Dispatch shows the approval, but it does not stand for the latest version (Stands).
func startsNotStanding() dispatch.Approval {
	return dispatch.Approval{IssueKey: startsRoot, State: "approved", Version: new(3), LatestVersion: 5, DigestOwed: new(true),
		By: dispatch.Actor{Kind: "user", ID: "alice"}}
}

// standingDispatch is a Dispatch that shows every document's approval standing for its latest
// version (dispatch.Approval.Stands), serves no stored Dispatch event, so a read-back through it
// fails t (IssueEvent), which a rig that hands the fake to a consumer sets, and reaches the nil
// Client it embeds for every other call: the read before each start the design gate holds
// (designGateStandsInDispatch), for a test whose gate is the record's alone. It is no gate seed's
// answer: it names no version.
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

// startsDispatch is a Dispatch that answers each document's approval with answer and counts the
// reads. It serves no stored Dispatch event, so a read-back through it fails t (IssueEvent), which a
// rig that hands the fake to a consumer sets. Every other call reaches the nil Client it embeds: a
// start reads nothing else of it.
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

// reads is how many approval reads the fake has answered.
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
		provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		},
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
	// The holders took version 4, so a merger's start is owed no news.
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
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, Entry: 1, EntryFrom: from, EntryTask: "Work it.",
			EntryRaisedAt: r.clock})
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

func (r *startsRig) released(role claim.Role) *supervise.Machine {
	r.t.Helper()
	if role == claim.RoleMerger {
		return releasedMergerOf(r.t, r.sup, r.trees, startsRoot, 0)
	}
	machine, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: mustClaimToken(r.t, startsRoot, role), Project: "legion", Tree: startsRoot,
		Issue: startsRoot, Role: role, Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended,
		SuspendedBy: supervise.SuspendedByReleased, Session: "ses-" + string(role), SessionFile: r.t.TempDir() + "/session.jsonl"}, "")
	if err != nil {
		r.t.Fatalf("create the released %s's claim: %v", role, err)
	}
	if err := r.trees.PutClaim(r.ctx, machine.Claim()); err != nil {
		r.t.Fatalf("record the released %s's claim: %v", role, err)
	}
	return machine
}

// releasedMergerOn records the merger's phases row of the root on entry and creates the root's
// released merger (releasedMergerOf), whose claim took and retired the task of entry served of
// the issue's run: whether that merger is at work is workflow.MergerAtWork over the two.
func (r *startsRig) releasedMergerOn(entry, served int64) *supervise.Machine {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: startsRoot, Role: claim.RoleMerger, Entry: entry, EntryTask: "Merge it.",
			EntryRaisedAt: r.clock})
	}); err != nil {
		r.t.Fatalf("record the merger's row of %s: %v", startsRoot, err)
	}
	return releasedMergerOf(r.t, r.sup, r.trees, startsRoot, served)
}

// releasedMergerOf creates the merger's claim on issue as an idle release left it: suspended with
// the source `released`, its session intact, and nothing but a wake to bring its pod back. The last
// task it took and retired is that of entry served of the issue's run, none where served is 0
// (supervise.Claim.ServedEntry). The claim's row goes into trees too, the store the runner reads,
// as a daemon's supervisor writes the row of every claim it holds (supervisor.Create,
// store.Store.AdmitClaim): a delivery wake takes nothing for a claim the record holds no row of
// (store.Store.TakeDeliveryWake), and the rig's supervisor writes its claims to a store of its own
// (outboxClaimStore).
func releasedMergerOf(t *testing.T, sup *supervisor, trees *store.Store, issue string, served int64) *supervise.Machine {
	t.Helper()
	machine, _, err := sup.Create(context.Background(), supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleMerger),
		Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleMerger, Generation: 1, ServingGeneration: 1,
		GivenEntry: served, ServedEntry: served, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
		Session: "ses-merger", SessionFile: t.TempDir() + "/session.jsonl"}, "")
	if err != nil {
		t.Fatalf("create the released merger's claim on %s: %v", issue, err)
	}
	if held := machine.Claim(); !held.Released() {
		t.Fatalf("the merger of %s is %s by %s, want it released", issue, held.State, held.SuspendedBy)
	}
	if err := trees.PutClaim(context.Background(), machine.Claim()); err != nil {
		t.Fatalf("record the released merger's claim on %s: %v", issue, err)
	}
	return machine
}

func (r *startsRig) heldWake(role claim.Role) error {
	r.t.Helper()
	const number, head = 42, "head"
	removal := mustOutboxRow(r.t, startsRoot, record.MergeQueueRemoval{Number: number, Head: head}, r.clock)
	if role == claim.RoleMerger {
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: startsRoot,
				Repo: "acme/widgets", Number: number, Branch: "legion/" + startsRoot, HeadSHA: head, Failing: []string{}})
		}); err != nil {
			r.t.Fatalf("record the open pull request of %s: %v", startsRoot, err)
		}
		return r.runner.execute(r.ctx, removal)
	}
	return r.runner.deliverHeld(r.ctx, removal, heldMessage{issue: *readIssue(r.t, r.pool, startsRoot), token: mustClaimToken(r.t, startsRoot, role),
		role: role, what: "the held message of " + startsRoot, message: "a held message", claimEnded: "ended", delivered: "delivered"})
}

// Before each start the design gate holds, the daemon reads Dispatch for each document the tree is
// gated on (R4 of dispatch://INFRA-6065): a member's first phase, the root's or a child's, and
// every row of a merger that is not at work, its start and a held message that would wake it
// among them. The record is read first: a gate it holds closed holds the start with no read, and
// a read never opens it. Where the record shows the gate open, the start acts only once Dispatch
// shows each approval standing (dispatch.Approval.Stands); otherwise it waits and queues one gate
// seed of the step, which a second try does not queue again. A read that fails holds the start on
// its backoff, logged with the reason. A step on an ancestor's basis and a carried copy are not
// read, and a copy an older daemon carried unmarked is passed over on Dispatch naming its document
// on another issue. A merger already at work, whose start carries news alone, reads the record
// alone, and no other start reads Dispatch: a later phase, a held retry of a first phase, a
// re-admitted mid-phase member, a return from awaiting_children, a held wake of another role, and
// a held message to a released merger at work, which goes on (it reads no gate, on the record or
// in Dispatch). A tree with no gate row, and a deployment that gates no step, read nothing. Each
// case counts the fake's reads.
func TestHashGateStartsConfirmWithDispatch(t *testing.T) {
	t.Parallel()
	steps := config.DesignGateRootIssues.Steps()
	type kind struct {
		name string
		// run makes the start of the kind ready on r and runs it once.
		run func(r *startsRig) error
	}
	kinds := []kind{
		{name: "the root's first phase", run: func(r *startsRig) error { return r.execute(startsRoot, r.firstPhase(startsRoot)) }},
		{name: "a child's first phase", run: func(r *startsRig) error { return r.execute(startsChild, r.firstPhase(startsChild)) }},
		{name: "a merger's start", run: func(r *startsRig) error { return r.execute(startsRoot, r.merger()) }},
	}
	// A held message to a released merger at work (workflow.MergerAtWork; it served entry 1,
	// the entry its phases row names): the gate holds nothing of it, so the message wakes the merger
	// on a gate Dispatch does not show standing and on a closed record, with no read of Dispatch.
	// Its negative control is deliveryWake calling mergerWaitsForTheDesignGate for every released
	// merger, which holds a released merger at work for the gate as well. A held message to a
	// released merger that is not at work, whose issue moved back out of merging and entered it
	// again (it served entry 1, and its phases row stands on entry 2), reads the gate as every row
	// of such a merger does (mergerWaitsForTheDesignGate): it wakes nothing, and waits on one read
	// of Dispatch, which seeds the step, where the record shows the gate open, and on the record
	// alone where it holds the gate closed.
	for _, gate := range []struct {
		name string
		gate *record.DesignGate
		// reads is how often a held message to a merger not at work reads Dispatch, and the seeds
		// it queues.
		reads int
	}{{name: "Dispatch shows no approval standing", gate: startsGate(), reads: 1}, {name: "the record holds the gate closed", gate: closedGate()}} {
		t.Run("a held message to a released merger at work reads no gate where "+gate.name, func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, steps, gate.gate)
			r.client.answers(startsNotStanding())
			r.merger()
			machine := r.releasedMergerOn(1, 1)
			if err := r.heldWake(claim.RoleMerger); err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the held message = %v, want the merger woken", err)
			}
			if machine.Claim().Released() || r.client.reads() != 0 || len(r.seeds()) != 0 {
				t.Fatalf("released = %t, reads = %d, seeds = %v; want the merger woken with no read",
					machine.Claim().Released(), r.client.reads(), r.seeds())
			}
		})
		t.Run("a held message to a released merger not at work waits where "+gate.name, func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, steps, gate.gate)
			r.client.answers(startsNotStanding())
			r.merger()
			machine := r.releasedMergerOn(2, 1)
			err := r.heldWake(claim.RoleMerger)
			if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "does not wake the released merger") {
				t.Fatalf("the held message = %v, want it waiting for the gate before it wakes the merger", err)
			}
			if !machine.Claim().Released() || r.client.reads() != gate.reads || len(r.seeds()) != gate.reads {
				t.Fatalf("released = %t, reads = %d, seeds = %v; want the merger left released, on %d reads and as many seeds",
					machine.Claim().Released(), r.client.reads(), r.seeds(), gate.reads)
			}
		})
	}
	for _, k := range kinds {
		t.Run(k.name+" acts once Dispatch shows the approval standing", func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, steps, startsGate())
			err := k.run(r)
			if err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start = %v, want it let through", err)
			}
			if r.spawns() != 1 || r.client.reads() != 1 || len(r.seeds()) != 0 {
				t.Fatalf("spawns = %d, reads = %d, seeds = %v (%v); want it acted on one read and no seed", r.spawns(), r.client.reads(), r.seeds(), err)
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
				if r.spawns() != 0 || r.client.reads() != try {
					t.Fatalf("try %d: spawns = %d, reads = %d; want it held after %d reads", try, r.spawns(), r.client.reads(), try)
				}
				if got := r.seeds(); len(got) != 1 || got[0] != want[0] {
					t.Fatalf("try %d: gate seeds = %+v, want the one seed of the step %+v", try, got, want)
				}
			}
			if lines := loggedLines(t, r.logs.String(), "Dispatch does not show the approval of a gated step standing"); len(lines) != 2 || lines[0]["step"] != "spec" {
				t.Fatalf("the hold's log lines = %v, want one per try naming the step", lines)
			}
		})
		t.Run(k.name+" waits on a closed record with no read", func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, steps, closedGate())
			if err := k.run(r); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start = %v, want it held (wait.ErrWaiting)", err)
			}
			if r.spawns() != 0 || r.client.reads() != 0 || len(r.seeds()) != 0 {
				t.Fatalf("spawns = %d, reads = %d, seeds = %v; want it held with no read, though Dispatch shows the approval standing", r.spawns(), r.client.reads(), r.seeds())
			}
		})
	}

	rootStarts := []struct {
		name  string
		start func(*startsRig) record.SuperviseRequest
	}{
		{"a first phase", func(r *startsRig) record.SuperviseRequest { return r.firstPhase(startsRoot) }},
		{"a merger", (*startsRig).merger},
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
		for _, start := range rootStarts {
			t.Run(tc.name+" holds "+start.name+"'s start on its backoff", func(t *testing.T) {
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
				client := dispatch.New(baseURL, dispatch.BearerTransport("dispatch-token", nil))
				r.client.answer = func(ctx context.Context, artifactID string) (dispatch.Approval, error) {
					if tc.bound > 0 {
						bounded, cancel := context.WithTimeout(ctx, tc.bound)
						defer cancel()
						ctx = bounded
					}
					return client.Approval(ctx, artifactID)
				}
				row := mustOutboxRow(t, startsRoot, start.start(r), r.clock.Add(-time.Minute))
				enqueueOutbox(t, r.pool, r.records, row)
				if err := r.runner.RunOnce(r.ctx); err != nil {
					t.Fatalf("drain %s's start: %v", start.name, err)
				}
				var attempts int
				var next time.Time
				var last string
				if err := r.pool.QueryRow(r.ctx, `select attempts, next_at, last_error from outbox where kind = $1 and issue = $2`,
					string(record.OutboxKindSupervise), startsRoot).Scan(&attempts, &next, &last); err != nil {
					t.Fatalf("read %s's start after the drain: %v", start.name, err)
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
		for _, start := range rootStarts {
			t.Run(tc.name+" is not read before "+start.name+"'s start", func(t *testing.T) {
				t.Parallel()
				gate := tc.gate()
				if !record.GateOpen(*gate) {
					t.Fatalf("the case's gate %+v reads closed, want it open on the record", gate)
				}
				r := newStartsRig(t, steps, gate)
				r.client.answers(startsNotStanding())
				if err := r.execute(startsRoot, start.start(r)); err != nil {
					t.Fatalf("%s's start = %v, want it run", start.name, err)
				}
				if r.spawns() != 1 || r.client.reads() != 0 {
					t.Fatalf("spawns = %d, reads = %d; want %s started with no read", r.spawns(), r.client.reads(), start.name)
				}
			})
		}
	}

	// A copy a daemon from before the carried column carried (Departure D3): Dispatch names its
	// document on the old root, so the step is logged and passed over, neither held nor seeded.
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
			r.released(claim.RoleMerger)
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
	t.Run("a held wake of another role reads nothing", func(t *testing.T) {
		t.Parallel()
		r := newStartsRig(t, steps, startsGate())
		r.client.answers(startsNotStanding())
		machine := r.released(claim.RoleImplementer)
		if err := r.heldWake(claim.RoleImplementer); !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "released pod") {
			t.Fatalf("the held wake = %v, want it waiting for the pod it woke", err)
		}
		if machine.Claim().Released() || r.client.reads() != 0 {
			t.Fatalf("released = %t, reads = %d; want the implementer woken with no read", machine.Claim().Released(), r.client.reads())
		}
	})

	// A tree with no gate row, and a deployment that gates no step (whose registration writes its
	// row approved), read nothing.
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
