package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	cutBootProject = "CUTBOOT"
	cutBootIssue   = cutBootProject + "-1"
	cutBootRepo    = "acme/widgets"
	cutBootAccount = "system:serviceaccount:legion-example:legion-daemon"
	cutBootStream  = "ENVOY_NOTIFICATIONS"
	cutBootCreates = "$JS.API.CONSUMER.CREATE." + cutBootStream + "."
)

func TestAScopedBootKeepsAdmissionHeldAfterARefusedRepositoryCut(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	lane := consumernames.DaemonConsumerName(cutBootProject, consumernames.DaemonPrivateProject)
	cut := cutBootCreates + lane + "-probe-leader.private." + cutBootProject + ".notifications.dispatch.project." + cutBootProject + ".project.updated"
	fixture := newCutBootFixture(t, ctx, cut)
	conn := fixture.js.Conn()
	watch, err := conn.SubscribeSync(cutBootCreates + ">")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = watch.Unsubscribe() })
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	fixture.start(t, ctx)

	testwait.Eventually(t, "the recovery of the boot's owed repository to fail on its refused cut", fixture.log.cutFailed)
	if calls := fixture.proxy.Refused(cut); calls == 0 {
		t.Fatal("the failed recovery never sent the cut that the proxy refuses")
	}
	if count := fixture.slots(t, ctx); count != 0 {
		t.Fatalf("%s held %d slots after its repository's notification cut failed", cutBootIssue, count)
	}
	ack, err := fixture.js.Publish(ctx, "private.PEER.notifications.dispatch.issue.PEER-1.issue.updated", []byte(`{}`))
	if err != nil || ack.Stream != cutBootStream || ack.Sequence == 0 {
		t.Fatalf("the stream did not acknowledge an independent publish while recovery was blocked: ack %+v, error %v", ack, err)
	}
	fixture.proxy.Allow(cut)
	testwait.Eventually(t, cutBootIssue+" to hold one slot after the repository recovers", func() bool {
		return fixture.slots(t, ctx) == 1
	})
	testwait.Eventually(t, "the daemon to serve ready after recovery", func() bool { return fixture.ready(ctx) })
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	pending, _, err := watch.Pending()
	if err != nil {
		t.Fatal(err)
	}
	seenDurable, seenCut := false, false
	for range pending {
		msg, err := watch.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(msg.Subject, cutBootCreates), ".")
		seenDurable = seenDurable || name == lane
		if !strings.HasSuffix(name, "-probe-leader") {
			continue
		}
		var request struct {
			Config jetstream.ConsumerConfig `json:"config"`
		}
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			t.Fatal(err)
		}
		if request.Config.DeliverPolicy == jetstream.DeliverLastPolicy {
			t.Errorf("scoped boot recovery searched retained notifications through %s", name)
		}
		seenCut = seenCut || msg.Subject == cut && request.Config.DeliverPolicy == jetstream.DeliverNewPolicy
	}
	if !seenDurable || !seenCut {
		t.Fatalf("the watcher saw durable creation %t and a new-delivery cut %t; want both", seenDurable, seenCut)
	}
}

type cutBootFixture struct {
	cfg   config.Config
	o     overrides
	js    jetstream.JetStream
	proxy *testnats.RefusingProxy
	db    *store.Store
	log   cutBootLog
}

func newCutBootFixture(t *testing.T, ctx context.Context, cut string) *cutBootFixture {
	t.Helper()
	bearer := testnkeys.ServiceToken(cutBootAccount, time.Now().Add(time.Hour))
	hub := testnatscallout.Start(t, "daemon/-/-="+cutBootAccount,
		func(_ context.Context, token string) (string, bool, time.Time, time.Time, error) {
			if token != bearer {
				return "", false, time.Time{}, time.Time{}, fmt.Errorf("wrong fixture token")
			}
			now := time.Now()
			return cutBootAccount, false, now, now.Add(time.Hour), nil
		}, testnatscallout.DaemonProjects(cutBootAccount, cutBootProject))
	upstream, err := url.Parse(hub.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := testnats.NewRefusingProxy(t, upstream.Host, cut)
	js, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: cutBootStream, Subjects: []string{"notifications.>", "private.*.notifications.>"},
	}); err != nil {
		t.Fatal(err)
	}
	broker := sharedScratchBroker()
	board := httptest.NewServer(broker.answersWhoami(http.HandlerFunc(serveCutBootDispatch)))
	t.Cleanup(board.Close)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/"+cutBootRepo {
			_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, cutBootRepo)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(github.Close)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	dsn := testpg.Clone(t, "legion_cut_boot")
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	state := testtmp.Dir(t, streamSocket)
	operator := filepath.Join(state, "operator-token")
	if err := os.WriteFile(operator, []byte("cut-boot-operator\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	natsToken := filepath.Join(state, "nats-token")
	if err := os.WriteFile(natsToken, []byte(bearer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pane, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	return &cutBootFixture{
		js: js, proxy: proxy, db: db,
		cfg: config.Config{
			Project: cutBootProject, Projects: map[string]config.Project{cutBootProject: {}},
			Bind: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, DaemonURL: "http://" + listener.Addr().String(),
			PostgresDSN: dsn, StateDir: state,
			Runtime: config.Runtime{Name: "tmux"}, OperatorTokenFile: operator,
			DispatchURL: board.URL, EnvoyURL: board.URL, AdmissionCap: 4, ControllerLaunch: config.ControllerLaunchOperator,
			DispatchTokenBroker: true, DispatchTokenFile: broker.accountFile,
			NatsURLs: []string{"nats://" + proxy.Addr}, ScopedNATSIntake: true,
			NatsDaemonServiceTokenFile: natsToken,
			WorkerBootTimeout:          120 * time.Second, WorkerBootRegistrationDeadlineIntervals: 3,
			WorkerRPCTimeout: 5 * time.Second, WorkerStopTimeout: 10 * time.Second,
			TreeStopTimeout: 60 * time.Second, SlowCommandTimeout: 300 * time.Second,
			ProbeInterval: 30 * time.Second, LaunchFailureLimit: 3, PromptFailureLimit: 3, PromptRetireLimit: 2,
		},
		o: overrides{
			listen: handed(listener), paneLegion: pane, githubAPI: github.URL, workflowTokens: cutBootApps{},
			environ: broker.withDaemonIdentity([]string{
				"HOME=" + state,
				"PATH=" + workerbin.LauncherDir(state) + string(filepath.ListSeparator) + os.Getenv("PATH"),
				"LEGION_GH_PATH=" + os.Getenv("LEGION_GH_PATH"),
			}),
			runtime: func(context.Context, *stream.Listener, string, appauth.Source, appauth.RoleApps,
				func(context.Context, string) (ghrepo.Repository, string, error), *store.Store, func() []ghrepo.Repository, func() bool) (runtime.Runtime, error) {
				return rt, nil
			},
			readRetry: &bootprobe.Retry{Initial: 500 * time.Millisecond, Max: 2 * time.Second},
		},
	}
}

func (f *cutBootFixture) start(t *testing.T, wait context.Context) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	serving := make(chan struct{})
	f.o.beforeServingLatched = func(context.Context) { close(serving) }
	done := make(chan error, 1)
	go func() { done <- run(ctx, f.cfg, slog.New(slog.NewJSONHandler(&f.log, nil)), f.o) }()
	exited := false
	t.Cleanup(func() {
		stop()
		if exited {
			return
		}
		if err := testwait.Receive(t, "the daemon to stop", done); err != nil {
			t.Errorf("the daemon exited: %v\n%s", err, f.log.text())
		}
	})
	select {
	case <-serving:
	case err := <-done:
		exited = true
		t.Fatalf("daemon exited before serving: %v\n%s", err, f.log.text())
	case <-wait.Done():
		t.Fatalf("daemon did not start serving: %v\n%s", wait.Err(), f.log.text())
	}
}

func (f *cutBootFixture) slots(t *testing.T, ctx context.Context) int {
	t.Helper()
	var count int
	if err := f.db.Pool().QueryRow(ctx, `select count(*) from slots where issue = $1`, cutBootIssue).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f *cutBootFixture) ready(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.cfg.DaemonURL+"/readyz", nil)
	if err != nil {
		return false
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	return res.StatusCode == http.StatusOK
}

type cutBootLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *cutBootLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(b)
}

func (l *cutBootLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *cutBootLog) cutFailed() bool {
	for row := range strings.Lines(l.text()) {
		var line struct {
			Message string   `json:"msg"`
			Repos   []string `json:"repositories"`
			Error   string   `json:"error"`
		}
		if json.Unmarshal([]byte(row), &line) == nil && slices.Equal(line.Repos, []string{cutBootRepo}) &&
			strings.HasPrefix(line.Message, "workflow: the issues of the repositories to recover were not recovered from Dispatch's listing") &&
			strings.Contains(line.Error, "read the committed stream cut with the stream leader") {
			return true
		}
	}
	return false
}

func serveCutBootDispatch(w http.ResponseWriter, r *http.Request) {
	issue := map[string]any{"key": cutBootIssue, "title": cutBootIssue, "project": cutBootProject, "status": "todo", "rank": "A1",
		"labels": []string{dispatch.LegionLabel}, "last_seq": 1, "resolved_repo": cutBootRepo, "external_links": []any{}}
	const issues = "/api/v2/issues"
	const project = "/api/v2/projects/" + cutBootProject
	var body any
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects":
		body = dispatchtest.Page(r.URL.Query(), []map[string]string{{"key": cutBootProject}})
	case r.Method == http.MethodGet && r.URL.Path == project+"/outside-task-grants":
		body = map[string]any{"grants": []any{}}
	case r.Method == http.MethodGet && r.URL.Path == issues:
		body = dispatchtest.Page(r.URL.Query(), []map[string]any{issue})
	case r.Method == http.MethodGet && r.URL.Path == issues+"/"+cutBootIssue:
		body = issue
	case r.Method == http.MethodGet && r.URL.Path == issues+"/"+cutBootIssue+"/events":
		body = dispatchtest.Page(r.URL.Query(), []any{})
	case r.Method == http.MethodGet && r.URL.Path == issues+"/"+cutBootIssue+"/workflow":
		body = map[string]any{"issue": cutBootIssue, "project": cutBootProject, "open": false}
	case r.Method == http.MethodPatch && (r.URL.Path == issues+"/"+cutBootIssue || r.URL.Path == project):
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		body = map[string]string{"code": "NO_ROUTE", "error": r.Method + " " + r.URL.Path}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

type cutBootApps struct{}

func (cutBootApps) Token(_ context.Context, role appauth.AppRole, _ string) (appauth.Lease, error) {
	return appauth.Lease{Token: "cut-boot-app", ExpiresAt: time.Now().Add(time.Hour), Identity: appauth.GitIdentity{Name: "legion-" + string(role) + "[bot]"}}, nil
}

func (cutBootApps) AppLogin(_ context.Context, role appauth.AppRole) (string, error) {
	return "legion-" + string(role) + "[bot]", nil
}

func (cutBootApps) Forget(appauth.AppRole, string) {}

func (cutBootApps) InstalledOn(context.Context, appauth.AppRole, ghrepo.Repository) (bool, error) {
	return true, nil
}

func (cutBootApps) InstalledUnder(context.Context, appauth.AppRole, ghrepo.Repository) (bool, error) {
	return true, nil
}

func (cutBootApps) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"acme"}, nil
}
