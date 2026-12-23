package intake_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	redeliveredProject  = "ACME"
	redeliveredIssue    = "ACME-7"
	redeliveredRepo     = "acme/widgets"
	redeliveredNumber   = 7
	redeliveredGUID     = "8a4f2c10-b5e6-11f0-9d3e-0c7f1e2a4b6d"
	redeliveredSecret   = "redelivered-webhook-secret"
	redeliveredClientID = "Iv1.redelivered"
	githubSubjects      = "notifications.github.>"
)

type redeliveredRepositories struct{}

func (redeliveredRepositories) ResolveRepository(resolved string) (workflow.Resolution, error) {
	if resolved == redeliveredRepo {
		return workflow.Resolution{Repo: redeliveredRepo, DefaultBranch: "main", GitHubRepo: redeliveredRepo}, nil
	}
	return workflow.Resolution{Refusal: "GitHub has not been read for " + resolved + " yet", Unread: true}, nil
}

func TestADeliveryNATSRefusedIsRedeliveredByTheSweepAndApplied(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")

	dsn := testpg.Clone(t, "legion_intake_redelivered_test")
	pool := drainPool(t, dsn)
	seedRedeliveredIssue(t, pool)

	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	natsURL := js.Conn().ConnectedUrl()

	testbuild.ProvisionFixtureBuckets(t, natsURL)
	port, socket := heldListenerSocket(t)
	listener := startListener(t, binary, natsURL, port, socket)

	logs := &warnings{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	repository := ghrepo.MustParse(redeliveredRepo)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: redeliveredProject, Repositories: redeliveredRepositories{}, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 10, redeliveredProject, log)
	consumers, err := intake.OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), intake.ConsumerSpec{
		Project: redeliveredProject, Repositories: []ghrepo.Repository{repository},
		AckWait: 30 * time.Second, NakDelay: time.Second, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the redelivery's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the redelivery's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, blockers.NewMirror(records, redeliveredProject), engine, admission) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the consumers' Run to end", done); err != nil {
			t.Errorf("Run: %v", err)
		}
	})

	captured := streamSubjects(t, stream)
	if !slices.Contains(captured, githubSubjects) {
		t.Fatalf("the stream the listener reconciled captures %v, want %s among them", captured, githubSubjects)
	}
	setStreamSubjects(t, js, stream, slices.DeleteFunc(slices.Clone(captured), func(subject string) bool { return subject == githubSubjects }))
	t.Logf("1. the stream ENVOY_NOTIFICATIONS captures %v: no %s", streamSubjects(t, stream), githubSubjects)

	key, pemText := redeliveredAppKey(t)
	github := newFakeGitHub(t, &key.PublicKey, redeliveredClientID, listenerWebhook(port))
	body := redeliveredPullRequestOpened()
	original := github.deliver(redeliveredGUID, "pull_request", "opened", body)
	if original.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("the listener answered the delivery %d, want 503 while the stream does not capture it:\n%s", original.StatusCode, listener.output.String())
	}
	t.Logf("2. GitHub delivered pull_request.opened %s (%s#%d on legion/%s): the listener answered %d (%s); GitHub's log lists attempt %d, status_code %d, status %q",
		redeliveredGUID, redeliveredRepo, redeliveredNumber, redeliveredIssue, original.StatusCode,
		listener.line(t, "github publish failed"), original.ID, original.StatusCode, original.Status)
	subject := "notifications.github.acme.widgets.pr." + strconv.Itoa(redeliveredNumber)
	if n := storedOn(t, stream, subject); n != 0 {
		t.Fatalf("the stream holds %d messages on %s after the refused publish, want none", n, subject)
	}

	setStreamSubjects(t, js, stream, captured)
	t.Logf("3. the stream captures %s again", githubSubjects)

	listener.stop(t)
	gateCtx := testwait.Context(t)
	state, err := js.CreateKeyValue(gateCtx, jetstream.KeyValueConfig{Bucket: "envoy_webhook_redelivery", TTL: 72 * time.Hour})
	if err != nil {
		t.Fatalf("create the webhook redelivery bucket: %v", err)
	}
	gate := fmt.Sprintf(`{"until":%q,"holder":"daemon-intake-test","epoch":1}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano))
	if _, err := state.Create(gateCtx, "gate", []byte(gate)); err != nil {
		t.Fatalf("open the listener's redelivery gate: %v", err)
	}
	port, socket = heldListenerSocket(t)
	github.target(listenerWebhook(port))
	listener = startListener(t, binary, natsURL, port, socket,
		"ENVOY_WEBHOOK_REDELIVERY=on",
		"ENVOY_WEBHOOK_REDELIVERY_APP_CLIENT_ID="+redeliveredClientID,
		"ENVOY_WEBHOOK_REDELIVERY_APP_KEY="+base64.StdEncoding.EncodeToString([]byte(pemText)),
		"ENVOY_WEBHOOK_REDELIVERY_GITHUB_API_BASE="+github.url)
	t.Logf("4. the listener started again with ENVOY_WEBHOOK_REDELIVERY=on: %s", listener.line(t, "ENVOY_WEBHOOK_REDELIVERY=on"))

	attempts := testwait.Until(t, "the listener's sweep to ask GitHub for the failed delivery and GitHub to re-send it", func() ([]hookDelivery, bool) {
		_, attempts := github.requestsAndLog()
		return attempts, len(attempts) > 1
	})
	requests, _ := github.requestsAndLog()
	if !slices.Equal(requests, []int64{original.ID}) {
		t.Fatalf("redelivery requests %v, want one, for attempt %d", requests, original.ID)
	}
	if len(attempts) != 2 || attempts[1].GUID != redeliveredGUID || !attempts[1].Redelivery || attempts[1].StatusCode != http.StatusOK {
		t.Fatalf("GitHub's delivery log %+v, want the 503 and one redelivery of %s answered 200", attempts, redeliveredGUID)
	}
	t.Logf("5. the sweep asked GitHub once (POST /app/hook/deliveries/%d/attempts); GitHub re-sent %s and the listener answered %d (attempt %d, redelivery)",
		original.ID, redeliveredGUID, attempts[1].StatusCode, attempts[1].ID)

	factID := "github." + redeliveredGUID
	testwait.Eventually(t, "the daemon to apply "+factID, func() bool {
		return slices.Contains(redeliveredGitHubEvents(t, pool), factID)
	})
	if got := redeliveredGitHubEvents(t, pool); !slices.Equal(got, []string{factID}) {
		t.Errorf("processed GitHub events %v, want exactly %s", got, factID)
	}
	if n := storedOn(t, stream, subject); n != 1 {
		t.Errorf("the stream holds %d messages on %s, want the redelivered one", n, subject)
	}
	var pr *record.PullRequest
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		pr, err = records.PullRequestByNumber(ctx, tx, redeliveredRepo, redeliveredNumber)
		return err
	}); err != nil {
		t.Fatalf("read the recorded pull request: %v", err)
	}
	if pr == nil || pr.Issue != redeliveredIssue || pr.Branch != "legion/"+redeliveredIssue || pr.HeadSHA != redeliveredHead || pr.State != record.PullRequestOpen {
		t.Fatalf("%s#%d recorded as %+v, want open on %s at %s", redeliveredRepo, redeliveredNumber, pr, redeliveredIssue, redeliveredHead)
	}
	var recorded int
	if err := pool.QueryRow(ctx, `select count(*) from pull_requests`).Scan(&recorded); err != nil {
		t.Fatalf("count the recorded pull requests: %v", err)
	}
	if recorded != 1 {
		t.Errorf("%d pull requests recorded, want %s's one", recorded, redeliveredIssue)
	}
	if logged := logs.String(); logged != "" {
		t.Errorf("the consumer and the handlers logged, want nothing at warn or above:\n%s", logged)
	}
	t.Logf("6. the daemon applied %s once: processed_events holds %v from GitHub, and %s#%d is recorded open on %s at %s",
		factID, redeliveredGitHubEvents(t, pool), redeliveredRepo, redeliveredNumber, pr.Issue, pr.HeadSHA)
}

func redeliveredGitHubEvents(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select source || ':' || event_id from processed_events`)
	if err != nil {
		t.Fatalf("read the processed events: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the processed events: %v", err)
	}
	var github []string
	for _, id := range ids {
		source, eventID, _ := strings.Cut(id, ":")
		switch source {
		case "github":
			github = append(github, eventID)
		case "envoy":
		default:
			t.Fatalf("processed event %s is from %s, want only GitHub's and the listener's (envoy)", eventID, source)
		}
	}
	slices.Sort(github)
	return github
}

const redeliveredHead = "4c1e9a7b2d5f8e0a3c6b9d2f5e8a1c4b7d0e3f6a"

func redeliveredPullRequestOpened() []byte {
	return drainJSON(map[string]any{
		"action": "opened",
		"number": redeliveredNumber,
		"pull_request": map[string]any{
			"number": redeliveredNumber, "title": "Widgets", "body": "Dispatch: " + redeliveredIssue,
			"user":     map[string]any{"login": "implementer", "type": "User"},
			"html_url": "https://github.com/" + redeliveredRepo + "/pull/" + strconv.Itoa(redeliveredNumber),
			"head":     map[string]any{"sha": redeliveredHead, "ref": "legion/" + redeliveredIssue, "repo": map[string]any{"full_name": redeliveredRepo}},
			"base":     map[string]any{"sha": strings.Repeat("0", 40), "ref": "main"},
			"merged":   false, "merge_commit_sha": nil, "merged_by": nil, "updated_at": "2026-10-28T09:00:00Z",
		},
		"repository":   map[string]any{"id": 4242, "name": "widgets", "full_name": redeliveredRepo, "owner": map[string]any{"login": "acme"}},
		"sender":       map[string]any{"login": "implementer", "type": "User"},
		"installation": map[string]any{"id": 135459902},
	})
}

func seedRedeliveredIssue(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	token, err := claim.ProjectToken(redeliveredProject)
	if err != nil {
		t.Fatalf("the project token of %s: %v", redeliveredProject, err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, record.NewStore(), record.Issue{Key: redeliveredIssue, Tree: redeliveredIssue,
			Project: redeliveredProject, Title: redeliveredIssue, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "M", HandedOver: true, LastDispatchSeq: 1, Repo: redeliveredRepo, DefaultBranch: "main",
			GitHubRepo: redeliveredRepo}, phase.Implementing); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into dispatch_issues (key, project, status, blockers, dispatch_seq) values ($1, $2, 'in_progress', '{}', 1)`,
			redeliveredIssue, redeliveredProject); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`,
			token, redeliveredIssue); err != nil {
			return err
		}
		held, err := claim.NewToken(token, redeliveredIssue, claim.RoleImplementer)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, $2, $3, $3, $4, 1, 'ses', '/sessions/ses.jsonl', $5, 1, 0, 0, 0, 0)`,
			string(held), token, redeliveredIssue, string(claim.RoleImplementer), string(supervise.StateWorking)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, redeliveredIssue)
		return err
	}); err != nil {
		t.Fatalf("seed %s: %v", redeliveredIssue, err)
	}
}

type listenerProcess struct {
	port   int
	output *processOutput
	cmd    *exec.Cmd
	exited <-chan struct{}
}

type processOutput = testlog.Buffer

func (l *listenerProcess) line(t *testing.T, text string) string {
	t.Helper()
	for line := range strings.SplitSeq(l.output.String(), "\n") {
		if strings.Contains(line, text) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func (l *listenerProcess) stop(t *testing.T) {
	t.Helper()
	_ = l.cmd.Process.Signal(os.Interrupt)
	defer func() {
		_ = l.cmd.Process.Kill()
		<-l.exited
	}()
	testwait.Until(t, "the listener to stop after SIGINT", func() (string, bool) {
		select {
		case <-l.exited:
			return "", true
		default:
			return l.output.String(), false
		}
	})
}

func heldListenerSocket(t *testing.T) (int, *os.File) {
	t.Helper()
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold a loopback port: %v", err)
	}
	socket, err := held.(*net.TCPListener).File()
	_ = held.Close()
	if err != nil {
		t.Fatalf("take the held socket's descriptor: %v", err)
	}
	return held.Addr().(*net.TCPAddr).Port, socket
}

func listenerWebhook(port int) string {
	return "http://127.0.0.1:" + strconv.Itoa(port) + "/webhook/github"
}

func startListener(t *testing.T, binary, natsURL string, port int, socket *os.File, env ...string) *listenerProcess {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Env = append([]string{
		"PORT=" + strconv.Itoa(port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_LISTEN_FD=3",
		"ENVOY_MACHINE_ID=redelivered",
		"NATS_URLS=" + natsURL,
		"ENVOY_API_TOKEN=redelivered-listener-token",
		"ENVOY_WEBHOOKS=github",
		"ENVOY_GITHUB_WEBHOOK_SECRET=" + redeliveredSecret,
		"ENVOY_REVIEWER_APP_ID=1",
	}, env...)
	cmd.ExtraFiles = []*os.File{socket}
	output := &processOutput{}
	cmd.Stdout, cmd.Stderr = output, output
	err := cmd.Start()
	_ = socket.Close()
	if err != nil {
		t.Fatalf("start the listener: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	listener := &listenerProcess{port: port, output: output, cmd: cmd, exited: exited}
	t.Cleanup(func() { listener.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}
	url := "http://127.0.0.1:" + strconv.Itoa(port) + "/healthz"
	testwait.Eventually(t, "the listener to report healthy", func() bool {
		select {
		case <-exited:
			t.Fatalf("the listener exited before it was healthy:\n%s", output.String())
		default:
		}
		response, err := client.Get(url)
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		return json.NewDecoder(response.Body).Decode(&health) == nil && health.Status == "healthy"
	})
	return listener
}

func streamSubjects(t *testing.T, stream jetstream.Stream) []string {
	t.Helper()
	info, err := stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's info: %v", err)
	}
	return info.Config.Subjects
}

func setStreamSubjects(t *testing.T, js jetstream.JetStream, stream jetstream.Stream, subjects []string) {
	t.Helper()
	ctx := testwait.Context(t)
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("read the stream's info: %v", err)
	}
	config := info.Config
	config.Subjects = subjects
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("set the stream's subjects to %v: %v", subjects, err)
	}
}

func storedOn(t *testing.T, stream jetstream.Stream, subject string) uint64 {
	t.Helper()
	info, err := stream.Info(testwait.Context(t), jetstream.WithSubjectFilter(subject))
	if err != nil {
		t.Fatalf("read the stream's messages on %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

func redeliveredAppKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate the App key: %v", err)
	}
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

type hookDelivery struct {
	ID             int64     `json:"id"`
	GUID           string    `json:"guid"`
	DeliveredAt    time.Time `json:"delivered_at"`
	Redelivery     bool      `json:"redelivery"`
	Duration       float64   `json:"duration"`
	Status         string    `json:"status"`
	StatusCode     int       `json:"status_code"`
	Event          string    `json:"event"`
	Action         *string   `json:"action"`
	InstallationID int64     `json:"installation_id"`
	RepositoryID   int64     `json:"repository_id"`
}

type fakeGitHub struct {
	t         *testing.T
	url       string
	publicKey *rsa.PublicKey
	clientID  string
	client    *http.Client

	mu       sync.Mutex
	webhook  string
	log      []hookDelivery
	bodies   map[int64][]byte
	nextID   int64
	requests []int64
}

func newFakeGitHub(t *testing.T, publicKey *rsa.PublicKey, clientID, webhook string) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{t: t, publicKey: publicKey, clientID: clientID, webhook: webhook,
		client: &http.Client{Timeout: 10 * time.Second}, bodies: map[int64][]byte{}, nextID: 3_844_000_000_000_000_000}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/hook/deliveries", g.list)
	mux.HandleFunc("POST /app/hook/deliveries/{id}/attempts", g.attempt)
	g.url = githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	return g
}

func (g *fakeGitHub) deliver(guid, event, action string, body []byte) hookDelivery {
	return g.send(guid, event, action, body, false)
}

func (g *fakeGitHub) target(url string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.webhook = url
}

func (g *fakeGitHub) send(guid, event, action string, body []byte, redelivery bool) hookDelivery {
	g.mu.Lock()
	webhook := g.webhook
	g.mu.Unlock()
	request, err := http.NewRequest(http.MethodPost, webhook, bytes.NewReader(body))
	if err != nil {
		g.t.Errorf("webhook request: %v", err)
		return hookDelivery{}
	}
	mac := hmac.New(sha256.New, []byte(redeliveredSecret))
	mac.Write(body)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "GitHub-Hookshot/redelivered")
	request.Header.Set("X-GitHub-Delivery", guid)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	started := time.Now()
	code := 0
	if response, err := g.client.Do(request); err == nil {
		code = response.StatusCode
		_ = response.Body.Close()
	}
	status := "OK"
	if code < 200 || code > 299 {
		status = fmt.Sprintf("Invalid HTTP Response: %d", code)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nextID += 17
	recorded := hookDelivery{ID: g.nextID, GUID: guid, DeliveredAt: started.UTC(), Redelivery: redelivery,
		Duration: time.Since(started).Seconds(), Status: status, StatusCode: code, Event: event,
		Action: &action, InstallationID: 135459902, RepositoryID: 4242}
	g.log = append(g.log, recorded)
	g.bodies[recorded.ID] = body
	return recorded
}

func (g *fakeGitHub) requestsAndLog() ([]int64, []hookDelivery) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests), slices.Clone(g.log)
}

func (g *fakeGitHub) list(w http.ResponseWriter, r *http.Request) {
	if !g.verifyAppJWT(w, r) {
		return
	}
	g.mu.Lock()
	rows := slices.Clone(g.log)
	g.mu.Unlock()
	slices.Reverse(rows)
	if err := json.NewEncoder(w).Encode(rows); err != nil {
		g.t.Errorf("encode the delivery log: %v", err)
	}
}

func (g *fakeGitHub) attempt(w http.ResponseWriter, r *http.Request) {
	if !g.verifyAppJWT(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	g.mu.Lock()
	g.requests = append(g.requests, id)
	body, found := g.bodies[id]
	var original hookDelivery
	for _, row := range g.log {
		if row.ID == id {
			original = row
		}
	}
	g.mu.Unlock()
	if !found {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	g.send(original.GUID, original.Event, *original.Action, body, true)
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write([]byte("{}"))
}

func (g *fakeGitHub) verifyAppJWT(w http.ResponseWriter, r *http.Request) bool {
	refuse := func(format string, args ...any) bool {
		g.t.Errorf("%s %s: "+format, append([]any{r.Method, r.URL.Path}, args...)...)
		http.Error(w, `{"message":"A JSON web token could not be decoded"}`, http.StatusUnauthorized)
		return false
	}
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(raw, ".")
	if !ok || len(parts) != 3 {
		return refuse("Authorization %q is no App JWT", r.Header.Get("Authorization"))
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return refuse("decode the JWT signature: %v", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(g.publicKey, crypto.SHA256, digest[:], signature); err != nil {
		return refuse("the JWT does not verify against the App's key: %v", err)
	}
	encoded, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return refuse("decode the JWT claims: %v", err)
	}
	var claims struct {
		Iss string `json:"iss"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(encoded, &claims); err != nil {
		return refuse("parse the JWT claims: %v", err)
	}
	if now := time.Now().Unix(); claims.Iss != g.clientID || claims.Exp <= now || claims.Exp > now+10*60 {
		return refuse("JWT iss %q exp %d, want %q and an expiry within ten minutes", claims.Iss, claims.Exp, g.clientID)
	}
	return true
}
