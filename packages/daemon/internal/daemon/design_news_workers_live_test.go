//go:build e2e

package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const taskWorkerNewsWait = 2 * time.Minute

type sessionMessages struct {
	rest http.Handler
	mu   sync.Mutex
	sent []listenerwire.SendRequest
}

func (m *sessionMessages) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/messages/send" {
		m.rest.ServeHTTP(w, r)
		return
	}
	var sent listenerwire.SendRequest
	if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	m.sent = append(m.sent, sent)
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(listenerwire.SendResponse{
		Recipient: sent.TargetSession, EventID: uuid.NewString(), State: listenerwire.SendConnected,
	})
}

func (m *sessionMessages) news(session string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var texts []string
	for _, sent := range m.sent {
		if sent.TargetSession == session && strings.HasPrefix(sent.Message, "The approved design of ") {
			texts = append(texts, sent.Message)
		}
	}
	return texts
}

type taskWorkerNewsLive struct {
	*handoffRecordsLive
	messages             *sessionMessages
	key, spec            string
	architect            *handoffClaimant
	planner, implementer *newsWorker
}

type newsWorker struct {
	*handoffClaimant
	task       *handoffReportIdentity
	client     *http.Client
	credential string
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestATaskWorkerIsToldANewApprovalLive(t *testing.T) {
	fixtureenv.Live(t)
	r := startTaskWorkerNews(t)
	r.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	r.open()
	r.step("a-running-planner-is-told-the-new-version", r.plannerIsTold)
	r.step("a-later-implementer-is-told-only-what-came-after-its-start", r.implementerStartsFromTheNewVersion)
	r.step("an-approval-while-the-daemon-is-down-reaches-the-worker-once", r.downDaemonTellsLater)
}

func startTaskWorkerNews(t *testing.T) *taskWorkerNewsLive {
	t.Helper()
	proof := newLiveProof(t, "scripts/e2e/task-worker-news.sh")
	proof.cfg.Project = "TW" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 8
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	root := liveCLICheckout(t)
	r := &handoffRecordsLive{
		liveProof: proof, rt: fake.NewRuntime(), built: &built{}, root: root,
		cliHome: t.TempDir(), claimants: map[claim.Token]*handoffClaimant{},
	}
	r.rt.InPod = true
	messages := &sessionMessages{rest: r.notices}
	envoy := httptest.NewServer(messages)
	t.Cleanup(envoy.Close)
	account := filepath.Join(t.TempDir(), "dispatch-listener-token")
	if err := os.WriteFile(account, []byte("header.eyJleHAiOjQxMDI0NDQ4MDB9.signature\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	natsURL, evidence := r.cfg.NatsURLs[0], ""
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		evidence = filepath.Dir(daemonLog)
	}
	r.github = taskWorkerGitHub(t, headCommit(r.cfg.Project, "main"))
	watchStatesBus(t, natsURL).makeCIBucket(t, statesRecordLifetime)
	startStatesListener(t, natsURL, evidence)
	r.dispatch = startStatesDispatch(t, root, natsURL, r.github, evidence,
		[]string{"ENVOY_URL=" + envoy.URL, "ENVOY_ACCOUNT_TOKEN_FILE=" + account})
	activateCILaneLongAgo(t, r.dispatch.database)
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.dispatch.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Task worker news live proof"}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	return &taskWorkerNewsLive{handoffRecordsLive: r, messages: messages}
}

func taskWorkerGitHub(t *testing.T, head string) string {
	t.Helper()
	states := startStatesGitHub(t)
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		var answer any
		switch r.URL.EscapedPath() {
		case "/repos/" + liveRepo + "/git/ref/heads/main":
			answer = map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": head}}
		case "/repos/" + liveRepo + "/git/trees/" + head:
			answer = map[string]any{"sha": head, "tree": []any{}, "truncated": false}
		default:
			states.serve(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}})
}

func taskWorkerDesign(version int) string {
	return fmt.Sprintf("The reader takes %d pages at a time.", version)
}

func (r *taskWorkerNewsLive) open() {
	var created struct {
		Key     string `json:"key"`
		Primary string `json:"primary_artifact_id"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "Task worker news", "force": true,
		"repo": liveRepo, "spec": versionNewsSpec("task worker news", taskWorkerDesign(1), false)}, http.StatusCreated, &created)
	r.key, r.spec = created.Key, created.Primary
	r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	r.boot()
	r.architect = r.claimant(claim.RoleArchitect, r.key, "ses_news_architect")
	r.architect.awaitPrompt()
	r.architect.endTurn()
	if status, body := r.dispatch.agentPost("/api/v1/artifacts/"+r.spec+"/approval-requests", map[string]any{
		"actor": map[string]string{"kind": "session", "id": r.architect.session}, "summary": "The design of the task worker news.",
	}); status != http.StatusCreated {
		r.t.Fatalf("the architect's approval request = %d %s, want 201", status, body)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: r.architect.session, Secret: r.architect.secret, Tree: r.key, Issue: r.key}, false)
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil || status != http.StatusOK {
		r.t.Fatalf("the architect's grant = %d %s (%v), want 200", status, body, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: granted.GrantID, Issue: r.key, ArtifactID: r.spec, Version: 1, Step: record.DesignStepSpec,
	}, false); status != http.StatusOK {
		r.t.Fatalf("the architect's register_gate = %d %s, want 200", status, body)
	}
	r.approve(1)
}

func (r *taskWorkerNewsLive) edit(version int) {
	r.t.Helper()
	if status, body := r.dispatch.agentPost("/api/v1/artifacts/"+r.spec+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": taskWorkerDesign(version - 1), "with": taskWorkerDesign(version)}},
		"actor": map[string]string{"kind": "session", "id": r.architect.session},
	}); status != http.StatusOK {
		r.t.Fatalf("the edit to version %d = %d %s, want 200", version, status, body)
	}
}

func (r *taskWorkerNewsLive) approve(version int) {
	r.t.Helper()
	var review struct {
		Version int    `json:"version"`
		State   string `json:"state"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/artifacts/"+r.spec+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, &review)
	if review.Version != version || review.State != "approved" {
		r.t.Fatalf("the person's review = %s at version %d, want approved at version %d", review.State, review.Version, version)
	}
	r.note("%s approved version %d of the spec of %s", handoffRecordsUser, version, r.key)
}

func (r *taskWorkerNewsLive) awaitGate(version int) {
	t := r.t
	t.Helper()
	testwait.WithinPolling(t, taskWorkerNewsWait, testwait.Poll, fmt.Sprintf("the daemon's record of the approval of version %d", version), func() bool {
		var approved bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists (select 1 from design_gates
			where issue = $1 and artifact_id = $2 and approved_version = $3)`, r.key, r.spec, version).Scan(&approved); err != nil {
			t.Fatalf("read the design gate of %s: %v", r.key, err)
		}
		return approved
	})
	r.note("the daemon recorded the approval of version %d", version)
}

func (r *taskWorkerNewsLive) worker(role claim.Role) *newsWorker {
	t := r.t
	t.Helper()
	token := testwait.Until(t, fmt.Sprintf("the launch of a task's %s", role), func() (claim.Token, bool) {
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Role == role {
				return call.Spec.Claim, true
			}
		}
		return "", false
	})
	w := &newsWorker{handoffClaimant: r.registerClaimant(r.awaitClaimantLaunch(token, 0), "ses_news_"+string(role))}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	w.credential = sharedScratchBroker().mint(w.session, r.cfg.Project, false, keyThumbprint(t, key))
	w.client = &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	w.task, _ = taskReportIdentity(t, w.awaitPrompt(handoffReportMarker).Message)
	w.endTurn()
	return w
}

func (w *newsWorker) pass(word, summary string) {
	t := w.r.t
	t.Helper()
	status, body, err := dispatchExchange(w.client, w.r.dispatch.base, http.MethodPut,
		"/api/v2/issues/"+w.issue+"/runs/"+w.task.Run+"/reports",
		report.Submission{Launch: uint64(w.task.Launch), BindingID: w.task.BindingID, Facts: report.Facts{
			Summary: summary, Body: string(w.r.smallBody(w.issue, word, summary)), Commit: headCommit(w.issue, "head"),
		}}, func(request *http.Request) {
			request.Header.Set("Authorization", "DPoP "+w.credential)
			request.Header.Set("Idempotency-Key", uuid.NewString())
		})
	if err != nil || status != http.StatusOK {
		t.Fatalf("Dispatch answered the report of %s %d %s (%v), want 200", w.token, status, body, err)
	}
	w.r.note("%s reported %s", w.session, w.task.Run)
}

func (r *taskWorkerNewsLive) awaitVersion(worker *newsWorker, versions ...int) {
	t := r.t
	t.Helper()
	last := fmt.Sprintf("version %d,", versions[len(versions)-1])
	testwait.WithinPolling(t, taskWorkerNewsWait, testwait.Poll, "a message to "+worker.session+" that names "+last, func() bool {
		return slices.ContainsFunc(r.messages.news(worker.session), func(text string) bool { return strings.Contains(text, last) })
	})
	r.holdMessages(worker, versions...)
	texts := r.messages.news(worker.session)
	text := texts[len(texts)-1]
	read := fmt.Sprintf("dispatch doc-read --issue %s --artifact %s --version %d", r.key, r.spec, versions[len(versions)-1])
	for _, want := range []string{r.key, "Design", read} {
		if !strings.Contains(text, want) {
			t.Fatalf("the message to %s does not hold %q: %s", worker.session, want, text)
		}
	}
	r.note("%s was sent: %q", worker.session, text)
}

func (r *taskWorkerNewsLive) holdMessages(worker *newsWorker, versions ...int) {
	r.t.Helper()
	time.Sleep(liveSettle)
	texts := r.messages.news(worker.session)
	if len(texts) != len(versions) {
		r.t.Fatalf("%s was sent %d messages, want %d, of versions %v: %q", worker.session, len(texts), len(versions), versions, texts)
	}
	for i, version := range versions {
		if want := fmt.Sprintf("version %d,", version); !strings.Contains(texts[i], want) {
			r.t.Fatalf("message %d to %s does not name %q: %q", i+1, worker.session, want, texts[i])
		}
	}
}

func (r *taskWorkerNewsLive) plannerIsTold() {
	r.awaitGate(1)
	r.planner = r.worker(claim.RolePlanner)
	r.holdMessages(r.planner)
	r.edit(2)
	r.approve(2)
	r.awaitGate(2)
	r.awaitVersion(r.planner, 2)
}

func (r *taskWorkerNewsLive) implementerStartsFromTheNewVersion() {
	r.approve(2)
	r.planner.pass("plan", "The plan follows version 2.")
	r.implementer = r.worker(claim.RoleImplementer)
	r.edit(3)
	r.approve(3)
	r.awaitVersion(r.implementer, 3)
	r.holdMessages(r.planner, 2)
}

func (r *taskWorkerNewsLive) downDaemonTellsLater() {
	r.d.stop()
	r.edit(4)
	r.approve(4)
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	r.awaitVersion(r.implementer, 3, 4)
	r.holdMessages(r.planner, 2)
}
