package main

// Scratch probe for PR #22554 (not for merge). Every outcome is logged on a line that starts with
// "PROBE" so the same file can run at the PR's head and at its base.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/lossdispatchtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	rpRepository     = exchangeRepository
	rpWorkflow       = ".github/workflows/runbook.yaml"
	rpRef            = "refs/heads/main"
	rpEvent          = "workflow_dispatch"
	rpService        = "example-runbook-reader"
	rpSession        = "example-runbook-read"
	rpResourceOrigin = "https://resource.example"
	rpReleaseSession = "example-release"
)

func rpSetting(entries ...string) string {
	return "BROKER_EXCHANGE_READ_WORKFLOWS=" + strings.Join(entries, " ")
}

func rpEntry(repository, workflow, ref string) string {
	return strings.Join([]string{repository, workflow, ref, rpEvent, rpService, rpSession}, "=")
}

type rpStand struct {
	databaseURL           string
	cluster, github       *oidctest.Issuer
	clusterKey, githubKey *oidctest.Key
	apiToken              string
	broker                *brokerProcess
	key                   *ecdsa.PrivateKey
	live                  *liveBroker
	thumbprint            string
	runs                  int
}

func newRPStand(t *testing.T, env ...string) *rpStand {
	t.Helper()
	s := &rpStand{databaseURL: storetest.URL(t), cluster: oidctest.New(t), github: oidctest.New(t)}
	s.clusterKey = s.cluster.PublishKey(t, "cluster-key")
	s.githubKey = s.github.PublishKey(t, "github-key")
	binary, giveUp := brokerGivingUp(t)
	full := append(exchangeEnv(t, s.databaseURL, s.cluster, s.github, longAccessSeconds), env...)
	s.broker = startBroker(t, brokerOptions{Binary: binary, Env: append(full, giveUp)})
	s.key = proofKey(t)
	s.live = newLiveBroker(s.broker.Addr, s.key)
	s.apiToken = accountToken(t, s.cluster, s.clusterKey, apiAccount)
	jkt, err := proof.Thumbprint(&s.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	s.thumbprint = jkt
	return s
}

type rpRun struct {
	repository, workflow, ref, event string
	// job is job_workflow_ref; "" is the run's own workflow_ref.
	job string
	sub string
}

func rpListed() rpRun {
	return rpRun{repository: rpRepository, workflow: rpWorkflow, ref: rpRef, event: rpEvent}
}

// runToken signs the claims GitHub gives the run.
func (s *rpStand) runToken(t *testing.T, r rpRun) string {
	t.Helper()
	s.runs++
	workflowRef := r.repository + "/" + r.workflow + "@" + r.ref
	job := r.job
	if job == "" {
		job = workflowRef
	}
	sub := r.sub
	if sub == "" {
		sub = "repo:" + r.repository + ":ref:" + r.ref
	}
	claims := s.github.Claims(sub, workflowAudience)
	claims["jti"] = "run-" + strconv.Itoa(s.runs) + "-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	claims["exp"] = time.Now().Add(10 * time.Minute).Unix()
	claims["repository"], claims["workflow_ref"], claims["job_workflow_ref"], claims["ref"] = r.repository, workflowRef, job, r.ref
	claims["event_name"] = r.event
	claims["repository_owner"] = strings.Split(r.repository, "/")[0]
	claims["run_id"], claims["run_attempt"] = "4242"+strconv.Itoa(s.runs), "1"
	claims["sha"] = "0123456789abcdef0123456789abcdef01234567"
	claims["runner_environment"] = "github-hosted"
	return s.github.Mint(t, s.githubKey, claims)
}

func rpForm(runToken, session string) url.Values {
	form := exchangeForm(runToken, session)
	form.Set("subject_token_type", oauthwire.SubjectTokenTypeGitHub)
	if session == "" {
		form.Del("session")
	}
	return form
}

// tokens counts every access token the broker stored.
func (s *rpStand) tokens(t *testing.T) int {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), s.databaseURL)
	if err != nil {
		t.Fatalf("connect to the broker's database: %v", err)
	}
	defer conn.Close(context.Background())
	var n int
	if err := conn.QueryRow(t.Context(), `select (select count(*) from oauth_access_tokens) + (select count(*) from oauth_narrowed_access_tokens)`).Scan(&n); err != nil {
		t.Fatalf("count the broker's access tokens: %v", err)
	}
	return n
}

func rpShown(body map[string]any) string {
	shown := map[string]any{}
	for k, v := range body {
		shown[k] = v
	}
	if token, ok := shown["access_token"].(string); ok {
		shown["access_token"] = "<" + strconv.Itoa(len(token)) + " bytes>"
	}
	encoded, _ := json.Marshal(shown)
	return string(encoded)
}

// exchanged trades the run's token with the stand's key and answers the access token, "" when refused.
func (s *rpStand) exchanged(t *testing.T, what string, r rpRun, session string) string {
	t.Helper()
	status, body := s.live.exchange(t, rpForm(s.runToken(t, r), session))
	t.Logf("PROBE exchange %s: %d %s", what, status, rpShown(body))
	token, _ := body["access_token"].(string)
	if status != http.StatusOK {
		return ""
	}
	return token
}

func (s *rpStand) verify(t *testing.T, token string, servesReadOnly bool) (ciphertoken.Caller, error) {
	t.Helper()
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: "http://" + s.broker.Addr, Account: staticAccount(s.apiToken), Origins: []string{rpResourceOrigin},
		Replay: &spentProofs{}, Address: func(*http.Request) string { return "127.0.0.1" }, ServesReadOnly: servesReadOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	request := ciphertokentest.NewCallerWith(t, s.key).Signed(t, http.MethodPost, rpResourceOrigin+"/api/v1/issues/ACME-1/comments", token)
	return verifier.Verify(t.Context(), request)
}

// Claims 1, 3 (resource server) and 4 (boot record).
func TestReadProbeBootAndMint(t *testing.T) {
	t.Parallel()
	s := newRPStand(t, rpSetting(rpEntry(rpRepository, rpWorkflow, rpRef)))
	record := s.broker.AwaitRecord(t, "token exchange", map[string]any{"state": "on"})
	encoded, _ := json.Marshal(record)
	t.Logf("PROBE boot record: %s", encoded)
	if record["read_workflows"] != float64(1) {
		t.Errorf("PROBE FAIL boot record read_workflows = %v, want 1", record["read_workflows"])
	}

	before := s.tokens(t)
	status, body := s.live.exchange(t, rpForm(s.runToken(t, rpListed()), ""))
	after := s.tokens(t)
	t.Logf("PROBE exchange the listed run: %d %s; stored tokens %d -> %d", status, rpShown(body), before, after)
	token, _ := body["access_token"].(string)
	if status != http.StatusOK || token == "" {
		t.Fatalf("PROBE FAIL the listed run minted no token")
	}
	if body["token_type"] != "DPoP" {
		t.Errorf("PROBE FAIL token_type %v, want DPoP", body["token_type"])
	}
	status, raw := s.live.introspect(t, token, s.apiToken)
	rawText, _ := json.Marshal(raw)
	t.Logf("PROBE introspection by the Dispatch API account: %d %s (the key's thumbprint is %s)", status, rawText, s.thumbprint)
	answer := s.live.introspected(t, token, s.apiToken)
	for _, c := range []struct {
		name      string
		got, want any
	}{
		{"active", answer.Active, true},
		{"scope", answer.Scope, oauthwire.ScopeRead},
		{"service", answer.Service, rpService},
		{"session", answer.Session, rpSession},
		{"person", answer.Person, ""},
		{"projects", len(answer.Projects), 0},
		{"project_scope", answer.ProjectScope, oauthwire.ProjectScopeNone},
		{"jkt", answer.Thumbprint, s.thumbprint},
		{"ci", answer.CI == nil, true},
	} {
		if c.got != c.want {
			t.Errorf("PROBE FAIL introspection %s = %v, want %v", c.name, c.got, c.want)
		}
	}
	for _, scope := range []string{oauthwire.ScopeRead, oauthwire.Scope} {
		asked := rpForm(s.runToken(t, rpListed()), "")
		asked.Set("scope", scope)
		status, body := s.live.exchange(t, asked)
		scoped, _ := body["access_token"].(string)
		t.Logf("PROBE exchange the listed run asking scope %q: %d %s", scope, status, rpShown(body))
		if scoped != "" {
			a := s.live.introspected(t, scoped, s.apiToken)
			t.Logf("PROBE  introspects as scope=%q project_scope=%q service=%q session=%q person=%q projects=%v", a.Scope, a.ProjectScope, a.Service, a.Session, a.Person, a.Projects)
			if a.Scope != oauthwire.ScopeRead || a.Person != "" || len(a.Projects) != 0 {
				t.Errorf("PROBE FAIL scope %q trade introspects as %+v", scope, a)
			}
		}
	}

	caller, err := ciphertoken.SessionCaller(answer)
	t.Logf("PROBE ciphertoken.SessionCaller(read token's introspection) = %+v, %v", caller, err)
	if !errors.Is(err, ciphertoken.ErrNotASession) {
		t.Errorf("PROBE FAIL SessionCaller admitted the read token")
	}
	caller, err = s.verify(t, token, false)
	t.Logf("PROBE write-only ciphertoken.Verifier (no Serves* option) on a DPoP POST with the read token = %+v, %v", caller, err)
	if err == nil {
		t.Errorf("PROBE FAIL a verifier that takes only writing tokens admitted the read token")
	}
	caller, err = s.verify(t, token, true)
	t.Logf("PROBE control: ServesReadOnly verifier on the same read token = %+v, %v", caller, err)

	write := s.exchanged(t, "control: the release workflow's run (BROKER_EXCHANGE_WORKFLOWS, person and project)",
		rpRun{repository: exchangeRepository, workflow: releaseWorkflow, ref: "refs/heads/main", event: "push"}, rpReleaseSession)
	if write == "" {
		t.Fatalf("PROBE FAIL control: the writing workflow minted no token")
	}
	wa := s.live.introspected(t, write, s.apiToken)
	t.Logf("PROBE control: writing token introspects as scope=%q project_scope=%q person=%q projects=%v", wa.Scope, wa.ProjectScope, wa.Person, wa.Projects)
	caller, err = ciphertoken.SessionCaller(wa)
	t.Logf("PROBE control: SessionCaller(writing token) = %+v, %v", caller, err)
	caller, err = s.verify(t, write, false)
	t.Logf("PROBE control: write-only verifier on the writing token = %+v, %v", caller, err)
	if err != nil {
		t.Errorf("PROBE FAIL control: the write-only verifier refused a writing token, so it cannot tell the two apart")
	}
}

// Claim 2: each other run is refused and stores no token; the listed run in the same broker mints.
func TestReadProbeRefusals(t *testing.T) {
	t.Parallel()
	s := newRPStand(t, rpSetting(rpEntry(rpRepository, rpWorkflow, rpRef)))
	at := func(ref string) string { return rpRepository + "/" + rpWorkflow + "@" + ref }
	listed := rpListed()
	for _, c := range []struct {
		name   string
		run    rpRun
		change func(url.Values)
		plain  bool
	}{
		{name: "another workflow of the repository", run: rpRun{repository: rpRepository, workflow: ".github/workflows/other.yaml", ref: rpRef, event: rpEvent}},
		{name: "the same workflow on another branch", run: rpRun{repository: rpRepository, workflow: rpWorkflow, ref: "refs/heads/topic", event: rpEvent}},
		{name: "a pull_request run", run: rpRun{repository: rpRepository, workflow: rpWorkflow, ref: "refs/pull/7/merge", event: "pull_request", sub: "repo:" + rpRepository + ":pull_request"}},
		{name: "a pull_request_target run on the branch", run: rpRun{repository: rpRepository, workflow: rpWorkflow, ref: rpRef, event: "pull_request_target", sub: "repo:" + rpRepository + ":pull_request"}},
		{name: "a push run on the branch", run: rpRun{repository: rpRepository, workflow: rpWorkflow, ref: rpRef, event: "push"}},
		{name: "a schedule run on the branch", run: rpRun{repository: rpRepository, workflow: rpWorkflow, ref: rpRef, event: "schedule"}},
		{name: "a job written in a reusable workflow of the repository", run: rpRun{repository: rpRepository, workflow: rpWorkflow, ref: rpRef, event: rpEvent, job: rpRepository + "/.github/workflows/reused.yaml@" + rpRef}},
		{name: "a job written in another repository's reusable workflow", run: rpRun{repository: rpRepository, workflow: rpWorkflow, ref: rpRef, event: rpEvent, job: "other-org/shared/.github/workflows/reused.yaml@refs/heads/main"}},
		{name: "a job of the listed workflow at another ref", run: rpRun{repository: rpRepository, workflow: rpWorkflow, ref: rpRef, event: rpEvent, job: at("refs/heads/topic")}},
		{name: "an unlisted repository", run: rpRun{repository: "other-org/other-repo", workflow: rpWorkflow, ref: rpRef, event: rpEvent}},
		{name: "the listed run naming a project", run: listed, change: func(f url.Values) { f.Set(oauthwire.FormProjects, project) }},
		{name: "the listed run asking for a placeholder", run: listed, change: func(f url.Values) { f.Set("requested_token_type", oauthwire.TokenTypeProxyPlaceholder) }},
		{name: "the listed run without a DPoP proof", run: listed, plain: true},
	} {
		form := rpForm(s.runToken(t, c.run), "")
		if c.change != nil {
			c.change(form)
		}
		before := s.tokens(t)
		var status int
		var body map[string]any
		if c.plain {
			status, body = s.live.post(t, s.live.plain, "/v1/oauth/token", form, "")
		} else {
			status, body = s.live.exchange(t, form)
		}
		after := s.tokens(t)
		t.Logf("PROBE refusal %q: %d %s; stored tokens %d -> %d", c.name, status, rpShown(body), before, after)
		if status == http.StatusOK || body["access_token"] != nil || after != before {
			t.Errorf("PROBE FAIL %q was not refused, or stored a token", c.name)
		}
	}
	runToken := s.runToken(t, listed)
	before := s.tokens(t)
	status, body := s.live.exchange(t, rpForm(runToken, ""))
	after := s.tokens(t)
	t.Logf("PROBE control: the listed run in the same broker: %d %s; stored tokens %d -> %d", status, rpShown(body), before, after)
	if status != http.StatusOK || after != before+1 {
		t.Errorf("PROBE FAIL control: the listed run did not mint exactly one token")
	}
	status, body = s.live.exchange(t, rpForm(runToken, ""))
	t.Logf("PROBE the same run token again: %d %s", status, rpShown(body))
	status, body = s.live.exchange(t, rpForm(s.runToken(t, listed), "another-session"))
	t.Logf("PROBE the listed run asking another session: %d %s", status, rpShown(body))
	if token, _ := body["access_token"].(string); token != "" {
		a := s.live.introspected(t, token, s.apiToken)
		t.Logf("PROBE  it introspects with session %q", a.Session)
	}
}

// Claim 4: a read entry for a workflow another workflow setting lists is refused at start.
func TestReadProbeBootRefusals(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		env  []string
	}{
		{name: "control: the read entry alone", env: []string{rpSetting(rpEntry(rpRepository, rpWorkflow, rpRef))}},
		{name: "the release workflow BROKER_EXCHANGE_WORKFLOWS lists, at its ref", env: []string{rpSetting(rpEntry(exchangeRepository, releaseWorkflow, "refs/heads/main"))}},
		{name: "the release workflow BROKER_EXCHANGE_WORKFLOWS lists, at another ref", env: []string{rpSetting(rpEntry(exchangeRepository, releaseWorkflow, "refs/heads/other"))}},
		{name: "the runbook BROKER_EXCHANGE_JOB_WORKFLOWS lists", env: []string{rpSetting(rpEntry(rpRepository, rpWorkflow, rpRef)),
			"BROKER_EXCHANGE_JOB_WORKFLOWS=" + rpRepository + "=" + rpWorkflow + "=refs/heads/other=public"}},
		{name: "the runbook listed twice", env: []string{rpSetting(rpEntry(rpRepository, rpWorkflow, rpRef), rpEntry(rpRepository, rpWorkflow, "refs/heads/other"))}},
		{name: "a read entry fixing the session a BROKER_EXCHANGE_READ_ACCOUNTS entry fixes", env: []string{
			"BROKER_EXCHANGE_READ_WORKFLOWS=" + strings.Join([]string{rpRepository, rpWorkflow, rpRef, rpEvent, rpService, readerSession}, "=")}},
		{name: "a read entry without the GitHub issuer and audience", env: []string{rpSetting(rpEntry(rpRepository, rpWorkflow, rpRef)),
			"BROKER_EXCHANGE_WORKFLOWS=", "BROKER_EXCHANGE_GITHUB_ISSUER=", "BROKER_EXCHANGE_GITHUB_AUDIENCE="}},
		{name: "a read entry whose ref is a wildcard", env: []string{rpSetting(rpEntry(rpRepository, rpWorkflow, "refs/heads/*"))}},
		{name: "a read entry with a blank event", env: []string{"BROKER_EXCHANGE_READ_WORKFLOWS=" + strings.Join([]string{rpRepository, rpWorkflow, rpRef, "", rpService, rpSession}, "=")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cluster, github := oidctest.New(t), oidctest.New(t)
			cluster.PublishKey(t, "cluster-key")
			github.PublishKey(t, "github-key")
			binary, giveUp := brokerGivingUp(t)
			env := append(append(exchangeEnv(t, storetest.URL(t), cluster, github, longAccessSeconds), c.env...), giveUp)
			broker := startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: env})
			outcome := testwait.Until(t, "the broker to exit or listen", func() (string, bool) {
				select {
				case <-broker.Exited:
					return "exited", true
				default:
				}
				if _, _, listening := listeningIn(broker.Log()); listening {
					return "listening", true
				}
				return "", false
			})
			said := ""
			lines := strings.Split(strings.TrimSpace(broker.Log()), "\n")
			for i, line := range lines {
				if strings.Contains(line, "READ_WORKFLOWS") || strings.Contains(line, "exchange:") || (outcome == "exited" && i >= len(lines)-3) {
					said += line + "\n"
				}
			}
			t.Logf("PROBE boot %q: %s; log lines naming it:\n%s", c.name, outcome, said)
			if outcome == "listening" {
				if record := recordsWith(broker.Log(), "token exchange", nil); len(record) != 0 {
					encoded, _ := json.Marshal(record[0])
					t.Logf("PROBE  token exchange record: %s", encoded)
				}
			}
			wantListening := strings.HasPrefix(c.name, "control")
			if (outcome == "listening") != wantListening {
				t.Errorf("PROBE FAIL boot %q: %s", c.name, outcome)
			}
		})
	}
}

func rpCall(t *testing.T, d *lossdispatchtest.Dispatch, answer any, name string, args ...string) {
	t.Helper()
	body, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, d.Calls+"/"+name, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	defer response.Body.Close()
	said, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("%s %v: %s %s", name, args, response.Status, said)
	}
	if err := json.Unmarshal(said, answer); err != nil {
		t.Fatalf("%s: read %q: %v", name, said, err)
	}
}

// Claim 3 at Dispatch: Dispatch's production routes, with the verifier options Dispatch deploys
// with, asking the live broker.
func TestReadProbeDispatch(t *testing.T) {
	t.Parallel()
	s := newRPStand(t, rpSetting(rpEntry(rpRepository, rpWorkflow, rpRef)))
	d := lossdispatchtest.New(t)
	d.AddPeople(t, person)
	d.AddProject(t, project, person)
	var seeded map[string]string
	rpCall(t, d, &seeded, "SeedAnsweredAsk", project, person)
	t.Logf("PROBE seeded an answered ask: %v", seeded)
	var dispatchURL string
	rpCall(t, d, &dispatchURL, "ServeTokensAsDeployedOf", "http://"+s.broker.Addr, writeTempFile(t, "dispatch-broker-token", []byte(s.apiToken+"\n")))
	dpop := &http.Client{Transport: cipherclient.NewDPoPTransport(s.key, http.DefaultTransport.(*http.Transport).Clone())}
	do := func(method, path, token string, body any) (int, string) {
		t.Helper()
		var reader io.Reader = http.NoBody
		if body != nil {
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			reader = bytes.NewReader(encoded)
		}
		request, err := http.NewRequestWithContext(testwait.Context(t), method, dispatchURL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		client := http.DefaultClient
		if token != "" {
			request.Header.Set("Authorization", "DPoP "+token)
			client = dpop
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer response.Body.Close()
		said, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(said)
	}
	short := func(text string) string {
		if len(text) > 600 {
			return text[:600] + "..."
		}
		return text
	}
	ask := "/api/v1/asks/" + seeded["ask"]
	comments := "/api/v1/issues/" + seeded["issue"] + "/comments"
	commentCount := func(token string) int {
		status, text := do(http.MethodGet, comments, token, nil)
		var listed []json.RawMessage
		if status != http.StatusOK || json.Unmarshal([]byte(text), &listed) != nil {
			t.Logf("PROBE GET %s = %d %s", comments, status, short(text))
			return -1
		}
		return len(listed)
	}

	status, text := do(http.MethodGet, ask, "", nil)
	t.Logf("PROBE control: GET %s with no token = %d %s", ask, status, short(text))
	write := s.exchanged(t, "control: the release workflow's run (person and project)",
		rpRun{repository: exchangeRepository, workflow: releaseWorkflow, ref: "refs/heads/main", event: "push"}, rpReleaseSession)
	if write != "" {
		status, text = do(http.MethodGet, ask, write, nil)
		t.Logf("PROBE control: GET %s with the writing token = %d %s", ask, status, short(text))
	}

	read := s.exchanged(t, "the listed run", rpListed(), "")
	if read == "" {
		t.Fatalf("PROBE FAIL no read token to present to Dispatch")
	}
	status, text = do(http.MethodGet, ask, read, nil)
	t.Logf("PROBE GET %s with the read token = %d %s", ask, status, short(text))
	var got struct {
		ID     string `json:"id"`
		State  string `json:"state"`
		Answer *struct {
			Selected []string `json:"selected"`
		} `json:"answer"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(text), &got) != nil || got.ID != seeded["ask"] || got.Answer == nil {
		t.Errorf("PROBE FAIL the read token did not read the answered ask")
	} else {
		t.Logf("PROBE  the ask read: id=%s state=%s selected=%v", got.ID, got.State, got.Answer.Selected)
	}
	before := commentCount(read)
	for _, w := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, comments, map[string]any{"body": "The runbook restarted the session."}},
		{http.MethodPost, ask + "/answer", map[string]any{"selected": []string{"No"}, "expected_edited_at": nil}},
		{http.MethodPut, "/api/v2/asks/" + seeded["ask"] + "/state", map[string]any{"state": "resolved", "reason": "The runbook ran."}},
	} {
		status, text := do(w.method, w.path, read, w.body)
		t.Logf("PROBE write %s %s with the read token = %d %s", w.method, w.path, status, short(text))
		if status != http.StatusForbidden || !strings.Contains(text, "READ_ONLY_TOKEN") {
			t.Errorf("PROBE FAIL Dispatch did not refuse %s %s from the read token as READ_ONLY_TOKEN", w.method, w.path)
		}
	}
	afterRead := commentCount(read)
	t.Logf("PROBE comments on %s before and after the read token's writes: %d -> %d", seeded["issue"], before, afterRead)
	if afterRead != before {
		t.Errorf("PROBE FAIL the comment count moved")
	}
	status, text = do(http.MethodGet, ask, read, nil)
	t.Logf("PROBE the ask after the read token's writes: %d %s", status, short(text))
	if write != "" {
		status, text = do(http.MethodPost, comments, write, map[string]any{"body": "A writing token's comment."})
		t.Logf("PROBE control: POST %s with the writing token = %d %s", comments, status, short(text))
		t.Logf("PROBE control: comments after the writing token's comment: %d", commentCount(read))
	}
}
