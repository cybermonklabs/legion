package daemon

import (
	"bytes"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type besideRun struct {
	t         *testing.T
	r         *tasksRig
	client    *dispatch.HTTPClient
	listener  *idleRigListener
	architect *stepClaimant
	inbox     <-chan idleRigEnvelope
	relayed   []idleRigEnvelope
	aRun      string
	receipts  []string
	fixes     []string
}

type besideWork struct {
	id, branch, head string
	pull             int
}

type besideRunning struct {
	name, id string
	task     attestationTask
	starts   int
}

type besideWait struct {
	id         string
	wakeAt     time.Time
	declaredAt time.Time
	attempt    string
	launch     uint64
	task       string
	session    string
}

func newBesideRun(t *testing.T) *besideRun {
	t.Helper()
	var envoy atomic.Pointer[url.URL]
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		target := envoy.Load()
		if target == nil {
			http.Error(w, "the Envoy listener has not started", http.StatusServiceUnavailable)
			return
		}
		httputil.NewSingleHostReverseProxy(target).ServeHTTP(w, req)
	}))
	t.Cleanup(relay.Close)
	issuer, identity := besideDispatchIdentity(t)
	s := &besideRun{t: t}
	s.r, s.client = newConfiguredAttestationRig(t, func(r *tasksRig) {
		s.listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "defect-beside-run", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1", "ENVOY_API_TOKEN="+besideListenerToken,
			"ENVOY_OIDC_ISSUER="+issuer, "ENVOY_OIDC_AUDIENCE="+besideListenerAudience,
			"ENVOY_OIDC_ACCOUNTS="+besideDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL="+besideDispatchPrincipal)
		r.cfg.EnvoyURL = s.listener.url
		r.cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "envoy-token")
		if err := os.WriteFile(r.cfg.EnvoyTokenFile, []byte(besideListenerToken+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		target, err := url.Parse(s.listener.url)
		if err != nil {
			t.Fatal(err)
		}
		envoy.Store(target)
	}, "ENVOY_URL="+relay.URL, "ENVOY_ACCOUNT_TOKEN_FILE="+identity)
	s.architect = s.r.worker(claim.RoleArchitect)
	bus, err := nats.Connect(s.r.cfg.NatsURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	s.inbox = s.architectInbox(bus)
	return s
}

func (s *besideRun) architectInbox(bus *nats.Conn) <-chan idleRigEnvelope {
	t := s.t
	t.Helper()
	session := s.architect.session
	messages := make(chan idleRigEnvelope, 128)
	sub, err := bus.Subscribe(idleRigDeliverSubjectPrefix+session, func(msg *nats.Msg) {
		if msg.Header.Get(idleRigProbeHeader) != "1" {
			var envelope idleRigEnvelope
			if err := json.Unmarshal(msg.Data, &envelope); err != nil {
				t.Errorf("decode the Envoy relay of %s: %v", session, err)
				return
			}
			messages <- envelope
		}
		_ = msg.Respond([]byte(idleRigRelayDone))
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := bus.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/interests/subscribe", map[string]any{"session_id": session, "topics": []string{}, "self_subscribed": true,
			"capabilities": []string{"aside", "steer"},
			"delivery":     map[string]any{"consumer": true, "epoch": fmt.Sprint(s.r.d.claim(s.architect.token).Generation)}}},
		{"/v1/roles/set", map[string]any{"session_id": session, "role": string(s.architect.token)}},
	} {
		encoded, err := json.Marshal(call.body)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.listener.url+call.path, bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+besideListenerToken)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("%s of %s = %d %s (%v)", call.path, session, response.StatusCode, answer, err)
		}
	}
	return messages
}

const (
	besideListenerToken     = "defect-beside-run-listener-token"
	besideListenerAudience  = "defect-beside-run-listener"
	besideDispatchPrincipal = "system:serviceaccount:dispatch:defect-beside-run"
)

func besideDispatchIdentity(t *testing.T) (string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": server.URL, "jwks_uri": server.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "use": "sig", "kid": "defect-beside-run", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
	})
	encode := func(value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(data)
	}
	now := time.Now()
	unsigned := encode(map[string]string{"alg": "RS256", "kid": "defect-beside-run", "typ": "JWT"}) + "." +
		encode(map[string]any{"iss": server.URL, "sub": besideDispatchPrincipal, "aud": besideListenerAudience, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "dispatch-identity")
	if err := os.WriteFile(path, []byte(unsigned+"."+base64.RawURLEncoding.EncodeToString(signature)), 0o600); err != nil {
		t.Fatal(err)
	}
	return server.URL, path
}

func (s *besideRun) work(id, base string) besideWork {
	s.t.Helper()
	branch := claim.IssueBranch(s.r.key) + "." + id
	head := s.r.repo.Commit(s.t, branch, map[string]string{id + ".txt": id + "\n"}, "Implement "+id)
	provider, number := attestationPull(s.r, branch, head, base)
	if _, err := provider.Exec(s.t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now()) on conflict (repo) do nothing`, liveRepo, base); err != nil {
		s.t.Fatal(err)
	}
	return besideWork{id: id, branch: branch, head: head, pull: number}
}

func (w besideWork) url() string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, w.pull)
}

func (w besideWork) published(summary string) report.Facts {
	return report.Facts{Summary: summary, Commit: w.head, Body: "{}", PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: w.pull}}
}

func (s *besideRun) mergeFacts(w besideWork, merge string) report.Facts {
	return report.Facts{Summary: "GitHub merged " + w.id + ".", Commit: w.head,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: w.pull, MergeCommit: merge}}
}

func (s *besideRun) ref(id string) string {
	return "dispatch://" + s.r.key + "/artifact/plan-md#b-" + id
}

func (s *besideRun) implementation(w besideWork, needs string) string {
	extra := ""
	if needs != "" {
		extra = fmt.Sprintf(" needs=%q", s.ref(needs))
	}
	return fmt.Sprintf(":::plan_task{#%s role=\"implementer\" merges=\"true\" workspace=\"worktree\"%s}\nImplement %s.\n:::\n\n", w.id, extra, w.id)
}

func (s *besideRun) checking(id, role string, w besideWork, text string) string {
	return fmt.Sprintf(":::plan_task{#%s role=%q needs=%q attests=%q pull_request=%q}\n%s\n:::\n\n", id, role, s.ref(w.id), s.ref(w.id), w.url(), text)
}

func (s *besideRun) afterMerge(id, role string, w besideWork, text string) string {
	return fmt.Sprintf(":::plan_task{#%s role=%q needs=%q attests=%q}\n%s\n:::\n\n", id, role, s.ref(w.id), s.ref(w.id), text)
}

func (s *besideRun) pass(w besideWork, id string) {
	s.t.Helper()
	review := takeAttestationTask(s.r, s.client, id, claim.RoleReviewer, w.head, w.pull)
	review.submit(s.t, s.client, report.Facts{Summary: "Independent review of " + w.id + ".", Verdict: "pass", Commit: w.head, Body: "{}"})
	review.worker.endTurn()
}

func (s *besideRun) generated(role string, of attestationTask, w besideWork) attestationTask {
	s.t.Helper()
	return takeAttestationTask(s.r, s.client, "generated/"+role+"/1/"+of.saved.Task, claim.Role(role), w.head, w.pull)
}

func (s *besideRun) finishRetro(of attestationTask, w besideWork) {
	s.t.Helper()
	retro := s.generated("retro", of, w)
	retro.submit(s.t, s.client, report.Facts{Summary: "Retro of " + w.id + ".", Rating: new(4), RatingReason: new("The plan gave " + w.id + " an independent review.")})
	retro.worker.endTurn()
}

func (s *besideRun) running(name, id string, task attestationTask) besideRunning {
	return besideRunning{name: name, id: id, task: task, starts: launchesOfToken(s.r.rt, task.worker.token)}
}

func (s *besideRun) kept(view dispatch.WorkflowSnapshot, when string, run besideRunning, receipt string) {
	t := s.t
	t.Helper()
	attempt := attestationAttempt(t, view, run.task.start.Run)
	slot := typedPlanSlot(t, view, run.id)
	attempts := 0
	for _, each := range view.Attempts {
		if each.Definition.ID == run.id {
			attempts++
		}
	}
	starts := launchesOfToken(s.r.rt, run.task.worker.token)
	goesOn := attempts == 1 && slot.Attempt == attempt.ID && len(attempt.Launches) == 1 &&
		attempt.Launches[0].Number == run.task.start.Launch && !attempt.Launches[0].Retired && starts == run.starts
	if receipt == "" {
		goesOn = goesOn && attempt.Current && attempt.Report == nil && attempt.Launches[0].EndedAt == nil && attempt.Launches[0].ScopeEndedAt == nil
	} else {
		goesOn = goesOn && attempt.Report != nil && attempt.Report.ID == receipt
	}
	if !goesOn {
		t.Fatalf("%s did not go on %s: attempt %+v, slot %+v, %d attempts of %s, %d process starts (want %d)",
			run.name, when, attempt, slot, attempts, run.id, starts, run.starts)
	}
}

func (s *besideRun) declareWait(task attestationTask, wakeAt time.Time) besideWait {
	t := s.t
	t.Helper()
	task.worker.mu.Lock()
	secret := task.worker.secret
	task.worker.mu.Unlock()
	status, body := s.r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: task.worker.token,
		SessionID: task.worker.session, Secret: secret, WaitingOn: "the service y needs", WakeAt: wakeAt.Format(time.RFC3339)}, false)
	var declared api.WaitResponse
	if err := json.Unmarshal(body, &declared); status != http.StatusOK || err != nil || declared.Wait == nil ||
		declared.Wait.TaskAttempt != task.start.Run || declared.Wait.TaskLaunch != task.start.Launch || !declared.Wait.WakeAt.Equal(wakeAt) {
		t.Fatalf("UNKNOWN: Y's wait of 24 hours on attempt %s = %d %s (%v)", task.start.Run, status, body, err)
	}
	wait := s.currentWait(declared.Wait.ID)
	if wait == nil || wait.Attempt != task.start.Run || wait.Launch != task.start.Launch || wait.Session != task.saved.Session ||
		wait.WakeAt.Sub(wait.DeclaredAt) < 23*time.Hour {
		t.Fatalf("UNKNOWN: Dispatch holds no current wait of 24 hours %s on Y's attempt %s: %+v", declared.Wait.ID, task.start.Run, wait)
	}
	return besideWait{id: wait.ID, wakeAt: wait.WakeAt, declaredAt: wait.DeclaredAt, attempt: wait.Attempt, launch: wait.Launch,
		task: wait.Task, session: wait.Session}
}

func (s *besideRun) currentWait(id string) *report.TaskWait {
	s.t.Helper()
	for _, wait := range readTypedPlan(s.t, s.client, s.r.key).TaskWaits() {
		if wait.ID == id && wait.Current && wait.EndedAt == nil {
			return &wait
		}
	}
	return nil
}

func (s *besideRun) stillWaits(wait besideWait, task attestationTask) {
	t := s.t
	t.Helper()
	held := s.currentWait(wait.id)
	if held == nil || held.Attempt != wait.attempt || held.Launch != wait.launch || held.Task != wait.task ||
		held.Session != wait.session || !held.DeclaredAt.Equal(wait.declaredAt) || !held.WakeAt.Equal(wait.wakeAt) {
		t.Fatalf("after B merged, Y is no longer in its declared wait %s: %+v", wait.id, held)
	}
	view := readTypedPlan(t, s.client, s.r.key)
	if attempt := attestationAttempt(t, view, task.start.Run); !attempt.Current || attempt.Report != nil || typedPlanSlot(t, view, "y").Attempt != attempt.ID {
		t.Fatalf("after B merged, Y's original attempt %s does not wait: %+v", task.start.Run, attempt)
	}
	if slot := typedPlanSlot(t, view, "w"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("after B merged, W no longer needs Y: %+v", slot)
	}
}

func (s *besideRun) noTurnBeside(waiting attestationTask) {
	t := s.t
	t.Helper()
	var open []string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "each launch but Y's waiting one to end", func() bool {
		open = open[:0]
		for _, attempt := range readTypedPlan(t, s.client, s.r.key).Attempts {
			for _, launch := range attempt.Launches {
				if attempt.ID != waiting.start.Run && launch.Session != "" && !launch.Retired && launch.EndedAt == nil && launch.ScopeEndedAt == nil {
					open = append(open, attempt.Definition.ID)
				}
			}
		}
		return len(open) == 0
	})
	for token, c := range s.r.claims {
		held, found, err := s.r.st.ReadClaim(t.Context(), token)
		if err != nil {
			t.Fatal(err)
		}
		if _, inTurn := held.OpenTurn(); found && inTurn && c.issue == s.r.key && token != s.architect.token {
			t.Fatalf("UNKNOWN: %s takes a turn while Y waits and W needs Y: %+v", token, held)
		}
	}
}

func (s *besideRun) endWait(wait besideWait, task attestationTask) {
	t := s.t
	t.Helper()
	task.worker.mu.Lock()
	secret := task.worker.secret
	task.worker.mu.Unlock()
	status, body := s.r.d.request(http.MethodPost, "/legion/v1/claims/wait-news", api.WaitNewsRequest{ClaimToken: task.worker.token,
		SessionID: task.worker.session, Secret: secret, WaitID: wait.id}, false)
	var news api.WaitNewsResponse
	if err := json.Unmarshal(body, &news); status != http.StatusOK || err != nil || !news.Ended {
		t.Fatalf("UNKNOWN: the end of Y's wait %s = %d %s (%v)", wait.id, status, body, err)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to end Y's wait", func() bool { return s.currentWait(wait.id) == nil })
}

func (s *besideRun) deployedCheck(merge string) string {
	t := s.t
	t.Helper()
	deployed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/healthz" {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("X-Build-Revision", merge)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(deployed.Close)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, deployed.URL+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	health, err := deployed.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := health.Body.Close(); err != nil {
		t.Fatal(err)
	}
	revision := health.Header.Get("X-Build-Revision")
	if health.StatusCode == http.StatusOK || revision != merge {
		t.Fatalf("UNKNOWN: the deployed build answered %s at revision %q, want a failure at A's merge %s", health.Status, revision, merge)
	}
	status, body := s.r.agent(http.MethodPost, "/api/v1/issues/"+s.r.key+"/results", map[string]any{
		"actor": map[string]string{"kind": "session", "id": s.architect.session}, "check": "deployed-health", "verdict": "fail",
		"commit": revision, "surface": "api", "run": "GET /healthz", "observed": health.Status,
		"negative_control": "Deploy a build whose health endpoint fails and require a failure.",
	})
	var recorded struct {
		Result struct {
			ID           string `json:"id"`
			Session      string `json:"session"`
			Role         string `json:"role"`
			CheckBlockID string `json:"check_block_id"`
			CommitSHA    string `json:"commit_sha"`
			Verdict      string `json:"verdict"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &recorded); status != http.StatusCreated || err != nil || recorded.Result.ID == "" ||
		recorded.Result.Session != s.architect.session || recorded.Result.Role != "architect" || recorded.Result.CheckBlockID != "deployed-health" ||
		recorded.Result.CommitSHA != merge || recorded.Result.Verdict != "fail" {
		t.Fatalf("UNKNOWN: the architect's failed check of the deployed build = %d %s (%v)", status, body, err)
	}
	return recorded.Result.ID
}

func (s *besideRun) defectCame(what, receipt string, running ...besideRunning) {
	t := s.t
	t.Helper()
	view := readTypedPlan(t, s.client, s.r.key)
	want := dispatch.WorkflowDefect{Attempt: s.aRun, Receipt: receipt}
	if !slices.Contains(view.Defects, want) {
		t.Fatalf("%s is not on the issue at the first read after it came: defects %+v, want %+v", what, view.Defects, want)
	}
	for _, run := range running {
		s.kept(view, "after "+what+" while B runs", run, "")
	}
	s.receipts = append(s.receipts, receipt)
	s.notified(receipt)
}

func (s *besideRun) notified(receipt string) {
	t := s.t
	t.Helper()
	var states []string
	var relayed []string
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		for drained := false; !drained; {
			select {
			case envelope := <-s.inbox:
				s.relayed = append(s.relayed, envelope)
			default:
				drained = true
			}
		}
		relayed = relayed[:0]
		for _, envelope := range s.relayed {
			if strings.Contains(envelope.text(), "`"+receipt+"`") {
				relayed = append(relayed, envelope.EventID)
			}
		}
		states = architectNoticeStates(s.r, s.r.key, s.architect.session, receipt)
		return slices.Contains(states, "sent "+s.architect.session) && len(relayed) != 0
	}) {
		t.Fatalf("the architect %s got no delivered message for defect %s: delivery states %q, %d relayed messages name it; messages of the issue %q",
			s.architect.session, receipt, states, len(relayed), besideIssueMessages(s.r, s.r.key, receipt))
	}
	if len(states) != 1 || len(relayed) != 1 {
		t.Fatalf("the architect %s got %d messages for defect %s with %d relays, want one: delivery states %q, relayed events %q",
			s.architect.session, len(states), receipt, len(relayed), states, relayed)
	}
}

func (s *besideRun) fixStarted() bool {
	view := readTypedPlan(s.t, s.client, s.r.key)
	for _, id := range s.fixes {
		slot := typedPlanSlot(s.t, view, id)
		launches, err := s.r.st.TaskLaunches(s.t.Context(), s.r.key, slot.Key)
		if err != nil {
			s.t.Fatal(err)
		}
		if slot.Ready || slot.LaunchReady || slot.Attempt != "" || len(launches) != 0 {
			return true
		}
	}
	return slices.ContainsFunc(view.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return slices.Contains(s.fixes, attempt.Definition.ID) })
}

func (s *besideRun) held(when string) {
	t := s.t
	t.Helper()
	view := readTypedPlan(t, s.client, s.r.key)
	for _, id := range s.fixes {
		slot := typedPlanSlot(t, view, id)
		launches, err := s.r.st.TaskLaunches(t.Context(), s.r.key, slot.Key)
		if err != nil {
			t.Fatal(err)
		}
		if slot.Ready || slot.LaunchReady || slot.Attempt != "" || len(launches) != 0 {
			t.Fatalf("the next change started %s: %s is %+v, with %d daemon launches", when, id, slot, len(launches))
		}
	}
	for _, attempt := range view.Attempts {
		if slices.Contains(s.fixes, attempt.Definition.ID) {
			t.Fatalf("the next change started %s: Dispatch holds attempt %s of %s", when, attempt.ID, attempt.Definition.ID)
		}
	}
}

func (s *besideRun) holds(when string) {
	s.t.Helper()
	s.held(when)
	if testwait.Holds(3*time.Second, testwait.Poll, s.fixStarted) {
		s.held(when)
		s.t.Fatalf("the next change started %s", when)
	}
}

func (s *besideRun) boundOnce(fix attestationTask, id, receipt string, mark int, delivered int64, waited ...attestationTask) {
	t := s.t
	t.Helper()
	view := readTypedPlan(t, s.client, s.r.key)
	for _, work := range waited {
		if !attestationAttempt(t, view, work.start.Run).Delivered {
			t.Fatalf("the next change's %s started before %s was delivered", id, work.saved.Task)
		}
	}
	attempt := attestationAttempt(t, view, fix.start.Run)
	attempts := 0
	for _, each := range view.Attempts {
		if each.Definition.ID == id {
			attempts++
		}
	}
	if attempts != 1 || attempt.Definition.FixesDefect != receipt || len(attempt.Launches) != 1 ||
		attempt.Launches[0].Number != fix.start.Launch || attempt.Launches[0].Session != fix.saved.Session {
		t.Fatalf("the next change's %s is not one start bound to defect %s: %d attempts, attempt %+v", id, receipt, attempts, attempt)
	}
	requireAttestationDispatchBinding(s.r, fix.start, fix.saved.Session)
	var starts, early int
	for i, call := range s.r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == fix.worker.token {
			starts++
			if i < mark {
				early++
			}
		}
	}
	if starts != 1 || early != 0 {
		t.Fatalf("the next change's %s has %d process starts, %d of them before W's delivery, want exactly one after it", id, starts, early)
	}
	db, err := pgx.Connect(t.Context(), s.r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	var granted int64
	if err := db.QueryRow(t.Context(), `select (task->>'team_seq')::bigint from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
		s.r.key, fix.start.Run).Scan(&granted); err != nil {
		t.Fatalf("read the grant of %s: %v", id, err)
	}
	if delivered <= 0 || granted < delivered {
		t.Fatalf("Dispatch granted the next change's %s at sequence %d, before W's protected delivery at sequence %d", id, granted, delivered)
	}
	t.Logf("the next change's %s started once: attempt %s launch %d binding %s, granted at sequence %d after W's delivery at %d",
		id, fix.start.Run, fix.start.Launch, fix.start.BindingID, granted, delivered)
	fix.worker.endTurn()
}

func landPull(r *tasksRig, listener *idleRigListener, branch, head string, number int) (string, int64) {
	t := r.t
	t.Helper()
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number)
	var pull map[string]any
	r.hub("merge", http.MethodGet, pullPath, nil, http.StatusOK, &pull)
	merged := mergeAttestationInput(r, "main", branch)
	r.hub("merge", http.MethodPatch, pullPath, map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merged
	r.githubMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pull["state"], pull["merged"], pull["merge_commit_sha"] = "closed", true, merged
	pull["merged_at"], pull["closed_at"], pull["updated_at"] = now, now, now
	pull["user"] = map[string]any{"login": "fixture-worker", "type": "User"}
	payload, err := json.Marshal(map[string]any{
		"action": "closed", "number": number, "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker", "type": "User"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(findingWebhookSecret))
	mac.Write(payload)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, listener.url+"/webhook/github", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", fmt.Sprintf("merge-%s-%d", r.key, number))
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("Envoy webhook of merged %s#%d = %d %s", liveRepo, number, response.StatusCode, body)
	}
	var finalized int64
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to record the protected merge of #%d from the webhook", number), func() bool {
		for _, event := range scratchEventsOf(t, r.dispatch.base, r.key) {
			if event.Type != "pull_request.finalized" {
				continue
			}
			var final struct {
				Number    int    `json:"number"`
				Head      string `json:"head"`
				Merge     string `json:"merge"`
				Protected bool   `json:"protected"`
			}
			if err := json.Unmarshal(event.Payload, &final); err != nil {
				t.Fatal(err)
			}
			if final.Number == number && final.Head == head && final.Merge == merged && final.Protected {
				finalized = event.Seq
				return true
			}
		}
		return false
	})
	return merged, finalized
}

func mergeByWebhook(r *tasksRig, listener *idleRigListener, branch, head string, number int) string {
	r.t.Helper()
	merged, _ := landPull(r, listener, branch, head, number)
	return merged
}

func architectNoticeStates(r *tasksRig, issue, session, receipt string) []string {
	t := r.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	rows, err := db.Query(t.Context(), `select coalesce((select d.state || ' ' || coalesce(d.session_id, '') from message_deliveries d where d.message_id = m.id
			order by d.attempt desc, d.created_at desc limit 1), 'none')
		from messages m where m.issue_key = $1 and m.target = $2 and position($3 in m.body) > 0 order by m.created_at`,
		issue, "session:"+session, "`"+receipt+"`")
	if err != nil {
		t.Fatalf("read the messages to the architect %s: %v", session, err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the messages to the architect %s: %v", session, err)
	}
	return states
}

func architectNoticesNaming(r *tasksRig, issue, session, receipt string) []string {
	t := r.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	rows, err := db.Query(t.Context(), `
		select c.body from comments c join delivery_intents i on i.post_kind = 'comment' and i.post_id = c.id
		where c.issue_key = $1 and i.target = $2 order by c.created_at, c.id`,
		issue, "session:"+session)
	if err != nil {
		t.Fatalf("read the messages to the architect %s: %v", session, err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the messages to the architect %s: %v", session, err)
	}
	return slices.DeleteFunc(bodies, func(body string) bool { return !strings.Contains(body, "`"+receipt+"`") })
}

func besideIssueMessages(r *tasksRig, issue, receipt string) []string {
	t := r.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	rows, err := db.Query(t.Context(), `select coalesce(m.target, '') || ' ' || coalesce(d.state, 'none') || ' ' || coalesce(d.error, '') || ' ' ||
			case when position($2 in m.body) > 0 then 'names the receipt' else '' end
		from messages m left join message_deliveries d on d.message_id = m.id where m.issue_key = $1 order by m.created_at`, issue, "`"+receipt+"`")
	if err != nil {
		t.Fatalf("read the messages of %s: %v", issue, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the messages of %s: %v", issue, err)
	}
	return lines
}
