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

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type besideRun struct {
	t        *testing.T
	r        *tasksRig
	client   *dispatch.HTTPClient
	listener *idleRigListener
	aRun     string
}

type besideWork struct {
	id, branch, head string
	pull             int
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
	s.r.worker(claim.RoleArchitect)
	return s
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
