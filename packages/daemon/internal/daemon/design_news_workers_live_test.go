//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
	live *workerNewsListener
	mu   sync.Mutex
	sent []listenerwire.SendRequest
}

func (m *sessionMessages) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/messages/send" {
		m.rest.ServeHTTP(w, r)
		return
	}
	if m.live.enabled.Load() {
		m.live.ServeHTTP(w, r)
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
	listener             *statesListener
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
	r.step("terminal-delivery-restarts-with-the-same-worker-and-notice-key", r.terminalDeliveryAfterRestart)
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
	listener := startStatesListener(t, natsURL, evidence)
	messages := &sessionMessages{rest: r.notices, live: newWorkerNewsListener(t, listener.base)}
	envoy := httptest.NewServer(messages)
	t.Cleanup(envoy.Close)
	r.dispatch = startStatesDispatch(t, root, natsURL, r.github, evidence,
		[]string{"ENVOY_URL=" + envoy.URL, "ENVOY_ACCOUNT_TOKEN_FILE=" + account})
	activateCILaneLongAgo(t, r.dispatch.database)
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.dispatch.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Task worker news live proof"}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	return &taskWorkerNewsLive{handoffRecordsLive: r, messages: messages, listener: listener}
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

type workerNewsListener struct {
	enabled, unavailable, loseReply atomic.Bool
	proxy                           *httputil.ReverseProxy
	mu                              sync.Mutex
	replies                         []listenerwire.SendResponse
}

func newWorkerNewsListener(t *testing.T, base string) *workerNewsListener {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	l := &workerNewsListener{}
	l.proxy = &httputil.ReverseProxy{
		Rewrite: func(req *httputil.ProxyRequest) { req.SetURL(target) },
		ModifyResponse: func(response *http.Response) error {
			if response.StatusCode != http.StatusOK {
				return nil
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				return err
			}
			var reply listenerwire.SendResponse
			if err := json.Unmarshal(body, &reply); err != nil {
				return err
			}
			l.mu.Lock()
			l.replies = append(l.replies, reply)
			l.mu.Unlock()
			if l.loseReply.Load() {
				panic(http.ErrAbortHandler)
			}
			response.Body = io.NopCloser(bytes.NewReader(body))
			return nil
		},
	}
	return l
}

func (l *workerNewsListener) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if l.unavailable.Load() {
		panic(http.ErrAbortHandler)
	}
	l.proxy.ServeHTTP(w, req)
}

func (l *workerNewsListener) responses() []listenerwire.SendResponse {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.replies)
}

type workerNewsAttempt struct {
	number             int
	state, intentState string
	tried, duplicate   bool
}

func (r *taskWorkerNewsLive) terminalDeliveryAfterRestart() {
	t := r.t
	t.Helper()
	worker := r.implementer
	baseKey := "design-news:" + worker.task.BindingID + ":spec@"
	key5, key6 := baseKey+"5", baseKey+"6"
	target := "session:" + worker.session
	live := r.messages.live
	ctx := t.Context()
	db, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	status, body, err := dispatchExchange(pollClient, r.listener.base, http.MethodPost, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: worker.session, Topics: []string{}, Capabilities: []string{"aside"}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: uuid.NewString()},
	}, func(*http.Request) {})
	if err != nil || status != http.StatusOK {
		t.Fatalf("register the exact worker at the real listener: %d %s (%v)", status, body, err)
	}
	attempt := func(key string) workerNewsAttempt {
		var a workerNewsAttempt
		err := db.QueryRow(ctx, `select d.attempt, d.state, i.state, coalesce(i.last_error, '') <> '', d.duplicate
			from messages m join message_deliveries d on d.message_id = m.id
			join delivery_intents i on i.post_kind = 'message' and i.post_id = m.id and i.attempt = d.attempt
			where m.issue_key = $1 and m.target = $2 and i.target = $2 and i.dedupe_id = $3
			order by d.attempt desc limit 1`, r.key, target, key).Scan(&a.number, &a.state, &a.intentState, &a.tried, &a.duplicate)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return a
	}
	version := func() int {
		var v int
		err := r.st.Pool().QueryRow(ctx, `select (design_versions->>'spec')::int from task_agent_launches
			where issue = $1 and attempt = $2 and launch = $3 and binding_id = $4 and session = $5 and ended_at is null`,
			r.key, worker.task.Run, worker.task.Launch, worker.task.BindingID, worker.session).Scan(&v)
		if err != nil {
			t.Fatalf("read design credit for the same active launch: %v", err)
		}
		return v
	}
	await := func(what string, test func() bool) {
		testwait.WithinPolling(t, 45*time.Second, testwait.Poll, what, test)
	}
	expire := func(number int) {
		t.Helper()
		tag, err := db.Exec(ctx, `update delivery_intents i
			set created_at = now() - interval '25 hours', first_tried_at = now() - interval '25 hours',
			    next_attempt_at = now()
			from messages m where m.id = i.post_id and m.issue_key = $1 and m.target = $2
			  and i.dedupe_id = $3 and i.attempt = $4 and i.state = 'pending'`, r.key, target, key5, number)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("move pending v5 attempt %d past the relay's retry bound: %v, %v", number, tag, err)
		}
		await(fmt.Sprintf("real relay to settle v5 attempt %d as failed", number), func() bool {
			a := attempt(key5)
			return a.number == number && a.state == "failed" && a.intentState == "failed"
		})
		r.note("Dispatch stored terminal failure for %s on attempt %d", key5, number)
		if v := version(); v != 4 || attempt(key6).number != 0 {
			t.Fatalf("after terminal v5 attempt %d the exact worker has credit %d and v6 attempt %+v", number, v, attempt(key6))
		}
	}
	restart := func() {
		rebindHeldPorts(t, &r.cfg)
		r.boot()
	}

	if v := version(); v != 4 {
		t.Fatalf("the original active launch has design credit %d at the start, want 4", v)
	}
	live.unavailable.Store(true)
	live.enabled.Store(true)
	r.edit(5)
	r.approve(5)
	await("Dispatch to accept v5 and relay attempt 1 to record an unavailable listener", func() bool {
		a := attempt(key5)
		return a.number == 1 && a.tried
	})
	r.d.stop()
	expire(1)
	if replies := live.responses(); len(replies) != 0 {
		t.Fatalf("the unavailable listener accepted %d notices", len(replies))
	}
	r.edit(6)
	r.approve(6)
	live.loseReply.Store(true)
	live.unavailable.Store(false)
	restart()
	r.awaitGate(6)
	await("the retained v5 to reach the real listener after daemon restart", func() bool { return len(live.responses()) != 0 })
	await("Dispatch to record that v5 attempt 2 lost its listener response", func() bool {
		a := attempt(key5)
		return a.number == 2 && a.tried
	})
	r.d.stop()
	expire(2)
	live.loseReply.Store(false)
	restart()
	await("the same active launch to have design credit 6", func() bool { return version() == 6 })

	var stored []string
	var firstID, duplicateID string
	for _, reply := range live.responses() {
		if reply.Recipient != worker.session {
			t.Fatalf("listener receipt for %q, want the exact worker %q", reply.Recipient, worker.session)
		}
		if reply.Duplicate {
			if reply.DedupeKey != "agent."+worker.session+"."+key5 {
				t.Fatalf("listener reported an unexpected duplicate %+v", reply)
			}
			duplicateID = reply.EventID
			continue
		}
		if len(stored) == 0 {
			firstID = reply.EventID
		}
		stored = append(stored, reply.DedupeKey)
	}
	want := []string{"agent." + worker.session + "." + key5, "agent." + worker.session + "." + key6}
	a5, a6 := attempt(key5), attempt(key6)
	if !slices.Equal(stored, want) || firstID == "" || duplicateID != firstID ||
		a5.number != 3 || !a5.duplicate || a6.number != 1 || a6.duplicate {
		t.Fatalf("listener stored %v, want %v, and a v5 replay of event %q, got %q. Dispatch attempts v5=%+v, v6=%+v",
			stored, want, firstID, duplicateID, a5, a6)
	}
	var streamKeys []string
	subject := "notifications.agent." + worker.session
	for _, msg := range (&rigNATS{t: t, js: r.js}).storedOn(subject) {
		var envelope listenerwire.Envelope
		if err := json.Unmarshal(msg.data, &envelope); err != nil {
			t.Fatalf("decode a stored envelope on %s: %v", subject, err)
		}
		if strings.HasPrefix(envelope.DedupeKey, "agent."+worker.session+"."+baseKey) {
			streamKeys = append(streamKeys, envelope.DedupeKey)
		}
	}
	if !slices.Equal(streamKeys, want) {
		t.Fatalf("JetStream holds task notices %v on %s, want %v in order", streamKeys, subject, want)
	}
	r.note("the listener stored %v, repeated v5 as event %s, and the original launch recorded 6", stored, duplicateID)
}

//nolint:paralleltest // fixtureenv.Live uses the operator's test process environment.
func TestATaskWorkerCatchesUpAfterAMissedNoticeLive(t *testing.T) {
	proveExpiredWorkerNotice(t, false, 5)
}

//nolint:paralleltest // fixtureenv.Live uses the operator's test process environment.
func TestATaskWorkerCatchesUpAfterALostNoticeReplyLive(t *testing.T) {
	proveExpiredWorkerNotice(t, true, 6)
}

func proveExpiredWorkerNotice(t *testing.T, originalStored bool, latest int) {
	t.Helper()
	fixtureenv.Live(t)
	r := startTaskWorkerNews(t)
	r.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	r.open()
	r.plannerIsTold()
	r.implementerStartsFromTheNewVersion()
	r.downDaemonTellsLater()
	r.expiredNoticeCatchUp(originalStored, latest)
}

func (r *taskWorkerNewsLive) expiredNoticeCatchUp(originalStored bool, latest int) {
	t := r.t
	t.Helper()
	ctx := t.Context()
	worker := r.implementer
	oldKey := "design-news:" + worker.task.BindingID + ":spec@5"
	streamPrefix := "agent." + worker.session + ".design-news:" + worker.task.BindingID + ":"
	oldStreamKey := streamPrefix + "spec@5"
	db, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	status, body, err := dispatchExchange(pollClient, r.listener.base, http.MethodPost, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: worker.session, Topics: []string{}, Capabilities: []string{"aside"}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: uuid.NewString()},
	}, func(*http.Request) {})
	if err != nil || status != http.StatusOK {
		t.Fatalf("register the exact worker at the real listener: %d %s (%v)", status, body, err)
	}
	version := func() int {
		var v int
		err := r.st.Pool().QueryRow(ctx, `select (design_versions->>'spec')::int from task_agent_launches
			where issue = $1 and attempt = $2 and launch = $3 and binding_id = $4 and session = $5 and ended_at is null`,
			r.key, worker.task.Run, worker.task.Launch, worker.task.BindingID, worker.session).Scan(&v)
		if err != nil {
			t.Fatalf("read design credit for the exact active launch: %v", err)
		}
		return v
	}
	original := func() workerNewsAttempt {
		var a workerNewsAttempt
		err := db.QueryRow(ctx, `select d.attempt, d.state, i.state, coalesce(i.last_error, '') <> ''
			from messages m join message_deliveries d on d.message_id = m.id
			join delivery_intents i on i.post_kind = 'message' and i.post_id = m.id and i.attempt = d.attempt
			where m.issue_key = $1 and m.target = $2 and i.target = $2 and i.dedupe_id = $3
			order by d.attempt desc limit 1`, r.key, "session:"+worker.session, oldKey).Scan(&a.number, &a.state, &a.intentState, &a.tried)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return a
	}
	readStored := func() []listenerwire.Envelope {
		var notices []listenerwire.Envelope
		for _, msg := range (&rigNATS{t: t, js: r.js}).storedOn("notifications.agent." + worker.session) {
			var envelope listenerwire.Envelope
			if err := json.Unmarshal(msg.data, &envelope); err != nil {
				t.Fatalf("read the stored worker notice: %v", err)
			}
			if strings.HasPrefix(envelope.DedupeKey, streamPrefix) {
				notices = append(notices, envelope)
			}
		}
		return notices
	}
	await := func(what string, test func() bool) {
		testwait.WithinPolling(t, 30*time.Second, testwait.Poll, what, test)
	}
	live := r.messages.live
	live.unavailable.Store(!originalStored)
	live.loseReply.Store(originalStored)
	live.enabled.Store(true)
	r.edit(5)
	r.approve(5)
	await("the old approval's first delivery attempt to lose its reply", func() bool {
		a := original()
		return a.number == 1 && a.tried
	})
	r.d.stop()
	var rowID int64
	err = r.st.Pool().QueryRow(ctx, `update outbox
		set created_at = created_at - interval '73 hours', next_at = next_at - interval '73 hours',
		    lease_until = lease_until - interval '73 hours'
		where issue = $1 and kind = 'supervise' and first_publish->>'dedupe_key' = $2
		returning id`, r.key, oldKey).Scan(&rowID)
	if err != nil {
		t.Fatalf("age the same daemon's retained offer and its lease: %v", err)
	}
	r.note("aged daemon row %d for the expired approval on the same launch", rowID)
	leases, err := r.st.Pool().Exec(ctx, `update outbox set lease_until = lease_until - interval '73 hours'
		where issue = $1 and id <> $2 and kind = any($3::text[]) and lease_until is not null`,
		r.key, rowID, record.LaneKinds(record.LaneLifecycle))
	if err != nil {
		t.Fatalf("age the stopped daemon's other leases in the same issue lifecycle lane: %v", err)
	}
	r.note("aged %d other lifecycle leases held by the stopped daemon", leases.RowsAffected())
	tag, err := db.Exec(ctx, `update delivery_intents i
		set created_at = now() - interval '73 hours', first_tried_at = now() - interval '73 hours', next_attempt_at = now()
		from messages m where m.id = i.post_id and m.issue_key = $1 and m.target = $2
		and i.dedupe_id = $3 and i.attempt = 1 and i.state = 'pending'`, r.key, "session:"+worker.session, oldKey)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the exact first attempt beyond the duplicate window: %v, %v", tag, err)
	}
	await("the original attempt to become a terminal failure in Dispatch", func() bool {
		a := original()
		return a.number == 1 && a.state == "failed" && a.intentState == "failed"
	})
	before := readStored()
	if originalStored && (len(before) != 1 || before[0].DedupeKey != oldStreamKey) || !originalStored && len(before) != 0 {
		t.Fatalf("original stored=%t, JetStream held %+v", originalStored, before)
	}
	if v := version(); v != 4 {
		t.Fatalf("the expired original attempt advanced the exact launch to %d, want 4", v)
	}
	if latest == 6 {
		r.edit(6)
		r.approve(6)
	}
	live.unavailable.Store(false)
	live.loseReply.Store(true)
	restart := func() {
		rebindHeldPorts(t, &r.cfg)
		r.boot()
	}
	restart()
	r.awaitGate(latest)
	var catchUp listenerwire.Envelope
	await("a distinct catch-up for the same worker after the old retry window ended", func() bool {
		notices := readStored()
		if len(notices) != len(before)+1 {
			return false
		}
		catchUp = notices[len(before)]
		return catchUp.DedupeKey != oldStreamKey
	})
	wantText := fmt.Sprintf("version %d, since version 4,", latest)
	if !strings.Contains(catchUp.Payload, wantText) || version() != 4 {
		t.Fatalf("catch-up %q must show %q and await listener credit", catchUp.Payload, wantText)
	}
	r.d.stop()
	live.loseReply.Store(false)
	restart()
	await("the same active binding to record the accepted catch-up", func() bool { return version() == latest })
	after := readStored()
	if len(after) != len(before)+1 || after[len(before)].EventID != catchUp.EventID || original().number != 1 {
		t.Fatalf("the old identity or catch-up appeared again: before=%+v after=%+v original=%+v", before, after, original())
	}
	if len(before) == 1 && before[0].EventID != after[0].EventID {
		t.Fatalf("the original stored event changed from %s to %s", before[0].EventID, after[0].EventID)
	}
	r.note("expired %s had one failed attempt and %d stored events; catch-up %s reached the same worker once and confirmed version %d",
		oldKey, len(before), catchUp.EventID, latest)
}
