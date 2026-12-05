package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const answerRoutesYAML = "providers:\n  openai: {api: openai-responses}\n  anthropic: {api: anthropic-messages}\n"

func answerRoutesFile(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "models.yml")
	if err := os.WriteFile(file, []byte(answerRoutesYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

const fixtureOMPVersion = "17.2.3-fixture"

func answerOMPFixture(t *testing.T) string {
	t.Helper()
	return writeAnswerExecutable(t, t.TempDir(), "omp", "[ \"$1\" = --version ] || exit 9\nprintf '%s\\n' '"+fixtureOMPVersion+"'\n")
}

func fixtureAnswering() *answering {
	return &answering{host: answer.HostOMP{Invocation: "/bin/false", Release: fixtureOMPVersion}, start: procgroup.NoReaper}
}

type gatedAnswerEngine struct {
	attempts   chan string
	registered chan struct{}
	release    chan struct{}
	returned   chan struct{}
	finish     sync.Once
	ended      atomic.Bool
}

func (e *gatedAnswerEngine) unblock() { e.finish.Do(func() { close(e.release) }) }

func (e *gatedAnswerEngine) End(session string) bool {
	select {
	case e.attempts <- session:
	default:
	}
	select {
	case <-e.registered:
	default:
		return false
	}
	e.unblock()
	<-e.returned
	e.ended.Store(true)
	return true
}

// orderedAnswerRuntime checks the actual Spawn and Resume boundaries of a real machine.
type orderedAnswerRuntime struct {
	runtime.Runtime
	engine *gatedAnswerEngine
	order  chan bool
}

func (r orderedAnswerRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.order <- r.engine.ended.Load()
	return r.Runtime.Spawn(ctx, spec)
}

func (r orderedAnswerRuntime) Resume(ctx context.Context, loc *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.order <- r.engine.ended.Load()
	return r.Runtime.Resume(ctx, loc, spec)
}

func answerMachine(t *testing.T, rt runtime.Runtime, state supervise.ClaimState, by supervise.SuspendSource) (*store.Store, *supervision, *supervise.Machine) {
	t.Helper()
	cfg := testConfig(t)
	cfg.Answers = &config.Answers{}
	st, err := store.Open(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	key := cfg.Project + "-1"
	token, err := claim.NewToken(project, key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, err := st.OpenTreeLifecycle(t.Context(), project, key, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutIssue(ctx, tx, record.Issue{
			Key: key, Tree: key, Project: cfg.Project, Phase: phase.Testing, Status: "in_progress", Generation: 1,
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "Test answer ordering",
		})
	}); err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Project: project, Issue: key, Tree: key,
		Role: claim.RoleTester, Session: "ses_answer_gate", SessionFile: "session-key", State: state, SuspendedBy: by, Generation: 1, TreeEpoch: lifecycle.Epoch}
	if err := st.PutClaim(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	o := fakeRuntime(rt, &built{})
	bundle, err := prompts.New(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	p := plan{project: project, stream: "unix://" + filepath.Join(cfg.StateDir, streamSocket), clock: o.clock, newRuntime: o.runtime, prompts: bundle}
	s, err := openSupervision(t.Context(), cfg, quietLogger(), p, st, nil, nil, 0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.stop)
	if _, err := s.supervisor.restore(t.Context(), []supervise.Claim{c}); err != nil {
		t.Fatal(err)
	}
	m, ok := s.supervisor.Machine(c.Token)
	if !ok {
		t.Fatal("no machine for the seeded claim")
	}
	return st, s, m
}

func TestEveryStartOfAnAgentEndsTheAnswerOnItsConversationFirst(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		state supervise.ClaimState
		by    supervise.SuspendSource
		start func(context.Context, *store.Store, *supervise.Machine, supervise.ClaimView) error
	}{
		{"phase", supervise.StateSuspended, supervise.SuspendedByDaemon, func(ctx context.Context, _ *store.Store, m *supervise.Machine, c supervise.ClaimView) error {
			return m.Handle(ctx, supervise.RequestDeliver{Claim: c.Token, ID: "phase-row", Task: "Run the test phase.", Phase: phase.Testing, Generation: 1, Entry: 1})
		}},
		{"resume", supervise.StateSuspended, supervise.SuspendedByOperator, func(ctx context.Context, _ *store.Store, m *supervise.Machine, c supervise.ClaimView) error {
			return m.Handle(ctx, supervise.RequestResume{Claim: c.Token, By: supervise.SuspendedByOperator})
		}},
		{"retry", supervise.StateFailed, "", func(ctx context.Context, _ *store.Store, m *supervise.Machine, c supervise.ClaimView) error {
			return m.Handle(ctx, supervise.RequestAskedRetry{Claim: c.Token, By: supervise.SuspendedByOperator})
		}},
		{"wake", supervise.StateSuspended, supervise.SuspendedByReleased, func(ctx context.Context, st *store.Store, m *supervise.Machine, c supervise.ClaimView) error {
			r := outbox{trees: st, project: c.Project, now: time.Now, log: quietLogger()}
			_, _, err := r.deliveryWake(ctx, c.Token, claimWake{machine: m, view: c, resume: true, issue: record.Issue{Key: c.Issue, Generation: 1}}, "test delivery", 0)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			engine := &gatedAnswerEngine{attempts: make(chan string, 1), registered: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
			rt := orderedAnswerRuntime{Runtime: fake.NewRuntime(), engine: engine, order: make(chan bool, 1)}
			st, s, m := answerMachine(t, rt, row.state, row.by)
			s.answerGate.engine = engine
			c := m.View()
			t.Cleanup(engine.unblock)
			write := make(chan error, 1)
			go func() {
				registered := false
				_, err := s.answerGate.Write(c.Token, c.Session, func() error {
					registered = true
					close(engine.registered)
					<-engine.release
					close(engine.returned)
					return nil
				})
				if !registered {
					if err == nil {
						err = fmt.Errorf("gate refused the offline conversation: %s", c.State)
					}
					// Publish the result before waking the test's registration wait.
					write <- err
					close(engine.registered)
					return
				}
				write <- err
			}()
			testwait.Receive(t, "the answer engine to register", engine.registered)
			select {
			case err := <-write:
				t.Fatal(err)
			default:
			}
			// The negative control must fail at the ordering assertion, not at the test binary's deadline.
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := row.start(ctx, st, m, c)
			if !engine.ended.Load() {
				t.Fatalf("End(%s) did not return before runtime start or resume (request error: %v)", c.Session, err)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, "the End call's session", engine.attempts); got != c.Session {
				t.Fatalf("End(%q), want %q", got, c.Session)
			}
			if !testwait.Receive(t, "the runtime launch", rt.order) {
				t.Fatal("runtime start or resume ran before End returned")
			}
			if err := testwait.Receive(t, "the answer writer to leave", write); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestADaemonWhoseOhMyPiIsNotTheAgentsReleaseOffersNoAnswerLoop(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	kube := kubernetesConfig(t, "https://127.0.0.1:1")
	cfg.Runtime, cfg.AdvertiseHost, cfg.LeakCheck = kube.Runtime, kube.AdvertiseHost, leakCheckSetting
	cfg.Answers = answersConfig(filepath.Join(t.TempDir(), "key-command"), dsnFileOf(t, conversationsDSN))
	writes := registryListener(t, &cfg)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.environ = append(answersEnvironment(t), leakguard.TagVariable+"="+leakCheckTag)
	const agents = "99.8.7-image"
	o.probe = func(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
		return bootprobe.ImageReport{OmpVersion: agents}, nil
	}
	var logs testlog.Buffer
	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))
	lines := loggedMessages(t, logs.String(), "answers: off")
	if len(lines) != 1 || lines[0]["level"] != "WARN" || !strings.Contains(fmt.Sprint(lines[0]["why"]), fixtureOMPVersion) || !strings.Contains(fmt.Sprint(lines[0]["why"]), agents) {
		t.Fatalf("want one warning naming both Oh My Pi releases, got %v", lines)
	}
	if bootHeartbeat(t, writes, cfg) {
		t.Fatal("a daemon with mismatched releases says it answers")
	}
	if err := lookupAnswerConsumer(t, cfg); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Fatalf("mismatched Oh My Pi opened a hand-off consumer: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir, "answers")); !os.IsNotExist(err) {
		t.Fatalf("mismatched Oh My Pi built an engine: %v", err)
	}
}

// lookupAnswerConsumer reads the public durable name so a rename fails the enabled-loop test.
func lookupAnswerConsumer(t *testing.T, cfg config.Config) error {
	t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	js := workflowJetStream(t, cfg.NatsURLs[0])
	_, err = js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+project+"-answers")
	return err
}

func TestConfigCheckSaysTheLoopIsOffWithNoOhMyPiOnTheHost(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"tmux", "kubernetes"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := config.Config{Answers: &config.Answers{}, Runtime: config.Runtime{Name: name}}
			env := func(path string) func(string) (string, bool) {
				return environLookup([]string{"LEGION_OMP_PATH=" + path})
			}
			line, ok := CheckAnswerStatus(t.Context(), cfg, env(filepath.Join(t.TempDir(), "missing"))).AnswersOMPLine()
			if !ok || !strings.HasPrefix(line, "answers: off: ") {
				t.Fatalf("missing Oh My Pi: %q, %t", line, ok)
			}
			line, ok = CheckAnswerStatus(t.Context(), cfg, env(answerOMPFixture(t))).AnswersOMPLine()
			if !ok || !strings.Contains(line, "answers: Oh My Pi "+fixtureOMPVersion+" (") {
				t.Fatalf("installed Oh My Pi: %q, %t", line, ok)
			}
		})
	}
}

// The fake engine receives the actual request generated by the daemon's answer loop.
func TestACyberPolicyRefusalIsRecordedOnTheClaimAndTheNextQuestionCallsNoModel(t *testing.T) {
	t.Parallel()
	st, s, m := answerMachine(t, fake.NewRuntime(), supervise.StateSuspended, supervise.SuspendedByOperator)
	c := m.View()
	file := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	seen := make(chan answer.Request, 4)
	cfg := config.Config{Answers: &config.Answers{}}
	p := plan{project: c.Project}
	loopCfg := answerQuestionLoopConfig(t, st, s, c, file, cfg, p, func(_ context.Context, req answer.Request) (answer.Reply, error) {
		seen <- req
		return answer.Reply{Fault: answer.CyberPolicy, Calls: 1}, nil
	})
	loop, err := answerloop.New(loopCfg)
	if err != nil {
		t.Fatal(err)
	}
	runAnswerLoop(t, t.Context(), loop)
	receiveAnswerQuestion(t, loop, c, "first")
	assertPassedAnswer(t, st, c.Project, 1, answerloop.ReasonHeldForCyberPolicy)
	if got := len(seen); got != 1 {
		t.Fatalf("first question called the engine %d times, want 1", got)
	}
	row, found, err := st.ReadClaim(t.Context(), c.Token)
	if err != nil || !found || !slices.Equal(row.CyberPolicySessions, []string{c.Session}) || !slices.Equal(m.View().CyberPolicySessions, []string{c.Session}) {
		t.Fatalf("refused session %s was not recorded in both the claim row (%v, %v) and machine view (%v)", c.Session, row.CyberPolicySessions, err, m.View().CyberPolicySessions)
	}
	receiveAnswerQuestion(t, loop, c, "second")
	assertPassedAnswer(t, st, c.Project, 2, answerloop.ReasonHeldForCyberPolicy)
	if got := len(seen); got != 1 {
		t.Fatalf("held session called the engine %d times, want 1 total", got)
	}
}

func TestCloudSQLAnswerLookupUsesTheProxyClientURLAndKeepsTheEngineDSNFile(t *testing.T) {
	t.Parallel()
	st, s, m := answerMachine(t, fake.NewRuntime(), supervise.StateSuspended, supervise.SuspendedByOperator)
	db := ompsessions.Database{Instance: "project:region:instance", Name: "sessions", User: "daemon@example.iam",
		ImpersonateServiceAccount: "pods@example.iam.gserviceaccount.com", WriterAudience: "pod-audience"}
	cfg := config.Config{
		StateDir: testtmp.Dir(t, filepath.Join("conv-4294967295", ompsessions.SocketName)),
		Answers:  &config.Answers{ConversationStore: config.ConversationStore{Database: db}},
	}
	var proxy sessionproxy.Config
	var listener net.Listener
	closed := false
	settled, backfill, lookupURL, closeProxy, err := answerConversationStore(t.Context(), cfg, "", func(_ context.Context, received sessionproxy.Config) (io.Closer, error) {
		proxy = received
		var err error
		listener, err = net.Listen("unix", proxy.Socket)
		if err != nil {
			return nil, err
		}
		return answerProxyCloser(func() {
			_ = listener.Close()
			closed = true
		}), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !closed {
			closeProxy()
		}
	})
	file := settled.Answers.ConversationStore.DSNFile
	dir := filepath.Dir(file)
	endpoint := ompsessions.Endpoint{SocketDir: dir, Database: db.Name, User: db.User}
	if proxy.Socket != endpoint.Socket() || proxy.Instance != db.Instance || proxy.ProofTimeout != 30*time.Second || proxy.ImpersonateServiceAccount != "" || proxy.WriterAudience != "" || proxy.WriterTokenFile != "" {
		t.Fatalf("proxy = %+v, want only the daemon's instance and socket", proxy)
	}
	if filepath.Dir(dir) != cfg.StateDir || cfg.Answers.ConversationStore.DSNFile != "" || backfill != endpoint.ClientURL() {
		t.Fatalf("proxy directory %q, original DSN %q, backfill %q", dir, cfg.Answers.ConversationStore.DSNFile, backfill)
	}
	for path, mode := range map[string]os.FileMode{file: 0o600, dir: 0o700} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: stat = %v, %v; want mode %o", path, info, err, mode)
		}
	}
	body, err := os.ReadFile(file)
	agentURL := strings.TrimSpace(string(body))
	if err != nil || agentURL != endpoint.AgentURL() {
		t.Fatalf("proxy DSN file = %q, %v; want AgentURL %q", body, err, endpoint.AgentURL())
	}
	c := m.View()
	p := plan{project: c.Project, answers: answersReads{backfillDSN: backfill, sessionTableURL: lookupURL}}
	loopCfg := answerQuestionLoopConfig(t, st, s, c, "table-key-not-a-file", settled, p, func(context.Context, answer.Request) (answer.Reply, error) {
		t.Error("the loop called the engine without a session row")
		return answer.Reply{}, errors.New("unexpected answer call")
	})
	if got, want := loopCfg.SessionTableURL, endpoint.ClientURL(); got != want || got == agentURL {
		t.Fatalf("loop session lookup URL = %q; want ClientURL %q, not the engine DSN file's AgentURL %q", got, want, agentURL)
	}
	if got := loopCfg.Answers.ConversationStore.DSNFile; got != file {
		t.Fatalf("engine DSN file = %q; want %q", got, file)
	}
	loop, err := answerloop.New(loopCfg)
	if err != nil {
		t.Fatal(err)
	}
	stop := runAnswerLoop(t, t.Context(), loop)
	receiveAnswerQuestion(t, loop, c, "proxy")
	// Accept only; the stand-in is not Postgres and does not answer the startup packet.
	accepted := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			_ = conn.Close()
		}
		accepted <- err
	}()
	if err := testwait.Receive(t, "the loop's session lookup to connect to the daemon's proxy socket", accepted); err != nil {
		t.Fatal(err)
	}
	stop()
	closeProxy()
	if _, err := os.Stat(dir); !closed || !os.IsNotExist(err) {
		t.Fatalf("proxy closed=%t, directory stat=%v", closed, err)
	}
}

// TestCloudSQLAnswerRunnerSharesTheDaemonsPrivateProxyDSNFile binds the daemon's proxy socket
// beside the engine and proves the file there names that socket, rather than one in state_dir.
func TestCloudSQLAnswerRunnerSharesTheDaemonsPrivateProxyDSNFile(t *testing.T) {
	t.Parallel()
	parent := testtmp.Dir(t, "conv-4294967295/.s.PGSQL.5432")
	db := ompsessions.Database{Instance: "project:region:instance", Name: "sessions", User: "daemon@example.iam"}
	cfg := config.Config{StateDir: t.TempDir(), Answers: &config.Answers{
		RunnerSocket: filepath.Join(parent, "runner.sock"), ConversationStore: config.ConversationStore{Database: db},
	}}
	var socket string
	settled, backfill, _, stop, err := answerConversationStore(t.Context(), cfg, "", func(_ context.Context, proxy sessionproxy.Config) (io.Closer, error) {
		socket = proxy.Socket
		return net.Listen("unix", socket)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	file := settled.Answers.ConversationStore.DSNFile
	dir := filepath.Dir(file)
	endpoint := ompsessions.Endpoint{SocketDir: dir, Database: db.Name, User: db.User}
	if filepath.Dir(dir) != parent || socket != endpoint.Socket() || backfill != endpoint.ClientURL() {
		t.Fatalf("DSN file = %q, socket = %q, backfill = %q; want private directory under %q", file, socket, backfill, parent)
	}
	if body, err := os.ReadFile(file); err != nil || strings.TrimSpace(string(body)) != endpoint.AgentURL() {
		t.Fatalf("proxy DSN file = %q, %v; want a URL for %q", body, err, socket)
	}
	conn, err := (&net.Dialer{}).DialContext(testwait.Context(t), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
}

type answerProxyCloser func()

func (f answerProxyCloser) Close() error { f(); return nil }

type answerTestFacts struct{}

func (answerTestFacts) Facts(context.Context, string) (answerloop.IssueFacts, error) {
	return answerloop.IssueFacts{Recorded: true, Repository: ghrepo.MustParse("acme/widgets")}, nil
}

type unusedAnswerTool struct{ answerloop.Tool }

func (unusedAnswerTool) Close() error { return nil }

type unusedAnswerTools struct{}

func (unusedAnswerTools) Open(context.Context, ghtool.Agent, string) (answerloop.Tool, error) {
	return unusedAnswerTool{}, nil
}

func answerQuestionLoopConfig(t *testing.T, st *store.Store, s *supervision, c supervise.ClaimView, location string, cfg config.Config, p plan, runAnswer func(context.Context, answer.Request) (answer.Reply, error)) answerloop.Config {
	t.Helper()
	client := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"reply"}`))
	}))
	t.Cleanup(client.Close)
	now := time.Now()
	_, err := st.RegisterConversation(t.Context(), store.AgentConversation{Session: c.Session, Project: c.Project, Issue: c.Issue, Role: c.Role,
		Token: c.Token, Harness: runtime.BackendOmp, Location: location, StartedAt: now, RecordedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	cfg.EnvoyURL = client.URL
	w := workflowRuntime{pool: st.Pool(), records: projectRecords{project: c.Project, Store: record.NewStore()}, log: quietLogger()}
	loopCfg := w.answersLoop(cfg, p, s, st, dispatch.New(client.URL, dispatch.BearerTransport("test", nil)), ghTools{}, runAnswer)
	loopCfg.Answers.Bounds = config.AnswerBounds{Answer: time.Minute, Concurrent: 1, DailyUSD: 1}
	loopCfg.Issues, loopCfg.Tools = answerTestFacts{}, unusedAnswerTools{}
	return loopCfg
}

func receiveAnswerQuestion(t *testing.T, loop *answerloop.Loop, c supervise.ClaimView, id string) {
	t.Helper()
	topic := "notifications.agent." + c.Session
	payload, err := json.Marshal(map[string]any{
		"event": map[string]any{"type": "message.created", "actor": intake.DispatchActor{Kind: "user", ID: "tester@example.com"},
			"issue_key": c.Issue, "project": strings.ToUpper(c.Project),
			"payload": map[string]any{"id": id, "issue_key": c.Issue, "body": "Why did the test pass?", "target": "session:" + c.Session}},
		"delivery": map[string]any{"attempt": 1, "mode": "btw"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := intake.Handoff{OriginalTopic: topic, TargetSession: c.Session, RoleToken: string(c.Token), Project: c.Project,
		Envelope: intake.HandoffEnvelope{EventID: id, Source: "dispatch", SourceEventID: id, Topic: topic, DedupeKey: id, Payload: string(payload), TraceID: id}}
	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	if dropped, err := loop.Receive(t.Context(), h, raw); dropped || err != nil {
		t.Fatalf("Receive %s = dropped %t, %v", id, dropped, err)
	}
}

func assertPassedAnswer(t *testing.T, st *store.Store, project string, count int, reason answerloop.Reason) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d questions passed to the controller as %s", count, reason), func() bool {
		var rows []store.PassedQuestion
		err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			rows, err = st.PassedQuestionsTx(ctx, tx, project, time.Now().Add(-time.Hour), 10)
			return err
		})
		return err == nil && len(rows) == count && rows[0].PassReason == string(reason)
	})
}
