package daemon

// The run of a gateway_class outbox row: one write of its target's mark through the runtime
// (runtime.GatewayClassWriter), whose answer the run acts on in the transaction that finishes the
// row, and the key every row of the kind is written under.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The lines the Sandbox runtime ends each attempt of a write of the mark with (internal/runtime/
// sandbox's gateway_class.go), as these tests read them from the runtime's own log.
const (
	markWrittenLog   = "sandbox runtime: wrote the gateway-class mark"
	markRefusedLog   = "sandbox runtime: Kubernetes refused the gateway-class mark's write; a fresh write of the target follows"
	markGoneLog      = "sandbox runtime: the Sandbox the gateway-class write was for is gone"
	markUnneededLog9 = markUnneededPrefix + "9)"
)

// markAPI is the package's Kubernetes stand-in (issueSandboxAPI) on a server of the test's own,
// which counts every PATCH of a Sandbox, can refuse the next ones with Kubernetes' 403, as an RBAC
// refusal answers, and can hold a patch it applied before its answer goes back (held), as an
// answer still on its way leaves the writer waiting.
type markAPI struct {
	*issueSandboxAPI
	url     string
	mu      sync.Mutex
	patches int
	refuse  int
	held    func()
}

// newMarkAPI is markAPI holding sandboxes, on a server closed with the test.
func newMarkAPI(t *testing.T, sandboxes ...map[string]any) *markAPI {
	t.Helper()
	api := &markAPI{issueSandboxAPI: newIssueSandboxAPI(sandboxes...)}
	server := httptest.NewServer(http.HandlerFunc(api.serve))
	t.Cleanup(server.Close)
	api.url = server.URL
	api.issueSandboxAPI.url = server.URL
	return api
}

func (a *markAPI) serve(w http.ResponseWriter, r *http.Request) {
	resource, _, _ := kubePath(r.URL.Path)
	if r.Method != http.MethodPatch || resource != "sandboxes" {
		a.issueSandboxAPI.ServeHTTP(w, r)
		return
	}
	a.mu.Lock()
	a.patches++
	refused := a.refuse > 0
	if refused {
		a.refuse--
	}
	held := a.held
	a.mu.Unlock()
	if refused {
		kubeStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden)
		return
	}
	if held == nil {
		a.issueSandboxAPI.ServeHTTP(w, r)
		return
	}
	answer := httptest.NewRecorder()
	a.issueSandboxAPI.ServeHTTP(answer, r)
	held()
	for key, values := range answer.Header() {
		w.Header()[key] = values
	}
	w.WriteHeader(answer.Code)
	_, _ = w.Write(answer.Body.Bytes())
}

// refuseNext has the API refuse the next n patches of a Sandbox.
func (a *markAPI) refuseNext(n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refuse = n
}

// patched is how many patches of a Sandbox reached the API, refused ones included.
func (a *markAPI) patched() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.patches
}

// replace deletes the Sandbox name and makes another under the same name with uid, as a delete and
// a launch that made it again leave it.
func (a *markAPI) replace(name, uid string, object map[string]any) {
	a.issueSandboxAPI.mu.Lock()
	defer a.issueSandboxAPI.mu.Unlock()
	a.deleteLocked("sandboxes", name)
	meta := object["metadata"].(map[string]any)
	meta["uid"] = uid
	a.putLocked("sandboxes", name, object)
}

// templateMark is the gateway-class label and counter annotation the Sandbox name's pod template
// carries, "" for each it does not.
func (a *issueSandboxAPI) templateMark(name string) (label, counter string) {
	held := a.sandbox(name)
	spec, _ := held["spec"].(map[string]any)
	template, _ := spec["podTemplate"].(map[string]any)
	metadata, _ := template["metadata"].(map[string]any)
	labels, _ := metadata["labels"].(map[string]any)
	annotations, _ := metadata["annotations"].(map[string]any)
	label, _ = labels["legion.dev/gateway-class"].(string)
	counter, _ = annotations["legion.dev/gateway-class-seq"].(string)
	return label, counter
}

// markedSandbox is a Running issue Sandbox of project legion whose pod template carries the
// gateway-class label label and the counter annotation counter, each left off where it is "".
func markedSandbox(name, uid, issue, label, counter string) map[string]any {
	object := issueSandbox(name, uid, issue, issue)
	labels, annotations := map[string]any{"legion.dev/sandbox": name}, map[string]any{}
	if label != "" {
		labels["legion.dev/gateway-class"] = label
	}
	if counter != "" {
		annotations["legion.dev/gateway-class-seq"] = counter
	}
	object["spec"].(map[string]any)["podTemplate"] = map[string]any{
		"metadata": map[string]any{"labels": labels, "annotations": annotations},
		"spec":     map[string]any{"containers": []any{map[string]any{"name": "launcher", "image": "ghcr.io/example/worker"}}},
	}
	return object
}

// markRuntime is the real Sandbox runtime of project legion over api, reading st and logging to
// log, built as issueSandboxRuntime builds it; it stops when the test ends, before the server.
func markRuntime(t *testing.T, api *markAPI, st sandbox.Store, log *slog.Logger) *sandbox.Runtime {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	rt, err := sandbox.New(ctx, sandboxRESTConfig(api.url), issueSandboxOptions(t, st, log))
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

// gatewayRowRig is an outbox as the boot's early runner of the gateway-class lane is built
// (workflowRuntime.startGatewayClassLane): the project's records, the runtime's write of the mark,
// and a clock the test holds, which RunOnce drains at.
type gatewayRowRig struct {
	pool   *store.Pool
	st     *store.Store
	runner *outbox
	clock  *heldClock
	logs   *logtest.Buffer
}

func newGatewayRowRig(t *testing.T) *gatewayRowRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	rig := &gatewayRowRig{pool: pool, st: st, clock: microClock(), logs: &logtest.Buffer{}}
	log := slog.New(slog.NewJSONHandler(rig.logs, nil))
	rig.runner = &outbox{pool: pool, dispatchProject: "LEGION", project: "legion", records: record.NewStore(), log: log}
	rig.runner.records = projectRecords{Store: record.NewStore(), project: "LEGION", wake: rig.runner.wake, log: log}
	rig.runner.now, rig.runner.clock = rig.clock.Now, rig.clock
	return rig
}

// logger is the rig's log, which the runtime the test builds writes to beside the outbox.
func (r *gatewayRowRig) logger() *slog.Logger { return slog.New(slog.NewJSONHandler(r.logs, nil)) }

// queue writes a gateway_class row of target, due now, keyed as the daemon keys it.
func (r *gatewayRowRig) queue(t *testing.T, target record.GatewayClass) {
	t.Helper()
	row := mustOutboxRow(t, record.GatewayClassKey("LEGION", target), target, r.clock.Now())
	enqueueOutbox(t, r.pool, r.runner.records, row)
}

// drain runs every row due at the clock's time, as one sweep of the lane would.
func (r *gatewayRowRig) drain(t *testing.T) {
	t.Helper()
	if err := r.runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// gatewayRow is one gateway_class row the outbox holds.
type gatewayRow struct {
	id       int64
	issue    string
	target   record.GatewayClass
	nextAt   time.Time
	attempts int
	leased   bool
}

// gatewayRows is every gateway_class row the outbox holds, in id order.
func gatewayRows(t *testing.T, pool *store.Pool) []gatewayRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, issue, payload, next_at, attempts, lease_token <> ''
		from outbox where kind = $1 order by id`, string(record.OutboxKindGatewayClass))
	if err != nil {
		t.Fatalf("list the gateway_class rows: %v", err)
	}
	defer rows.Close()
	var held []gatewayRow
	for rows.Next() {
		var row gatewayRow
		var payload []byte
		if err := rows.Scan(&row.id, &row.issue, &payload, &row.nextAt, &row.attempts, &row.leased); err != nil {
			t.Fatalf("scan a gateway_class row: %v", err)
		}
		if err := json.Unmarshal(payload, &row.target); err != nil {
			t.Fatalf("decode the gateway_class row %d: %v", row.id, err)
		}
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the gateway_class rows: %v", err)
	}
	return held
}

// seedMarkRecord records issue, and takes out the gateway_class row its first write queued where
// the record is high, so the rows a test reads are the ones it queues itself.
func seedMarkRecord(t *testing.T, pool *store.Pool, issue record.Issue) {
	t.Helper()
	putOutboxIssue(t, pool, record.NewStore(), issue)
	if _, err := pool.Exec(context.Background(), `delete from outbox where kind = $1`, string(record.OutboxKindGatewayClass)); err != nil {
		t.Fatalf("take out the row the record's first write queued: %v", err)
	}
}

// setGatewayClassSeq sets the record of key's gateway-class counter, as the changes of its class
// before the test would have raised it.
func setGatewayClassSeq(t *testing.T, pool *store.Pool, key string, seq int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update issues set gateway_class_seq = $2 where key = $1`, key, seq); err != nil {
		t.Fatalf("set the gateway-class counter of %s: %v", key, err)
	}
}

// p0Record is the record of key at its own priority, a root of its own tree in the workflow.
func p0Record(key string, priority record.Priority) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: key, Title: "Mark", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", Priority: priority}
}

// runtimeLines is every line of the rig's log whose message is msg, decoded.
func (r *gatewayRowRig) runtimeLines(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for _, line := range loggedMessages(t, r.logs.String(), msg) {
		if line["msg"] == msg {
			found = append(found, line)
		}
	}
	return found
}

// markLines is every line the Sandbox runtime wrote of a write of the mark, the attempt's end.
func (r *gatewayRowRig) markLines(t *testing.T) []map[string]any {
	t.Helper()
	return loggedMessages(t, r.logs.String(), "sandbox runtime: ")
}

// noMarks is a runtime that writes no gateway-class mark: the fake with every method but
// runtime.GatewayClassWriter's, as the tmux runtime implements none of it.
type noMarks struct{ runtime.Runtime }

// finishFails is the outbox's store with the next fails finishes of a leased row failing, as a
// run the daemon's stop cut short leaves its transaction rolled back, and the next blocks finishes
// held until their transaction's context ends, as a statement a locked row or a stalled server
// holds is.
type finishFails struct {
	record.Store
	fails, blocks atomic.Int32
}

func (s *finishFails) FinishLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	if s.blocks.Add(-1) >= 0 {
		<-ctx.Done()
		return ctx.Err()
	}
	s.blocks.Store(0)
	if s.fails.Add(-1) >= 0 {
		return errors.New("the daemon stopped before the row's finish committed")
	}
	s.fails.Store(0)
	return s.Store.FinishLeasedOutbox(ctx, tx, id, leaseToken)
}

// A gateway_class row's run is one write of its target's mark, and the row's own pace when the
// write does not land: Kubernetes' refusal finishes the row and queues one more naming the uid
// the try read, due five seconds later whatever the number of tries before it, never on the
// outbox's backoff; a row whose Sandbox is gone, or holds another uid, finishes with no row after it
// and no request; each follow-up is a fresh write that reads the Sandbox and the record and logs
// only what it found and did; a runtime that writes no mark finishes the row with no act; a row
// that names no uid makes no request and queues one naming the uid it read, due at once; and a row
// whose finish did not commit after a refusal finds, at its next run, the Sandbox it was for gone
// once it was made again under its name, and sends that new Sandbox nothing.
func TestAGatewayClassRowRetriesAtItsOwnPaceUntilItLandsOrTheSandboxIsGone(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	name := sandbox.SandboxName(mustClaimToken(t, key, "implementer"))

	t.Run("a refusal queues its follow-up five seconds later, past the sixth try too", func(t *testing.T) {
		t.Parallel()
		rig := newGatewayRowRig(t)
		rt := fake.NewRuntime()
		rig.runner.marks = rt
		rt.ScriptGatewayClassWrite(runtime.GatewayClassTarget{Issue: key}, runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: "uid-read"}, nil)
		rig.queue(t, record.GatewayClass{Issue: key, SandboxUID: "uid-row"})
		for try := 1; try <= 8; try++ {
			ran := rig.clock.Now()
			rig.drain(t)
			calls := rt.CallsOf("WriteGatewayClass")
			if len(calls) != try {
				t.Fatalf("try %d: %d writes, want one a try", try, len(calls))
			}
			if want := map[bool]string{true: "uid-row", false: "uid-read"}[try == 1]; calls[try-1].GatewayClass != (runtime.GatewayClassTarget{Issue: key, SandboxUID: want}) {
				t.Fatalf("try %d wrote %+v, want %s pinned to %s", try, calls[try-1].GatewayClass, key, want)
			}
			rows := gatewayRows(t, rig.pool)
			if len(rows) != 1 {
				t.Fatalf("try %d left %d gateway_class rows, want the one follow-up: %+v", try, len(rows), rows)
			}
			follow := rows[0]
			if follow.issue != key || follow.target != (record.GatewayClass{Issue: key, SandboxUID: "uid-read"}) || follow.attempts != 0 || follow.leased {
				t.Fatalf("try %d's follow-up is %+v, want a fresh row of %s naming the uid the try read", try, follow, key)
			}
			if want := ran.Add(gatewayClassPace); !follow.nextAt.Equal(want) {
				t.Fatalf("try %d's follow-up is due at %s, want %s: the held clock's %s and the row's pace %s", try, follow.nextAt, want, ran, gatewayClassPace)
			}
			// Not due before its pace: a drain at the try's own moment runs nothing.
			rig.drain(t)
			if got := len(rt.CallsOf("WriteGatewayClass")); got != try {
				t.Fatalf("try %d's follow-up ran at once (%d writes), want it held to its pace", try, got)
			}
			rig.clock.advance(follow.nextAt.Sub(ran))
		}
	})

	t.Run("a follow-up that finds its Sandbox gone, or another uid, finishes with no request", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			held  []map[string]any
			found string
		}{
			{name: "no Sandbox", found: "no Sandbox"},
			{name: "another uid", held: []map[string]any{markedSandbox(name, "uid-new", key, "", "")}, found: "another uid, uid-new"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				rig := newGatewayRowRig(t)
				api := newMarkAPI(t, tc.held...)
				rig.runner.marks = markRuntime(t, api, rig.st, rig.logger())
				rig.queue(t, record.GatewayClass{Issue: key, SandboxUID: "uid-old"})
				rig.drain(t)
				if rows := gatewayRows(t, rig.pool); len(rows) != 0 {
					t.Fatalf("the row left %+v, want no follow-up", rows)
				}
				if patches := api.patched(); patches != 0 {
					t.Fatalf("the row sent %d patches, want none", patches)
				}
				gone := rig.runtimeLines(t, markGoneLog)
				if len(gone) != 1 || gone[0]["sandbox"] != name || gone[0]["uid"] != "uid-old" || gone[0]["found"] != tc.found {
					t.Fatalf("the gone lines are %v, want one naming %s at uid-old, found %q", gone, name, tc.found)
				}
			})
		}
		// The fake's own answer, for a runtime that reads the Sandbox gone: the row ends with it.
		rig := newGatewayRowRig(t)
		rt := fake.NewRuntime()
		rig.runner.marks = rt
		rt.ScriptGatewayClassWrite(runtime.GatewayClassTarget{Controller: true}, runtime.GatewayClassWrite{Outcome: runtime.GatewayClassGone, SandboxUID: "uid-c"}, nil)
		rig.queue(t, record.GatewayClass{Controller: true, SandboxUID: "uid-c"})
		rig.drain(t)
		if rows := gatewayRows(t, rig.pool); len(rows) != 0 {
			t.Fatalf("the controller's gone row left %+v, want none", rows)
		}
	})

	// Each follow-up is a fresh write: it reads the Sandbox by the uid its row names and the
	// record, decides by the Sandbox runtime's decideMark, and logs what it found and did, never
	// what became of the try before it. The first try of each row is refused (403).
	t.Run("each follow-up is a fresh write", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			// priority and seq are the record of the key, none where recorded is false.
			recorded bool
			priority record.Priority
			seq      int64
			// label and counter are the template before the first try.
			label, counter string
			// between is the template the Sandbox carries before the follow-up runs, as another
			// writer left it, "" for each to leave the template as the refused try found it.
			betweenLabel, betweenCounter string
			// msg is the one line the follow-up writes, and fields what it names; wantLabel and
			// wantCounter the template it leaves.
			msg                    string
			fields                 map[string]any
			wantLabel, wantCounter string
			patches                int
		}{
			{name: "the template already carries the record's counter 9", recorded: true, priority: record.P0, seq: 9,
				counter: "8", betweenLabel: "high", betweenCounter: "9",
				msg: markUnneededLog9, fields: map[string]any{"class": "high", "recordCounter": float64(9), "templateCounter": float64(9)},
				wantLabel: "high", wantCounter: "9", patches: 1},
			{name: "a launch wrote 7 over the refused 8's 5", recorded: true, priority: record.P0, seq: 8,
				counter: "5", betweenLabel: "high", betweenCounter: "7",
				msg: markWrittenLog, fields: map[string]any{"value": "high", "counter": "8", "cause": "own P0"},
				wantLabel: "high", wantCounter: "8", patches: 2},
			{name: "a refused removal of a key with no record", label: "high", counter: "2",
				msg: markWrittenLog, fields: map[string]any{"value": "removed", "counter": "removed", "cause": "no record"},
				patches: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				rig := newGatewayRowRig(t)
				if tc.recorded {
					seedMarkRecord(t, rig.pool, p0Record(key, tc.priority))
					setGatewayClassSeq(t, rig.pool, key, tc.seq)
				}
				api := newMarkAPI(t, markedSandbox(name, "uid-1", key, tc.label, tc.counter))
				rig.runner.marks = markRuntime(t, api, rig.st, rig.logger())
				api.refuseNext(1)
				rig.queue(t, record.GatewayClass{Issue: key, SandboxUID: "uid-1"})
				rig.drain(t)
				rows := gatewayRows(t, rig.pool)
				if len(rows) != 1 || rows[0].target != (record.GatewayClass{Issue: key, SandboxUID: "uid-1"}) {
					t.Fatalf("the refused try left %+v, want its follow-up naming uid-1", rows)
				}
				if refused := rig.runtimeLines(t, markRefusedLog); len(refused) != 1 {
					t.Fatalf("the refused try logged %d refusals, want one", len(refused))
				}
				if tc.betweenCounter != "" {
					api.editTemplateMetadata(t, name, func(metadata map[string]any) {
						metadata["labels"].(map[string]any)["legion.dev/gateway-class"] = tc.betweenLabel
						metadata["annotations"].(map[string]any)["legion.dev/gateway-class-seq"] = tc.betweenCounter
					})
				}
				before := len(rig.markLines(t))
				rig.clock.advance(5 * time.Second)
				rig.drain(t)
				if rows := gatewayRows(t, rig.pool); len(rows) != 0 {
					t.Fatalf("the follow-up left %+v, want none", rows)
				}
				lines := rig.markLines(t)[before:]
				if len(lines) != 1 || lines[0]["msg"] != tc.msg {
					t.Fatalf("the follow-up logged %v, want the one line %q", lines, tc.msg)
				}
				for field, want := range tc.fields {
					if lines[0][field] != want {
						t.Errorf("the follow-up's line names %s %v, want %v: %v", field, lines[0][field], want, lines[0])
					}
				}
				for _, line := range lines {
					for _, word := range []string{"supersed", "earlier", "previous", "whose write"} {
						if strings.Contains(fmt.Sprint(line), word) {
							t.Errorf("the follow-up's line says %q of another write: %v", word, line)
						}
					}
				}
				if label, counter := api.templateMark(name); label != tc.wantLabel || counter != tc.wantCounter {
					t.Fatalf("the template carries %q at %q, want %q at %q", label, counter, tc.wantLabel, tc.wantCounter)
				}
				if patches := api.patched(); patches != tc.patches {
					t.Fatalf("%d patches reached the API, want %d", patches, tc.patches)
				}
			})
		}
	})

	t.Run("a runtime that writes no mark finishes the row with no act", func(t *testing.T) {
		t.Parallel()
		rt := fake.NewRuntime()
		for _, tc := range []struct {
			name    string
			runtime string
			rt      runtime.Runtime
		}{
			{name: "a runtime without the interface under kubernetes", runtime: "kubernetes", rt: noMarks{rt}},
			{name: "a runtime with it under tmux", runtime: "tmux", rt: rt},
		} {
			marks, ok := gatewayClassWriter(config.Config{Runtime: config.Runtime{Name: tc.runtime}}, tc.rt)
			if ok || marks != nil {
				t.Fatalf("%s writes the mark (%v), want none", tc.name, marks)
			}
		}
		if marks, ok := gatewayClassWriter(config.Config{Runtime: config.Runtime{Name: "kubernetes"}}, rt); !ok || marks != rt {
			t.Fatalf("the fake under kubernetes writes the mark through %v, want the runtime itself", marks)
		}
		rig := newGatewayRowRig(t)
		rig.queue(t, record.GatewayClass{Issue: key})
		rig.drain(t)
		if rows := gatewayRows(t, rig.pool); len(rows) != 0 {
			t.Fatalf("the row left %+v under a runtime that writes no mark, want it finished", rows)
		}
	})

	t.Run("a row that names no uid pins the uid it read, due at once, with no request", func(t *testing.T) {
		t.Parallel()
		rig := newGatewayRowRig(t)
		seedMarkRecord(t, rig.pool, p0Record(key, record.P0))
		api := newMarkAPI(t, markedSandbox(name, "uid-7", key, "", ""))
		rig.runner.marks = markRuntime(t, api, rig.st, rig.logger())
		rig.queue(t, record.GatewayClass{Issue: key})
		ran := rig.clock.Now()
		rig.drain(t)
		rows := gatewayRows(t, rig.pool)
		if len(rows) != 1 || rows[0].target != (record.GatewayClass{Issue: key, SandboxUID: "uid-7"}) || rows[0].issue != key {
			t.Fatalf("the row that named no uid left %+v, want one row of %s naming uid-7", rows, key)
		}
		if !rows[0].nextAt.Equal(ran) {
			t.Fatalf("the pinned row is due at %s, want at once (%s)", rows[0].nextAt, ran)
		}
		if patches := api.patched(); patches != 0 {
			t.Fatalf("the row that named no uid sent %d patches, want none", patches)
		}
		rig.drain(t)
		if label, counter := api.templateMark(name); label != "high" || counter != "1" {
			t.Fatalf("the pinned row left the template at %q %q, want high at the record's counter 1", label, counter)
		}
	})

	t.Run("a row whose finish fails once still queues its pinned follow-up in the same run", func(t *testing.T) {
		t.Parallel()
		rig := newGatewayRowRig(t)
		failing := &finishFails{Store: rig.runner.records}
		rig.runner.records = failing
		seedMarkRecord(t, rig.pool, p0Record(key, record.P0))
		api := newMarkAPI(t, markedSandbox(name, "uid-7", key, "", ""))
		rig.runner.marks = markRuntime(t, api, rig.st, rig.logger())
		rig.queue(t, record.GatewayClass{Issue: key})
		failing.fails.Store(1)
		ran := rig.clock.Now()
		rig.drain(t)
		rows := gatewayRows(t, rig.pool)
		if len(rows) != 1 || rows[0].target != (record.GatewayClass{Issue: key, SandboxUID: "uid-7"}) || rows[0].leased || !rows[0].nextAt.Equal(ran) {
			t.Fatalf("the run whose first finish rolled back left %+v, want its pinned follow-up naming uid-7, unleased and due at once", rows)
		}
		if again := rig.runtimeLines(t, "outbox row finish not recorded; trying it again, so the row's follow-up is queued"); len(again) != 1 {
			t.Fatalf("the outbox logged %d lines of a finish tried again, want one: %v", len(again), again)
		}
		rig.drain(t)
		if label, counter := api.templateMark(name); label != "high" || counter != "1" {
			t.Fatalf("the pinned follow-up left the template at %q %q, want high at the record's counter 1", label, counter)
		}
	})

	t.Run("a row whose finish blocks once still queues its pinned follow-up within the finish's bound", func(t *testing.T) {
		t.Parallel()
		rig := newGatewayRowRig(t)
		failing := &finishFails{Store: rig.runner.records}
		rig.runner.records = failing
		seedMarkRecord(t, rig.pool, p0Record(key, record.P0))
		api := newMarkAPI(t, markedSandbox(name, "uid-8", key, "", ""))
		rig.runner.marks = markRuntime(t, api, rig.st, rig.logger())
		rig.queue(t, record.GatewayClass{Issue: key})
		failing.blocks.Store(1)
		drained := make(chan error, 1)
		go func() { drained <- rig.runner.RunOnce(context.Background()) }()
		if err := testwait.ReceiveWithin(t, gatewayClassFinishTry+gatewayClassFinishPause+3*time.Second, "the end of the run whose first finish blocked",
			fmt.Sprintf("the run does not end its blocked try at %s and commit the next one", gatewayClassFinishTry), drained); err != nil {
			t.Fatal(err)
		}
		rows := gatewayRows(t, rig.pool)
		if len(rows) != 1 || rows[0].target != (record.GatewayClass{Issue: key, SandboxUID: "uid-8"}) || rows[0].leased {
			t.Fatalf("the run whose first finish blocked left %+v, want its pinned follow-up naming uid-8, unleased", rows)
		}
	})

	t.Run("a landed write whose finish blocks frees the lane within the finish's budget", func(t *testing.T) {
		t.Parallel()
		rig := newGatewayRowRig(t)
		failing := &finishFails{Store: rig.runner.records}
		rig.runner.records = failing
		seedMarkRecord(t, rig.pool, p0Record(key, record.P0))
		api := newMarkAPI(t, markedSandbox(name, "uid-9", key, "", ""))
		rig.runner.marks = markRuntime(t, api, rig.st, rig.logger())
		rig.queue(t, record.GatewayClass{Issue: key, SandboxUID: "uid-9"})
		failing.blocks.Store(1)
		started := time.Now()
		done := make(chan error, 1)
		go func() { done <- rig.runner.RunOnce(context.Background()) }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(gatewayClassFinishBudget + 5*time.Second):
			t.Fatalf("the run whose landed write's finish blocked still holds the lane after %s, want it freed within the finish's budget of %s", time.Since(started), gatewayClassFinishBudget)
		}
		if label, counter := api.templateMark(name); label != "high" || counter != "1" {
			t.Fatalf("the write left the template at %q %q, want high at the record's counter 1", label, counter)
		}
		if lines := rig.runtimeLines(t, "outbox row finish not recorded; it runs again when its lease expires"); len(lines) != 1 {
			t.Fatalf("the outbox logged %d lines of a finish not recorded, want one: %v", len(lines), lines)
		}
		if again := rig.runtimeLines(t, "outbox row finish not recorded; trying it again, so the row's follow-up is queued"); len(again) != 0 {
			t.Fatalf("the outbox tried a finish that queues nothing again: %v", again)
		}
	})

	t.Run("a row run again after its finish rolled back finds a replaced Sandbox gone", func(t *testing.T) {
		t.Parallel()
		rig := newGatewayRowRig(t)
		failing := &finishFails{Store: rig.runner.records}
		rig.runner.records = failing
		seedMarkRecord(t, rig.pool, p0Record(key, record.P0))
		api := newMarkAPI(t, markedSandbox(name, "uid-1", key, "", ""))
		rig.runner.marks = markRuntime(t, api, rig.st, rig.logger())
		rig.queue(t, record.GatewayClass{Issue: key, SandboxUID: "uid-1"})
		api.refuseNext(1)
		// Every try of the finish fails, as a store that stays down fails them.
		failing.fails.Store(gatewayClassFinishTries)
		rig.drain(t)
		rows := gatewayRows(t, rig.pool)
		if len(rows) != 1 || rows[0].target != (record.GatewayClass{Issue: key, SandboxUID: "uid-1"}) || !rows[0].leased {
			t.Fatalf("the run whose every finish rolled back left %+v, want its own row still leased and no follow-up", rows)
		}
		api.replace(name, "uid-2", markedSandbox(name, "uid-2", key, "", ""))
		rig.clock.advance(outboxLease + time.Second)
		rig.drain(t)
		if rows := gatewayRows(t, rig.pool); len(rows) != 0 {
			t.Fatalf("the run again left %+v, want the row finished with no follow-up", rows)
		}
		if patches := api.patched(); patches != 1 {
			t.Fatalf("%d patches reached the API, want the one refused: none to the new Sandbox", patches)
		}
		gone := rig.runtimeLines(t, markGoneLog)
		if len(gone) != 1 || gone[0]["uid"] != "uid-1" || gone[0]["found"] != "another uid, uid-2" {
			t.Fatalf("the gone lines are %v, want one naming the Sandbox of uid-1 gone for uid-2", gone)
		}
		if label, counter := api.templateMark(name); label != "" || counter != "" {
			t.Fatalf("the new Sandbox's template carries %q %q, want what its own launch left", label, counter)
		}
	})
}

// A trigger queued for a pinned target whose refused write already queued a follow-up joins that
// follow-up rather than adding a row, and takes the earlier of the two due times, so it runs at
// once; its own refusal then leaves one follow-up a pace after that run.
func TestGatewayClassRefusedTriggersKeepOneQueuedRow(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	target := record.GatewayClass{Issue: key, SandboxUID: "uid-1"}
	pinned := runtime.GatewayClassTarget(target)
	rig := newGatewayRowRig(t)
	rt := fake.NewRuntime()
	rig.runner.marks = rt
	rt.ScriptGatewayClassWrite(runtime.GatewayClassTarget{Issue: key},
		runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: target.SandboxUID}, nil)

	t0 := rig.clock.Now()
	rig.queue(t, target)
	rig.drain(t)
	if calls := rt.CallsOf("WriteGatewayClass"); len(calls) != 1 || calls[0].GatewayClass != pinned {
		t.Fatalf("the first trigger made the writes %+v, want one pinned to %+v", calls, pinned)
	}
	rows := gatewayRows(t, rig.pool)
	if len(rows) != 1 || rows[0].target != target || rows[0].leased || !rows[0].nextAt.Equal(t0.Add(gatewayClassPace)) {
		t.Fatalf("the first refusal left %+v, want one unleased follow-up of %+v due at %s", rows, target, t0.Add(gatewayClassPace))
	}

	rig.clock.advance(time.Second)
	t1 := rig.clock.Now()
	rig.queue(t, target)
	rows = gatewayRows(t, rig.pool)
	if len(rows) != 1 || rows[0].target != target || !rows[0].nextAt.Equal(t1) {
		t.Fatalf("the trigger queued beside the follow-up left %+v, want one row of %+v due at the earlier %s", rows, target, t1)
	}

	rig.drain(t)
	calls := rt.CallsOf("WriteGatewayClass")
	if len(calls) != 2 || calls[0].GatewayClass != pinned || calls[1].GatewayClass != pinned {
		t.Fatalf("the two triggers made the writes %+v, want two pinned to %+v", calls, pinned)
	}
	rows = gatewayRows(t, rig.pool)
	if len(rows) != 1 {
		t.Fatalf("the second refusal left %d gateway_class rows: %+v, want one queued follow-up", len(rows), rows)
	}
	follow := rows[0]
	if follow.target != target || follow.leased || follow.attempts != 0 || !follow.nextAt.Equal(t1.Add(gatewayClassPace)) {
		t.Fatalf("the follow-up is %+v, want %+v unleased, at no attempt, due at %s", follow, target, t1.Add(gatewayClassPace))
	}

	rig.drain(t)
	if calls := rt.CallsOf("WriteGatewayClass"); len(calls) != 2 {
		t.Fatalf("a further sweep at %s made %d writes, want the two before it: the follow-up is not due", t1, len(calls))
	}
}

// A refused run queued again under its lease frees the row before enqueueing its follow-up.
// That follow-up merges into the freed row and keeps the trigger due at once.
func TestGatewayClassRefusedFollowUpKeepsATriggerQueuedDuringItsRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const key = "LEGION-208"
	target := record.GatewayClass{Issue: key, SandboxUID: "uid-read"}
	rig := newGatewayRowRig(t)
	rt := fake.NewRuntime()
	rig.runner.marks = rt
	rt.ScriptGatewayClassWrite(runtime.GatewayClassTarget{Issue: key},
		runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: target.SandboxUID}, nil)
	rig.queue(t, target)
	queued := gatewayRows(t, rig.pool)[0]
	var running record.OutboxRow
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var claimed bool
		var err error
		running, claimed, err = rig.runner.records.ClaimRow(ctx, tx, queued.id, rig.clock.Now(), time.Minute)
		if err == nil && !claimed {
			t.Fatal("the gateway-class lane did not claim its due row")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rig.queue(t, target)
	if err := rig.runner.gatewayClass(ctx, running, target); err != nil {
		t.Fatal(err)
	}
	rows := gatewayRows(t, rig.pool)
	if len(rows) != 1 {
		t.Fatalf("the refused run queued again left %+v, want one freed row", rows)
	}
	follow := rows[0]
	if follow.id != queued.id || follow.target != target || follow.leased || follow.attempts != 0 ||
		!follow.nextAt.Equal(rig.clock.Now()) {
		t.Fatalf("follow-up = %+v, want the original row %d freed and due at once", follow, queued.id)
	}
}

// Every gateway_class row is keyed so the project's own outbox runs it: the row of an issue of the
// project by the issue, and the rows of the controller, of an operator's spawn of another project's
// key and of a Sandbox named by its name by the bare project key. Each is queued (no refusal of
// projectRecords.Enqueue, and no line of one), the boot's and the launch callback's alike, wakes its
// lane as it commits, and is run there.
func TestAGatewayClassRowIsKeyedSoItsProjectsOutboxRunsIt(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	// The trigger keeps the key each gateway_class row is queued under, in the transaction that
	// queues it: the table outlives the rows, which the lanes end. The database is this test's own.
	if _, err := pool.Exec(context.Background(), `
		create table gateway_keys_seen (issue text not null, payload jsonb not null);
		create function gateway_keys_seen() returns trigger language plpgsql as $$
		begin
			if new.kind = 'gateway_class' then
				insert into gateway_keys_seen (issue, payload) values (new.issue, new.payload);
			end if;
			return new;
		end $$;
		create trigger gateway_keys_seen after insert on outbox for each row execute function gateway_keys_seen();`); err != nil {
		t.Fatalf("keep the keys the gateway_class rows are queued under: %v", err)
	}
	clock := microClock()
	logs := &logtest.Buffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	rt := fake.NewRuntime()
	runner := &outbox{pool: pool, dispatchProject: "LEGION", project: "legion", marks: rt, log: log}
	runner.records = projectRecords{Store: record.NewStore(), project: "LEGION", wake: runner.wake, log: log}
	runLanes(t, runner, clock)
	// The boot's step and the launch's word queue their rows due at the wall clock's now; the lanes
	// list them at the held clock's, which is set ahead so each row is due when its commit wakes it.
	clock.advance(time.Hour)
	w := &workflowRuntime{pool: pool, records: runner.records, dispatchProject: "LEGION", projectID: "legion", log: log, bootRecord: 41}

	boot := []runtime.GatewayClassTarget{
		{Issue: "LEGION-208", SandboxUID: "uid-issue"},
		{Controller: true, SandboxUID: "uid-controller"},
		{Issue: "OTHER-5", SandboxUID: "uid-spawn"},
		{Sandbox: "legion-cache-acme-widgets", SandboxUID: "uid-cache"},
	}
	rt.ScriptGatewayClassDifferences(boot, nil)
	if err := w.queueGatewayClassBoot(context.Background(), rt); err != nil {
		t.Fatalf("the boot's step: %v", err)
	}
	if calls := rt.CallsOf("GatewayClassDifferences"); len(calls) != 1 {
		t.Fatalf("the boot asked the differences %+v, want once", calls)
	}
	marks := &launchMarks{}
	stopMarks := marks.bind(context.Background(), w.enqueueGatewayClass, log)
	defer stopMarks()
	refused := runtime.GatewayClassTarget{Controller: true, SandboxUID: "uid-controller-launch"}
	marks.refused(context.Background(), refused)
	spawned := runtime.GatewayClassTarget{Issue: "OTHER-6"}
	marks.refused(context.Background(), spawned)

	want := map[runtime.GatewayClassTarget]string{
		boot[0]: "LEGION-208", boot[1]: "LEGION", boot[2]: "LEGION", boot[3]: "LEGION", refused: "LEGION",
		spawned: "LEGION", {Issue: "OTHER-6", SandboxUID: fake.UnscriptedSandboxUID(spawned)}: "LEGION",
	}
	testwait.Eventually(t, "every row ran on its lane and the outbox holds none", func() bool {
		return len(gatewayRows(t, pool)) == 0 && len(rt.CallsOf("WriteGatewayClass")) == len(want)
	})
	for _, call := range rt.CallsOf("WriteGatewayClass") {
		if _, ok := want[call.GatewayClass]; !ok {
			t.Errorf("the lane wrote %+v, which no row of the test names", call.GatewayClass)
		}
	}
	for _, line := range loggedMessages(t, logs.String(), "outbox: refused a row keyed by another project's issue") {
		t.Errorf("projectRecords refused a row: %v", line)
	}
	seen, err := pool.Query(context.Background(), `select issue, payload from gateway_keys_seen`)
	if err != nil {
		t.Fatalf("read the keys the rows were queued under: %v", err)
	}
	defer seen.Close()
	queued := map[runtime.GatewayClassTarget]string{}
	for seen.Next() {
		var key string
		var payload []byte
		if err := seen.Scan(&key, &payload); err != nil {
			t.Fatalf("scan a queued key: %v", err)
		}
		var row record.GatewayClass
		if err := json.Unmarshal(payload, &row); err != nil {
			t.Fatalf("decode a queued row's payload: %v", err)
		}
		queued[runtime.GatewayClassTarget{Issue: row.Issue, Controller: row.Controller, Sandbox: row.Sandbox, SandboxUID: row.SandboxUID}] = key
	}
	if err := seen.Err(); err != nil {
		t.Fatalf("read the keys the rows were queued under: %v", err)
	}
	if !maps.Equal(queued, want) {
		t.Errorf("the rows were queued under the keys %v, want %v", queued, want)
	}
	lines := loggedMessages(t, logs.String(), gatewayClassBootLine)
	if len(lines) != 1 || lines[0]["rows"] != float64(len(boot)) || lines[0]["boot"] != float64(41) {
		t.Fatalf("the boot's lines are %v, want one naming its %d rows at boot 41", lines, len(boot))
	}
}

// The boot's own runner of the gateway-class lane (startGatewayClassLane) writes a row it is woken
// for, and once stopGatewayClassMarks returns it takes no row: a row queued and woken after the stop
// stays queued, and the runtime is asked no write of it. run calls that stop before supervision's
// stop, whose wait has no bound, and before the store closes, so no write of the mark runs once
// the daemon has begun to stop. A second call returns at once.
func TestTheGatewayClassLaneTakesNoRowOnceItsStopReturns(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	logs := &logtest.Buffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	rt := fake.NewRuntime()
	w := &workflowRuntime{pool: pool, dispatchProject: "LEGION", projectID: "legion", log: log, bootRecord: 41, outboxSweep: time.Hour}
	w.records = projectRecords{Store: record.NewStore(), project: "LEGION", wake: w.wakeOutbox, log: log}
	if err := w.startGatewayClassLane(t.Context(), rt); err != nil {
		t.Fatal(err)
	}
	if err := w.enqueueGatewayClass(t.Context(), runtime.GatewayClassTarget{Controller: true, SandboxUID: "uid-controller"}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the lane to write the row queued while it runs", func() bool {
		return len(rt.CallsOf("WriteGatewayClass")) == 1 && len(gatewayRows(t, pool)) == 0
	})
	w.stopGatewayClassMarks()
	w.stopGatewayClassMarks()
	if err := w.enqueueGatewayClass(t.Context(), runtime.GatewayClassTarget{Issue: "LEGION-208", SandboxUID: "uid-issue"}); err != nil {
		t.Fatal(err)
	}
	// A lane that still ran would take the woken row within milliseconds, as it took the first.
	time.Sleep(time.Second)
	if calls := rt.CallsOf("WriteGatewayClass"); len(calls) != 1 {
		t.Fatalf("the runtime was asked %d writes, want only the one before the stop: %+v", len(calls), calls)
	}
	if rows := gatewayRows(t, pool); len(rows) != 1 {
		t.Fatalf("the outbox holds %+v after the stop, want the row queued after it, untaken", rows)
	}
}

// A launch's word of a due mark (launchMarks.refused) returns at once while the store holds the
// queue of its row, and the holder owns the row from then: a queue that fails is logged at Warn and
// tried again until it lands, once. A word given after the holder stopped is logged at Error, so
// none is lost without a line.
func TestALaunchsWordIsTakenAtOnceAndQueuedUntilItLands(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	target := runtime.GatewayClassTarget{Issue: "LEGION-208", SandboxUID: "uid-issue"}
	held := make(chan struct{})
	var mu sync.Mutex
	var queued []runtime.GatewayClassTarget
	calls := 0
	queue := func(ctx context.Context, targets ...runtime.GatewayClassTarget) error {
		mu.Lock()
		calls++
		call := calls
		mu.Unlock()
		if call == 1 {
			// The store holds the first queue until the test lets it go, then refuses it.
			select {
			case <-held:
			case <-ctx.Done():
			}
			return errors.New("the store refused the row")
		}
		mu.Lock()
		queued = append(queued, targets...)
		mu.Unlock()
		return nil
	}
	marks := &launchMarks{}
	stop := marks.bind(context.Background(), queue, log)
	started := time.Now()
	marks.refused(context.Background(), target)
	if took := time.Since(started); took > time.Second {
		t.Fatalf("the launch's word took %s to hand over while the store held its queue, want it taken at once", took)
	}
	close(held)
	testwait.Eventually(t, "the word's row to be queued after the store refused it once", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(queued) == 1 && queued[0] == target
	})
	if again := loggedMessages(t, logs.String(), "daemon: the gateway-class write a launch could not make is not queued yet; trying again"); len(again) != 1 {
		t.Fatalf("the holder logged %d lines of a queue tried again, want one: %v", len(again), again)
	}
	stop()
	marks.refused(context.Background(), runtime.GatewayClassTarget{Controller: true, SandboxUID: "uid-late"})
	if dropped := loggedMessages(t, logs.String(), "daemon: the gateway-class write a launch could not make was not queued; the daemon's next start finds the mark among its differences"); len(dropped) != 1 {
		t.Fatalf("the holder logged %d lines of a word given after its stop, want one: %v", len(dropped), dropped)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queued) != 1 {
		t.Fatalf("the holder queued %+v, want only the word given before its stop", queued)
	}
}

// A burst of launch words larger than any fixed buffer waits in full while the store holds the
// first queue, each target's row is queued once when the store lets go, a target told twice before
// its row is queued is queued once, and no word is dropped.
func TestABurstOfLaunchWordsIsQueuedInFull(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	held := make(chan struct{})
	var mu sync.Mutex
	queued := map[runtime.GatewayClassTarget]int{}
	first := true
	queue := func(ctx context.Context, targets ...runtime.GatewayClassTarget) error {
		mu.Lock()
		wait := first
		first = false
		mu.Unlock()
		if wait {
			select {
			case <-held:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		mu.Lock()
		defer mu.Unlock()
		for _, target := range targets {
			queued[target]++
		}
		return nil
	}
	marks := &launchMarks{}
	stop := marks.bind(context.Background(), queue, slog.New(slog.NewJSONHandler(logs, nil)))
	defer stop()
	const burst = 600
	for i := range burst {
		marks.refused(context.Background(), runtime.GatewayClassTarget{Issue: fmt.Sprintf("LEGION-%d", i), SandboxUID: "uid"})
	}
	marks.refused(context.Background(), runtime.GatewayClassTarget{Issue: "LEGION-599", SandboxUID: "uid"})
	close(held)
	testwait.Eventually(t, "every word of the burst to be queued", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(queued) == burst
	})
	mu.Lock()
	defer mu.Unlock()
	for target, n := range queued {
		if n != 1 {
			t.Errorf("the holder queued %+v %d times, want once", target, n)
		}
	}
	if dropped := loggedMessages(t, logs.String(), "daemon: the gateway-class write a launch could not make was not queued; the daemon's next start finds the mark among its differences"); len(dropped) != 0 {
		t.Errorf("the holder dropped %d words of the burst, want none: %v", len(dropped), dropped)
	}
}

// A holder whose drainer ended because its context did, before any stop, logs at Error a word given
// after that, as it logs one given after its stop: no word enters a holder nobody drains.
func TestALaunchWordAfterTheDrainersContextEndedIsLogged(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	ctx, cancel := context.WithCancel(context.Background())
	marks := &launchMarks{}
	stop := marks.bind(ctx, func(context.Context, ...runtime.GatewayClassTarget) error { return nil }, slog.New(slog.NewJSONHandler(logs, nil)))
	defer stop()
	cancel()
	testwait.Eventually(t, "the drainer to close the holder's intake as its context ended", func() bool {
		marks.mu.Lock()
		defer marks.mu.Unlock()
		return marks.closed
	})
	marks.refused(context.Background(), runtime.GatewayClassTarget{Controller: true, SandboxUID: "uid-after"})
	if dropped := loggedMessages(t, logs.String(), "daemon: the gateway-class write a launch could not make was not queued; the daemon's next start finds the mark among its differences"); len(dropped) != 1 {
		t.Fatalf("the holder logged %d lines of a word given after its drainer ended, want one: %v", len(dropped), dropped)
	}
}

// run's last wait for the gateway-class lane (closeWorkflowConnections) ends within the NATS
// close's own bound, natsCloseTimeout, even where the lane never returns, and says so in one Warn
// line; a lane that returns ends the wait at once and logs nothing.
func TestRunsLastWaitForTheGatewayClassLaneIsBounded(t *testing.T) {
	t.Parallel()
	for name, returns := range map[string]bool{"a lane that never returns": false, "a lane that returns": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := &logtest.Buffer{}
			stuck := make(chan struct{})
			t.Cleanup(func() { close(stuck) })
			w := &workflowRuntime{stopGatewayClassLane: func() {
				if !returns {
					<-stuck
				}
			}}
			done := make(chan time.Duration, 1)
			started := time.Now()
			go func() {
				closeWorkflowConnections(w, slog.New(slog.NewJSONHandler(logs, nil)))
				done <- time.Since(started)
			}()
			took := testwait.Receive(t, "run's last wait for the lane to end", done)
			warned := len(loggedMessages(t, logs.String(), "legion daemon stopped waiting for its gateway-class lane to stop")) == 1
			switch {
			case returns && (took > natsCloseTimeout/2 || warned):
				t.Fatalf("the wait for a lane that returns took %s and warned %t, want it to end at once with no line", took, warned)
			case !returns && (took < natsCloseTimeout || took > natsCloseTimeout+3*time.Second || !warned):
				t.Fatalf("the wait for a lane that never returns took %s and warned %t, want %s and one Warn line", took, warned, natsCloseTimeout)
			}
		})
	}
}
