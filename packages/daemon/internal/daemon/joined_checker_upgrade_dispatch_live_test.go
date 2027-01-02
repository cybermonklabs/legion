//go:build e2e && linux

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	installedJoinedOwner        = "example-org"
	installedJoinedRepo         = "joined-checker"
	installedJoinedRepositoryID = 81
	installedJoinedBranch       = "joined"
)

type installedJoinedDispatch struct {
	t                                                   *testing.T
	board                                               *scratchDispatch
	front                                               *httptest.Server
	trace                                               *installedJoinedTrace
	listener                                            *statesListener
	broker                                              *dispatchBrokerRig
	daemonClient, daemonThroughFront                    *dispatch.HTTPClient
	daemonEnv                                           []string
	host, natsURL, envoyURL, project, issue, repository string
	githubAPI, githubURL, githubCA, remote              string
	baseSHA, firstSHA, secondSHA, joinSHA               string
	pullNumber                                          int
	pullID                                              int64
	git                                                 *githubtest.GitRepo
	observation                                         atomic.Pointer[installedJoinedPullRead]
}

type installedJoinedPullRead struct {
	path   string
	object map[string]any
}

type installedJoinedMerge struct {
	SHA     string `json:"sha"`
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
}

func startInstalledJoinedPostgres(t *testing.T) {
	t.Helper()
	image := os.Getenv("LEGION_TEST_JOINED_POSTGRES_IMAGE")
	if image == "" || os.Getenv("DOCKER_HOST") == "" {
		t.Fatal("the installed proof needs its declared Docker PostgreSQL image and DOCKER_HOST")
	}
	name := "legion-joined-checker-" + uuid.NewString()
	password := uuid.NewString()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	start := exec.CommandContext(ctx, "docker", "run", "--detach", "--init", "--pull=never", "--name", name,
		"--tmpfs", "/var/lib/postgresql", "--shm-size", "1g", "--publish", "127.0.0.1::5432", "--env", "POSTGRES_PASSWORD",
		image, "-c", "shared_preload_libraries=pg_textsearch", "-c", "pg_textsearch.compress_segments=off")
	start.Env = append(os.Environ(), "POSTGRES_PASSWORD="+password)
	if output, err := start.CombinedOutput(); err != nil {
		t.Fatalf("start the installed proof's PostgreSQL: %v: %s", err, output)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if output, err := exec.CommandContext(ctx, "docker", "rm", "--force", name).CombinedOutput(); err != nil {
			t.Errorf("remove the installed proof's PostgreSQL: %v: %s", err, output)
		}
	})
	output, err := exec.CommandContext(ctx, "docker", "port", name, "5432/tcp").CombinedOutput()
	if err != nil {
		t.Fatalf("read the installed proof's PostgreSQL port: %v: %s", err, output)
	}
	address := strings.TrimSpace(string(output))
	host, _, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("the installed proof's PostgreSQL needs a published loopback port, got %q", address)
	}
	dsn := (&url.URL{Scheme: "postgres", User: url.UserPassword("postgres", password),
		Host: address, Path: "/postgres", RawQuery: "sslmode=disable"}).String()
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		probe, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		conn, err := pgx.Connect(probe, dsn)
		if err != nil {
			return false
		}
		return conn.Close(probe) == nil
	}) {
		t.Fatalf("the installed proof's PostgreSQL did not accept connections on %s", address)
	}
	t.Setenv("LEGION_TEST_PG_DSN", dsn)
	t.Setenv("DISPATCH_TEST_DATABASE_URL", dsn)
	t.Setenv("BROKER_TEST_DATABASE_URL", dsn)
	t.Logf("installed proof's pinned PostgreSQL is reachable on %s", address)
}

func newInstalledJoinedDispatch(t *testing.T, dispatchBin, listenerBin string) *installedJoinedDispatch {
	t.Helper()
	if !filepath.IsAbs(dispatchBin) || !filepath.IsAbs(listenerBin) {
		t.Fatal("the installed fixture requires absolute paths to Dispatch A and the Envoy listener")
	}
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		dsn := os.Getenv("LEGION_TEST_PG_DSN")
		if dsn == "" {
			t.Fatal("the installed fixture requires an isolated PostgreSQL service for the broker")
		}
		t.Setenv("BROKER_TEST_DATABASE_URL", dsn)
	}
	host := installedJoinedHost(t)
	nats, err := natsserver.NewServer(&natsserver.Options{
		Host: "0.0.0.0", Port: -1, NoSigs: true, JetStream: true, StoreDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	go nats.Start()
	t.Cleanup(func() {
		nats.Shutdown()
		nats.WaitForShutdown()
	})
	if !nats.ReadyForConnections(10 * time.Second) {
		t.Fatal("the installed proof's NATS server did not start")
	}
	natsPort := strconv.Itoa(nats.Addr().(*net.TCPAddr).Port)
	localNATS := "nats://" + net.JoinHostPort("127.0.0.1", natsPort)
	natsURL := "nats://" + net.JoinHostPort(host, natsPort)
	broker := ciphertest.NewRig(t, ciphertest.WithDelegationAccounts(),
		ciphertest.WithPodService(ciphertest.DelegationAccount, "legion-daemon"))
	f := &installedJoinedDispatch{
		t: t, host: host, natsURL: natsURL, project: ciphertest.DelegationProject,
		repository: installedJoinedOwner + "/" + installedJoinedRepo,
		broker:     &dispatchBrokerRig{t: t, broker: broker, dir: t.TempDir()}, trace: &installedJoinedTrace{},
	}
	socket, err := net.Listen("tcp4", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	f.front = httptest.NewUnstartedServer(f.trace.observer())
	_ = f.front.Listener.Close()
	f.front.Listener = socket
	f.front.Start()
	t.Cleanup(f.front.Close)
	f.startGitHub()
	f.startListener(listenerBin, localNATS)
	logs := &syncBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("joined Dispatch log:\n%s", logs.String())
		}
	})
	f.board = startScratchDispatchOn(t, scratchDispatchOptions{
		root: liveCheckout(t), binary: dispatchBin, natsURL: localNATS, github: f.githubAPI, log: logs,
		env: []string{
			"DISPATCH_AGENT_SECRETS_URL=" + broker.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + f.broker.file("dispatch-token", broker.UIToken),
			"DISPATCH_PROOF_ORIGINS=" + f.front.URL,
			"ENVOY_URL=" + f.envoyURL,
			"DISPATCH_TEST_RECONCILE_AT_START=1",
			"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=2s",
			"DISPATCH_TEST_LEASE_INTERVAL=2s",
		},
	})
	f.trace.targetAt(t, f.board.base)
	f.broker.dispatch = f.board
	f.broker.url = f.front.URL
	f.createIssueAndPlan()
	return f
}

func installedJoinedHost(t *testing.T) string {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		ip, _, err := net.ParseCIDR(address.String())
		if err == nil && ip.To4() != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			t.Logf("installed sandbox fixture uses non-loopback IPv4 %s", ip)
			return ip.String()
		}
	}
	t.Fatal("the installed sandbox proof requires a non-loopback IPv4 address in the test's network namespace")
	return ""
}

func (f *installedJoinedDispatch) startListener(binary, localNATS string) {
	t := f.t
	t.Helper()
	testbuild.ProvisionFixtureBuckets(t, localNATS, "-ci-evidence")
	socket, port, err := takeSocket(net.JoinHostPort(f.host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	logs := &syncBuffer{}
	f.listener = &statesListener{t: t, binary: binary, natsURL: localNATS, home: t.TempDir(), socket: socket,
		base: "http://" + net.JoinHostPort(f.host, strconv.Itoa(port)), log: logs}
	f.envoyURL = f.listener.base
	f.listener.env = []string{
		"ENVOY_AGENT_SECRETS_URL=" + f.broker.broker.URL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + f.broker.file("listener-account-token", f.broker.broker.UIToken),
		"ENVOY_PUBLIC_URL=" + f.envoyURL,
	}
	t.Cleanup(func() {
		f.listener.stop()
		if t.Failed() {
			t.Logf("joined Envoy listener log:\n%s", logs.String())
		}
	})
	f.listener.start()
}

func (f *installedJoinedDispatch) startGitHub() {
	t := f.t
	t.Helper()
	f.git = githubtest.GitRepository(t, installedJoinedOwner, installedJoinedRepo, "main")
	f.git.Identify(installedJoinedRepositoryID)
	f.remote = f.git.Dir()
	f.baseSHA = f.git.Head(t, "main")
	f.firstSHA = f.git.Commit(t, "left", map[string]string{"left.txt": "left input\n"}, "Produce the left input")
	f.secondSHA = f.git.Commit(t, "right", map[string]string{"right.txt": "right input\n"}, "Produce the right input")
	gitRoot := t.TempDir()
	ownerRoot := filepath.Join(gitRoot, installedJoinedOwner)
	if err := os.Mkdir(ownerRoot, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{installedJoinedRepo, installedJoinedRepo + ".git"} {
		if err := os.Symlink(f.remote, filepath.Join(ownerRoot, name)); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !f.serveGitHub(w, r) {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	f.githubAPI = server.URL
	f.githubURL, f.githubCA = loopbackGitHub(t, gitRoot, f.baseSHA, f.serveGitHub)
	f.github(http.MethodPost, "/git/refs", map[string]string{"ref": "refs/heads/" + installedJoinedBranch, "sha": f.firstSHA}, http.StatusCreated, nil)
	var joined installedJoinedMerge
	f.github(http.MethodPost, "/merges", map[string]string{"head": "right", "base": installedJoinedBranch}, http.StatusCreated, &joined)
	f.requireMerge(joined, f.firstSHA, f.secondSHA, installedJoinedBranch)
	f.joinSHA = joined.SHA
}

func (f *installedJoinedDispatch) createIssueAndPlan() {
	t := f.t
	t.Helper()
	scratchProject(t, f.board.base, f.project, f.repository)
	if status, body := dispatchAnswerWith(t, f.board.base, http.MethodGet, "/api/v1/whoami", nil, func(req *http.Request) {
		req.Header.Set("X-Dispatch-User", ciphertest.DelegationDaemonPerson)
	}); status != http.StatusOK {
		t.Fatalf("sign in the daemon's operator: HTTP %d %s", status, body)
	}
	dispatchCallAs(t, f.board.base, http.MethodPut, "/api/v2/projects/"+f.project+"/access/persons/"+
		url.PathEscape(ciphertest.DelegationDaemonPerson), nil, nil, asPerson)
	subject := f.broker.file("daemon-subject", f.broker.broker.MintSubjectToken(t, ciphertest.DelegationDaemonAccount, uuid.NewString()))
	brokerEnv := map[string]string{
		cipherclient.BrokerURLVar:        f.broker.broker.URL,
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: subject,
	}
	for _, name := range []string{cipherclient.BrokerURLVar, cipherclient.IdentityVar, cipherclient.MachineTokenFileVar} {
		f.daemonEnv = append(f.daemonEnv, name+"="+brokerEnv[name])
	}
	cfg := config.Config{Project: f.project, DispatchURL: f.board.base, DispatchTokenBroker: true}
	transport, err := settledDispatch(t.Context(), cfg, getenvOf(brokerEnv), quietLogger())
	if err != nil {
		t.Fatalf("exchange the daemon's fixture credential: %v", err)
	}
	f.daemonClient = daemonDispatchClient(cfg, transport, "")
	frontConfig := cfg
	frontConfig.DispatchURL = f.front.URL
	f.daemonThroughFront = daemonDispatchClient(frontConfig, transport, "")

	rig := &personHandoverRig{t: t, cfg: cfg, baseURL: f.board.base}
	issue := rig.create(asPerson, "Check both components at their joined revision", map[string]any{"force": true})
	f.issue = issue.Key
	if issue.Status != "backlog" {
		rig.setStatus(f.issue, "backlog")
	}
	rig.approve(issue.PrimaryArtifactID)
	var opened struct {
		Number int   `json:"number"`
		ID     int64 `json:"id"`
	}
	f.github(http.MethodPost, "/pulls", map[string]string{
		"head": installedJoinedBranch, "base": "main", "title": f.issue + " Join both inputs", "body": "Dispatch: " + f.issue,
	}, http.StatusCreated, &opened)
	f.pullNumber, f.pullID = opened.Number, opened.ID
	if f.pullNumber <= 0 || f.pullID <= 0 {
		t.Fatalf("the fixture GitHub did not open an identified pull: %+v", opened)
	}
	f.postPull("opened", f.pullObject(), "")
	f.awaitPull("the original signed pull", func(p report.TaskPull) bool {
		return p.Head == f.joinSHA && p.State == "open"
	})

	const document = `:::plan_task{#left}
Produce the left component.
:::

:::plan_task{#right}
Produce the right component.
:::

:::plan_task{#join}
Join the component changes.
:::

:::plan_task{#test}
Check both components in the joined checkout.
:::
`
	planID := uuid.NewString()
	artifact := rig.uploadDocument(f.issue, "plan.md", document)
	plan, err := f.daemonClient.PutTaskPlan(t.Context(), f.issue, planID, dispatch.TaskPlanWrite{
		Source: "owner", Generation: 1, PlanDocument: &dispatch.PlanDocument{ArtifactID: artifact, Version: 1},
		Tasks: []dispatch.WorkflowTask{
			{ID: "left", Role: "implementer", Needs: []string{}, Merges: new(false)},
			{ID: "right", Role: "implementer", Needs: []string{}, Merges: new(false)},
			{ID: "join", Role: "joiner", Needs: []string{"left", "right"}, Merges: new(true), Repository: f.repository, PullRequest: f.pullNumber},
			{ID: "test", Role: "tester", Needs: []string{"join"}, Attests: []string{"left", "right"}, Workspace: new("worktree")},
		},
	})
	if err != nil {
		t.Fatalf("select the owner plan on Dispatch A: %v", err)
	}
	selected := f.snapshot().Plan
	if selected == nil || plan.ID != planID || selected.ID != planID || selected.Version == nil || *selected.Version != 1 || len(selected.Tasks) != 4 {
		t.Fatalf("Dispatch A did not retain the one four-task plan %s: %+v", planID, selected)
	}
	f.awaitPull("the selected task plan's exact pull repository proof", func(p report.TaskPull) bool {
		return p.Head == f.joinSHA && p.State == "open" && p.HeadRepository == f.repository
	})
	t.Logf("Dispatch A issue=%s plan=%s repository=%s pull=%d base=%s left=%s right=%s join=%s",
		f.issue, planID, f.repository, f.pullNumber, f.baseSHA, f.firstSHA, f.secondSHA, f.joinSHA)
}

func (f *installedJoinedDispatch) admit(d *daemon) {
	t := f.t
	t.Helper()
	dispatchCallAs(t, f.board.base, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{"labels": []string{"legion"}}, nil, asPerson)
	setDispatchStatus(t, f.board.base, f.issue, "todo")
	settled(t, d, "admit the joined checker issue", func(s api.State) bool { return slices.Contains(s.Admission.Active, f.issue) })
	awaitDispatchStatus(t, f.board.base, f.issue, "in_progress")
}

func (f *installedJoinedDispatch) snapshot() dispatch.WorkflowSnapshot {
	f.t.Helper()
	view, err := f.daemonClient.WorkflowSnapshot(f.t.Context(), f.issue)
	if err != nil {
		f.t.Fatalf("read workflow %s from Dispatch: %v", f.issue, err)
	}
	return view
}

func (f *installedJoinedDispatch) workflow() composedOutsideWorkflow {
	f.t.Helper()
	var view composedOutsideWorkflow
	dispatchCallAs(f.t, f.board.base, http.MethodGet, "/api/v2/issues/"+f.issue+"/workflow", nil, &view, asPerson)
	if view.Issue != f.issue || view.Tasks == nil || view.Attempts == nil {
		f.t.Fatalf("Dispatch did not enumerate workflow %s: %+v", f.issue, view)
	}
	return view
}

func (f *installedJoinedDispatch) awaitWorkflow(label string, check func(dispatch.WorkflowSnapshot) bool) dispatch.WorkflowSnapshot {
	f.t.Helper()
	var view dispatch.WorkflowSnapshot
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		view = f.snapshot()
		return check(view)
	}) {
		f.t.Fatalf("await %s in workflow %s, last view: %+v", label, f.issue, view)
	}
	return view
}

func (f *installedJoinedDispatch) awaitPull(label string, check func(report.TaskPull) bool) {
	f.t.Helper()
	var view struct {
		PullRequests []report.TaskPull `json:"pull_requests"`
	}
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		dispatchCallAs(f.t, f.board.base, http.MethodGet, "/api/v2/issues/"+f.issue+"/workflow", nil, &view, asPerson)
		return slices.ContainsFunc(view.PullRequests, func(p report.TaskPull) bool {
			return p.Repository == f.repository && p.Number == f.pullNumber && p.RepositoryID == installedJoinedRepositoryID && p.PullID == f.pullID && check(p)
		})
	}) {
		f.t.Fatalf("await %s for %s #%d, last pulls: %+v", label, f.issue, f.pullNumber, view.PullRequests)
	}
}

func (f *installedJoinedDispatch) receipt(attempt, id string) report.Receipt {
	f.t.Helper()
	receipt, err := f.daemonClient.RunReportReceipt(f.t.Context(), f.issue, attempt, id)
	if err != nil || receipt.ID != id || receipt.Run != attempt || receipt.Issue != f.issue {
		f.t.Fatalf("read the exact persisted receipt %s/%s/%s: %+v (%v)", f.issue, attempt, id, receipt, err)
	}
	return receipt
}

func (f *installedJoinedDispatch) pullRoute() string {
	return "/pulls/" + strconv.Itoa(f.pullNumber)
}

func (f *installedJoinedDispatch) pullObject() map[string]any {
	f.t.Helper()
	var object map[string]any
	f.github(http.MethodGet, f.pullRoute(), nil, http.StatusOK, &object)
	return object
}

func (f *installedJoinedDispatch) repositoryObject() map[string]any {
	return map[string]any{"id": installedJoinedRepositoryID, "full_name": f.repository, "name": installedJoinedRepo,
		"default_branch": "main", "owner": map[string]string{"login": installedJoinedOwner}}
}

func (f *installedJoinedDispatch) postPull(action string, object map[string]any, before string) {
	f.t.Helper()
	body := map[string]any{
		"action": action, "number": f.pullNumber, "pull_request": object, "repository": f.repositoryObject(),
		"installation": map[string]int{"id": 1}, "sender": map[string]string{"login": "joined-checker-worker", "type": "User"},
	}
	if before != "" {
		head := object["head"].(map[string]any)
		body["before"], body["after"] = before, head["sha"]
	}
	f.listener.post("pull_request", body)
}

func (f *installedJoinedDispatch) movePull() string {
	f.t.Helper()
	moved := f.git.Commit(f.t, installedJoinedBranch, map[string]string{"later.txt": "change after the original report\n"}, "Move the joined pull")
	f.postPull("synchronize", f.pullObject(), f.joinSHA)
	f.awaitPull("the original pull at its moved head", func(p report.TaskPull) bool {
		return p.Head == moved && p.State == "open" && p.HeadRepository == f.repository
	})
	return moved
}

func (f *installedJoinedDispatch) closePull() {
	f.t.Helper()
	f.github(http.MethodPatch, f.pullRoute(), map[string]string{"state": "closed"}, http.StatusOK, nil)
	f.postPull("closed", f.pullObject(), "")
	f.awaitPull("the original pull closed without merging", func(p report.TaskPull) bool {
		return p.State == "closed" && p.Head == f.joinSHA && p.Merge == ""
	})
	if f.git.Head(f.t, "main") != f.baseSHA {
		f.t.Fatal("closing the pull without merging moved main")
	}
}

func (f *installedJoinedDispatch) withholdRepositoryProof() {
	f.t.Helper()
	object := f.pullObject()
	delete(object["head"].(map[string]any), "repo")
	object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	f.observation.Store(&installedJoinedPullRead{path: "/repos/" + f.repository + f.pullRoute(), object: object})
	f.postPull("edited", object, "")
	f.awaitPull("the same open pull without repository proof", func(p report.TaskPull) bool {
		return p.State == "open" && (p.Head == f.joinSHA || p.Head == "") && p.HeadRepository == ""
	})
}

func (f *installedJoinedDispatch) requireMerge(result installedJoinedMerge, base, head, branch string) {
	f.t.Helper()
	if result.SHA == "" || len(result.Parents) != 2 || result.Parents[0].SHA != base || result.Parents[1].SHA != head || f.git.Head(f.t, branch) != result.SHA {
		f.t.Fatalf("Git did not merge %s and %s into %s: %+v", base, head, branch, result)
	}
}

func (f *installedJoinedDispatch) landProtectedPull() string {
	t := f.t
	t.Helper()
	path := f.pullRoute() + "/merge"
	f.github(http.MethodPut, path, map[string]string{"sha": f.firstSHA}, http.StatusConflict, nil)
	if f.git.Head(t, "main") != f.baseSHA {
		t.Fatal("the protected merge accepted a component revision in place of the joined head")
	}
	var merged struct {
		SHA    string `json:"sha"`
		Merged bool   `json:"merged"`
	}
	f.github(http.MethodPut, path, map[string]string{"sha": f.joinSHA}, http.StatusOK, &merged)
	if !merged.Merged {
		t.Fatalf("the protected merge did not land %s: %+v", f.joinSHA, merged)
	}
	var commit installedJoinedMerge
	f.github(http.MethodGet, "/git/commits/"+merged.SHA, nil, http.StatusOK, &commit)
	f.requireMerge(commit, f.baseSHA, f.joinSHA, "main")
	f.postPull("closed", f.pullObject(), "")
	f.awaitPull("the joined pull merged into protected main", func(p report.TaskPull) bool {
		return p.State == "merged" && p.Head == f.joinSHA && p.Merge == merged.SHA && p.Base == "main" && p.Protected
	})
	return merged.SHA
}

func (f *installedJoinedDispatch) mergeAndClose() {
	t := f.t
	t.Helper()
	merge := f.landProtectedPull()

	ctx := t.Context()
	var state dispatch.CloseState
	var err error
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		state, err = f.daemonClient.ReadCloseState(ctx, f.issue)
		return err == nil && (state.State == "closed" || len(state.Blockers) == 0)
	}) {
		t.Fatalf("read the verified close basis of %s after protected merge %s: %+v (%v)", f.issue, merge, state, err)
	}
	var receipt dispatch.CloseRecord
	for range 8 {
		if state.State == "closed" && state.Request != nil {
			receipt = *state.Request
			break
		}
		receipt, err = f.daemonClient.RequestClose(ctx, f.issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: state.Revision})
		var refused *dispatch.Error
		if !errors.As(err, &refused) || refused.Code != dispatch.CloseRevisionStale {
			break
		}
		state, err = f.daemonClient.ReadCloseState(ctx, f.issue)
		if err != nil {
			t.Fatalf("read the new revision after a concurrent issue change: %v", err)
		}
	}
	if err != nil || receipt.RequestID == "" || receipt.Outcome != "closed" && receipt.Outcome != "already_closed" {
		t.Fatalf("Dispatch did not verify Close for %s: %+v (%v)", f.issue, receipt, err)
	}
	state, err = f.daemonClient.ReadCloseState(ctx, f.issue)
	if err != nil || state.State != "closed" || state.Disposition != "verified" || state.Request == nil {
		t.Fatalf("Dispatch did not retain verified Close for %s: %+v (%v)", f.issue, state, err)
	}
	canonical := *state.Request
	if canonical.Outcome != "closed" || canonical.Issue != f.issue || canonical.RequestID == "" {
		t.Fatalf("Dispatch did not retain the original verified Close: %+v", canonical)
	}
	replay, err := f.daemonClient.RequestClose(ctx, f.issue, dispatch.CloseRequest{RequestID: canonical.RequestID, ExpectedRevision: canonical.ExpectedRevision})
	if err != nil || replay != canonical {
		t.Fatalf("replay changed the verified Close receipt: first %+v, replay %+v (%v)", canonical, replay, err)
	}
	f.requireDeliveryEvents(merge, canonical.RequestID)
}

func (f *installedJoinedDispatch) requireDeliveryEvents(merge, requestID string) {
	f.t.Helper()
	mergeCount, closeCount := 0, 0
	for _, event := range scratchEventsOf(f.t, f.board.base, f.issue) {
		switch event.Type {
		case "pull_request.finalized":
			var result composedFinalization
			if err := json.Unmarshal(event.Payload, &result); err != nil {
				f.t.Fatal(err)
			}
			if result.Protected {
				want := composedFinalization{Repository: f.repository, Number: f.pullNumber, Head: f.joinSHA, Merge: merge, State: "merged", Base: "main", Protected: true}
				if result != want || event.Actor != (scratchActor{Kind: "system", ID: "pull-request-finalized"}) {
					f.t.Fatalf("unexpected protected delivery: %+v, actor %+v", result, event.Actor)
				}
				mergeCount++
			}
		case "issue.closed":
			var result struct {
				Close struct {
					Disposition string       `json:"disposition"`
					RequestID   string       `json:"request_id"`
					Actor       scratchActor `json:"actor"`
				} `json:"close"`
			}
			if err := json.Unmarshal(event.Payload, &result); err != nil {
				f.t.Fatal(err)
			}
			if result.Close.Disposition != "verified" || result.Close.RequestID != requestID ||
				result.Close.Actor != (scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.project)}) {
				f.t.Fatalf("unexpected Close event: %s", event.Payload)
			}
			closeCount++
		}
	}
	if mergeCount != 1 || closeCount != 1 {
		f.t.Fatalf("%s recorded %d protected merges and %d Close events, want one each", f.issue, mergeCount, closeCount)
	}
}

func (f *installedJoinedDispatch) github(method, path string, input any, want int, output any) {
	f.t.Helper()
	status, answer := dispatchAnswerWith(f.t, f.githubAPI, method, "/repos/"+f.repository+path, input, func(*http.Request) {})
	if status != want {
		f.t.Fatalf("GitHub %s %s returned HTTP %d %s, want %d", method, path, status, answer, want)
	}
	if output != nil {
		if err := json.Unmarshal(answer, output); err != nil {
			f.t.Fatalf("GitHub %s %s returned %s: %v", method, path, answer, err)
		}
	}
}

func (f *installedJoinedDispatch) serveGitHub(w http.ResponseWriter, r *http.Request) bool {
	prefix := "/repos/" + f.repository
	path := r.URL.Path
	permissions := map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"}
	answer := func(status int, object any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(object)
	}
	switch {
	case r.Method == http.MethodPut && strings.HasPrefix(path, prefix+"/pulls/") && strings.HasSuffix(path, "/merge"):
		f.protectedMerge(w, r, strings.TrimSuffix(path, "/merge"))
	case path == prefix+"/merges" && r.Method == http.MethodPost:
		var input struct {
			Base string `json:"base"`
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil || json.Unmarshal(raw, &input) != nil {
			http.Error(w, "malformed GitHub request", http.StatusBadRequest)
			return true
		}
		if input.Base == "main" {
			http.Error(w, "main requires a pull merge at an exact head", http.StatusForbidden)
			return true
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		return f.git.Handler(w, r)
	case strings.HasPrefix(path, prefix+"/pulls/") && strings.HasSuffix(path, "/commits") && r.Method == http.MethodGet:
		pull, status := f.readGitPull(r, strings.TrimSuffix(path, "/commits"))
		if status != http.StatusOK {
			http.Error(w, "no matching pull request", status)
			return true
		}
		head := pull["head"].(map[string]any)["sha"].(string)
		commits, err := f.git.PullCommits(f.baseSHA, head)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return true
		}
		answer(http.StatusOK, commits)
	case strings.HasPrefix(path, prefix+"/pulls/") && !strings.Contains(strings.TrimPrefix(path, prefix+"/pulls/"), "/") && r.Method == http.MethodGet:
		if read := f.observation.Load(); read != nil && read.path == path {
			answer(http.StatusOK, read.object)
			return true
		}
		pull, status := f.readGitPull(r, path)
		answer(status, pull)
	case path == prefix+"/branches/main" || path == prefix+"/commits/main":
		head, err := f.git.TryHead("main")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return true
		}
		if strings.Contains(r.Header.Get("Accept"), "vnd.github.sha") {
			_, _ = w.Write([]byte(head))
			return true
		}
		answer(http.StatusOK, map[string]any{"name": "main", "sha": head, "protected": true, "commit": map[string]string{"sha": head}})
	case path == prefix+"/rules/branches/main":
		answer(http.StatusOK, []map[string]any{{"type": "pull_request", "ruleset_source_type": "Repository",
			"ruleset_source": f.repository, "ruleset_id": 1, "parameters": map[string]int{"required_approving_review_count": 0}}})
	case path == prefix+"/branches/main/protection/required_status_checks":
		answer(http.StatusOK, map[string]any{"strict": false, "contexts": []string{}, "checks": []any{}})
	case path == "/app" || path == "/apps/legion-implement":
		answer(http.StatusOK, map[string]any{"id": 1, "slug": "legion-implement"})
	case path == "/apps/legion-review":
		answer(http.StatusOK, map[string]any{"id": 2, "slug": "legion-review"})
	case path == "/app/installations":
		answer(http.StatusOK, []map[string]any{{"id": 1, "account": map[string]string{"login": installedJoinedOwner}}})
	case path == "/app/installations/1" || path == prefix+"/installation" || path == "/orgs/"+installedJoinedOwner+"/installation":
		answer(http.StatusOK, map[string]any{"id": 1, "account": map[string]string{"login": installedJoinedOwner}, "permissions": permissions})
	case path == "/app/installations/1/access_tokens":
		answer(http.StatusCreated, map[string]any{"token": "joined-checker-fixture-token", "expires_at": time.Now().Add(time.Hour).UTC(),
			"repository_selection": "selected", "permissions": permissions, "repositories": []map[string]any{f.repositoryObject()}})
	case path == "/installation/repositories":
		answer(http.StatusOK, map[string]any{"total_count": 1, "repositories": []map[string]any{f.repositoryObject()}})
	case path == "/app/hook/deliveries":
		answer(http.StatusOK, []any{})
	case path == "/rate_limit":
		answer(http.StatusOK, map[string]any{"resources": map[string]any{"core": map[string]int{"limit": 5000, "remaining": 4999}, "graphql": map[string]int{"limit": 5000, "remaining": 4999}}})
	case path == "/graphql":
		login := "legion-implement[bot]"
		if strings.Contains(r.Header.Get("Authorization"), "ghs_review") {
			login = "legion-review[bot]"
		}
		answer(http.StatusOK, map[string]any{"data": map[string]any{"viewer": map[string]string{"login": login}, "repository": nil}})
	case path == "/users/legion-implement[bot]" || path == "/users/legion-review[bot]":
		answer(http.StatusOK, map[string]int{"id": 42})
	default:
		return f.git.Handler(w, r)
	}
	return true
}

func (f *installedJoinedDispatch) readGitPull(r *http.Request, path string) (map[string]any, int) {
	r = r.Clone(r.Context())
	r.URL.Path = path
	r.Method = http.MethodGet
	recorder := httptest.NewRecorder()
	f.git.Handler(recorder, r)
	var object map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &object); err != nil {
		return nil, http.StatusInternalServerError
	}
	if recorder.Code == http.StatusOK {
		object["user"] = map[string]string{"login": "joined-checker-worker", "type": "User"}
	}
	return object, recorder.Code
}

func (f *installedJoinedDispatch) protectedMerge(w http.ResponseWriter, r *http.Request, path string) {
	var input struct {
		SHA string `json:"sha"`
	}
	if !decodeJoinedGitHubRequest(w, r, &input) {
		return
	}
	object, status := f.readGitPull(r, path)
	if status != http.StatusOK {
		http.Error(w, "no matching pull request", status)
		return
	}
	head, base := object["head"].(map[string]any), object["base"].(map[string]any)
	if input.SHA == "" || input.SHA != head["sha"] || base["ref"] != "main" || object["state"] != "open" || f.observation.Load() != nil {
		http.Error(w, "merge requires the exact open pull head into main", http.StatusConflict)
		return
	}
	r = httptest.NewRequest(http.MethodPost, "/repos/"+f.repository+"/merges", strings.NewReader(fmt.Sprintf(`{"head":%q,"base":"main"}`, input.SHA)))
	recorder := httptest.NewRecorder()
	f.git.Handler(recorder, r)
	var merge installedJoinedMerge
	if recorder.Code != http.StatusCreated || json.Unmarshal(recorder.Body.Bytes(), &merge) != nil {
		http.Error(w, "Git did not merge the exact pull head into main", http.StatusConflict)
		return
	}
	closed := httptest.NewRecorder()
	f.git.Handler(closed, httptest.NewRequest(http.MethodPatch, path, strings.NewReader(`{"state":"closed"}`)))
	if closed.Code != http.StatusOK {
		http.Error(w, "Git merged the pull but the fixture could not close it", http.StatusInternalServerError)
		return
	}
	now := time.Now().UTC()
	object["state"], object["merged"], object["merge_commit_sha"] = "closed", true, merge.SHA
	object["closed_at"], object["merged_at"], object["updated_at"] = now, now, now
	f.observation.Store(&installedJoinedPullRead{path: path, object: object})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"sha": merge.SHA, "merged": true})
}

func decodeJoinedGitHubRequest(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		http.Error(w, "malformed GitHub request", http.StatusBadRequest)
		return false
	}
	return true
}
