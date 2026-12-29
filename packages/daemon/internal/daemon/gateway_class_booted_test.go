package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const markBound = 30 * time.Second

const markRestartBound = 2 * time.Minute

type timedWrite struct {
	target runtime.GatewayClassTarget
	at     time.Time
}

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

func (m *timedMarks) answerWrite(target runtime.GatewayClassTarget, write runtime.GatewayClassWrite) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.answers == nil {
		m.answers = map[runtime.GatewayClassTarget]runtime.GatewayClassWrite{}
	}
	m.answers[target] = write
}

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

type markBoot struct {
	liveProof
	rt   *timedMarks
	logs *syncBuffer
	o    overrides
}

func newMarkBoot(t *testing.T) *markBoot {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	r := &markBoot{liveProof: proof, rt: &timedMarks{Runtime: fake.NewRuntime()}, logs: &syncBuffer{}}
	r.rt.InPod = true
	r.o = fakeRuntime(r.rt, &built{})
	r.o.workflowTokens = &workflowTokenRecorder{}
	r.o.githubAPI = admissionIssuesGitHub(t)
	r.o.outboxSweep = time.Hour
	r.watchGatewayRows()
	return r
}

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

func (r *markBoot) rowQueued(issue string, before time.Time) time.Time {
	r.t.Helper()
	var at time.Time
	if err := r.st.Pool().QueryRow(context.Background(), `select max(at) from gateway_rows_seen
		where payload->>'issue' = $1 and coalesce(payload->>'sandboxUid', '') = '' and at <= $2`, issue, before).Scan(&at); err != nil {
		r.t.Fatalf("read when the row of %s was queued: %v", issue, err)
	}
	return at
}

func (r *markBoot) boot() {
	r.t.Helper()
	log := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	r.d = startDaemonLogging(r.t, r.cfg, r.o, log)
}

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

func (r *markBoot) event(key string, seq int, priority *liveDispatchPriority, changed ...string) {
	r.t.Helper()
	payload, at := priorityPayload(r.board, key, seq, priority, changed...)
	r.publishIssueEvent(key, seq, payload, at)
}

func (r *markBoot) publishIssueEvent(key string, seq int, payload map[string]any, at string) {
	r.t.Helper()
	r.board.sequence(key, "U", int64(seq))
	r.publishLogged(key, issueUpdatedEvent(r.cfg.Project, key, seq, payload, at))
}

// publishLogged publishes event and keeps it in key's event log too: the issue worker reads that log from the
// revision it records through the one it is shown, and takes a gap in it as an unread history.
func (r *markBoot) publishLogged(key string, event map[string]any) (stored json.RawMessage, eventID string) {
	r.t.Helper()
	stored, eventID = r.board.storeNext(event)
	r.board.logEvents(key, stored)
	r.publishEnvelope("notifications.dispatch.issue."+key+".issue.updated", "dispatch", eventID, string(stored))
	return stored, eventID
}

func issueUpdatedEvent(project, key string, seq int, payload map[string]any, at string) map[string]any {
	return map[string]any{
		"issue_key": key, "artifact_id": nil, "project": project, "seq": seq, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "human"}, "notify": true, "created_at": at, "payload": payload,
	}
}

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

func priorityBody(body map[string]any, seq int, at string, changed ...string) map[string]any {
	ancestors := []string{}
	if parent, ok := body["parent"].(string); ok {
		ancestors = []string{parent}
	}
	maps.Copy(body, map[string]any{"changed": changed, "last_seq": seq, "number": 0, "ancestors": ancestors, "claim": nil,
		"blocked_by": []string{}, "closed_at": nil, "created_at": at, "updated_at": at})
	return body
}

func (r *markBoot) handOver(key string, priority *liveDispatchPriority) {
	r.t.Helper()
	r.board.place(key, "todo", "", true)
	r.event(key, 2, priority, "status", "labels")
	r.waitRecorded(key)
}

func (r *markBoot) waitRecorded(key string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the state records "+key, func() bool {
		state, read := r.readState()
		_, recorded := state.Issues[key]
		return read && recorded
	})
}

const stateChangedWhileReading = `{"error":"state changed while reading"}`

func (r *markBoot) readState() (api.State, bool) {
	r.t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status == http.StatusServiceUnavailable && strings.TrimSpace(string(body)) == stateChangedWhileReading {
		return api.State{}, false
	}
	if status != http.StatusOK {
		r.t.Fatalf("GET the state = %d; body %s", status, body)
	}
	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		r.t.Fatalf("decode the state %s: %v", body, err)
	}
	return state, true
}

func (r *markBoot) state() api.State {
	r.t.Helper()
	return testwait.Until(r.t, "a read of the state that no change cut short", r.readState)
}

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

func (r *markBoot) requireResolved(key, own, resolved string) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the state gives %s own %s and resolved %s", key, own, resolved), func() bool {
		state, read := r.readState()
		issue := state.Issues[key]
		return read && priorityText(issue.Priority) == own && priorityText(issue.ResolvedPriority) == resolved
	})
}

func TestTheGatewayClassLaneRunsBeforeTheCatchUpEnds(t *testing.T) {
	t.Parallel()
	r := newMarkBoot(t)
	demoted, promoted, found := r.cfg.Project+"-1", r.cfg.Project+"-2", r.cfg.Project+"-3"
	r.seedRoot(demoted, record.P0, liveDispatchPriority{own: new(2), resolved: new(2)})
	r.seedRoot(promoted, record.P2, liveDispatchPriority{own: new(0), resolved: new(0)})
	r.board.lists = true
	r.board.rootWorkflows = true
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

func TestTheGatewayClassFollowsALivePriorityChangeOfARunningRoot(t *testing.T) {
	t.Parallel()
	r := newMarkBoot(t)
	r.board.rootWorkflows = true
	running := r.cfg.Project + "-5"
	r.seedRoot(running, record.P1, liveDispatchPriority{own: new(1), resolved: new(1)})
	r.boot()
	since := time.Now()
	r.event(running, 2, &liveDispatchPriority{own: new(0), resolved: new(0)}, "priority", "resolved_priority")
	r.requireResolved(running, "P0", "P0")
	r.pinnedWrites("a running root's P1 to P0", running, since)
}

func TestAnOlderPriorityEventDeliveredAgainLeavesTheNewerPriority(t *testing.T) {
	t.Parallel()
	r := newMarkBoot(t)
	r.board.rootWorkflows = true
	running := r.cfg.Project + "-6"
	r.seedRoot(running, record.P1, liveDispatchPriority{own: new(1), resolved: new(1)})
	r.boot()
	subject := "notifications.dispatch.issue." + running + ".issue.updated"
	payload, at := priorityPayload(r.board, running, 2, &liveDispatchPriority{own: new(0), resolved: new(0)}, "priority", "resolved_priority")
	r.board.sequence(running, "U", 2)
	stored, eventID := r.publishLogged(running, issueUpdatedEvent(r.cfg.Project, running, 2, payload, at))
	r.requireResolved(running, "P0", "P0")
	r.event(running, 3, &liveDispatchPriority{own: new(2), resolved: new(2)}, "priority", "resolved_priority")
	r.requireResolved(running, "P2", "P2")
	id, err := strconv.ParseInt(strings.TrimPrefix(eventID, "dispatch-"), 10, 64)
	if err != nil {
		t.Fatalf("the stored event %s names no number: %v", eventID, err)
	}
	reads := len(r.board.idReadsOf(id))
	r.publishEnvelope(subject, "dispatch", eventID, string(stored))
	testwait.Eventually(t, "the daemon to read the older event "+eventID+" again", func() bool {
		return len(r.board.idReadsOf(id)) > reads
	})
	testwait.Holds(liveSettle, testwait.Poll, func() bool {
		state, read := r.readState()
		return read && priorityText(state.Issues[running].Priority) != "P2"
	})
	if issue := r.state().Issues[running]; priorityText(issue.Priority) != "P2" || priorityText(issue.ResolvedPriority) != "P2" {
		t.Fatalf("the state gives %s own %s and resolved %s after its older event came again, want the newer P2",
			running, priorityText(issue.Priority), priorityText(issue.ResolvedPriority))
	}
}

func TestTheGatewayClassFollowsEachPriorityChangeBooted(t *testing.T) {
	t.Parallel()
	r := newMarkBoot(t)
	r.board.rootWorkflows = true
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
		if testwait.Holds(liveSettle, testwait.Poll, func() bool { return len(r.rt.writesOf(own, false)) != 0 }) {
			t.Fatalf("a first record at P1 asked %d writes, want none", len(r.rt.writesOf(own, false)))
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
		for i, tc := range []struct {
			want  string
			board liveDispatchPriority
		}{
			{want: "P0", board: liveDispatchPriority{resolved: new(0), from: "OTHER-5"}},
			{want: "none", board: liveDispatchPriority{}},
		} {
			since := time.Now()
			r.board.prioritize(child, tc.board)
			r.board.sequence(child, "U", int64(events[i]["seq"].(float64)))
			r.publishLogged(child, events[i])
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
		if testwait.Holds(liveSettle, testwait.Poll, func() bool { return len(r.rt.writesOf(high, false)) != asked }) {
			t.Fatalf("the priority_from-only event asked %d writes of %s, want none", len(r.rt.writesOf(high, false))-asked, high)
		}
	})

	older := project + "-30"
	r.step("e-an-event-with-no-resolved-priority-is-decided-by-its-own", func() {
		r.board.place(older, "todo", "", true)
		r.event(older, 2, nil, "status", "labels")
		r.waitRecorded(older)
		r.board.prioritize(older, liveDispatchPriority{own: new(0), ownOnly: true})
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
		r.board.lists = true
		// The change the daemon missed while it was down is in the issue's log at the revision the listing shows.
		payload, at := priorityPayload(r.board, own, 5, &liveDispatchPriority{own: new(0), resolved: new(0)}, "priority", "resolved_priority")
		r.board.sequence(own, "U", 5)
		missed, _ := r.board.storeNext(issueUpdatedEvent(r.cfg.Project, own, 5, payload, at))
		r.board.logEvents(own, missed)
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
		if !testwait.Holds(testwait.Bounded(t, time.Until(bound), 30*time.Second), 100*time.Millisecond, func() bool {
			controller, pinned := landed()
			return controller && pinned
		}) {
			controller, pinned := landed()
			t.Fatalf("the restart's writes did not all come by %s, two minutes after its first /readyz 200 at %s: the controller's at its boot id %t, %s's pinned write %t; the state gives %s %s",
				bound, ready, controller, own, pinned, own, priorityText(r.state().Issues[own].Priority))
		}
		r.requireResolved(own, "P0", "P0")
		for _, write := range r.rt.writesOf(own, false)[before:] {
			r.note("restart: %s's write %+v asked %s after the restart began, %s from its first /readyz 200", own, write.target,
				write.at.Sub(since), write.at.Sub(ready))
		}
		state := r.state()
		if issue := state.Issues[own]; priorityText(issue.Priority) != "P0" {
			t.Fatalf("the state gives %s %s after the restart, want P0", own, priorityText(issue.Priority))
		}
	})
}
