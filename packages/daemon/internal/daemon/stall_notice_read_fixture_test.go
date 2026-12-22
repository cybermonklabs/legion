package daemon

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	stallReadRepo        = "acme/widgets"
	stallReadNumber      = 86
	stallReadHeadA       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	stallReadHeadB       = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	stallReadListenerEnv = "LEGION_E2E_STALL_NOTICE_LISTENER"
	stallReadListenerPin = "22b9c62f658d894abcfb20dd8dc140dd534cc22b"
)

type stallReadAnswer struct {
	head, base string
	state      record.Mergeability
	gate       <-chan struct{}
}

type stallReadFixture struct {
	t                                      *testing.T
	cfg                                    config.Config
	pool                                   *store.Pool
	records                                record.Store
	key, natsURL, githubURL, reportSubject string
	listener                               *testenvoy.Listener
	stream                                 jetstream.Stream
	reports                                *nats.Subscription
	logs                                   *syncBuffer
	rt                                     *fake.Runtime
	publishes                              *atomic.Uint64
	takes                                  uint64
	apply                                  func(context.Context, string, string, intake.Fact) (intake.Result, error)
	sup                                    *supervisor
	answer                                 atomic.Pointer[stallReadAnswer]
	answers                                func(int32) stallReadAnswer
	reads, batchReads                      atomic.Int32
	allowRoleRow                           atomic.Int64
	allowMergeRow                          atomic.Int64
	releasedRows                           sync.Map // outbox row ID to its persisted created_at
	holdConfirm                            atomic.Bool
}

func newStallReadFixture(t *testing.T, at phase.Phase, withPull bool) *stallReadFixture {
	t.Helper()
	binary := os.Getenv(stallReadListenerEnv)
	if binary == "" {
		t.Skipf("%s must name the scratch Envoy listener built at %s; the stock release does not prove a take", stallReadListenerEnv, stallReadListenerPin)
	}
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatalf("read the scratch listener build information: %v", err)
	}
	var revision, modified string
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = setting.Value
		}
	}
	if info.Path != "github.com/sjawhar/envoy/cmd/listener" || revision != stallReadListenerPin || modified != "false" {
		t.Fatalf("scratch listener is %s at %s (modified=%s), want the clean listener at %s", info.Path, revision, modified, stallReadListenerPin)
	}
	// Unlike workflowNATS, let the listener create its real stream. A catch-all stream would
	// also store the transient relay frames a session receives on its core NATS subscription.
	_, natsURL := testnats.StartInProcess(t)
	testbuild.ProvisionFixtureBuckets(t, natsURL)
	broker := sharedScratchBroker()
	front := httptest.NewUnstartedServer(nil)
	t.Cleanup(front.Close)
	var publishes atomic.Uint64
	origin := "http://" + front.Listener.Addr().String()
	listener := testenvoy.Start(t, binary, natsURL, testenvoy.Options{Env: []string{
		"ENVOY_PUBLIC_URL=" + origin,
		"ENVOY_AGENT_SECRETS_URL=" + broker.url,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + broker.accountFile,
	}})
	target, err := url.Parse(listener.BaseURL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish" {
			publishes.Add(1)
		}
		proxy.ServeHTTP(w, r)
	})
	front.Start()
	pool := isolatedOutboxPool(t)
	cfg := workflowConfig(t, natsURL)
	cfg.PostgresDSN, cfg.EnvoyURL = pool.Config().ConnString(), front.URL
	cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	cfg.Runtime.Kubernetes.AgentSecrets = listenerBrokerConfig(front.URL).Runtime.Kubernetes.AgentSecrets
	cfg.DispatchTokenFile = ""
	f := &stallReadFixture{t: t, cfg: cfg, pool: pool, records: record.NewStore(),
		key: cfg.Project + "-1", natsURL: natsURL, listener: listener, logs: &syncBuffer{}, rt: fake.NewRuntime(),
		reportSubject: "notifications.legion." + cfg.Project + ".reports", publishes: &publishes}
	f.rt.InPod = true
	f.answer.Store(&stallReadAnswer{head: stallReadHeadA, base: "initial-base", state: record.MergeabilityMergeable})
	js := workflowJetStream(t, natsURL)
	f.stream, err = js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	reader := testnats.Connect(t, natsURL)
	f.reports, err = reader.SubscribeSync(f.reportSubject)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	seedWorkflowTree(t, cfg.PostgresDSN, project, runningRoot(f.key, at))
	if withPull {
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return f.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: f.key, Repo: stallReadRepo, Number: stallReadNumber,
				State: record.PullRequestOpen, Branch: claim.IssueBranch(f.key), Base: "main", HeadSHA: stallReadHeadA,
				HeadUpdatedAt: time.Now().UTC().Add(-time.Minute), Failing: []string{},
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
		}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *stallReadFixture) github(w http.ResponseWriter, r *http.Request) {
	const pulls = "/repos/" + stallReadRepo + "/pulls"
	pull := r.URL.Path == pulls+"/86"
	batch := r.URL.Path == "/graphql"
	if pull || batch {
		var asked []int
		if batch {
			asked = readBatchRequestWithToken(f.t, r, workflowAppToken)
			if !slices.Equal(asked, []int{stallReadNumber}) {
				http.Error(w, "want just pull request 86", http.StatusBadRequest)
				return
			}
			f.batchReads.Add(1)
		}
		number := f.reads.Add(1)
		answer := *f.answer.Load()
		if f.answers != nil {
			answer = f.answers(number)
		}
		if answer.gate != nil {
			select {
			case <-answer.gate:
			case <-r.Context().Done():
				return
			}
		}
		var mergeable *bool
		restState, graphMergeable, graphState := "unknown", "UNKNOWN", "UNKNOWN"
		switch answer.state {
		case record.MergeabilityMergeable:
			mergeable, restState, graphMergeable, graphState = new(true), "clean", "MERGEABLE", "CLEAN"
		case record.MergeabilityConflicting:
			mergeable, restState, graphMergeable, graphState = new(false), "dirty", "CONFLICTING", "DIRTY"
		}
		branch := claim.IssueBranch(f.key)
		if batch {
			node := batchNode(stallReadNumber, answer.head, graphMergeable, graphState)
			node["headRefName"], node["baseRefOid"] = branch, answer.base
			_, _ = io.WriteString(w, batchAnswer(f.t, asked, node))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": stallReadNumber, "state": "open", "mergeable": mergeable, "mergeable_state": restState,
			"base": map[string]string{"ref": "main", "sha": answer.base},
			"head": map[string]string{"ref": branch, "sha": answer.head},
		})
		return
	}
	switch r.URL.Path {
	case pulls, pulls + "/86/reviews", "/repos/" + stallReadRepo + "/rules/branches/main":
		_, _ = io.WriteString(w, `[]`)
	case "/repos/" + stallReadRepo + "/branches/main":
		_, _ = io.WriteString(w, `{"name":"main","protected":false}`)
	case "/repos/" + stallReadRepo:
		_, _ = io.WriteString(w, `{"full_name":"acme/widgets","default_branch":"main"}`)
	default:
		if !answerRoleFileRead(w, r) {
			http.NotFound(w, r)
		}
	}
}

func (f *stallReadFixture) boot() *daemon {
	f.t.Helper()
	if f.githubURL == "" {
		f.githubURL = githubtest.Server(f.t, githubtest.Spec{Handle: f.github})
	}
	o := fakeRuntime(f.rt, &built{})
	// The fake agents load no session. Let the pod's post-registration timer fire
	// so the next role can use the same pod.
	o.clock = nil
	o.podLoadSettle = time.Millisecond
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI, o.mergeStateRetry, o.outboxSweep = f.githubURL, 20*time.Millisecond, 50*time.Millisecond
	o.entrySweep = time.Hour
	o.supervising = func(sup *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		f.sup, f.apply = sup, apply
	}
	o.holdOutbox = func(row record.OutboxRow) bool {
		switch row.Kind {
		case record.OutboxKindConflictConfirm:
			return f.holdConfirm.Load()
		case record.OutboxKindRoleMessage, record.OutboxKindMergeForward:
			allowed := f.allowRoleRow.Load()
			if row.Kind == record.OutboxKindMergeForward {
				allowed = f.allowMergeRow.Load()
			}
			if row.ID != allowed {
				return true
			}
			f.releasedRows.LoadOrStore(row.ID, row.CreatedAt)
			return false
		default:
			return true
		}
	}
	return startDaemonLogging(f.t, f.cfg, o, slog.New(slog.NewJSONHandler(f.logs, nil)))
}

func (f *stallReadFixture) fact(source, id string, fact intake.Fact) {
	f.t.Helper()
	result, err := f.apply(f.t.Context(), source, id, fact)
	if err != nil || result.Refusal != nil {
		f.t.Fatalf("apply %s %s (%T): %v, refusal %+v", source, id, fact, err, result.Refusal)
	}
}

func (f *stallReadFixture) pull() *record.PullRequest {
	f.t.Helper()
	return recordedPull(f.t, f.pool, f.key)
}

func (f *stallReadFixture) secondRead() (record.ConflictConfirm, time.Time, bool) {
	f.t.Helper()
	var raw []byte
	var due time.Time
	var count int
	err := f.pool.QueryRow(f.t.Context(), `select payload, next_at, count(*) over () from outbox where issue = $1 and kind = $2`, f.key, record.OutboxKindConflictConfirm).Scan(&raw, &due, &count)
	if err == pgx.ErrNoRows {
		return record.ConflictConfirm{}, time.Time{}, false
	}
	if err != nil {
		f.t.Fatal(err)
	}
	if count != 1 {
		f.t.Fatalf("outbox has %d conflict confirm rows for %s, want one", count, f.key)
	}
	var payload record.ConflictConfirm
	if err := json.Unmarshal(raw, &payload); err != nil {
		f.t.Fatal(err)
	}
	return payload, due, true
}

func (f *stallReadFixture) conflictRows() map[int64]record.RoleMessage {
	f.t.Helper()
	found := make(map[int64]record.RoleMessage)
	for _, row := range roleMessageRows(f.t, f.pool, f.key) {
		var msg record.RoleMessage
		if err := json.Unmarshal(row.Payload, &msg); err != nil {
			f.t.Fatal(err)
		}
		if msg.Conflict != nil {
			found[row.ID] = msg
		}
	}
	return found
}

func (f *stallReadFixture) onlyConflictRow(role claim.Role, at phase.Phase, head string) int64 {
	f.t.Helper()
	rows := f.conflictRows()
	if len(rows) != 1 {
		f.t.Fatalf("conflict rows = %+v; want exactly one for %s in %s at %s", rows, role, at, head)
	}
	for id, msg := range rows {
		f.checkRow(msg, role, at, head)
		return id
	}
	panic("one row did not enumerate")
}

func (f *stallReadFixture) checkRow(msg record.RoleMessage, role claim.Role, at phase.Phase, head string) {
	f.t.Helper()
	wantRole := string(f.token(role))
	if c := msg.Conflict; c == nil || c.Head != head || c.Generation != 1 || c.Repo != stallReadRepo || c.Number != stallReadNumber || c.Phase != at || msg.Role != wantRole {
		f.t.Fatalf("row %+v (conflict %+v); want %s in %s at %s on %s#%d", msg, msg.Conflict, wantRole, at, head, stallReadRepo, stallReadNumber)
	}
}

func (f *stallReadFixture) rowEnded(id int64) {
	f.t.Helper()
	testwait.Eventually(f.t, fmt.Sprintf("outbox row %d to finish", id), func() bool {
		var found bool
		if err := f.pool.QueryRow(f.t.Context(), `select exists(select 1 from outbox where id = $1)`, id).Scan(&found); err != nil {
			f.t.Fatal(err)
		}
		return !found
	})
}

type stallReadWire struct {
	EventID         string `json:"event_id"`
	Source          string `json:"source"`
	SourceEventID   string `json:"source_event_id"`
	SourceDedupeKey string `json:"source_dedupe_key"`
	DedupeKey       string `json:"dedupe_key"`
	Topic           string `json:"topic"`
	Payload         string `json:"payload"`
}

type stallReadSession struct {
	id     string
	role   claim.Token
	kind   claim.Role
	frames chan *nats.Msg
}

func (f *stallReadFixture) token(role claim.Role) claim.Token {
	f.t.Helper()
	project, err := claim.ProjectToken(f.cfg.Project)
	if err != nil {
		f.t.Fatal(err)
	}
	token, err := claim.NewToken(project, f.key, role)
	if err != nil {
		f.t.Fatal(err)
	}
	return token
}

func (f *stallReadFixture) live(role claim.Role) stallReadSession {
	f.t.Helper()
	token := f.token(role)
	machine, ok := f.sup.Machine(token)
	if !ok {
		p, err := claim.ProjectToken(f.cfg.Project)
		if err != nil {
			f.t.Fatal(err)
		}
		machine, _, err = createPinnedForTest(f.t, f.sup, f.t.Context(), supervise.Claim{Token: token, Project: p, Tree: f.key,
			Issue: f.key, Role: role, State: supervise.StateQueued}, "Work the seeded issue.")
		if err != nil {
			f.t.Fatal(err)
		}
	}
	if machine.Claim().Generation == 0 {
		if err := machine.Handle(f.t.Context(), supervise.RequestSpawn{Claim: token}); err != nil {
			f.t.Fatal(err)
		}
	}
	// A role the daemon launched itself on a phase change is still launching until the runtime
	// records its process; the supervisor refuses a registration before then.
	testwait.Eventually(f.t, "the "+string(role)+" launch to record its process", func() bool {
		return machine.Claim().Locator != nil
	})
	session := machine.Claim().Session
	if session == "" {
		session = "ses_stall_" + string(role)
	}
	s := stallReadSession{id: session, role: token, kind: role, frames: make(chan *nats.Msg, 16)}
	conn := testnats.Connect(f.t, f.natsURL)
	if _, err := conn.Subscribe("notifications.envoy.deliver."+s.id, func(msg *nats.Msg) {
		if msg.Header.Get("Envoy-Probe") == "1" {
			_ = msg.Respond([]byte("done"))
			return
		}
		select {
		case s.frames <- msg:
		default:
			f.t.Error("more than 16 unconsumed stall notice frames")
		}
	}); err != nil {
		f.t.Fatal(err)
	}
	if err := conn.FlushWithContext(testwait.Context(f.t)); err != nil {
		f.t.Fatal(err)
	}
	f.listenerCall(http.MethodPost, "/v1/interests/subscribe", map[string]any{
		"session_id": s.id, "topics": []string{}, "self_subscribed": true,
		"delivery": map[string]any{"consumer": true, "epoch": "stall-notice-test"},
	})
	f.listenerCall(http.MethodPost, "/v1/roles/set", map[string]string{"session_id": s.id, "role": string(s.role)})
	readyClaimAs(f.t, f.sup, token, role, s.id)
	f.requireHolder(s)
	return s
}

func (f *stallReadFixture) listenerCall(method, path string, body any) []byte {
	f.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, f.listener.BaseURL()+path, bytes.NewReader(data))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.listener.Token())
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		f.t.Fatalf("%s %s = %d %s (%v)", method, path, resp.StatusCode, answer, err)
	}
	return answer
}

func (f *stallReadFixture) requireHolder(s stallReadSession) {
	f.t.Helper()
	var held struct {
		Holder string `json:"holder"`
		State  string `json:"holder_state"`
	}
	if err := json.Unmarshal(f.listenerCall(http.MethodGet, "/v1/roles/"+string(s.role), nil), &held); err != nil || held.Holder != s.id || held.State != "live" {
		f.t.Fatalf("holder of %s = %+v (%v), want live %s", s.role, held, err, s.id)
	}
	machine, ok := f.sup.Machine(s.role)
	if !ok {
		f.t.Fatalf("the daemon has no live claim for %s", s.role)
	}
	worker := machine.Claim()
	if worker.Session != s.id || worker.Generation != 1 ||
		(worker.State != supervise.StateReady && worker.State != supervise.StateIdle && worker.State != supervise.StateWorking) {
		f.t.Fatalf("daemon's %s claim = %+v, want live session %s at launch 1", s.kind, worker, s.id)
	}
}

func (f *stallReadFixture) storedCount(subject string) uint64 {
	f.t.Helper()
	info, err := f.stream.Info(f.t.Context(), jetstream.WithSubjectFilter(subject))
	if err != nil {
		f.t.Fatal(err)
	}
	return info.State.Subjects[subject]
}

func (f *stallReadFixture) take(s stallReadSession, id int64, wantText string) stallReadWire {
	f.t.Helper()
	var frame *nats.Msg
	select {
	case frame = <-s.frames:
	case <-time.After(20 * time.Second):
		f.t.Fatalf("no relay frame for %s, outbox row %d\nlistener: %s\ndaemon: %s", s.id, id, f.listener.Output(), f.logs.String())
	}
	var work stallReadWire
	if err := json.Unmarshal(frame.Data, &work); err != nil || work.EventID == "" || work.Topic != "notifications.role."+string(s.role) || !strings.Contains(work.Payload, wantText) || frame.Reply == "" {
		f.t.Fatalf("relay frame for %s: %+v (%v), want role %s and text %q", s.id, work, err, s.role, wantText)
	}
	if err := frame.Respond([]byte("received")); err != nil {
		f.t.Fatal(err)
	}
	// The frame has reached the relay, but the session has not taken it. Wait until the
	// outbox records its wait so the assertion cannot win a race with the HTTP return.
	testwait.WithinPolling(f.t, testwait.Bounded(f.t, 10*time.Second, time.Second), testwait.Poll,
		fmt.Sprintf("row %d to wait for a receipt after the listener stored the frame", id), func() bool {
			var waiting bool
			if err := f.pool.QueryRow(f.t.Context(), `select exists(select 1 from outbox
				where id = $1 and last_error like '%for Envoy''s dead letter or receipt%')`, id).Scan(&waiting); err != nil {
				f.t.Fatal(err)
			}
			return waiting
		})
	if stored := f.storedCount(f.reportSubject); stored != f.takes {
		f.t.Fatalf("before done, the listener holds %d reports for %d earlier takes", stored, f.takes)
	}
	pr := f.pull()
	if pr.ConflictNotice != nil && pr.ConflictNotice.Owner == s.role && pr.ConflictNotice.Delivered ||
		pr.MergeForward != nil && pr.MergeForward.Phase == phase.Merging && s.kind == claim.RoleMerger && pr.MergeForward.SentLaunch != 0 {
		f.t.Fatalf("outbox row %d earned launch credit from storage alone: notice %+v, ask %+v", id, pr.ConflictNotice, pr.MergeForward)
	}
	stamp, found := f.releasedRows.Load(id)
	if !found {
		f.t.Fatalf("outbox row %d had no persisted creation time recorded before release", id)
	}
	wantAt := stamp.(time.Time)
	if err := frame.Respond([]byte("done")); err != nil {
		f.t.Fatal(err)
	}
	msg, err := f.reports.NextMsg(20 * time.Second)
	if err != nil {
		f.t.Fatalf("the listener did not report %s taking %s: %v\n%s", s.id, work.EventID, err, f.listener.Output())
	}
	var receipt stallReadWire
	if err := json.Unmarshal(msg.Data, &receipt); err != nil || receipt.Source != "envoy" ||
		receipt.Topic != f.reportSubject || receipt.SourceEventID != work.EventID || !strings.HasPrefix(receipt.DedupeKey, "envoy.receipt.") ||
		!strings.Contains(receipt.Payload, "Session "+s.id+", which holds role "+string(s.role)+", took a message") {
		f.t.Fatalf("take report = %+v (%v), want the listener's receipt for event %s, holder %s", receipt, err, work.EventID, s.id)
	}
	rowID, createdAt, ok := record.ParseOutboxKey(receipt.SourceDedupeKey)
	if !ok || rowID != id || createdAt.IsZero() || !createdAt.Equal(wantAt) {
		f.t.Fatalf("receipt key %q named outbox row %d at %s (valid %t), want %q",
			receipt.SourceDedupeKey, rowID, createdAt, ok, record.OutboxPublishKey(id, wantAt))
	}
	f.takes++
	f.rowEnded(id)
	return receipt
}

func (f *stallReadFixture) waitForBootReads(n int) {
	f.t.Helper()
	testwait.Eventually(f.t, fmt.Sprintf("startup read summary for boot %d", n), func() bool {
		return len(loggedLines(f.t, f.logs.String(), "boot_read_summary")) == n
	})
}

func (f *stallReadFixture) pushAndRead(id, moved, answeredBase string, state record.Mergeability) {
	f.t.Helper()
	pr := f.pull()
	release := make(chan struct{})
	f.answer.Store(&stallReadAnswer{head: pr.HeadSHA, base: answeredBase, state: state, gate: release})
	f.fact("github", id, intake.BasePush{Repo: stallReadRepo, Branch: "main", After: moved})
	if pending := f.pull(); pending.BaseMoved != moved || pending.HeadSHA != pr.HeadSHA {
		f.t.Fatalf("while GitHub's answer is held, push %s left base marker %q and head %q; want %q and %q",
			id, pending.BaseMoved, pending.HeadSHA, moved, pr.HeadSHA)
	}
	close(release)
	testwait.WithinPolling(f.t, testwait.Bounded(f.t, 20*time.Second, time.Second), testwait.Poll,
		"base push "+id+" to record a new mergeability answer", func() bool {
			got := f.pull()
			return got.HeadSHA == pr.HeadSHA && got.StateReadAt.After(pr.StateReadAt) && got.Mergeability == state
		})
}

func (f *stallReadFixture) requireFirstRead(head string) time.Time {
	f.t.Helper()
	pr := f.pull()
	// A move to a new head keeps the earlier head's confirmation mark; the new head is unconfirmed
	// while that mark names another head.
	if pr.HeadSHA != head || pr.ConflictingHead == head || pr.Mergeability != record.MergeabilityConflicting ||
		pr.ConflictRead == nil || pr.ConflictRead.Head != head || pr.ConflictRead.Base != "main" {
		f.t.Fatalf("pull request = %+v, want the unconfirmed first conflict read of %s", pr, head)
	}
	first := pr.ConflictRead.At
	row, due, found := f.secondRead()
	if first.IsZero() || !found || row.Head != head || row.Repo != stallReadRepo || row.Number != stallReadNumber ||
		!row.FirstReadAt.Equal(first) || !due.Equal(first.Add(time.Minute).Truncate(time.Microsecond)) {
		f.t.Fatalf("confirmation debt = %+v, due %s, present %t; want a row due one minute after %s's first read at %s", row, due, found, head, first)
	}
	return first
}

func (f *stallReadFixture) waitForFirstRead(head string) time.Time {
	f.t.Helper()
	testwait.Eventually(f.t, "first conflicting answer at "+head, func() bool {
		pr := f.pull()
		return pr.HeadSHA == head && pr.ConflictRead != nil && pr.ConflictRead.Head == head
	})
	return f.requireFirstRead(head)
}

func (f *stallReadFixture) waitForConfirmation(head string) {
	f.t.Helper()
	testwait.WithinPolling(f.t, testwait.Bounded(f.t, 85*time.Second, time.Second), testwait.Poll,
		"mature conflict confirmation at "+head, func() bool {
			pr := f.pull()
			return pr.HeadSHA == head && pr.ConflictingHead == head && pr.ConflictRead == nil
		})
}

func (f *stallReadFixture) confirmObserved(head string) {
	f.t.Helper()
	f.pushAndRead("first-conflicting-answer", "first-conflicting-base", "first-conflicting-base", record.MergeabilityConflicting)
	f.requireFirstRead(head)
	f.requireNoConflictRows()
	f.waitForConfirmation(head)
}

func (f *stallReadFixture) requireNoConflictRows() {
	f.t.Helper()
	if rows := f.conflictRows(); len(rows) != 0 {
		f.t.Fatalf("pending conflict notices = %+v, want none", rows)
	}
}

func (f *stallReadFixture) requireNoMergeForward() {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(f.t.Context(), `select count(*) from outbox where issue = $1 and kind = $2`,
		f.key, record.OutboxKindMergeForward).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	if pr := f.pull(); n != 0 || pr.MergeForward != nil {
		f.t.Fatalf("unexpected merge-forward action: %d rows, record %+v", n, pr.MergeForward)
	}
}

func (f *stallReadFixture) requireStanding(want phase.Phase) {
	f.t.Helper()
	if issue := readIssue(f.t, f.pool, f.key); issue == nil || issue.Phase != want {
		f.t.Fatalf("record of %s = %+v, want phase %s", f.key, issue, want)
	}
}

func (f *stallReadFixture) requireCredit(owner claim.Token, at phase.Phase, head string, launch uint64) {
	f.t.Helper()
	want := record.ConflictNoticeState{Head: head, Generation: 1, Owner: owner, Phase: at, Delivered: launch > 0, SentLaunch: launch}
	if mark := f.pull().ConflictNotice; mark == nil || *mark != want {
		f.t.Fatalf("conflict notice credit = %+v, want %+v", mark, want)
	}
}

func (f *stallReadFixture) deliverConflict(s stallReadSession, at phase.Phase, head string) stallReadWire {
	f.t.Helper()
	id := f.onlyConflictRow(s.kind, at, head)
	f.allowRoleRow.Store(id)
	receipt := f.take(s, id, head+" conflicts with main")
	f.requireCredit(s.role, at, head, 1)
	f.requireNoConflictRows()
	return receipt
}

func (f *stallReadFixture) requireCounts(s stallReadSession, count uint64) {
	f.t.Helper()
	if got := f.publishes.Load(); got != count {
		f.t.Fatalf("daemon made %d publish requests, want %d", got, count)
	}
	if got := f.storedCount(f.reportSubject); got != count {
		f.t.Fatalf("stored Envoy reports = %d, want %d exact receipts", got, count)
	}
	if got := f.storedCount("notifications.agent." + s.id); got != count {
		f.t.Fatalf("wire copies stored for %s = %d, want %d", s.id, got, count)
	}
}

func (f *stallReadFixture) complete(id string, session stallReadSession, role claim.Role, verdict string) {
	f.t.Helper()
	fact := intake.HandoffComplete{Issue: f.key, Role: role, Claim: session.role, Session: session.id,
		Generation: 1, Verdict: verdict, Commit: stallReadHeadA, Summary: id, HandoffRecord: id, HandoffVersion: 1}
	if issue := readIssue(f.t, f.pool, f.key); issue != nil && issue.Phase == phase.Retro {
		fact.HandoffRecord, fact.HandoffVersion = "", 0
		fact.PlanRating = &record.PlanRating{Rating: 4, Reason: "The plan fit the work."}
	}
	fact, err := routeFact(f.t.Context(), f.pool, fact)
	if err != nil {
		f.t.Fatal(err)
	}
	f.fact("api", id, fact)
}
