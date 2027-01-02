//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type updateKindRequest struct {
	Operation string `json:"operation"`
	DryRun    bool   `json:"dryRun"`
	Status    int    `json:"status"`
}

type updateKindFaults struct {
	startSandbox, updateSandbox string
	keepOldPod                  atomic.Bool
	mu                          sync.Mutex
	requests                    []updateKindRequest
}

func (f *updateKindFaults) snapshot() []updateKindRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]updateKindRequest(nil), f.requests...)
}

type updateKindRoundTripper func(*http.Request) (*http.Response, error)

func (roundTrip updateKindRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return roundTrip(req)
}

func (f *updateKindFaults) wrap(next http.RoundTripper) http.RoundTripper {
	return updateKindRoundTripper(func(req *http.Request) (*http.Response, error) {
		var operation string
		var dryRun bool
		out := req.Clone(req.Context())
		switch {
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/pods/"+f.updateSandbox+"/eviction"):
			operation, dryRun = "eviction", f.keepOldPod.Load()
			if dryRun {
				var eviction policyv1.Eviction
				err := json.NewDecoder(req.Body).Decode(&eviction)
				_ = req.Body.Close()
				if err != nil {
					return nil, fmt.Errorf("decode the target Pod eviction: %w", err)
				}
				if eviction.DeleteOptions == nil || eviction.DeleteOptions.Preconditions == nil || eviction.DeleteOptions.Preconditions.UID == nil {
					return nil, fmt.Errorf("the target Pod eviction has no UID precondition")
				}
				eviction.DeleteOptions.DryRun = []string{metav1.DryRunAll}
				body, err := json.Marshal(eviction)
				if err != nil {
					return nil, err
				}
				out.Body = io.NopCloser(bytes.NewReader(body))
				out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
				out.ContentLength = int64(len(body))
			}
		case req.Method == http.MethodPatch && (strings.HasSuffix(req.URL.Path, "/sandboxes/"+f.startSandbox) || strings.HasSuffix(req.URL.Path, "/sandboxes/"+f.updateSandbox)):
			body, err := io.ReadAll(req.Body)
			_ = req.Body.Close()
			if err != nil {
				return nil, err
			}
			out.Body = io.NopCloser(bytes.NewReader(body))
			out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
			mode := updateKindOperatingMode(body)
			switch {
			case mode == "Running" && strings.HasSuffix(req.URL.Path, "/sandboxes/"+f.startSandbox):
				operation, dryRun = "start", true
			case mode == "Suspended" && strings.HasSuffix(req.URL.Path, "/sandboxes/"+f.updateSandbox):
				operation, dryRun = "suspend", f.keepOldPod.Load()
			}
			if dryRun {
				query := out.URL.Query()
				query.Set("dryRun", metav1.DryRunAll)
				out.URL.RawQuery = query.Encode()
			}
		}
		response, err := next.RoundTrip(out)
		if operation != "" && response != nil {
			f.mu.Lock()
			f.requests = append(f.requests, updateKindRequest{Operation: operation, DryRun: dryRun, Status: response.StatusCode})
			f.mu.Unlock()
		}
		return response, err
	})
}

func updateKindOperatingMode(data []byte) string {
	var merge struct {
		Spec struct{ OperatingMode string }
	}
	if json.Unmarshal(data, &merge) == nil {
		return merge.Spec.OperatingMode
	}
	var operations []struct {
		Op, Path string
		Value    json.RawMessage
	}
	if json.Unmarshal(data, &operations) != nil {
		return ""
	}
	for _, op := range operations {
		if (op.Op == "add" || op.Op == "replace") && op.Path == "/spec/operatingMode" {
			var value string
			if json.Unmarshal(op.Value, &value) == nil {
				return value
			}
		}
	}
	return ""
}

type updateKindCounts struct {
	Starts  int  `json:"starts"`
	Updates int  `json:"updates"`
	Notices int  `json:"notices"`
	Held    bool `json:"held"`
}

func readUpdateKindCounts(t *testing.T, ctx context.Context, pool *store.Pool, issue string) updateKindCounts {
	t.Helper()
	result, err := store.ReadOnly(ctx, pool, "read the pod failure proof counts", func(ctx context.Context, tx pgx.Tx) (updateKindCounts, error) {
		var count updateKindCounts
		err := tx.QueryRow(ctx, `select
			count(*) filter (where source = $2),
			count(*) filter (where source = $3),
			(select count(*) from (
				select id from outbox where issue = $1 and kind = $4 and payload->>'kind' = 'worker-died'
				union
				select id from published_controller_notices where issue = $1 and payload->>'kind' = 'worker-died'
			) as notices)
			from processed_events where starts_with(event_id, $1 || '/')`, issue,
			record.PodStartFailedSource, record.PodUpdateFailedSource, string(record.OutboxKindControllerNotice)).
			Scan(&count.Starts, &count.Updates, &count.Notices)
		if err != nil {
			return count, err
		}
		count.Held, err = record.PodTriesStopped(ctx, tx, issue)
		return count, err
	})
	if err != nil {
		t.Fatalf("read pod failure counts for %s: %v", issue, err)
	}
	return result
}

//nolint:paralleltest // The isolated live daemon rig sets process environment.
func TestAgentFailurePodUpdateInKind(t *testing.T) {
	if os.Getenv("LEGION_E2E_AGENT_FAILURES_CASE") != "update-retry" {
		t.Fatal("fixture: select update-retry")
	}
	const limit = 2
	const implementer = string(claim.RoleImplementer)
	w := newAgentFailureKindRun(t, "update-retry")
	defer w.writeEvidence()
	var startIssue string
	var requests updateKindFaults
	var recorder *layoutAPIRecorder
	w.boot(func(rc *rest.Config) {
		r := w.r
		r.cfg.LaunchFailureLimit = limit
		r.cfg.ControllerLaunch = config.ControllerLaunchOperator
		startIssue = firstMessageIssue(t, r, "Sandbox held before starting its pod", false)
		requests.startSandbox = sandbox.SandboxName(r.token(startIssue, claim.RoleImplementer))
		requests.updateSandbox = w.name
		requests.keepOldPod.Store(true)
		rc.ContentType, rc.AcceptContentTypes = "application/json", "application/json"
		rc.Wrap(requests.wrap)
		backend, err := url.Parse(r.cfg.DaemonURL)
		if err != nil {
			t.Fatalf("fixture: parse daemon URL: %v", err)
		}
		backend.Host = fmt.Sprintf("127.0.0.1:%d", r.cfg.Port)
		recorder = newLayoutAPIRecorder(t, backend.String(), filepath.Join(t.TempDir(), "claim-api.jsonl"))
		server := httptest.NewServer(recorder)
		t.Cleanup(server.Close)
		r.cfg.DaemonURL = podURLForward(t, w.env["LEGION_E2E_STREAM_HOST"], server.URL)
	},
		dispatch.WorkflowTask{ID: implementer, Role: implementer, Type: "implementation", Agent: implementer, Needs: []string{}, Merges: new(false)},
		dispatch.WorkflowTask{ID: "continue-implementation", Role: implementer, Type: "implementation", Agent: implementer, Needs: []string{implementer}, Merges: new(false)},
	)
	defer func() { w.note("Kubernetes write responses", requests.snapshot()) }()
	old, _ := w.ready(w.issue)
	if old.Name != requests.updateSandbox {
		t.Fatalf("fixture: issue pod is %q, want %q", old.Name, requests.updateSandbox)
	}
	r := w.r
	token := r.token(w.issue, claim.RoleImplementer)
	first := r.claim(token)
	w.note("original issue role", updateKindIdentity(first))

	session, secret := registerUpdateKindController(w)
	podUpdate := openUpdateKindRound(w, session, secret)
	w.note("requested pod update", podUpdate)
	if !testwait.Holds(45*time.Second, 200*time.Millisecond, func() bool {
		return r.claim(token).UpdateRound == podUpdate.Round
	}) {
		t.Fatal("fixture: issue role did not enter the requested update round")
	}
	held := r.claim(token)
	status, _ := r.d.request(http.MethodPost, "/legion/v1/claims/ready-for-update", claim.ReadyForUpdateRequest{
		ClaimToken: token, SessionID: held.Session, Secret: recorder.secret(held), Generation: held.Generation, Round: podUpdate.Round,
	}, false)
	if status != http.StatusNoContent {
		t.Fatalf("fixture: the role's update answer returned HTTP %d", status)
	}
	w.note("request accepted from the current issue role", map[string]any{"round": podUpdate.Round, "claim": token, "status": status})
	receipt := firstMessageMakeChecksReady(t, r, w.tasks, w.issue, firstMessagePodRepository.head)
	if receipt.Session != held.Session || (receipt.Status != report.Accepted && receipt.Status != report.Applied) {
		t.Fatalf("fixture: the update round's worker did not finish its original task: %+v", receipt)
	}
	w.note("original task report accepted", map[string]any{"attempt": receipt.Run, "launch": receipt.Launch, "status": receipt.Status})

	counts := func(issue string) updateKindCounts { return readUpdateKindCounts(t, w.ctx, r.st.Pool(), issue) }
	for attempt := 1; attempt <= limit; attempt++ {
		w.wait(kindProbeBootTimeout+2*time.Minute, fmt.Sprintf("planned update failure %d", attempt), func() bool {
			return counts(w.issue).Updates >= attempt
		})
		got := counts(w.issue)
		active := w.sandbox(old.Name)
		mode, _, err := unstructured.NestedString(active.Object, "spec", "operatingMode")
		pod := w.pod(old.Name)
		w.note(fmt.Sprintf("planned update failure %d", attempt), got)
		w.note("old pod after planned update failure", kindProbePodFacts(pod))
		w.note("live Sandbox after planned update failure", kindProbeSandboxFacts(active))
		if err != nil || mode != "Running" || pod == nil || pod.UID != old.UID || pod.DeletionTimestamp != nil ||
			countUpdateKindRequests(requests.snapshot(), "eviction", true) < attempt ||
			countUpdateKindRequests(requests.snapshot(), "suspend", true) < attempt {
			t.Fatalf("fixture: planned update %d did not keep its original running Pod after the dry-run writes", attempt)
		}
		wantNotices := 0
		if attempt == limit {
			wantNotices = 1
		}
		if got.Updates != attempt || got.Starts != 0 || got.Notices != wantNotices {
			t.Fatalf("planned update failure %d produced %+v, want %d updates, no starts and %d notices", attempt, got, attempt, wantNotices)
		}
	}
	threshold := counts(w.issue)
	expectUpdateKindNotice(w, session, w.issue, "An update of the pod of", string(old.UID))
	requests.keepOldPod.Store(false)
	newPod := waitForUpdateKindReplacement(w, old, threshold)
	if countUpdateKindRequests(requests.snapshot(), "eviction", false) != 1 ||
		countUpdateKindRequests(requests.snapshot(), "suspend", false) != 1 {
		t.Fatal("the supervisor did not complete exactly one real eviction and suspension after the notice")
	}
	w.wait(5*time.Minute, "the replacement Pod's role to register and become ready", func() bool {
		c := r.claim(token)
		return c.Locator != nil && c.Locator.Sandbox != nil && c.Locator.Sandbox.PodUID == string(newPod.UID) &&
			c.Session != "" && c.Generation > first.Generation && c.LastReady != nil && recorder.ready(token, c.Generation)
	})
	w.note("role registered in the replacement Pod", updateKindIdentity(r.claim(token)))
	w.note("replacement Pod", kindProbePodFacts(newPod))
	w.note("planned update count after retry", counts(w.issue))
	expectUpdateKindNotice(w, session, w.issue, "An update of the pod of", string(old.UID))

	seedFirstMessageTasks(t, r, w.tasks, startIssue, firstMessagePodRepository, false)
	for attempt := 1; attempt <= limit; attempt++ {
		w.wait(kindProbeBootTimeout+2*time.Minute, fmt.Sprintf("pod start failure %d", attempt), func() bool {
			return counts(startIssue).Starts >= attempt
		})
		got := counts(startIssue)
		w.note(fmt.Sprintf("pod start failure %d", attempt), got)
		if got.Starts != attempt || got.Updates != 0 || got.Held != (attempt == limit) ||
			w.pod(requests.startSandbox) != nil || countUpdateKindRequests(requests.snapshot(), "start", true) < attempt {
			t.Fatalf("start attempt %d produced %+v and unexpected Sandbox traffic", attempt, got)
		}
	}
	expectUpdateKindNotice(w, session, startIssue, "The pod of", "starts nothing of this issue")
}

func countUpdateKindRequests(requests []updateKindRequest, operation string, dryRun bool) int {
	count := 0
	for _, req := range requests {
		if req.Operation == operation && req.DryRun == dryRun && req.Status >= 200 && req.Status < 300 {
			count++
		}
	}
	return count
}

func waitForUpdateKindReplacement(w *kindProbeRun, old *corev1.Pod, threshold updateKindCounts) *corev1.Pod {
	w.t.Helper()
	var replacement *corev1.Pod
	observed := testwait.Holds(2*time.Minute, 200*time.Millisecond, func() bool {
		replacement = w.pod(old.Name)
		return replacement != nil && replacement.UID != old.UID
	})
	if threshold.Held {
		w.t.Fatalf("agent-failure update-retry: update failures alone set a pod hold at the notice threshold (replacement observed: %t)", observed)
	}
	if !observed {
		w.t.Fatal("agent-failure update-retry: no replacement after the notice threshold")
	}
	return replacement
}

func updateKindIdentity(c api.OperatorClaim) any {
	return map[string]any{"claim": c.Token, "session": c.Session, "generation": c.Generation,
		"lastReady": c.LastReady, "locator": c.Locator}
}

func openUpdateKindRound(w *kindProbeRun, session, secret string) api.PodUpdateResponse {
	w.t.Helper()
	status, body := w.r.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{SessionID: session, Secret: secret}, false)
	var grant api.GrantResponse
	if err := json.Unmarshal(body, &grant); status != http.StatusOK || err != nil || grant.GrantID == "" {
		w.t.Fatalf("fixture: mint the controller grant: HTTP %d (%v)", status, err)
	}
	status, body = w.r.d.request(http.MethodPost, "/legion/v1/issues/pod-update", api.PodUpdateRequest{GrantID: grant.GrantID, Issue: w.issue}, false)
	var answer api.PodUpdateResponse
	if err := json.Unmarshal(body, &answer); status != http.StatusOK || err != nil || !answer.Opened || answer.Round == "" {
		w.t.Fatalf("fixture: open a planned update: HTTP %d %s (%v)", status, body, err)
	}
	return answer
}

func registerUpdateKindController(w *kindProbeRun) (session, secret string) {
	t, r := w.t, w.r
	t.Helper()
	session = "ses_kind_controller_" + strings.ToLower(randomSuffix(t))
	status, body := r.d.request(http.MethodPost, "/legion/v1/controller/secret",
		api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); status != http.StatusOK || err != nil || capability.Secret == "" {
		t.Fatalf("fixture: mint the controller capability: HTTP %d (%v)", status, err)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: "kind-controller", PluginContract: api.DaemonAPIVersion(),
	}, false)
	var registered api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registered); status != http.StatusOK || err != nil || registered.Secret == "" {
		t.Fatalf("fixture: register the current controller: HTTP %d (%v)", status, err)
	}
	role := claim.ControllerToken(r.project)
	interest := map[string]any{
		"session_id": session, "dir": "/legion/controller", "topics": []string{},
		"host": "127.0.0.1", "title": "controller", "self_subscribed": true,
		"capabilities": []string{"prompt_async"}, "plugin": "kind-fixture", "plugin_version": "0",
		"delivery": map[string]any{"consumer": true, "epoch": session},
	}
	client := &http.Client{Timeout: 10 * time.Second}
	subscribe := func(ctx context.Context) error {
		return postUpdateKindListener(ctx, client, r, "/v1/interests/subscribe", interest)
	}
	if err := subscribe(w.ctx); err != nil {
		t.Fatalf("fixture: subscribe the controller with the listener: %v", err)
	}
	if err := postUpdateKindListener(w.ctx, client, r, "/v1/roles/set", map[string]any{"role": string(role), "session_id": session}); err != nil {
		t.Fatalf("fixture: take the controller's listener role: %v", err)
	}
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := subscribe(ctx); err != nil && ctx.Err() == nil {
					t.Errorf("fixture: renew the controller's listener subscription: %v", err)
				}
			}
		}
	}()
	w.wait(15*time.Second, "the current controller as the listener's live role holder", func() bool {
		holder, state, err := r.roleHolder(role)
		return err == nil && holder == session && state == notify.StateLive
	})
	w.note("current controller delivery recipient", map[string]any{"role": role, "session": session})
	return session, registered.Secret
}

func postUpdateKindListener(ctx context.Context, client *http.Client, r *rig, path string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.listenerURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.listenerToken)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		_, err = io.Copy(io.Discard, res.Body)
		return err
	}
	return fmt.Errorf("%s: HTTP %d", path, res.StatusCode)
}

func expectUpdateKindNotice(w *kindProbeRun, session, issue, prefix, detail string) {
	w.t.Helper()
	var found []rigNotice
	w.wait(45*time.Second, "the pod failure notice delivered to the current controller", func() bool {
		found = nil
		for _, receipt := range w.r.noticesFor(session, "worker-died") {
			if strings.Contains(receipt.reason, prefix+" "+issue+" ") {
				found = append(found, receipt)
			}
		}
		return len(found) > 0
	})
	if len(found) != 1 || !strings.Contains(found[0].reason, detail) {
		w.t.Fatalf("the current controller received %d matching notices for %s, want one containing %q", len(found), issue, detail)
	}
	w.note("notice received by the current controller", map[string]any{"session": session, "issue": issue,
		"sequence": found[0].seq, "reason": found[0].reason})
}
