//go:build e2e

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
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type workerNewsFault int

const (
	workerNewsNoFault workerNewsFault = iota
	workerNewsMissedNotice
	workerNewsLostReply
)

func TestATaskWorkerIsToldANewApprovalLive(t *testing.T) {
	taskWorkerApprovalNewsLive(t, false, workerNewsNoFault)
}

func TestATaskWorkerIsToldANewApprovalByCommandLive(t *testing.T) {
	taskWorkerApprovalNewsLive(t, true, workerNewsNoFault)
}

func TestATaskWorkerCatchesUpAfterAMissedNoticeLive(t *testing.T) {
	taskWorkerApprovalNewsLive(t, true, workerNewsMissedNotice)
}

func TestATaskWorkerCatchesUpAfterALostNoticeReplyLive(t *testing.T) {
	taskWorkerApprovalNewsLive(t, true, workerNewsLostReply)
}

func taskWorkerApprovalNewsLive(t *testing.T, byCommand bool, fault workerNewsFault) {
	t.Helper()
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/task-worker-news.sh")
	proof.cfg.Project = "TW" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	r := &handoffRecordsLive{liveProof: proof, rt: fake.NewRuntime(), built: &built{}, root: liveCLICheckout(t), cliHome: t.TempDir(),
		claimants: map[claim.Token]*handoffClaimant{}}
	r.rt.InPod = true
	issuer, account := firstMessageIdentity(t)
	var plannerSession, implementerSession atomic.Pointer[string]
	if !byCommand {
		planner, implementer := "ses_news_planner", "ses_news_implementer"
		plannerSession.Store(&planner)
		implementerSession.Store(&implementer)
	}
	const listenerToken = "task-worker-news-fixture"
	natsURL := r.cfg.NatsURLs[0]
	watchStatesBus(t, natsURL).makeCIBucket(t, statesRecordLifetime)
	listener := startStatesListener(t, natsURL, "",
		"ENVOY_API_TOKEN="+listenerToken,
		"ENVOY_OIDC_ISSUER="+issuer, "ENVOY_OIDC_AUDIENCE="+firstMessageAudience,
		"ENVOY_OIDC_ACCOUNTS="+firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL="+firstMessageDispatchPrincipal)
	listenerOrigin, err := url.Parse(listener.base)
	if err != nil {
		t.Fatal(err)
	}
	const listenerSend = "/v1/messages/send"
	var droppedListener atomic.Bool
	var plannerPosts atomic.Int32
	var originalListenerKey atomic.Pointer[string]
	var earlyListenerLookup atomic.Bool
	var recoveredListener atomic.Pointer[listenerwire.SendResponse]
	var oldListenerLookups atomic.Int32
	var recoveryArmed, pastRetryWindow atomic.Bool
	var listenerRepostsAfterExpiry atomic.Int32
	var recoveryKey atomic.Pointer[string]
	var lostPublication, recoveredPublication atomic.Pointer[listenerwire.SendResponse]
	var oldListener atomic.Bool
	oldListener.Store(!byCommand)
	listenerPublished := make(chan listenerwire.SendResponse, 1)
	dropListenerReply := make(chan struct{})
	retired := make(chan struct{})
	listenerAnswerLost := make(chan struct{})
	listenerProxy := &httputil.ReverseProxy{Rewrite: func(req *httputil.ProxyRequest) { req.SetURL(listenerOrigin) },
		ModifyResponse: func(resp *http.Response) error {
			if resp.Request.URL.Path != listenerSend || resp.StatusCode != http.StatusOK {
				return nil
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				return err
			}
			resp.Body = io.NopCloser(bytes.NewReader(body))
			var sent listenerwire.SendResponse
			if err := json.Unmarshal(body, &sent); err != nil {
				return err
			}
			if worker, key := implementerSession.Load(), recoveryKey.Load(); worker != nil && key != nil &&
				sent.Recipient == *worker && sent.DedupeKey == "agent."+*worker+"."+*key {
				switch resp.Request.Method {
				case http.MethodPost:
					if fault == workerNewsLostReply && lostPublication.CompareAndSwap(nil, &sent) {
						panic(http.ErrAbortHandler)
					}
				case http.MethodPut:
					recoveredPublication.CompareAndSwap(nil, &sent)
				}
			}
			if planner := plannerSession.Load(); planner == nil || sent.Recipient != *planner {
				return nil
			}
			switch resp.Request.Method {
			case http.MethodPost:
				if !strings.Contains(sent.DedupeKey, ".design-news:") || !droppedListener.CompareAndSwap(false, true) {
					return nil
				}
				listenerPublished <- sent
				select {
				case <-dropListenerReply:
				case <-resp.Request.Context().Done():
				case <-t.Context().Done():
				}
				close(listenerAnswerLost)
				panic(http.ErrAbortHandler)
			case http.MethodPut:
				recoveredListener.CompareAndSwap(nil, &sent)
			}
			return nil
		},
	}
	listenerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == listenerSend {
			switch req.Method {
			case http.MethodPost:
				body, err := io.ReadAll(req.Body)
				_ = req.Body.Close()
				var send listenerwire.SendRequest
				if err != nil || json.Unmarshal(body, &send) != nil {
					http.Error(w, "cannot observe the listener send", http.StatusBadRequest)
					return
				}
				req.Body = io.NopCloser(bytes.NewReader(body))
				planner := plannerSession.Load()
				if planner != nil && send.TargetSession == *planner && strings.HasPrefix(send.IdempotencyKey, "design-news:") {
					if plannerPosts.Add(1) == 1 {
						originalListenerKey.Store(&send.IdempotencyKey)
					}
				}
				if worker := implementerSession.Load(); fault == workerNewsLostReply && recoveryArmed.Load() &&
					worker != nil && send.TargetSession == *worker && strings.HasPrefix(send.IdempotencyKey, "design-news:") {
					first := recoveryKey.CompareAndSwap(nil, &send.IdempotencyKey)
					if !first && send.IdempotencyKey == *recoveryKey.Load() {
						if pastRetryWindow.Load() {
							listenerRepostsAfterExpiry.Add(1)
						}
						panic(http.ErrAbortHandler)
					}
				}
			case http.MethodPut:
				select {
				case <-retired:
				default:
					earlyListenerLookup.Store(true)
				}
				if oldListener.Load() {
					oldListenerLookups.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusMethodNotAllowed)
					_, _ = io.WriteString(w, `{"error":"method not allowed"}`)
					return
				}
			}
		}
		listenerProxy.ServeHTTP(w, req)
	}))
	t.Cleanup(listenerServer.Close)
	r.cfg.EnvoyURL = listenerServer.URL
	r.cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "listener-api")
	writeProofFile(t, r.cfg.EnvoyTokenFile, listenerToken)
	states := startStatesGitHub(t)
	head := headCommit(r.cfg.Project, "main")
	r.github = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		var answer any
		switch req.URL.EscapedPath() {
		case "/repos/" + liveRepo + "/git/ref/heads/main":
			answer = map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": head}}
		case "/repos/" + liveRepo + "/git/trees/" + head:
			answer = map[string]any{"sha": head, "tree": []any{}, "truncated": false}
		default:
			states.serve(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}})
	r.dispatch = startStatesDispatch(t, r.root, natsURL, r.github, "", []string{
		"ENVOY_URL=" + listenerServer.URL, "ENVOY_ACCOUNT_TOKEN_FILE=" + account,
	})
	activateCILaneLongAgo(t, r.dispatch.database)
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	origin, err := url.Parse(r.dispatch.base)
	if err != nil {
		t.Fatal(err)
	}
	var admissions, sentReceipts sync.Map
	omitStart := os.Getenv("TASK_WORKER_NEWS_OMIT_STARTING_APPROVAL") == "1"
	var mayTakeTask atomic.Bool
	var lostDispatch atomic.Pointer[report.TaskLaunchNoticeReceipt]
	var failedReceipt atomic.Pointer[report.TaskLaunchNoticeReceipt]
	var recoveryPosts atomic.Int32
	proxy := httputil.NewSingleHostReverseProxy(origin)
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.StatusCode != http.StatusOK || !strings.HasSuffix(resp.Request.URL.Path, "/notices") {
			return nil
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		var receipt report.TaskLaunchNoticeReceipt
		if err := json.Unmarshal(body, &receipt); err != nil {
			return err
		}
		switch resp.Request.Method {
		case http.MethodPost:
			admissions.LoadOrStore(receipt.MessageID, receipt)
			implementer := implementerSession.Load()
			if fault == workerNewsMissedNotice && recoveryArmed.Load() && implementer != nil && receipt.Session == *implementer {
				recoveryKey.CompareAndSwap(nil, &receipt.NoticeKey)
			}
			if implementer != nil && receipt.Session == *implementer && lostDispatch.CompareAndSwap(nil, &receipt) {
				panic(http.ErrAbortHandler)
			}
		case http.MethodPut:
			if receipt.DeliveryState == report.TaskNoticeSent {
				sentReceipts.Store(receipt.Session, receipt)
			}
			if key := recoveryKey.Load(); key != nil && receipt.NoticeKey == *key && receipt.DeliveryState == report.TaskNoticeFailed {
				failedReceipt.CompareAndSwap(nil, &receipt)
			}
		}
		return nil
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !mayTakeTask.Load() && req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/api/v2/issues/") &&
			strings.Contains(req.URL.Path, "/tasks/") && strings.HasSuffix(req.URL.Path, "/take") {
			http.Error(w, "the fixture has not recorded the starting approval", http.StatusServiceUnavailable)
			return
		}
		if worker := implementerSession.Load(); recoveryArmed.Load() && worker != nil &&
			req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/notices") &&
			req.Header.Get("X-Dispatch-Task-Session") == *worker {
			recoveryPosts.Add(1)
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	r.dispatch.acceptProofsAt(server.URL)
	r.cfg.DispatchURL = server.URL
	r.dispatch.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Task approval notice proof"}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	var issue struct {
		Key     string `json:"key"`
		Primary string `json:"primary_artifact_id"`
	}
	design := func(version int) string { return fmt.Sprintf("The reader takes %d pages at a time.", version) }
	r.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "Task approval notices", "force": true,
		"repo": liveRepo, "spec": versionNewsSpec("task approval notices", design(1), false)}, http.StatusCreated, &issue)
	r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	r.taskClient = typedPlanDispatchClient(t, r.cfg)
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	log := r.log()
	disabled := claim.Role(os.Getenv("TASK_WORKER_NEWS_DISABLE_REGISTRATION"))
	if disabled != "" && (!byCommand || (disabled != claim.RolePlanner && disabled != claim.RoleImplementer)) {
		t.Fatal("TASK_WORKER_NEWS_DISABLE_REGISTRATION needs command mode and either planner or implementer")
	}
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	plugin := buildClaudeEnvoy(t, r.root, t.TempDir(), bun)
	var local *localRuntime
	var commands *localLauncherRuntime
	var adapter string
	if byCommand {
		adapter = newsACPAdapter(t)
		work := t.TempDir()
		local = newLocalRuntime(t, r.cfg.StateDir, buildProofLegion(t, r.root, work), "", work, "")
		local.standsIn = func(claim.Token) bool { return true }
		local.daemonURL, local.envoyURL = r.cfg.DaemonURL, listenerServer.URL
		local.dispatchURL, local.dispatchTokenFile, local.natsURLs = r.dispatch.base, r.cfg.DispatchTokenFile, r.cfg.NatsURLs
		local.environment = []string{"ENVOY_TOKEN_FILE=" + r.cfg.EnvoyTokenFile}
		r.cfg.ACPRoles = []claim.Role{claim.RolePlanner, claim.RoleImplementer}
		r.cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RolePlanner: runtime.BackendClaude, claim.RoleImplementer: runtime.BackendClaude}
	}
	boot := func() {
		o := fakeRuntime(r.rt, r.built)
		if local != nil {
			commands = newLocalLauncherRuntime(local, adapter, log)
			commands.toolServers = func(role claim.Role, configDir string) []shimwire.LauncherToolServer {
				if role == disabled {
					return nil
				}
				name := claudelaunch.MCPServer
				server := claudelaunch.MCPServers(bun, plugin, configDir)[name]
				return []shimwire.LauncherToolServer{{Name: name, Command: server.Command, Args: server.Args, Env: server.Env}}
			}
			o = commands.overrides()
			o.environ = tmuxBootEnviron(r.cfg.StateDir, "LEGION_CLAUDE_PATH=/bin/true", "LEGION_ACTIVATE_ROLE_PATH=/bin/true",
				"LEGION_CLAUDE_AGENT_ACP_PATH="+adapter, "LEGION_CLAUDE_PLUGIN_DIR="+plugin)
		}
		o.workflowTokens = &workflowTokenRecorder{}
		o.githubAPI = r.github
		o.supervising = func(_ *supervisor, f func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			apply = f
		}
		r.d = startDaemonLogging(t, r.cfg, o, log)
		if local != nil {
			r.built.mu.Lock()
			r.built.address = local.stream
			r.built.mu.Unlock()
		}
	}
	boot()
	launchFor := func(role claim.Role) runtime.SpawnSpec {
		return testwait.Until(t, "the current "+string(role)+" process", func() (runtime.SpawnSpec, bool) {
			if local != nil {
				for _, spec := range local.Launches() {
					if spec.Issue == issue.Key && spec.Role == role {
						return spec, true
					}
				}
			} else {
				for _, call := range r.rt.Calls() {
					if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue.Key && call.Spec.Role == role {
						return call.Spec, true
					}
				}
			}
			return runtime.SpawnSpec{}, false
		})
	}
	architect := r.registerClaimant(launchFor(claim.RoleArchitect), "ses_news_architect")
	select {
	case <-architect.prompts:
		architect.endTurn()
	case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
		t.Fatal("the architect did not receive its opening prompt")
	}
	if !omitStart {
		if status, _ := r.dispatch.agentPost("/api/v1/artifacts/"+issue.Primary+"/approval-requests", map[string]any{
			"actor": map[string]string{"kind": "session", "id": architect.session}, "summary": "Approve the task design.",
		}); status != http.StatusCreated {
			t.Fatalf("approval request returned %d, want 201", status)
		}
	}
	approve := func(version int) {
		t.Helper()
		if version > 1 {
			status, _ := r.dispatch.agentPost("/api/v1/artifacts/"+issue.Primary+"/edits", map[string]any{
				"ops":   []map[string]string{{"op": "replace", "find": design(version - 1), "with": design(version)}},
				"actor": map[string]string{"kind": "session", "id": architect.session},
			})
			if status != http.StatusOK {
				t.Fatalf("edit for approval version %d: %d, want 200", version, status)
			}
		}
		var review struct{ Version int }
		r.dispatch.user(http.MethodPost, "/api/v1/artifacts/"+issue.Primary+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, &review)
		if review.Version != version {
			t.Fatalf("approved version = %d, want %d", review.Version, version)
		}
	}
	if !omitStart {
		approve(1)
	}
	if err := registerGateFact(t.Context(), apply, r.dispatch.base, r.dispatch.token, issue.Key, record.DesignStepSpec, issue.Primary, 1); err != nil {
		t.Fatal(err)
	}
	var initiallyApproved int
	err = r.st.Pool().QueryRow(t.Context(), `select coalesce(approved_version, 0) from design_gates
		where issue = $1 and step = 'spec' and artifact_id = $2`, issue.Key, issue.Primary).Scan(&initiallyApproved)
	if err != nil || (!omitStart && initiallyApproved != 1) || (omitStart && initiallyApproved != 0) {
		t.Fatalf("approval recorded before the planner took its task = %d, omit starting approval = %t: %v", initiallyApproved, omitStart, err)
	}
	bus, err := nats.Connect(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	type relayDelivery struct {
		listenerwire.Envelope
		reply string
	}
	type relayInbox struct{ ready, news chan relayDelivery }
	var relayed sync.Map
	inbox := func(session string) relayInbox {
		if value, ok := relayed.Load(session); ok {
			return value.(relayInbox)
		}
		value, _ := relayed.LoadOrStore(session, relayInbox{make(chan relayDelivery, 8), make(chan relayDelivery, 8)})
		return value.(relayInbox)
	}
	sub, err := bus.Subscribe(idleRigDeliverSubjectPrefix+"*", func(msg *nats.Msg) {
		if msg.Header.Get(idleRigProbeHeader) == "1" {
			return
		}
		var envelope listenerwire.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Errorf("decode the approval relay: %v", err)
			return
		}
		session := strings.TrimPrefix(msg.Subject, idleRigDeliverSubjectPrefix)
		var output chan relayDelivery
		switch {
		case strings.Contains(envelope.DedupeKey, ".design-news:"):
			output = inbox(session).news
		case byCommand && strings.Contains(envelope.DedupeKey, ".legion-task-waiting/"):
			output = inbox(session).ready
		default:
			return
		}
		select {
		case output <- relayDelivery{Envelope: envelope, reply: msg.Reply}:
		default:
			t.Error("the relay carried too many worker notices")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	var receipts sync.Map
	replies, err := bus.Subscribe(nats.InboxPrefix+"*.*.>", func(msg *nats.Msg) {
		if string(msg.Data) == idleRigRelayReceived || string(msg.Data) == idleRigRelayDone {
			receipts.Store(msg.Subject, struct{}{})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = replies.Unsubscribe() })
	if err := bus.Flush(); err != nil {
		t.Fatal(err)
	}
	mayTakeTask.Store(true)
	channelDirs := make(map[string]string)
	receive := func(what, session, content string, frames <-chan relayDelivery) listenerwire.Envelope {
		t.Helper()
		frame := receiveWorkerNews(t, what+" on the listener relay", frames)
		if frame.reply == "" {
			t.Fatalf("%s did not have a relay receipt address", what)
		}
		testwait.WithinPolling(t, time.Minute, testwait.Poll, "Claude Envoy's receipt for "+what, func() bool {
			_, received := receipts.Load(frame.reply)
			return received
		})
		testwait.WithinPolling(t, time.Minute, testwait.Poll, "the worker's Claude inbox to receive "+what, func() bool {
			body, err := os.ReadFile(newsChannelReceipt(channelDirs[session], frame.EventID))
			return err == nil && strings.Contains(string(body), content)
		})
		return frame.Envelope
	}
	waitForRegistration := func(role claim.Role, session string) {
		t.Helper()
		testwait.WithinPolling(t, time.Minute, testwait.Poll, "real Claude Envoy registration for the "+string(role)+"'s live session", func() bool {
			status, body, err := dispatchExchange(pollClient, listener.base, http.MethodGet, "/v1/interests/"+url.PathEscape(session), nil,
				func(req *http.Request) { req.Header.Set("Authorization", "Bearer "+listenerToken) })
			var interest listenerwire.Interest
			return err == nil && status == http.StatusOK && json.Unmarshal(body, &interest) == nil &&
				interest.SessionID == session && !interest.Stopped
		})
	}
	worker := func(role claim.Role, named *atomic.Pointer[string]) (store.SavedTaskLaunch, func(), func()) {
		t.Helper()
		spec := launchFor(role)
		if local != nil {
			pane := local.current(spec.Claim)
			if pane == nil || pane.launcherDir == "" || spec.AgentProgram != shimwire.AgentProgramClaudeCode {
				t.Fatalf("the %s did not start through the real launcher", role)
			}
			session := testwait.Until(t, "the launcher to identify its live "+string(role), func() (string, bool) {
				state, connected := commands.launchers.State(spec.Claim, pane.locator.LauncherID())
				if !connected || state.Child == nil || state.Child.Generation != spec.Generation || state.Child.Agent == nil {
					return "", false
				}
				child := state.Child
				return child.Agent.Session, child.Agent.Session != "" && alive(child.PID)
			})
			named.Store(&session)
			waitForRegistration(role, session)
			channelDirs[session] = filepath.Join(pane.launcherDir, "state", "claude")
			ready := receive("the "+string(role)+"'s ready-task notice", session, "A task of "+issue.Key+" waits for you:", inbox(session).ready)
			var waiting taskWaitingNotice
			if err := json.Unmarshal([]byte(ready.Payload), &waiting); err != nil ||
				waiting.Kind != "task-waiting" || waiting.Issue != issue.Key || waiting.Task == "" || waiting.Attempt == "" ||
				waiting.Launch == 0 || ready.EventID == "" || ready.Topic != "notifications.agent."+session ||
				!strings.HasPrefix(ready.PayloadSummary, "A task of "+issue.Key+" waits for you:") {
				t.Fatalf("the %s did not receive a ready-task notice for this issue: %v", role, err)
			}
			launch, found, err := r.st.LatestTaskLaunch(t.Context(), waiting.Issue, waiting.Task, waiting.Attempt)
			if err != nil || !found || launch.Claim != spec.Claim || launch.Session != session || launch.Launch != waiting.Launch ||
				launch.ProcessGeneration != spec.Generation || launch.ProcessLocator == nil ||
				launch.ProcessLocator.Incarnation != pane.locator.Incarnation {
				t.Fatalf("the %s's ready-task notice does not match its live launch: %v", role, err)
			}
			startNewsTaskByCommand(t, r, db, pane, launch)
			noPrompt := func() {
				t.Helper()
				if _, err := os.Stat(filepath.Join(pane.launcherDir, "state", "claude", newsPromptMarker)); !os.IsNotExist(err) {
					t.Fatalf("the %s received an ACP prompt instead of getting its task only by command (marker stat: %v)", role, err)
				}
			}
			noPrompt()
			t.Logf("%s: real ready-task notice, CLI read of the exact binding, no ACP task prompt", role)
			return launch, noPrompt, nil
		}
		c := r.registerClaimant(spec, *named.Load())
		home := t.TempDir()
		channelDirs[c.session] = home
		server := claudelaunch.MCPServers(bun, plugin, home)[claudelaunch.MCPServer]
		env := []string{"HOME=" + home, "CLAUDE_CONFIG_DIR=" + home, "XDG_RUNTIME_DIR=" + home,
			"ENVOY_URL=" + listenerServer.URL, "ENVOY_NATS_URL=" + natsURL, "ENVOY_TOKEN_FILE=" + r.cfg.EnvoyTokenFile}
		for name, value := range server.Env {
			env = append(env, name+"="+value)
		}
		if err := startNewsChannel(t.Context(), home, home, c.session, server.Command, server.Args, env); err != nil {
			t.Fatal(err)
		}
		waitForRegistration(role, c.session)
		launch := testwait.Until(t, "bound worker's first task", func() (store.SavedTaskLaunch, bool) {
			select {
			case prompt := <-c.prompts:
				if prompt.TaskLaunch == nil {
					c.endTurn()
					return store.SavedTaskLaunch{}, false
				}
				start := prompt.TaskLaunch
				launch, found, err := r.st.LatestTaskLaunch(t.Context(), start.Issue, start.Task, start.Attempt)
				if err != nil || !found || launch.Session != c.session || launch.Launch != start.Launch {
					t.Fatalf("disposable task prompt does not identify its live binding: %v", err)
				}
				return launch, true
			default:
			}
			return store.SavedTaskLaunch{}, false
		})
		return launch, func() {
			t.Helper()
			select {
			case <-c.prompts:
				t.Fatal("the approval started another worker prompt after the original task")
			default:
			}
		}, c.endTurn
	}
	readMessages := func(launch store.SavedTaskLaunch, keyPrefix string) []listenerwire.Envelope {
		t.Helper()
		var found []listenerwire.Envelope
		for _, msg := range (&rigNATS{t: t, js: r.js}).storedOn("notifications.agent." + launch.Session) {
			var envelope listenerwire.Envelope
			if err := json.Unmarshal(msg.data, &envelope); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(envelope.DedupeKey, "agent."+launch.Session+"."+keyPrefix) {
				found = append(found, envelope)
			}
		}
		return found
	}
	check := func(noPrompt func(), launch store.SavedTaskLaunch, version, total, readyBefore int, after string) report.TaskLaunchNoticeReceipt {
		t.Helper()
		var receipt report.TaskLaunchNoticeReceipt
		testwait.WithinPolling(t, time.Minute, testwait.Poll, "Dispatch's replayed sent approval receipt for "+launch.Session, func() bool {
			got, ok := sentReceipts.Load(launch.Session)
			if !ok {
				return false
			}
			receipt = got.(report.TaskLaunchNoticeReceipt)
			return receipt.EnvelopeID != after
		})
		if receipt.MessageID == "" || receipt.NoticeKey == "" || receipt.EnvelopeID == "" ||
			receipt.Issue != launch.Issue || receipt.Task != launch.Task || receipt.Run != launch.Attempt ||
			receipt.Launch != launch.Launch || receipt.Session != launch.Session ||
			receipt.TeamRun != launch.TeamRun || receipt.BindingID != launch.BindingID {
			t.Fatalf("approval receipt does not identify the original task binding: %+v", receipt)
		}
		value, ok := admissions.Load(receipt.MessageID)
		if !ok {
			t.Fatalf("Dispatch returned a sent receipt for unobserved admission %s", receipt.MessageID)
		}
		admitted := value.(report.TaskLaunchNoticeReceipt)
		pending := receipt
		pending.DeliveryState, pending.EnvelopeID, pending.DeliveryError = report.TaskNoticePending, "", ""
		if admitted != pending {
			t.Fatalf("admitted and sent receipts do not name the same notice: %+v, %+v", admitted, receipt)
		}
		var storedKey, target, session, intentState, state, envelopeID string
		var acknowledged, replied bool
		err := db.QueryRow(t.Context(), `select i.dedupe_id, i.target, d.session_id, i.state, d.state, coalesce(d.envelope_id, ''), d.accepted_at is not null, d.reply_id is not null
			from delivery_intents i join comment_deliveries d on d.comment_id = i.post_id and d.attempt = i.attempt and d.target = i.target
			where i.post_id = $1 and i.post_kind = 'comment'`, receipt.MessageID).Scan(&storedKey, &target, &session, &intentState, &state, &envelopeID, &acknowledged, &replied)
		if err != nil {
			t.Fatal(err)
		}
		if storedKey != receipt.NoticeKey || target != "session:"+launch.Session || session != launch.Session ||
			intentState != "sent" || state != report.TaskNoticeSent || envelopeID != receipt.EnvelopeID || acknowledged || replied {
			t.Fatalf("stored approval delivery = %s, %s, %s, intent %s, delivery %s, envelope %s, acknowledged %t, replied %t; want the exact sent receipt %+v and no acknowledgement or reply",
				storedKey, target, session, intentState, state, envelopeID, acknowledged, replied, receipt)
		}
		readDesign := fmt.Sprintf("dispatch doc-read --issue %s --artifact %s --version %d", issue.Key, issue.Primary, version)
		heard := receive("the worker's approval", launch.Session, readDesign, inbox(launch.Session).news)
		if heard.EventID != receipt.EnvelopeID {
			t.Fatalf("worker %s received approval %s, want the original %s", launch.Session, heard.EventID, receipt.EnvelopeID)
		}
		notices := readMessages(launch, "design-news:")
		if len(notices) != total || notices[len(notices)-1].EventID != receipt.EnvelopeID {
			t.Fatalf("session %s has %d approval envelopes, want %d ending in %s", launch.Session, len(notices), total, receipt.EnvelopeID)
		}
		envelope := notices[len(notices)-1]
		var message struct {
			Event struct {
				Payload struct {
					Body string `json:"body"`
				} `json:"payload"`
			} `json:"event"`
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &message); err != nil {
			t.Fatalf("decode the stored approval %s: %v", envelope.EventID, err)
		}
		body := message.Event.Payload.Body
		if !strings.Contains(body, readDesign) || !strings.Contains(body, `Sections: "Design" changed`) ||
			envelope.ExpectsReply == listenerwire.ExpectsReplyOptional || envelope.ExpectsReply == listenerwire.ExpectsReplyRequired {
			t.Fatalf("stored approval %s did not give version %d and the changed Design section without requesting a reply: body %q, expects_reply %q",
				envelope.EventID, version, body, envelope.ExpectsReply)
		}
		if ready := readMessages(launch, "legion-task-waiting/"); len(ready) != readyBefore {
			t.Fatalf("ready-task notices after approval = %d, before approval = %d", len(ready), readyBefore)
		}
		noPrompt()
		t.Logf("approved version %d: one exact sent receipt, %d stored approval notices, no worker reply", version, total)
		return receipt
	}
	planner, noPlannerPrompt, endPlannerTurn := worker(claim.RolePlanner, &plannerSession)
	var startingVersion int
	err = r.st.Pool().QueryRow(t.Context(), `select coalesce((design_start_versions->>$2)::int, 0)
		from task_agent_launches where binding_id = $1`, planner.BindingID, "spec:"+issue.Primary).Scan(&startingVersion)
	if err != nil || startingVersion != initiallyApproved {
		t.Fatalf("planner's first task read has starting approval version %d, want %d: %v", startingVersion, initiallyApproved, err)
	}
	t.Logf("planner's starting approval at first task read = %d", startingVersion)
	plannerReady := len(readMessages(planner, "legion-task-waiting/"))
	if byCommand && plannerReady != 1 {
		t.Fatalf("planner received %d ready-task notices before approval, want one", plannerReady)
	}
	approve(2)
	first := receiveWorkerNews(t, "the first successful planner approval publication", listenerPublished)
	if first.EventID == "" || first.Duplicate || first.State != listenerwire.SendConnected || first.Recipient != planner.Session {
		t.Fatalf("first listener POST = %+v, want a new connected delivery to the planner", first)
	}
	key := originalListenerKey.Load()
	if key == nil {
		t.Fatal("the original POST did not name a planner approval notice")
	}
	bound, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	holdRetry, err := db.Begin(bound)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holdRetry.Rollback(context.Background()) }()
	var originalMessageID, pendingState string
	err = holdRetry.QueryRow(bound, `select post_id::text, state from delivery_intents
		where post_kind = 'comment' and target = $1 and dedupe_id = $2 for update`,
		"session:"+planner.Session, *key).Scan(&originalMessageID, &pendingState)
	if err != nil || pendingState != "pending" {
		t.Fatalf("pin the original approval's pending delivery intent while the listener reply is hidden: state %q, %v", pendingState, err)
	}
	close(dropListenerReply)
	receiveWorkerNews(t, "the listener proxy to discard the held successful reply", listenerAnswerLost)
	facts := report.Facts{Summary: "The plan follows the new design", Body: string(r.smallBody(issue.Key, "plan", "The plan follows the new design")), Commit: head}
	receipt, err := r.taskClient.SubmitRunReport(bound, planner.Issue, planner.Attempt, report.Submission{
		Launch: planner.Launch, BindingID: planner.BindingID, Session: planner.Session, Facts: facts,
	})
	if err != nil || !receipt.ForLaunch(planner.Issue, planner.Attempt, planner.Launch, planner.Session) || !receipt.Facts.SameAs(facts) {
		t.Fatalf("planner report does not belong to its original launch: %v", err)
	}
	if err := r.taskClient.CancelReportLaunch(bound, planner.Issue, planner.Attempt, planner.Launch); err != nil {
		t.Fatalf("retire the planner's binding while holding its approval retry: %v", err)
	}
	var bindingRetired bool
	err = holdRetry.QueryRow(bound, `select retired from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = $3 and kind = 'task' and session = $4 and binding_id = $5`,
		planner.Issue, planner.Attempt, planner.Launch, planner.Session, planner.BindingID).Scan(&bindingRetired)
	if err != nil || !bindingRetired {
		t.Fatalf("the original planner binding was not retired before retry: %v", err)
	}
	close(retired)
	if err := holdRetry.Rollback(bound); err != nil {
		t.Fatalf("release the approval retry after the binding was retired: %v", err)
	}
	if !byCommand {
		testwait.WithinPolling(t, time.Minute, testwait.Poll, "Dispatch to retry the old listener's unsupported receipt lookup", func() bool {
			return oldListenerLookups.Load() >= 2
		})
		var intentState, deliveryState, envelopeID string
		err := db.QueryRow(bound, `select i.state, d.state, coalesce(d.envelope_id, '')
			from delivery_intents i join comment_deliveries d on d.comment_id = i.post_id and d.attempt = i.attempt and d.target = i.target
			where i.post_id = $1 and i.post_kind = 'comment'`, originalMessageID).Scan(&intentState, &deliveryState, &envelopeID)
		if err != nil || intentState != "pending" || deliveryState != report.TaskNoticePending || envelopeID != "" || plannerPosts.Load() != 1 {
			t.Fatalf("old listener: intent %q, delivery %q, envelope %q, approval POSTs %d, read error %v; want the retired planner's original receipt unresolved after HTTP 405 and exactly one POST",
				intentState, deliveryState, envelopeID, plannerPosts.Load(), err)
		}
		t.Log("old listener: HTTP 405 left the retired planner's original approval unresolved with no second POST")
		oldListener.Store(false)
	}
	plannerNotice := check(noPlannerPrompt, planner, 2, 1, plannerReady, "")
	replay := recoveredListener.Load()
	if plannerNotice.MessageID != originalMessageID || plannerNotice.NoticeKey != *key {
		t.Fatalf("the recovered receipt names another original message or notice: %+v", plannerNotice)
	}
	if replay == nil || !replay.Duplicate || replay.Recipient != first.Recipient ||
		replay.EventID != first.EventID || replay.DedupeKey != first.DedupeKey ||
		plannerNotice.EnvelopeID != first.EventID || earlyListenerLookup.Load() {
		t.Fatalf("lookup after retirement = %+v, durable receipt = %+v, early lookup = %t; want the original planner POST's same-key receipt %s",
			replay, plannerNotice, earlyListenerLookup.Load(), first.EventID)
	}
	if endPlannerTurn != nil {
		endPlannerTurn()
	}
	implementer, noImplementerPrompt, _ := worker(claim.RoleImplementer, &implementerSession)
	if implementer.Session == planner.Session || implementer.Task == planner.Task || implementer.Attempt == planner.Attempt {
		t.Fatal("the implementer did not take a different task with a different session and attempt")
	}
	implementerReady := len(readMessages(implementer, "legion-task-waiting/"))
	if byCommand && implementerReady != 1 {
		t.Fatalf("implementer received %d ready-task notices before approval, want one", implementerReady)
	}
	approve(3)
	implementerNotice := check(noImplementerPrompt, implementer, 3, 1, implementerReady, "")
	lost := lostDispatch.Load()
	if lost == nil || lost.MessageID != implementerNotice.MessageID || lost.NoticeKey != implementerNotice.NoticeKey ||
		lost.DeliveryState != report.TaskNoticePending || lost.EnvelopeID != "" {
		t.Fatalf("lost Dispatch POST = %+v, recovered PUT = %+v; want the implementer's original admission followed by its sent receipt", lost, implementerNotice)
	}
	r.d.stop()
	approve(4)
	restart := func() {
		rebindHeldPorts(t, &r.cfg)
		boot()
		if byCommand {
			testwait.Eventually(t, "the same live implementer to reconnect after daemon restart", func() bool {
				state, connected := commands.launchers.State(implementer.Claim, implementer.ProcessLocator.LauncherID())
				return connected && state.Child != nil && state.Child.Generation == implementer.ProcessGeneration &&
					state.Child.Agent != nil && state.Child.Agent.Session == implementer.Session && alive(state.Child.PID)
			})
		}
	}
	restart()
	afterRestart := check(noImplementerPrompt, implementer, 4, 2, implementerReady, implementerNotice.EnvelopeID)
	plannerNotices := readMessages(planner, "design-news:")
	if len(plannerNotices) != 1 || plannerNotices[0].EventID != first.EventID || plannerPosts.Load() != 1 {
		t.Fatalf("retired planner had %d approval POSTs and %d envelopes, want one POST and only the original envelope %s",
			plannerPosts.Load(), len(plannerNotices), first.EventID)
	}
	if ready := readMessages(planner, "legion-task-waiting/"); len(ready) != plannerReady {
		t.Fatalf("retired planner received %d ready-task notices, had %d before retirement", len(ready), plannerReady)
	}
	if byCommand {
		noPlannerPrompt()
	}
	var plannerIntents int
	if err := db.QueryRow(t.Context(), `select count(*) from delivery_intents i join comments c on c.id = i.post_id
		where c.issue_key = $1 and i.post_kind = 'comment' and i.target = $2 and i.dedupe_id like 'design-news:%'`, planner.Issue, "session:"+planner.Session).Scan(&plannerIntents); err != nil || plannerIntents != 1 {
		t.Fatalf("retired planner has %d recorded approval intents, want only the first one: %v", plannerIntents, err)
	}
	if fault == workerNewsNoFault {
		return
	}

	ctx := t.Context()
	credit := func() int {
		t.Helper()
		var version int
		err := r.st.Pool().QueryRow(ctx, `select (design_versions->>$1)::int from task_agent_launches
			where issue = $2 and task_key = $3 and attempt = $4 and launch = $5 and team_run = $6 and binding_id = $7
			  and session = $8 and ended_at is null and execution_ended_at is null and scope_end is null`,
			"spec:"+issue.Primary, implementer.Issue, implementer.Task, implementer.Attempt, implementer.Launch,
			implementer.TeamRun, implementer.BindingID, implementer.Session).Scan(&version)
		if err != nil {
			t.Fatalf("read design credit on the same active implementer launch: %v", err)
		}
		return version
	}
	awaitCredit := func(version int) {
		t.Helper()
		testwait.WithinPolling(t, time.Minute, testwait.Poll, fmt.Sprintf("the same active binding to record design version %d", version),
			func() bool { return credit() == version })
	}
	type noticeAttempt struct {
		id, intent, state, envelope string
		attempt                     int
		tried, failedTry            bool
	}
	original := func(key string) noticeAttempt {
		t.Helper()
		var attempt noticeAttempt
		err := db.QueryRow(ctx, `select i.post_id::text, i.attempt, i.state, d.state, coalesce(d.envelope_id, ''),
				i.first_tried_at is not null, coalesce(i.last_error, '') <> ''
			from delivery_intents i join comment_deliveries d on d.comment_id = i.post_id and d.attempt = i.attempt and d.target = i.target
			where i.post_kind = 'comment' and i.target = $1 and i.dedupe_id = $2
			order by i.attempt desc limit 1`, "session:"+implementer.Session, key).Scan(&attempt.id, &attempt.attempt,
			&attempt.intent, &attempt.state, &attempt.envelope, &attempt.tried, &attempt.failedTry)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the original approval intent and delivery: %v", err)
		}
		return attempt
	}
	awaitCredit(4)
	prefix := "design-news:" + implementer.BindingID + ":"
	missed := fault == workerNewsMissedNotice
	if missed {
		if _, err := db.Exec(ctx, `create function hold_original_worker_notice() returns trigger language plpgsql as $hold$
			begin
				new.next_attempt_at := now() + interval '1 day';
				return new;
			end; $hold$`); err != nil {
			t.Fatalf("define the fixture's hold before the first listener send: %v", err)
		}
		var hold string
		if err := db.QueryRow(ctx, `select format($trigger$
			create trigger hold_original_worker_notice before insert on delivery_intents for each row
			when (new.post_kind = 'comment' and new.target = %L and new.dedupe_id like %L and new.dedupe_id not like %L)
			execute function hold_original_worker_notice()$trigger$, $1::text, $2::text, $3::text)`,
			"session:"+implementer.Session, prefix+"%", prefix+"after:%").Scan(&hold); err != nil {
			t.Fatalf("scope the first listener send hold to the exact worker: %v", err)
		}
		if _, err := db.Exec(ctx, hold); err != nil {
			t.Fatalf("hold the exact worker's original notice before the first listener send: %v", err)
		}
	}
	recoveryArmed.Store(true)
	approve(5)
	testwait.WithinPolling(t, time.Minute, testwait.Poll, "Dispatch to record the original approval intent", func() bool {
		key := recoveryKey.Load()
		if key == nil {
			return false
		}
		attempt := original(*key)
		return attempt.id != "" && (missed || attempt.failedTry)
	})
	r.d.stop()
	noticeKey := *recoveryKey.Load()
	a := original(noticeKey)
	if !strings.HasPrefix(noticeKey, prefix) || a.attempt != 1 || a.intent != "pending" || a.state != report.TaskNoticePending ||
		a.envelope != "" || a.tried == missed || credit() != 4 || recoveredPublication.Load() != nil {
		t.Fatalf("the original notice %s must keep one pending attempt and version 4 credit on %s, with first send made = %t: %+v",
			noticeKey, implementer.BindingID, !missed, a)
	}
	noImplementerPrompt()
	before := readMessages(implementer, "design-news:")
	baseline := afterRestart.EnvelopeID
	const ageHours = 73
	tag, err := db.Exec(ctx, `update delivery_intents
		set created_at = now() - make_interval(hours => $4),
		    first_tried_at = case when first_tried_at is not null then now() - make_interval(hours => $4) end,
		    next_attempt_at = now()
		where post_kind = 'comment' and post_id = $1 and target = $2 and dedupe_id = $3 and attempt = 1 and state = 'pending'
		  and (first_tried_at is null) = $5`,
		a.id, "session:"+implementer.Session, noticeKey, ageHours, missed)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the original approval delivery intent by %d hours: %v, %v", ageHours, tag, err)
	}
	pastRetryWindow.Store(true)
	if missed {
		if len(before) != 2 || before[1].EventID != baseline {
			t.Fatalf("the untried notice must leave only the worker's two prior approvals: %+v", before)
		}
		testwait.WithinPolling(t, time.Minute, testwait.Poll, "Dispatch relay to settle the expired approval as failed", func() bool {
			old := original(noticeKey)
			return old.attempt == 1 && old.intent == "failed" && old.state == report.TaskNoticeFailed && !old.tried
		})
		if version := credit(); version != 4 {
			t.Fatalf("the expired attempt credited the original worker with version %d, want 4", version)
		}
		restart()
		catchUp := check(noImplementerPrompt, implementer, 5, 3, implementerReady, baseline)
		failed := failedReceipt.Load()
		admitted, observed := admissions.Load(a.id)
		if failed == nil || !observed {
			t.Fatalf("Dispatch did not return the original expired notice %s in a receipt read", a.id)
		}
		want := admitted.(report.TaskLaunchNoticeReceipt)
		want.DeliveryState, want.RetryWindowEnded, want.DeliveryError = report.TaskNoticeFailed, true, failed.DeliveryError
		if *failed != want || failed.DeliveryError == "" || failed.NoticeKey != noticeKey {
			t.Fatalf("original expired receipt = %+v, want %+v with a delivery error", failed, want)
		}
		old := original(noticeKey)
		if catchUp.MessageID == a.id || !strings.HasPrefix(catchUp.NoticeKey, prefix+"after:"+a.id+":") ||
			old.attempt != 1 || old.intent != "failed" || old.state != report.TaskNoticeFailed || old.tried || old.envelope != "" ||
			recoveryPosts.Load() != 2 {
			t.Fatalf("catch-up = %+v, original delivery = %+v, approval POSTs = %d, want the original and catch-up only", catchUp, old, recoveryPosts.Load())
		}
		body, err := os.ReadFile(newsChannelReceipt(channelDirs[implementer.Session], catchUp.EnvelopeID))
		if err != nil || !strings.Contains(string(body), "version 5, since version 4,") {
			t.Fatalf("the catch-up inbox must explain the change since the worker's credited version 4: %s (%v)", body, err)
		}
		awaitCredit(5)
		t.Logf("expired notice %s kept its sole failed attempt, and catch-up %s credited version 5 on the same binding", a.id, catchUp.EnvelopeID)
		return
	}

	firstPublication := lostPublication.Load()
	if firstPublication == nil || firstPublication.EventID == "" || firstPublication.Duplicate ||
		firstPublication.State != listenerwire.SendConnected || len(before) != 3 || before[2].EventID != firstPublication.EventID {
		t.Fatalf("lost listener reply = %+v, stored approvals = %+v, want one newly stored approval for the live implementer", firstPublication, before)
	}
	testwait.WithinPolling(t, time.Minute, testwait.Poll, "Dispatch to settle the expired attempt using the stored listener receipt", func() bool {
		old := original(noticeKey)
		if old.state == report.TaskNoticeFailed {
			t.Fatalf("Dispatch failed the original attempt with listener envelope %s still stored: %+v", firstPublication.EventID, old)
		}
		return old.attempt == 1 && old.intent == "sent" && old.state == report.TaskNoticeSent && old.envelope == firstPublication.EventID
	})
	if version := credit(); version != 4 {
		t.Fatalf("the stopped daemon credited the original worker with version %d, want 4 before restart", version)
	}
	restart()
	recovered := check(noImplementerPrompt, implementer, 5, 3, implementerReady, baseline)
	lookup := recoveredPublication.Load()
	old := original(noticeKey)
	if lookup == nil || !lookup.Duplicate || lookup.EventID != firstPublication.EventID || lookup.Recipient != implementer.Session ||
		lookup.DedupeKey != firstPublication.DedupeKey || recovered.MessageID != a.id || recovered.NoticeKey != noticeKey ||
		recovered.EnvelopeID != firstPublication.EventID || old.attempt != 1 || old.envelope != firstPublication.EventID ||
		failedReceipt.Load() != nil || recoveryPosts.Load() != 1 || listenerRepostsAfterExpiry.Load() != 0 {
		t.Fatalf("original listener reply = %+v, lookup after expiry = %+v, Dispatch receipt = %+v, original delivery = %+v, failed receipt = %+v, approval POSTs = %d, listener POST retries after expiry = %d",
			firstPublication, lookup, recovered, old, failedReceipt.Load(), recoveryPosts.Load(), listenerRepostsAfterExpiry.Load())
	}
	awaitCredit(5)
	approve(6)
	later := check(noImplementerPrompt, implementer, 6, 4, implementerReady, recovered.EnvelopeID)
	awaitCredit(6)
	if posts, resends := recoveryPosts.Load(), listenerRepostsAfterExpiry.Load(); posts != 2 || resends != 0 {
		t.Fatalf("approval POSTs = %d, original listener POST retries after expiry = %d, want only the original version 5 and the later version 6", posts, resends)
	}
	t.Logf("Dispatch read the real listener receipt %s after the retry window for notice %s. The daemon restarted and credited version 5, then version 6 through %s on the same binding.",
		lookup.EventID, recovered.MessageID, later.EnvelopeID)
}

func receiveWorkerNews[T any](t *testing.T, what string, values <-chan T) T {
	t.Helper()
	wait, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	select {
	case value := <-values:
		return value
	case <-wait.Done():
		t.Fatalf("timed out waiting for %s: %v", what, wait.Err())
		var zero T
		return zero
	}
}

const newsACPChild = "--legion-task-news-acp-child"
const newsPromptMarker = "fixture-received-a-prompt"

func init() {
	if len(os.Args) < 2 || os.Args[1] != newsACPChild {
		return
	}
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	agent := &agentruntest.Agent{
		ConfigDir: configDir,
		StartMCP: func(ctx context.Context, cwd, session, name, command string, args, env []string) error {
			if name != claudelaunch.MCPServer {
				return nil
			}
			base := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"),
				"TMPDIR=" + os.Getenv("TMPDIR"), "CLAUDE_CONFIG_DIR=" + configDir, "XDG_RUNTIME_DIR=" + configDir,
				"ENVOY_URL=" + os.Getenv("ENVOY_URL"), "ENVOY_NATS_URL=" + os.Getenv("ENVOY_NATS_URL"),
				"ENVOY_TOKEN_FILE=" + os.Getenv("ENVOY_TOKEN_FILE")}
			return startNewsChannel(ctx, cwd, configDir, session, command, args, append(base, env...))
		},
		Play: func(turn *agentruntest.Turn) agentruntest.Outcome {
			if err := os.WriteFile(filepath.Join(configDir, newsPromptMarker), nil, 0o600); err != nil {
				os.Exit(2)
			}
			return turn.Reply("OK")
		},
	}
	if err := agent.Serve(struct {
		io.Reader
		io.Writer
	}{os.Stdin, os.Stdout}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func newsACPAdapter(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	adapter := filepath.Join(dir, "adapter")
	if err := execfile.Write(adapter, []byte("#!/bin/sh\nexec "+shellQuote(self)+" "+newsACPChild+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return adapter
}

func startNewsChannel(ctx context.Context, cwd, configDir, session, command string, args, env []string) error {
	inboxSocket, err := startNewsInbox(ctx, configDir)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Dir, cmd.Env = cwd, append(env, "CLAUDE_CODE_SESSION_ID="+session, claudebridge.InboxVariable+"="+inboxSocket)
	input, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open Claude Envoy input: %w", err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		_ = input.Close()
		return fmt.Errorf("open Claude Envoy output: %w", err)
	}
	cmd.Cancel = input.Close
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		_ = input.Close()
		return fmt.Errorf("start the configured Claude Envoy channel: %w", err)
	}
	go func() {
		defer func() { _ = cmd.Wait() }()
		const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"task-news-fixture","version":"1"}}}`
		const initialized = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
		if _, err := io.WriteString(input, initialize+"\n"); err == nil {
			var reply struct {
				ID     int             `json:"id"`
				Result json.RawMessage `json:"result"`
			}
			if err := json.NewDecoder(output).Decode(&reply); err == nil && reply.ID == 1 && len(reply.Result) != 0 {
				_, _ = io.WriteString(input, initialized+"\n")
				_, _ = io.Copy(io.Discard, output)
			}
		}
		_ = input.Close()
	}()
	return nil
}

func newsChannelReceipt(dir, event string) string {
	return filepath.Join(dir, "envoy-notice-"+filepath.Base(event))
}

func startNewsInbox(ctx context.Context, configDir string) (string, error) {
	dir, err := os.MkdirTemp("/tmp", "legion-news-inbox-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "inbox.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		_ = os.Remove(dir)
		return "", err
	}
	context.AfterFunc(ctx, func() { _ = listener.Close() })
	go func() {
		defer func() { _ = os.Remove(dir) }()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				closeOnEnd := context.AfterFunc(ctx, func() { _ = conn.Close() })
				defer closeOnEnd()
				in, out := json.NewDecoder(conn), json.NewEncoder(conn)
				for {
					var request struct {
						claudebridge.InboxDelivery
						Kind string `json:"kind"`
					}
					if err := in.Decode(&request); err != nil {
						return
					}
					answer := claudebridge.InboxAnswer{ID: request.ID, OK: true}
					if request.Kind == "capabilities" {
						answer.Capabilities = &claudebridge.InboxCapabilities{InputUUID: true, CorrelatedAnswers: true}
					} else if err := os.WriteFile(newsChannelReceipt(configDir, request.ID), []byte(request.Content), 0o600); err != nil {
						answer.OK, answer.Error = false, err.Error()
					}
					if err := out.Encode(answer); err != nil {
						return
					}
				}
			}()
		}
	}()
	return path, nil
}

func startNewsTaskByCommand(t *testing.T, r *handoffRecordsLive, db *pgx.Conn, pane *localPane, launch store.SavedTaskLaunch) {
	t.Helper()
	read := func() (string, *time.Time) {
		var text string
		var readAt *time.Time
		err := db.QueryRow(t.Context(), `select text, read_at from workflow_launch_task_texts
			where issue_key = $1 and run_id = $2 and launch = $3`, launch.Issue, launch.Attempt, launch.Launch).Scan(&text, &readAt)
		if err != nil {
			t.Fatalf("read Dispatch's task text record: %v", err)
		}
		return text, readAt
	}
	socket := filepath.Join(pane.launcherDir, shimwire.GenerationDir(launch.ProcessGeneration), "agent.sock")
	env := []string{launcherwire.SocketVariable + "=" + socket}
	program := dispatchCLI(r.root)
	wrong := r.handoffReader(launch.Session, "ses_news_wrong_worker")
	if out, code := wrong.bun(env, program, "task", "start"); code == 0 || !strings.Contains(string(out.stderr), "task start: login refused") {
		t.Fatal("dispatch task start did not refuse a different worker's credential on the live launcher socket")
	}
	text, before := read()
	if strings.TrimSpace(text) == "" || before != nil {
		t.Fatal("Dispatch did not hold unread task text before the worker called task start")
	}
	worker := r.handoffReader(launch.Session, launch.Session)
	out, code := worker.bun(env, program, "task", "start")
	if code != 0 || string(out.stdout) != text {
		t.Fatalf("dispatch task start exited %d; did not return this launch's stored task text", code)
	}
	file := filepath.Join(pane.launcherDir, "state", "agent", "saved", launcherwire.TaskFile)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read the CLI's saved task identity: %v", err)
	}
	state, err := launcherwire.DecodeTaskState(raw)
	started, ok := state.(launcherwire.TaskStarted)
	if err != nil || !ok || started.Issue != launch.Issue || started.TaskKey != launch.Task ||
		started.Attempt != launch.Attempt || started.Launch != launch.Launch ||
		started.BindingID != launch.BindingID || started.TeamRun != launch.TeamRun || started.Session != launch.Session {
		t.Fatal("the CLI's saved task does not identify the launcher session and its exact binding")
	}
	if _, got := read(); got == nil || !got.Equal(started.At) {
		t.Fatal("the CLI's saved task does not carry Dispatch's first-read timestamp")
	}
}
