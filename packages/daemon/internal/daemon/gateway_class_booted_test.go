package daemon

// The gateway-class mark as the whole daemon keeps it: booted through this package's whole-daemon
// harness (run, as `legion start` calls it) under `runtime: kubernetes`, on a real Postgres and
// JetStream, over liveProof's Dispatch stand-in (liveDispatch) and the package's fake runtime,
// which stands in for the Sandbox runtime's write of the mark (runtime.GatewayClassWriter) and
// records each call. Every step is judged by what the fake was asked, the daemon's own log and GET
// /legion/v1/state, and the outbox sweep is set to an hour (overrides.outboxSweep), so only the
// commit's own wake can run a row in the test's time.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// markBound is the bound on a running pod's mark after a change of its record: the write of a
// change's row is asked within it of the row's commit.
const markBound = 30 * time.Second

// markRestartBound is the bound on the mark after a start of the daemon: the restart's writes are
// asked within it of the restart's first /readyz 200.
const markRestartBound = 2 * time.Minute

// timedWrite is one write of the mark the fake was asked, with the moment it was asked.
type timedWrite struct {
	target runtime.GatewayClassTarget
	at     time.Time
}

// timedMarks is the fake runtime with the moment of each write of the mark it was asked: the
// daemon's write of a row, which the fake answers as it is scripted to (fake.Runtime), or as
// answerWrite set for the target with the uid the write names, which the fake's own script, by the
// target alone, cannot tell apart.
type timedMarks struct {
	*fake.Runtime
	mu      sync.Mutex
	writes  []timedWrite
	answers map[runtime.GatewayClassTarget]runtime.GatewayClassWrite
}

func (m *timedMarks) WriteGatewayClass(ctx context.Context, target runtime.GatewayClassTarget) (runtime.GatewayClassWrite, error) {
	m.mu.Lock()
	write, answered := m.answers[target]
	m.mu.Unlock()
	var err error
	if !answered {
		write, err = m.Runtime.WriteGatewayClass(ctx, target)
	}
	m.mu.Lock()
	m.writes = append(m.writes, timedWrite{target: target, at: time.Now()})
	m.mu.Unlock()
	return write, err
}

// answerWrite makes every later write of target, by the uid it names, answer write.
func (m *timedMarks) answerWrite(target runtime.GatewayClassTarget, write runtime.GatewayClassWrite) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.answers == nil {
		m.answers = map[runtime.GatewayClassTarget]runtime.GatewayClassWrite{}
	}
	m.answers[target] = write
}

// writesOf is every write the fake was asked whose target names issue ("" for the controller's),
// in order.
func (m *timedMarks) writesOf(issue string, controller bool) []timedWrite {
	m.mu.Lock()
	defer m.mu.Unlock()
	var of []timedWrite
	for _, write := range m.writes {
		if write.target.Issue == issue && write.target.Controller == controller {
			of = append(of, write)
		}
	}
	return of
}

// markBoot is one run of the booted proof: the configuration, the stand-ins and the store
// (liveProof), the fake runtime, the daemon's log, and the overrides each boot runs with.
type markBoot struct {
	liveProof
	rt   *timedMarks
	logs *syncBuffer
	o    overrides
}

// newMarkBoot readies the daemon under `runtime: kubernetes` over the fake runtime, with the outbox
// sweep at an hour, and the store's record of each gateway_class row's insert (watchGatewayRows).
func newMarkBoot(t *testing.T) *markBoot {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	r := &markBoot{liveProof: proof, rt: &timedMarks{Runtime: fake.NewRuntime()}, logs: &syncBuffer{}}
	// The runtime provisions each claim's workspace itself (InPod), as the Sandbox runtime does.
	r.rt.InPod = true
	r.o = fakeRuntime(r.rt, &built{})
	r.o.workflowTokens = &workflowTokenRecorder{}
	r.o.githubAPI = admissionIssuesGitHub(t)
	r.o.outboxSweep = time.Hour
	r.watchGatewayRows()
	return r
}

// watchGatewayRows has the store keep the moment each gateway_class row was inserted, in the
// transaction that commits it, so a write's bound is read from the commit that queued its row
// (rowQueued). The database is this test's own clone (testDSN), so nothing else sees the trigger.
func (r *markBoot) watchGatewayRows() {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), `
		create table gateway_rows_seen (issue text not null, payload jsonb not null, at timestamptz not null default clock_timestamp());
		create function gateway_rows_seen() returns trigger language plpgsql as $$
		begin
			if new.kind = 'gateway_class' then
				insert into gateway_rows_seen (issue, payload) values (new.issue, new.payload);
			end if;
			return new;
		end $$;
		create trigger gateway_rows_seen after insert on outbox for each row execute function gateway_rows_seen();`); err != nil {
		r.t.Fatalf("record the gateway_class rows' inserts: %v", err)
	}
}

// rowQueued is when the latest gateway_class row of target with no uid (a change's row, which
// PutStanding queues) was inserted before before, the moment its commit began; a row's commit is
// later, so a write within markBound of this is within it of the commit.
func (r *markBoot) rowQueued(issue string, before time.Time) time.Time {
	r.t.Helper()
	var at time.Time
	if err := r.st.Pool().QueryRow(context.Background(), `select max(at) from gateway_rows_seen
		where payload->>'issue' = $1 and coalesce(payload->>'sandboxUid', '') = '' and at <= $2`, issue, before).Scan(&at); err != nil {
		r.t.Fatalf("read when the row of %s was queued: %v", issue, err)
	}
	return at
}

// boot runs the daemon until the test stops it, with its log kept for the steps' reads.
func (r *markBoot) boot() {
	r.t.Helper()
	log := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	r.d = startDaemonLogging(r.t, r.cfg, r.o, log)
}

// bootIDs is the boot id of every boot the daemon's log says started, in order.
func (r *markBoot) bootIDs() []int64 {
	r.t.Helper()
	var ids []int64
	for _, line := range loggedMessages(r.t, r.logs.String(), "legion daemon started") {
		if id, ok := line["boot"].(float64); ok {
			ids = append(ids, int64(id))
		}
	}
	return ids
}

// seedRoot records key as a root of its own tree in the workflow, standing at implementing on the
// plan and run that put it there (seedIssueAt), at its own priority, in the next free admission
// slot, as a root the daemon recorded at an earlier start, and puts it on the board in progress at
// board's priorities.
func (r *markBoot) seedRoot(key string, own record.Priority, board liveDispatchPriority) {
	r.t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
			Project: r.cfg.Project, Tree: key, Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			HandedOver: true, Rank: "U", Priority: own, LastDispatchSeq: 1}, phase.Implementing); err != nil {
			return err
		}
		return r.admit(ctx, tx, key)
	}); err != nil {
		r.t.Fatalf("record %s: %v", key, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
		r.t.Fatalf("open the lifecycle of %s: %v", key, err)
	}
	r.board.place(key, "in_progress", "", true)
	r.board.prioritize(key, board)
}

// event publishes Dispatch's issue.updated of key at seq, of the issue as the board holds it now,
// with its priority keys priority (priorityPayload), and changed naming what moved.
func (r *markBoot) event(key string, seq int, priority *liveDispatchPriority, changed ...string) {
	r.t.Helper()
	payload, at := priorityPayload(r.board, key, seq, priority, changed...)
	r.publishIssueEvent(key, seq, payload, at)
}

// publishIssueEvent publishes the issue.updated of key at seq whose issue is payload, once the
// board stores it under its next global id, as Dispatch's feed numbers it (publishDispatch).
func (r *markBoot) publishIssueEvent(key string, seq int, payload map[string]any, at string) {
	r.t.Helper()
	r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", issueUpdatedEvent(r.cfg.Project, key, seq, payload, at))
}

// issueUpdatedEvent is Dispatch's issue.updated event of key in project at seq, whose issue is
// payload, made by a person at at, as Dispatch stores it before its feed numbers it
// (liveDispatch.storeNext gives it its id).
func issueUpdatedEvent(project, key string, seq int, payload map[string]any, at string) map[string]any {
	return map[string]any{
		"issue_key": key, "artifact_id": nil, "project": project, "seq": seq, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "human"}, "notify": true, "created_at": at, "payload": payload,
	}
}

// priorityPayload is the issue of an event of key as board holds it, at priority (none of the three
// priority keys where it is nil), its `changed` naming changed and its last sequence seq, and the
// moment it was made. The board answers its reads of key with the same priorities from then on.
func priorityPayload(board *liveDispatch, key string, seq int, priority *liveDispatchPriority, changed ...string) (map[string]any, string) {
	board.mu.Lock()
	issue := board.issues[key]
	issue.priority = priority
	board.issues[key] = issue
	payload := board.issueBody(key)
	board.mu.Unlock()
	at := time.Now().UTC().Format(time.RFC3339Nano)
	return priorityBody(payload, seq, at, changed...), at
}

// priorityBody completes body, an issue as the board answers it (issueBody), into the issue of an
// event at seq made at at, its `changed` naming changed, and answers it.
func priorityBody(body map[string]any, seq int, at string, changed ...string) map[string]any {
	ancestors := []string{}
	if parent, ok := body["parent"].(string); ok {
		ancestors = []string{parent}
	}
	maps.Copy(body, map[string]any{"changed": changed, "last_seq": seq, "number": 0, "ancestors": ancestors, "claim": nil,
		"blocked_by": []string{}, "closed_at": nil, "created_at": at, "updated_at": at})
	return body
}

// handOver is a person handing key to Legion as a root of its own at priority: the board shows it
// todo with Legion's label, and Dispatch's issue.updated of that move at seq 2 is published. The
// step waits until the state records it.
func (r *markBoot) handOver(key string, priority *liveDispatchPriority) {
	r.t.Helper()
	r.board.place(key, "todo", "", true)
	r.event(key, 2, priority, "status", "labels")
	r.waitRecorded(key)
}

// waitRecorded waits until GET /legion/v1/state records key.
func (r *markBoot) waitRecorded(key string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the state records "+key, func() bool {
		_, recorded := r.d.state().Issues[key]
		return recorded
	})
}

// pinnedWrites waits for the write of the change of key's record that committed last before
// at: the row's write with no uid, which the fake answers unpinned, and the write of the row it
// queued naming the uid read, which the fake answers written. It requires both after since, the
// second within markBound of the commit that queued the change's row, and answers how many writes
// of key the fake was asked by then.
func (r *markBoot) pinnedWrites(what, key string, since time.Time) int {
	r.t.Helper()
	pinned := runtime.GatewayClassTarget{Issue: key, SandboxUID: fake.UnscriptedSandboxUID(runtime.GatewayClassTarget{Issue: key})}
	var landed timedWrite
	testwait.Eventually(r.t, what+": the write of "+key+"'s row and of the row it pinned", func() bool {
		var unpinned bool
		for _, write := range r.rt.writesOf(key, false) {
			switch {
			case !write.at.After(since):
			case write.target == runtime.GatewayClassTarget{Issue: key}:
				unpinned = true
			case unpinned && write.target == pinned:
				landed = write
				return true
			}
		}
		return false
	})
	queued := r.rowQueued(key, landed.at)
	if queued.Before(since) {
		r.t.Fatalf("%s: no row of %s was queued after %s, the first was at %s", what, key, since, queued)
	}
	if took := landed.at.Sub(queued); took > markBound {
		r.t.Fatalf("%s: the pinned write of %s came %s after its row's commit, want within %s", what, key, took, markBound)
	}
	r.note("%s: %s's row queued at %s, its pinned write asked %s later", what, key, queued.Format(time.RFC3339Nano), landed.at.Sub(queued))
	return len(r.rt.writesOf(key, false))
}

// requireResolved fails the step unless the state gives key the own and resolved priorities given,
// each as Dispatch names it or "none".
func (r *markBoot) requireResolved(key, own, resolved string) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the state gives %s own %s and resolved %s", key, own, resolved), func() bool {
		issue := r.d.state().Issues[key]
		return priorityText(issue.Priority) == own && priorityText(issue.ResolvedPriority) == resolved
	})
}

// With the roots' catch-up held at the boot (overrides.holdCatchUp), the gateway-class lane runs:
// the boot's listing commits a demotion of an issue whose Sandbox carries the mark and a promotion
// of another, and the fake runtime is asked each write within 30 seconds (markBound) of the commit
// that queued its row while the catch-up is still held; the rows of the boot's own step of the mark
// (queueGatewayClassBoot) run in that hold too; and no row of another kind runs before attach,
// which the hold keeps off: the boot's state event stays queued, nothing is launched and the
// listener is told nothing. Once the hold lets the catch-up go, the boot ends as every boot does
// and the state event goes out.
func TestTheGatewayClassLaneRunsBeforeTheCatchUpEnds(t *testing.T) {
	t.Parallel()
	r := newMarkBoot(t)
	demoted, promoted, found := r.cfg.Project+"-1", r.cfg.Project+"-2", r.cfg.Project+"-3"
	r.seedRoot(demoted, record.P0, liveDispatchPriority{own: new(2), resolved: new(2)})
	r.seedRoot(promoted, record.P2, liveDispatchPriority{own: new(0), resolved: new(0)})
	r.board.lists = true
	boot := []runtime.GatewayClassTarget{{Issue: found, SandboxUID: "uid-found"}, {Controller: true, SandboxUID: "uid-controller"}}
	r.rt.ScriptGatewayClassDifferences(boot, nil)
	held, release := make(chan time.Time, 1), make(chan struct{})
	r.o.holdCatchUp = func(ctx context.Context) {
		held <- time.Now()
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	log := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, r.cfg, log, bootEnviron(r.cfg, r.o)) }()
	defer func() {
		letGo()
		cancel()
		if err := testwait.Receive(t, "the daemon's run to return", done); err != nil {
			t.Errorf("run: %v", err)
		}
		if t.Failed() {
			t.Logf("the daemon's log:\n%s", r.logs.String())
		}
	}()
	heldAt := testwait.Receive(t, "the boot to reach its catch-up", held)
	r.note("the catch-up is held from %s", heldAt.Format(time.RFC3339Nano))

	pinned := func(key string) runtime.GatewayClassTarget {
		return runtime.GatewayClassTarget{Issue: key, SandboxUID: fake.UnscriptedSandboxUID(runtime.GatewayClassTarget{Issue: key})}
	}
	want := []runtime.GatewayClassTarget{{Issue: demoted}, pinned(demoted), {Issue: promoted}, pinned(promoted), boot[0], boot[1]}
	testwait.Eventually(t, "every write of the listing's changes and of the boot's step, with the catch-up held", func() bool {
		r.rt.mu.Lock()
		defer r.rt.mu.Unlock()
		asked := make([]runtime.GatewayClassTarget, 0, len(r.rt.writes))
		for _, write := range r.rt.writes {
			asked = append(asked, write.target)
		}
		for _, target := range want {
			if !slices.Contains(asked, target) {
				return false
			}
		}
		return true
	})
	select {
	case err := <-done:
		t.Fatalf("the daemon returned (%v) while its catch-up was held", err)
	default:
	}
	for _, key := range []string{demoted, promoted} {
		write := r.rt.writesOf(key, false)
		last := write[len(write)-1]
		if queued := r.rowQueued(key, last.at); last.at.Sub(queued) > markBound {
			t.Fatalf("%s's pinned write came %s after its row's commit, want within %s", key, last.at.Sub(queued), markBound)
		}
	}
	if calls := r.rt.CallsOf("GatewayClassDifferences"); len(calls) != 1 {
		t.Fatalf("the boot asked the differences %d times, want once", len(calls))
	}
	// No row of another kind runs before attach: the boot's state event is still queued, no claim
	// was launched, and the Envoy listener was told nothing.
	var stateRows int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where kind = $1`, string(record.OutboxKindStateBoot)).Scan(&stateRows); err != nil {
		t.Fatal(err)
	}
	if stateRows != 1 {
		t.Fatalf("the boot's state event rows left = %d with the catch-up held, want its one row still queued", stateRows)
	}
	for _, method := range []string{"Spawn", "Resume"} {
		if calls := r.rt.CallsOf(method); len(calls) != 0 {
			t.Fatalf("%d %s calls with the catch-up held, want none before attach", len(calls), method)
		}
	}
	r.notices.mu.Lock()
	published := append(slices.Clone(r.notices.accepted), r.notices.refused...)
	r.notices.mu.Unlock()
	if len(published) != 0 {
		t.Fatalf("the listener was told %d messages with the catch-up held, want none before attach: %v", len(published), published)
	}
	if lines := loggedMessages(t, r.logs.String(), "legion workflow boot stage"); slices.ContainsFunc(lines, func(line map[string]any) bool { return line["stage"] == "outbox" }) {
		t.Fatal("the outbox stage was logged with the catch-up held, want attach after it")
	}

	letGo()
	awaitHealthz(t, r.cfg, done)
	testwait.Eventually(t, "the boot's state event to go out once attach ran the outbox", func() bool {
		var left int
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where kind = $1`, string(record.OutboxKindStateBoot)).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left == 0
	})
}

// The gateway-class lane runs before the boot's listing: the runtime is told the boot's id first
// (SetGatewayClassBoot), and a gateway_class row an earlier boot left queued is written while the
// boot's listing is held, so a change the listing commits, an event its catch-up of an own write
// applies among them, reaches its pod within 30 seconds of its commit however long the rest of the
// listing takes. The boot's scan of the marks (GatewayClassDifferences) waits for the listing, so
// it reads the records the listing left, and runs once the listing goes on.
func TestTheGatewayClassLaneRunsWhileTheBootsListingIsHeld(t *testing.T) {
	t.Parallel()
	r := newMarkBoot(t)
	left := r.cfg.Project + "-4"
	r.seedRoot(left, record.P0, liveDispatchPriority{own: new(0), resolved: new(0)})
	row, err := gatewayClassRow(r.cfg.Project, runtime.GatewayClassTarget{Issue: left}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("queue the row an earlier boot left: %v", err)
	}
	arrived, release := r.board.holdListing()
	log := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, r.cfg, log, bootEnviron(r.cfg, r.o)) }()
	defer func() {
		release()
		cancel()
		if err := testwait.Receive(t, "the daemon's run to return", done); err != nil {
			t.Errorf("run: %v", err)
		}
		if t.Failed() {
			t.Logf("the daemon's log:\n%s", r.logs.String())
		}
	}()
	testwait.Receive(t, "the boot's listing to reach its hold", arrived)
	testwait.Eventually(t, "the row an earlier boot left to be written while the boot's listing is held", func() bool {
		return len(r.rt.writesOf(left, false)) > 0
	})
	if calls := r.rt.CallsOf("SetGatewayClassBoot"); len(calls) != 1 || calls[0].BootID <= 0 {
		t.Fatalf("the boot told the runtime its id %+v before its listing, want once at its boot id", calls)
	}
	if calls := r.rt.CallsOf("GatewayClassDifferences"); len(calls) != 0 {
		t.Fatalf("the boot scanned the marks %d times with its listing held, want none before the listing applies", len(calls))
	}
	release()
	awaitHealthz(t, r.cfg, done)
	if calls := r.rt.CallsOf("GatewayClassDifferences"); len(calls) != 1 {
		t.Fatalf("the boot scanned the marks %d times, want once after its listing", len(calls))
	}
}

// The gateway-class mark follows each change of an issue's record within 30 seconds (markBound),
// on the whole daemon, with only the commit's wake to run a row (the sweep at an hour):
//
//   - the boot writes the controller's mark at its boot's id (queueGatewayClassBoot, the fake's
//     differences);
//   - an own P1 to P0 event writes the mark, and the event back to P1 writes it again;
//   - the two events of internal/intake/testdata/dispatch-resolved/resolved-only.json, with their
//     keys changed to a child of a root of the project, set an inherited P0 and take it away, each
//     writing the mark;
//   - an event whose `changed` names `priority_from` alone, under a P0 parent, moves no class and
//     asks no write;
//   - an event with no `resolved_priority`, as an older Dispatch sends it, is decided by its own
//     priority, and writes the mark;
//   - a restart over the same store after a listing changed a priority while the daemon was
//     stopped: the issue's write comes by two minutes after the restart's first /readyz 200,
//     whether it ran before that 200, as the early lane allows, or after it, and the controller's
//     mark is written at the new, larger boot id by the same bound.
//
// Each change's row names no uid: its write is the fake's unpinned answer, and the row it pins is
// the write that lands (fake.UnscriptedSandboxUID).
func TestTheGatewayClassFollowsEachPriorityChangeBooted(t *testing.T) {
	t.Parallel()
	r := newMarkBoot(t)
	r.rt.ScriptGatewayClassDifferences([]runtime.GatewayClassTarget{{Controller: true, SandboxUID: "uid-controller"}}, nil)
	r.boot()
	project := r.cfg.Project

	r.step("a-the-boot-writes-the-controllers-mark-at-its-boot-id", func() {
		ids := r.bootIDs()
		if len(ids) != 1 || ids[0] <= 0 {
			t.Fatalf("the daemon logged boots %v, want one", ids)
		}
		calls := r.rt.CallsOf("SetGatewayClassBoot")
		if len(calls) != 1 || calls[0].BootID != ids[0] {
			t.Fatalf("the boot told the runtime its id %+v, want once at its boot id %d", calls, ids[0])
		}
		if scans := r.rt.CallsOf("GatewayClassDifferences"); len(scans) != 1 {
			t.Fatalf("the boot scanned the marks %d times, want once", len(scans))
		}
		testwait.Eventually(t, "the controller's mark written at the boot", func() bool {
			return slices.ContainsFunc(r.rt.writesOf("", true), func(write timedWrite) bool { return write.target.SandboxUID == "uid-controller" })
		})
		lines := loggedMessages(t, r.logs.String(), gatewayClassBootLine)
		if len(lines) != 1 || lines[0]["rows"] != float64(1) || lines[0]["boot"] != float64(ids[0]) {
			t.Fatalf("the boot's lines are %v, want one naming its one row at boot %d", lines, ids[0])
		}
		r.note("boot %d asked the differences at its id and wrote the controller's mark", ids[0])
	})

	own := project + "-1"
	r.step("b-an-own-p1-to-p0-event-and-back", func() {
		r.handOver(own, &liveDispatchPriority{own: new(1), resolved: new(1)})
		r.requireResolved(own, "P1", "P1")
		time.Sleep(liveSettle)
		if writes := r.rt.writesOf(own, false); len(writes) != 0 {
			t.Fatalf("a first record at P1 asked %d writes, want none", len(writes))
		}
		since := time.Now()
		r.event(own, 3, &liveDispatchPriority{own: new(0), resolved: new(0)}, "priority", "resolved_priority")
		r.requireResolved(own, "P0", "P0")
		r.pinnedWrites("P1 to P0", own, since)
		since = time.Now()
		r.event(own, 4, &liveDispatchPriority{own: new(1), resolved: new(1)}, "priority", "resolved_priority")
		r.requireResolved(own, "P1", "P1")
		r.pinnedWrites("P0 back to P1", own, since)
	})

	parent, child := project+"-7", project+"-13"
	r.step("c-the-two-resolved-only-events-set-and-take-an-inherited-p0", func() {
		r.handOver(parent, &liveDispatchPriority{own: new(2), resolved: new(2)})
		r.board.place(child, "todo", parent, false)
		r.event(child, 2, &liveDispatchPriority{}, "status")
		r.waitRecorded(child)
		raw, err := os.ReadFile("../intake/testdata/dispatch-resolved/resolved-only.json")
		if err != nil {
			t.Fatalf("read resolved-only.json: %v", err)
		}
		var events []map[string]any
		if err := json.Unmarshal([]byte(strings.ReplaceAll(string(raw), `"ACME`, `"`+project)), &events); err != nil {
			t.Fatalf("decode resolved-only.json: %v", err)
		}
		// Each event goes out as Dispatch wrote it, its envelope included (notify false, as a J3
		// update's), under the board's next global id, as Dispatch's feed numbers it
		// (publishDispatch), with the board answering a read of the child with what the event
		// carries.
		for i, tc := range []struct {
			want  string
			board liveDispatchPriority
		}{
			{want: "P0", board: liveDispatchPriority{resolved: new(0), from: "OTHER-5"}},
			{want: "none", board: liveDispatchPriority{}},
		} {
			since := time.Now()
			r.board.prioritize(child, tc.board)
			r.publishDispatch("notifications.dispatch.issue."+child+".issue.updated", events[i])
			r.requireResolved(child, "none", tc.want)
			r.pinnedWrites("resolved-only update "+fmt.Sprint(i+1), child, since)
		}
	})

	under, high := project+"-20", project+"-21"
	r.step("d-a-priority-from-only-event-under-a-p0-parent-asks-no-write", func() {
		r.handOver(under, &liveDispatchPriority{own: new(0), resolved: new(0)})
		r.board.place(high, "todo", under, false)
		since := time.Now()
		r.event(high, 2, &liveDispatchPriority{resolved: new(0), from: under}, "status")
		r.waitRecorded(high)
		r.requireResolved(high, "none", "P0")
		asked := r.pinnedWrites("a child entering under its P0 parent", high, since)
		r.event(high, 3, &liveDispatchPriority{own: new(0), resolved: new(0)}, "priority_from")
		r.requireResolved(high, "P0", "P0")
		time.Sleep(liveSettle)
		if got := len(r.rt.writesOf(high, false)); got != asked {
			t.Fatalf("the priority_from-only event asked %d writes of %s, want none", got-asked, high)
		}
	})

	older := project + "-30"
	r.step("e-an-event-with-no-resolved-priority-is-decided-by-its-own", func() {
		r.board.place(older, "todo", "", true)
		r.event(older, 2, nil, "status", "labels")
		r.waitRecorded(older)
		since := time.Now()
		r.board.mu.Lock()
		payload := r.board.issueBody(older)
		r.board.mu.Unlock()
		at := time.Now().UTC().Format(time.RFC3339Nano)
		maps.Copy(payload, map[string]any{"priority": 0, "changed": []string{"priority"}, "last_seq": 3, "number": 0, "ancestors": []string{},
			"claim": nil, "blocked_by": []string{}, "closed_at": nil, "created_at": at, "updated_at": at})
		r.publishIssueEvent(older, 3, payload, at)
		r.requireResolved(older, "P0", "none")
		r.pinnedWrites("an older Dispatch's own P0", older, since)
	})

	r.step("f-a-restart-after-a-listing-that-changed-a-priority", func() {
		first := r.bootIDs()[0]
		r.d.stop()
		// While the daemon is stopped, a person sets own's priority to P0: the listing the restart
		// reads holds it, at the sequence of the event that change appended after the last one the
		// daemon heard (4), and no event of it reaches the daemon.
		r.board.lists = true
		r.board.prioritize(own, liveDispatchPriority{own: new(0), resolved: new(0)})
		r.board.sequence(own, "U", 5)
		r.rt.ScriptGatewayClassDifferences([]runtime.GatewayClassTarget{{Controller: true, SandboxUID: "uid-controller-2"}}, nil)
		before := len(r.rt.writesOf(own, false))
		rebindHeldPorts(t, &r.cfg)
		since := time.Now()
		r.boot()
		var ready time.Time
		testwait.Eventually(t, "the restart's first /readyz 200", func() bool {
			status, _ := r.d.request(http.MethodGet, "/readyz", nil, false)
			ready = time.Now()
			return status == http.StatusOK
		})
		bound := ready.Add(markRestartBound)
		ids := r.bootIDs()
		if len(ids) != 2 || ids[1] <= first {
			t.Fatalf("the daemon logged boots %v, want a second larger than %d", ids, first)
		}
		calls := r.rt.CallsOf("SetGatewayClassBoot")
		if len(calls) != 2 || calls[1].BootID != ids[1] {
			t.Fatalf("the restart told the runtime its id %+v, want a second at its boot id %d", calls, ids[1])
		}
		if scans := r.rt.CallsOf("GatewayClassDifferences"); len(scans) != 2 {
			t.Fatalf("the restart scanned the marks %d times in all, want a second", len(scans))
		}
		landed := func() (controller, pinned bool) {
			writes := r.rt.writesOf(own, false)
			controller = slices.ContainsFunc(r.rt.writesOf("", true), func(write timedWrite) bool { return write.target.SandboxUID == "uid-controller-2" })
			pinned = len(writes) > before && slices.ContainsFunc(writes[before:], func(write timedWrite) bool { return write.target.SandboxUID != "" })
			return controller, pinned
		}
		if !envoytestwait.Holds(envoytestwait.Bounded(t, time.Until(bound), 30*time.Second), 100*time.Millisecond, func() bool {
			controller, pinned := landed()
			return controller && pinned
		}) {
			controller, pinned := landed()
			t.Fatalf("the restart's writes did not all come by %s, two minutes after its first /readyz 200 at %s: the controller's at its boot id %t, %s's pinned write %t; the state gives %s %s",
				bound, ready, controller, own, pinned, own, priorityText(r.d.state().Issues[own].Priority))
		}
		r.requireResolved(own, "P0", "P0")
		for _, write := range r.rt.writesOf(own, false)[before:] {
			r.note("restart: %s's write %+v asked %s after the restart began, %s from its first /readyz 200", own, write.target,
				write.at.Sub(since), write.at.Sub(ready))
		}
		state := r.d.state()
		if issue := state.Issues[own]; priorityText(issue.Priority) != "P0" {
			t.Fatalf("the state gives %s %s after the restart, want P0", own, priorityText(issue.Priority))
		}
	})
}
