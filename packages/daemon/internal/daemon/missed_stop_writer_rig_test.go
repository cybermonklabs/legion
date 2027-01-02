//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type missedStopWriterRig struct {
	*tasksRig
	client   *dispatch.HTTPClient
	listener *idleRigListener
	link     *missedStopLink
	bus      *missedStopBus
	procs    *missedStopRuntime
}

func newMissedStopWriterRig(t *testing.T, role claim.Role, tunes ...func(*overrides)) *missedStopWriterRig {
	t.Helper()
	m := &missedStopWriterRig{link: newMissedStopLink(t)}
	newConfiguredAttestationRig(t, func(r *tasksRig) {
		m.tasksRig = r
		m.listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "missed-stop", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
		r.cfg.EnvoyURL = m.listener.url
		m.client = typedPlanDispatchClient(t, r.cfg)
		m.link.connect(r.cfg.DispatchURL, r.key)
		r.cfg.DispatchURL = m.link.url
		m.bus = newMissedStopBus(t, r.cfg.NatsURLs[0], r.key)
		r.cfg.NatsURLs = []string{m.bus.url}
		m.procs = newMissedStopRuntime(t, role)
		r.tune = func(o *overrides) {
			m.procs.tasksPod = r.pod
			o.runtime = fakeRuntime(m.procs, r.built).runtime
			o.readRetry = &bootprobe.Retry{Initial: 200 * time.Millisecond, Max: time.Second}
			for _, tune := range tunes {
				tune(o)
			}
		}
	}, "DISPATCH_PROOF_ORIGINS="+m.link.url)
	return m
}

func (m *missedStopWriterRig) disconnect() time.Time {
	m.t.Helper()
	m.bus.cut()
	return m.link.cut()
}

func (m *missedStopWriterRig) reconnect() time.Time {
	m.t.Helper()
	restored := m.link.restore()
	m.bus.restore()
	return restored
}

func (m *missedStopWriterRig) givePlan(markdown string) {
	m.t.Helper()
	artifact := m.document("plan.md", markdown)
	if status, body := m.registerPlan(artifact, 1); status != http.StatusOK {
		m.t.Fatalf("register_plan of %s = %d %s, want 200", m.key, status, body)
	}
	approveTypedPlan(m.tasksRig)
}

type missedStopTask struct {
	agent      *stepClaimant
	prompt     shimwire.Prompt
	identity   reportTaskIdentity
	generation uint64
}

func (m *missedStopWriterRig) takeTask(id string, role claim.Role) missedStopTask {
	m.t.Helper()
	return m.receiveTask(id, role, nil)
}

func (m *missedStopWriterRig) takeRelaunchedTask(id string, role claim.Role) (missedStopTask, []shimwire.Prompt) {
	m.t.Helper()
	var notices []shimwire.Prompt
	task := m.receiveTask(id, role, &notices)
	return task, notices
}

func (m *missedStopWriterRig) receiveTask(id string, role claim.Role, notices *[]shimwire.Prompt) missedStopTask {
	t := m.t
	t.Helper()
	var task missedStopTask
	testwait.Eventually(t, "the "+string(role)+"'s prompt of task "+id, func() bool {
		m.attach()
		for _, worker := range m.claims {
			if worker.issue != m.key || worker.role != role {
				continue
			}
			select {
			case prompt := <-worker.prompts:
				if notices != nil && prompt.TaskLaunch == nil {
					*notices = append(*notices, prompt)
					worker.endTurn()
					continue
				}
				task.agent, task.prompt = worker, prompt
				return true
			default:
			}
		}
		return false
	})
	start, body, ok := strings.Cut(task.prompt.Message, "\n\nTask report identity: ")
	if !ok || !strings.HasPrefix(start, "Work on task ") || !strings.Contains(start, " of "+m.key+" as "+string(role)+".") {
		t.Fatalf("the prompt of task %s is %q, want the work of the %s", id, task.prompt.Message, role)
	}
	if err := json.Unmarshal([]byte(body), &task.identity); err != nil || task.identity.Run == "" || task.identity.Launch == 0 ||
		task.identity.BindingID == "" {
		t.Fatalf("the prompt of task %s names the execution identity %+v: %v", id, task.identity, err)
	}
	if task.prompt.TaskLaunch == nil || task.prompt.TaskLaunch.Attempt != task.identity.Run || task.prompt.DeliveryID == "" {
		t.Fatalf("the prompt of task %s carries the launch %+v and delivery %q, want attempt %s", id, task.prompt.TaskLaunch, task.prompt.DeliveryID, task.identity.Run)
	}
	task.generation = lastLaunch(t, m.rt, task.agent.token).Generation
	return task
}

func (m *missedStopWriterRig) endedAgents() {
	for token, claimant := range m.claims {
		if claimant.issue == m.key {
			claimant.closeConn()
			m.ended[token] = true
		}
	}
}

func (m *missedStopWriterRig) explain(t *testing.T, from time.Time) {
	for _, e := range m.link.exchanges() {
		if !e.at.Before(from) {
			t.Logf("link %s %s %s?%s %d down=%t", e.at.Format("15:04:05.000000"), e.method, e.path, e.query, e.status, e.down)
		}
	}
	m.procs.mu.Lock()
	calls := slices.Clone(m.procs.calls)
	runs := slices.Clone(m.procs.runs)
	m.procs.mu.Unlock()
	for _, call := range calls {
		t.Logf("runtime %s %s %s %s %s refused=%t", call.at.Format("15:04:05.000000"), call.method, call.claim, call.incarnation, call.kind, call.refused)
	}
	for _, run := range runs {
		for _, process := range []*missedStopProcess{run.agent, run.writer} {
			if process == nil {
				continue
			}
			for _, line := range process.lines() {
				t.Logf("%s %s %s %s %d", run.loc.Claim, process.name, line.at.Format("15:04:05.000000"), line.word, line.n)
			}
		}
	}
	for line := range strings.Lines(m.logs.String()) {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if at, _ := entry["time"].(string); at >= from.UTC().Format(time.RFC3339Nano) {
			t.Logf("daemon %.600s", strings.TrimSpace(line))
		}
	}
}

func (m *missedStopWriterRig) issueStatus() string {
	m.t.Helper()
	var read struct {
		Status string `json:"status"`
	}
	m.person(http.MethodGet, "/api/v1/issues/"+m.key, nil, http.StatusOK, &read)
	return read.Status
}

func (m *missedStopWriterRig) move(status string) time.Time {
	m.t.Helper()
	m.person(http.MethodPatch, "/api/v1/issues/"+m.key, map[string]any{"status": status}, http.StatusOK, nil)
	return time.Now()
}

func (m *missedStopWriterRig) daemonLogged(message string, match func(map[string]any) bool) []map[string]any {
	var found []map[string]any
	for line := range strings.Lines(m.logs.String()) {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != message {
			continue
		}
		if match == nil || match(entry) {
			found = append(found, entry)
		}
	}
	return found
}

func (m *missedStopWriterRig) awaitDaemonLog(t *testing.T, message string) map[string]any {
	t.Helper()
	return m.awaitDaemonLogMatching(t, message, nil)
}

func (m *missedStopWriterRig) awaitDaemonLogMatching(t *testing.T, message string, match func(map[string]any) bool) map[string]any {
	t.Helper()
	var found map[string]any
	testwait.Eventually(t, "the daemon to log "+message, func() bool {
		if logged := m.daemonLogged(message, match); len(logged) > 0 {
			found = logged[0]
			return true
		}
		return false
	})
	return found
}

func (m *missedStopWriterRig) openPull(branch, head string) (*pgx.Conn, int, string) {
	m.t.Helper()
	base := m.repo.Head(m.t, "main")
	provider, number := attestationPull(m.tasksRig, branch, head, base)
	if _, err := provider.Exec(m.t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now()) on conflict do nothing`, liveRepo, base); err != nil {
		m.t.Fatal(err)
	}
	return provider, number, base
}

type missedStopMerge struct {
	number    int
	head      string
	merge     string
	event     int64
	delivered time.Time
}

func (m *missedStopWriterRig) deliverMergedPull(branch, head string, number int) missedStopMerge {
	t := m.t
	t.Helper()
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number)
	var pull map[string]any
	m.hub("merge", http.MethodGet, pullPath, nil, http.StatusOK, &pull)
	merged := mergeAttestationInput(m.tasksRig, "main", branch)
	m.hub("merge", http.MethodPatch, pullPath, map[string]string{"state": "closed"}, http.StatusOK, nil)
	m.githubMu.Lock()
	m.merged[number] = merged
	m.githubMu.Unlock()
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
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, m.listener.url+"/webhook/github", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", "missed-stop-merge-"+m.key)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	delivered := time.Now()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("the repository event of merged %s#%d was answered %d %s, want 200", liveRepo, number, response.StatusCode, body)
	}
	return missedStopMerge{number: number, head: head, merge: merged, delivered: delivered}
}

func (m *missedStopWriterRig) protectedFinalization(merge missedStopMerge) (int64, bool) {
	event, found := missedStopFinalized(scratchEventsOf(m.t, m.dispatch.base, m.key), merge)
	return event.Seq, found
}

func missedStopFinalized(events []scratchEvent, merge missedStopMerge) (scratchEvent, bool) {
	for _, event := range events {
		if event.Type != "pull_request.finalized" {
			continue
		}
		var final struct {
			Number    int    `json:"number"`
			Head      string `json:"head"`
			Merge     string `json:"merge"`
			Protected bool   `json:"protected"`
		}
		if json.Unmarshal(event.Payload, &final) == nil && final.Number == merge.number && final.Head == merge.head &&
			final.Merge == merge.merge && final.Protected {
			return event, true
		}
	}
	return scratchEvent{}, false
}

func (m *missedStopWriterRig) architectStartedAfter(t *testing.T, after time.Time) (*stepClaimant, time.Time) {
	t.Helper()
	token := m.tokenOf(m.key, claim.RoleArchitect)
	var architect *stepClaimant
	var started time.Time
	testwait.Eventually(t, "an architect started after "+after.Format(time.RFC3339Nano)+" to hold its role in Dispatch", func() bool {
		m.procs.mu.Lock()
		i := slices.IndexFunc(m.procs.calls, func(call missedStopCall) bool {
			return (call.method == "Spawn" || call.method == "Resume") && call.claim == token && call.at.After(after)
		})
		if i >= 0 {
			started = m.procs.calls[i].at
		}
		m.procs.mu.Unlock()
		if i < 0 {
			return false
		}
		m.attach()
		c, ok := m.claims[token]
		if !ok || m.ended[token] {
			return false
		}
		architect = c
		return slices.ContainsFunc(scratchRoleHolders(t, m.dispatch.base, m.dispatch.token, m.key), func(h dispatch.RoleHolder) bool {
			return h.Role == string(claim.RoleArchitect) && h.Session == c.session
		})
	})
	return architect, started
}

func (m *missedStopWriterRig) readAs(t *testing.T, session string) func(path string) (int, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, m.cfg.Project, false, keyThumbprint(t, key))
	client := &http.Client{Timeout: 5 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return func(path string) (int, []byte) {
		t.Helper()
		return dispatchAnswerWithClient(t, client, m.dispatch.base, http.MethodGet, path, nil, func(r *http.Request) {
			r.Header.Set("Authorization", "DPoP "+token)
		})
	}
}

func (m *missedStopWriterRig) retainedMerge(snapshot dispatch.WorkflowSnapshot, merge missedStopMerge) (dispatch.WorkflowPull, bool) {
	for _, pull := range snapshot.PullRequests {
		if pull.Repository == liveRepo && pull.Number == merge.number && pull.Protected && pull.Merge == merge.merge {
			return pull, true
		}
	}
	return dispatch.WorkflowPull{}, false
}

type missedStopLink struct {
	t        *testing.T
	url      string
	issue    string
	mu       sync.Mutex
	upstream *httputil.ReverseProxy
	down     bool
	hold     func(missedStopExchange)
	traded   []missedStopExchange
}

type missedStopExchange struct {
	at     time.Time
	method string
	path   string
	query  string
	status int
	down   bool
	body   []byte
}

func newMissedStopLink(t *testing.T) *missedStopLink {
	t.Helper()
	l := &missedStopLink{t: t}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		l.mu.Lock()
		down, upstream := l.down, l.upstream
		if down || upstream == nil {
			l.traded = append(l.traded, missedStopExchange{at: time.Now(), method: request.Method, path: request.URL.Path,
				query: request.URL.RawQuery, status: http.StatusServiceUnavailable, down: true})
		}
		l.mu.Unlock()
		if down || upstream == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":"UNAVAILABLE","message":"the daemon's link to Dispatch is cut"}}`)
			return
		}
		upstream.ServeHTTP(w, request)
	}))
	t.Cleanup(server.Close)
	l.url = server.URL
	return l
}

func (l *missedStopLink) connect(target, issue string) {
	upstream, err := url.Parse(target)
	if err != nil {
		l.t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.FlushInterval = -1
	proxy.ModifyResponse = func(response *http.Response) error {
		exchange := missedStopExchange{method: response.Request.Method, path: response.Request.URL.Path,
			query: response.Request.URL.RawQuery, status: response.StatusCode}
		if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				return err
			}
			exchange.body = body
			if response.Header.Get("Content-Encoding") == "gzip" {
				if unzipped, err := gzip.NewReader(bytes.NewReader(body)); err == nil {
					if plain, err := io.ReadAll(unzipped); err == nil {
						exchange.body = plain
					}
				}
			}
			response.Body = io.NopCloser(bytes.NewReader(body))
		}
		l.mu.Lock()
		hold := l.hold
		l.mu.Unlock()
		if hold != nil {
			hold(exchange)
		}
		exchange.at = time.Now()
		l.mu.Lock()
		l.traded = append(l.traded, exchange)
		l.mu.Unlock()
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.upstream, l.issue = proxy, issue
}

func (l *missedStopLink) cut() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = true
	return time.Now()
}

func (l *missedStopLink) restore() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = false
	return time.Now()
}

func (l *missedStopLink) holdAnswers(hold func(missedStopExchange)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hold = hold
}

func (l *missedStopLink) exchanges() []missedStopExchange {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.traded)
}

func (e missedStopExchange) revealsStop(issue string) bool {
	if e.down || e.status != http.StatusOK || e.method != http.MethodGet {
		return false
	}
	var body any
	if json.Unmarshal(e.body, &body) != nil {
		return false
	}
	path := strings.TrimPrefix(strings.TrimPrefix(e.path, "/api/v1"), "/api/v2")
	if path == "/issues/"+issue+"/workflow" {
		var snapshot struct {
			Lifecycle struct {
				Last struct {
					Status string `json:"status"`
					Cause  string `json:"cause"`
				} `json:"last"`
			} `json:"lifecycle"`
		}
		if json.Unmarshal(e.body, &snapshot) == nil && snapshot.Lifecycle.Last.Status == "backlog" {
			return true
		}
	}
	var found bool
	var walk func(any)
	walk = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			if payload, ok := v["payload"].(map[string]any); ok {
				changed, _ := payload["changed"].([]any)
				if (v["issue_key"] == issue || payload["key"] == issue) && payload["status"] == "backlog" && slices.Contains(changed, any("status")) {
					found = true
				}
			}
			for _, each := range v {
				walk(each)
			}
		case []any:
			for _, each := range v {
				walk(each)
			}
		}
	}
	walk(body)
	return found
}

func (e missedStopExchange) checksLaunch(launch claim.TaskLaunch) bool {
	path := strings.TrimPrefix(strings.TrimPrefix(e.path, "/api/v1"), "/api/v2")
	return !e.down && e.method == http.MethodGet &&
		path == fmt.Sprintf("/issues/%s/runs/%s/launches/%d", launch.Issue, launch.Attempt, launch.Launch) &&
		strings.Contains(e.query, "task="+url.QueryEscape(launch.Task))
}

func (l *missedStopLink) firstRevealing(after time.Time) (missedStopExchange, bool) {
	for _, exchange := range l.exchanges() {
		if exchange.at.After(after) && exchange.revealsStop(l.issue) {
			return exchange, true
		}
	}
	return missedStopExchange{}, false
}

type missedStopBus struct {
	t      *testing.T
	url    string
	issue  string
	proxy  *testnats.CutProxy
	stream jetstream.Stream
	mu     sync.Mutex
	from   uint64
	held   []missedStopNotice
}

type missedStopNotice struct {
	seq     uint64
	subject string
	status  string
	data    []byte
}

func newMissedStopBus(t *testing.T, natsURL, issue string) *missedStopBus {
	t.Helper()
	upstream, err := url.Parse(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := workflowJetStream(t, natsURL).Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	proxy := testnats.NewCutProxy(t, upstream.Host)
	through := *upstream
	through.Host = proxy.Addr
	return &missedStopBus{t: t, url: through.String(), issue: issue, proxy: proxy, stream: stream}
}

func (b *missedStopBus) cut() {
	b.t.Helper()
	info, err := b.stream.Info(b.t.Context())
	if err != nil {
		b.t.Fatalf("read the notification stream before the cut: %v", err)
	}
	b.mu.Lock()
	b.from = info.State.LastSeq
	b.mu.Unlock()
	b.proxy.Cut()
}

func (b *missedStopBus) restore() {
	b.t.Helper()
	b.mu.Lock()
	var statuses []string
	for _, notice := range b.held {
		if !slices.Contains(statuses, notice.status) {
			statuses = append(statuses, notice.status)
		}
	}
	from := b.from
	b.mu.Unlock()
	info, err := b.stream.Info(b.t.Context())
	if err != nil {
		b.t.Fatalf("read the notification stream before the reconnect: %v", err)
	}
	for seq := from + 1; seq <= info.State.LastSeq; seq++ {
		msg, err := b.stream.GetMsg(b.t.Context(), seq)
		if err != nil || !b.ofIssue(msg.Subject) || !slices.ContainsFunc(statuses, func(status string) bool { return missedStopMoveTo(msg.Data, status) }) {
			continue
		}
		if err := b.stream.DeleteMsg(b.t.Context(), seq); err != nil {
			b.t.Fatalf("hold the notification %d of %s before the reconnect: %v", seq, b.issue, err)
		}
	}
	b.proxy.Restore()
}

func (b *missedStopBus) hold(status string) missedStopNotice {
	t := b.t
	t.Helper()
	var held []missedStopNotice
	testwait.Eventually(t, "Dispatch's notification of "+b.issue+"'s move to "+status, func() bool {
		info, err := b.stream.Info(t.Context())
		if err != nil {
			t.Fatalf("read the notification stream: %v", err)
		}
		b.mu.Lock()
		from := b.from
		b.mu.Unlock()
		for seq := from + 1; seq <= info.State.LastSeq; seq++ {
			msg, err := b.stream.GetMsg(t.Context(), seq)
			if err != nil || !b.ofIssue(msg.Subject) || !missedStopMoveTo(msg.Data, status) {
				continue
			}
			if err := b.stream.DeleteMsg(t.Context(), seq); err != nil {
				t.Fatalf("hold the notification %d of %s's move to %s: %v", seq, b.issue, status, err)
			}
			held = append(held, missedStopNotice{seq: seq, subject: msg.Subject, status: status, data: slices.Clone(msg.Data)})
		}
		return len(held) > 0
	})
	b.mu.Lock()
	b.held = append(b.held, held...)
	b.mu.Unlock()
	return held[0]
}

func (b *missedStopBus) redeliver(notices ...missedStopNotice) {
	b.t.Helper()
	js := workflowJetStream(b.t, b.url)
	for _, notice := range notices {
		if _, err := js.Publish(b.t.Context(), notice.subject, notice.data); err != nil {
			b.t.Fatalf("deliver the held notification %s of %s's move to %s: %v", notice.subject, b.issue, notice.status, err)
		}
	}
}

func (b *missedStopBus) ofIssue(subject string) bool {
	rest, ok := strings.CutPrefix(subject, "notifications.dispatch.issue.")
	if !ok {
		return false
	}
	return strings.HasPrefix(rest, b.issue+".") || strings.Contains(rest, "."+b.issue+".")
}

func missedStopMoveTo(data []byte, status string) bool {
	var envelope map[string]any
	if json.Unmarshal(data, &envelope) != nil {
		return false
	}
	var found bool
	var walk func(any)
	walk = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			changed, _ := v["changed"].([]any)
			if v["status"] == status && slices.Contains(changed, any("status")) {
				found = true
			}
			for _, each := range v {
				walk(each)
			}
		case []any:
			for _, each := range v {
				walk(each)
			}
		case string:
			var nested any
			if strings.HasPrefix(v, "{") && json.Unmarshal([]byte(v), &nested) == nil {
				walk(nested)
			}
		}
	}
	walk(envelope)
	return found
}

const (
	missedStopAgentScript = `#!/bin/bash
set -u
trace=$1 gate=$2
trap 'printf "%s term\n" "$EPOCHREALTIME" >>"$trace"; n=0; while [ -n "$gate" ] && [ ! -e "$gate" ] && [ $n -lt 2400 ]; do sleep 0.05; n=$((n+1)); done; printf "%s exit\n" "$EPOCHREALTIME" >>"$trace"; exit 0' TERM
printf "%s start\n" "$EPOCHREALTIME" >>"$trace"
n=0
while [ $n -lt 1200 ]; do sleep 0.1; n=$((n+1)); done
printf "%s expired\n" "$EPOCHREALTIME" >>"$trace"
`
	missedStopWriterScript = `#!/bin/bash
set -u
trace=$1 gate=$2
stop=
trap 'stop=1; printf "%s term\n" "$EPOCHREALTIME" >>"$trace"' TERM
n=0
while [ -z "$stop" ] && [ $n -lt 120 ]; do
	begun=${EPOCHREALTIME/./}
	printf "%s start %d\n" "$EPOCHREALTIME" "$n" >>"$trace"
	( trap '' TERM; for i in 1 2 3 4 5 6; do printf "%d.%d\n" "$n" "$i" >>"$trace.data"; sleep 0.1; done )
	printf "%s end %d\n" "$EPOCHREALTIME" "$n" >>"$trace"
	n=$((n+1))
	left=$((begun + 1000000 - ${EPOCHREALTIME/./}))
	if [ -z "$stop" ] && [ $left -gt 0 ]; then
		sleep "$((left / 1000000)).$(printf %06d $((left % 1000000)))"
	fi
done
printf "%s idle\n" "$EPOCHREALTIME" >>"$trace"
k=0
while [ ! -e "$gate" ] && [ $k -lt 2400 ]; do sleep 0.05; k=$((k+1)); done
printf "%s exit\n" "$EPOCHREALTIME" >>"$trace"
`
)

type missedStopRuntime struct {
	*tasksPod
	t             *testing.T
	dir           string
	role          claim.Role
	mu            sync.Mutex
	runs          []*missedStopRun
	calls         []missedStopCall
	agentGate     bool
	cut           bool
	dropAfterStop bool
}

type missedStopCall struct {
	at          time.Time
	method      string
	claim       claim.Token
	incarnation string
	kind        runtime.ObservationKind
	refused     bool
}

type missedStopRun struct {
	method string
	at     time.Time
	spec   runtime.SpawnSpec
	loc    runtime.Locator
	dir    string
	agent  *missedStopProcess
	writer *missedStopProcess
}

type missedStopProcess struct {
	name  string
	trace string
	gate  string
	cmd   *exec.Cmd
	done  chan struct{}
}

func newMissedStopRuntime(t *testing.T, role claim.Role) *missedStopRuntime {
	t.Helper()
	dir := t.TempDir()
	for name, script := range map[string]string{"agent.sh": missedStopAgentScript, "writer.sh": missedStopWriterScript} {
		if err := execfile.Write(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p := &missedStopRuntime{t: t, dir: dir, role: role}
	t.Cleanup(p.killAll)
	return p
}

func (p *missedStopRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := p.tasksPod.Spawn(ctx, spec)
	if err != nil {
		return loc, err
	}
	return loc, p.launched("Spawn", spec, loc)
}

func (p *missedStopRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := p.tasksPod.Resume(ctx, prev, spec)
	if err != nil {
		return loc, err
	}
	return loc, p.launched("Resume", spec, loc)
}

func (p *missedStopRuntime) launched(method string, spec runtime.SpawnSpec, loc runtime.Locator) error {
	p.record(missedStopCall{method: method, claim: spec.Claim, incarnation: loc.Incarnation})
	if spec.Role != p.role {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	run := &missedStopRun{method: method, at: time.Now(), spec: spec, loc: loc, dir: filepath.Join(p.dir, fmt.Sprintf("run-%d", len(p.runs)+1))}
	if err := os.MkdirAll(run.dir, 0o755); err != nil {
		return err
	}
	gate := ""
	if p.agentGate {
		gate = filepath.Join(run.dir, "agent.exit")
	}
	agent, err := p.start("agent", run.dir, gate, &syscall.SysProcAttr{Setpgid: true})
	if err != nil {
		return err
	}
	run.agent = agent
	p.runs = append(p.runs, run)
	return nil
}

func (p *missedStopRuntime) start(name, dir, gate string, attr *syscall.SysProcAttr) (*missedStopProcess, error) {
	process := &missedStopProcess{name: name, trace: filepath.Join(dir, name+".trace"), gate: gate, done: make(chan struct{})}
	process.cmd = exec.Command(filepath.Join(p.dir, name+".sh"), process.trace, gate)
	process.cmd.SysProcAttr = attr
	if err := process.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		_ = process.cmd.Wait()
		close(process.done)
	}()
	return process, nil
}

func (p *missedStopRuntime) startWriter(run *missedStopRun) *missedStopProcess {
	p.t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	writer, err := p.start("writer", run.dir, filepath.Join(run.dir, "writer.exit"),
		&syscall.SysProcAttr{Setpgid: true, Pgid: run.agent.cmd.Process.Pid})
	if err != nil {
		p.t.Fatalf("the agent of %s starts its writer: %v", run.spec.Claim, err)
	}
	run.writer = writer
	return writer
}

func (p *missedStopRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	if p.cutOff(loc) {
		p.record(missedStopCall{method: "Stop", claim: loc.Claim, incarnation: loc.Incarnation, refused: true})
		return fmt.Errorf("suspend %s: the launcher of its pod is not connected", loc.Claim)
	}
	p.signal("Stop", loc)
	return p.tasksPod.Stop(ctx, loc)
}

func (p *missedStopRuntime) Release(ctx context.Context, k runtime.Known) error {
	if k.Locator != nil && p.cutOff(*k.Locator) {
		p.record(missedStopCall{method: "Release", claim: k.Locator.Claim, incarnation: k.Locator.Incarnation, refused: true})
		return fmt.Errorf("release %s: the launcher of its pod is not connected", k.Locator.Claim)
	}
	if k.Locator != nil {
		p.signal("Release", *k.Locator)
	}
	return p.tasksPod.Runtime.Release(ctx, k)
}

func (p *missedStopRuntime) signal(method string, loc runtime.Locator) {
	p.record(missedStopCall{method: method, claim: loc.Claim, incarnation: loc.Incarnation})
	if run := p.runOf(loc); run != nil {
		_ = syscall.Kill(-run.agent.cmd.Process.Pid, syscall.SIGTERM)
		p.mu.Lock()
		p.cut = p.cut || p.dropAfterStop
		p.dropAfterStop = false
		p.mu.Unlock()
	}
}

func (p *missedStopRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	observed, err := p.tasksPod.Runtime.Probe(ctx, loc)
	if err != nil {
		return observed, err
	}
	if run := p.runOf(loc); run != nil {
		observed.Kind = runtime.Gone
		if run.agent.alive() || run.writer.alive() {
			observed.Kind = runtime.Alive
		}
		if p.cutOff(loc) {
			observed.Kind, observed.Detail = runtime.Uncertain, "the launcher of the pod is not connected"
		}
	}
	p.record(missedStopCall{method: "Probe", claim: loc.Claim, incarnation: loc.Incarnation, kind: observed.Kind})
	return observed, nil
}

func (p *missedStopRuntime) cutLauncher() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut = true
	return time.Now()
}

func (p *missedStopRuntime) restoreLauncher() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut = false
	return time.Now()
}

func (p *missedStopRuntime) cutAfterNextStop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropAfterStop = true
}

func (p *missedStopRuntime) cutOff(loc runtime.Locator) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cut && slices.ContainsFunc(p.runs, func(run *missedStopRun) bool { return run.loc.Claim == loc.Claim })
}

func (p *missedStopRuntime) record(call missedStopCall) {
	call.at = time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, call)
}

func (p *missedStopRuntime) runOf(loc runtime.Locator) *missedStopRun {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, run := range p.runs {
		if run.loc.Claim == loc.Claim && run.loc.Incarnation == loc.Incarnation {
			return run
		}
	}
	return nil
}

func (p *missedStopRuntime) runsOf(token claim.Token) []*missedStopRun {
	p.mu.Lock()
	defer p.mu.Unlock()
	var runs []*missedStopRun
	for _, run := range p.runs {
		if run.spec.Claim == token {
			runs = append(runs, run)
		}
	}
	return runs
}

func (p *missedStopRuntime) callsOf(method string, loc runtime.Locator) []missedStopCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	var calls []missedStopCall
	for _, call := range p.calls {
		if call.method == method && call.claim == loc.Claim && call.incarnation == loc.Incarnation {
			calls = append(calls, call)
		}
	}
	return calls
}

func (p *missedStopRuntime) launchesSince(after time.Time) []missedStopCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	var found []missedStopCall
	for _, call := range p.calls {
		if (call.method == "Spawn" || call.method == "Resume") && call.at.After(after) {
			found = append(found, call)
		}
	}
	return found
}

func (p *missedStopRuntime) killAll() {
	p.mu.Lock()
	runs := slices.Clone(p.runs)
	p.mu.Unlock()
	for _, run := range runs {
		_ = syscall.Kill(-run.agent.cmd.Process.Pid, syscall.SIGKILL)
		for _, process := range []*missedStopProcess{run.agent, run.writer} {
			if process == nil {
				continue
			}
			select {
			case <-process.done:
			case <-time.After(10 * time.Second):
				p.t.Errorf("the %s of %s (pid %d) did not end after its kill", process.name, run.spec.Claim, process.cmd.Process.Pid)
			}
		}
	}
}

func (process *missedStopProcess) alive() bool {
	if process == nil {
		return false
	}
	select {
	case <-process.done:
		return false
	default:
		return true
	}
}

func (process *missedStopProcess) release() {
	if err := os.WriteFile(process.gate, nil, 0o644); err != nil {
		panic(err)
	}
}

type missedStopTraceLine struct {
	at   time.Time
	word string
	n    int
}

func (process *missedStopProcess) lines() []missedStopTraceLine {
	data, err := os.ReadFile(process.trace)
	if err != nil {
		return nil
	}
	var lines []missedStopTraceLine
	for line := range strings.Lines(string(data)) {
		if !strings.HasSuffix(line, "\n") {
			break
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		seconds, micros, ok := strings.Cut(fields[0], ".")
		s, errS := strconv.ParseInt(seconds, 10, 64)
		u, errU := strconv.ParseInt(micros, 10, 64)
		if !ok || errS != nil || errU != nil || len(micros) != 6 {
			continue
		}
		parsed := missedStopTraceLine{at: time.UnixMicro(s*1_000_000 + u), word: fields[1], n: -1}
		if len(fields) > 2 {
			if n, err := strconv.Atoi(fields[2]); err == nil {
				parsed.n = n
			}
		}
		lines = append(lines, parsed)
	}
	return lines
}

func (process *missedStopProcess) words(word string) []missedStopTraceLine {
	var found []missedStopTraceLine
	for _, line := range process.lines() {
		if line.word == word {
			found = append(found, line)
		}
	}
	return found
}

func (process *missedStopProcess) awaitWord(t *testing.T, word string, after time.Time) missedStopTraceLine {
	t.Helper()
	var line missedStopTraceLine
	testwait.Eventually(t, "the "+process.name+"'s trace line "+word+" after "+after.Format(time.RFC3339Nano), func() bool {
		for _, each := range process.words(word) {
			if each.at.After(after) {
				line = each
				return true
			}
		}
		return false
	})
	return line
}

func (process *missedStopProcess) nextWord(word string, after time.Time, within time.Duration) (missedStopTraceLine, bool) {
	deadline := time.Now().Add(within)
	for {
		for _, each := range process.words(word) {
			if each.at.After(after) {
				return each, true
			}
		}
		if time.Now().After(deadline) {
			return missedStopTraceLine{}, false
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (process *missedStopProcess) exitedAt() (time.Time, bool) {
	exits := process.words("exit")
	if len(exits) == 0 || process.alive() {
		return time.Time{}, false
	}
	return exits[len(exits)-1].at, true
}

type missedStopReceipt struct {
	conn    net.Conn
	request *http.Request
	rest    []byte
	opened  time.Time
}

func (m *missedStopWriterRig) holdReceipt(task missedStopTask) *missedStopReceipt {
	t := m.t
	t.Helper()
	body, err := json.Marshal(claim.TaskDeliveryRequest{BootCaller: claim.BootCaller{BootToken: task.agent.bootToken},
		Generation: task.generation, DeliveryID: task.prompt.DeliveryID, TaskLaunch: *task.prompt.TaskLaunch})
	if err != nil {
		t.Fatal(err)
	}
	address := strings.TrimPrefix(m.d.base, "http://")
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("open the old connection to the daemon at %s: %v", address, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	request, err := http.NewRequest(http.MethodPost, m.d.base+"/legion/v1/claims/task", nil)
	if err != nil {
		t.Fatal(err)
	}
	head := fmt.Sprintf("POST /legion/v1/claims/task HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", address, len(body))
	cut := len(body) - 1
	if _, err := io.WriteString(conn, head+string(body[:cut])); err != nil {
		t.Fatalf("send the old connection's request up to its last byte: %v", err)
	}
	return &missedStopReceipt{conn: conn, request: request, rest: body[cut:], opened: time.Now()}
}

func (h *missedStopReceipt) finish(t *testing.T) (int, []byte, time.Time) {
	t.Helper()
	if _, err := h.conn.Write(h.rest); err != nil {
		t.Fatalf("send the last byte of the old connection's request: %v", err)
	}
	sent := time.Now()
	if err := h.conn.SetReadDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(h.conn), h.request)
	if err != nil {
		t.Fatalf("read the daemon's answer on the old connection: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("read the daemon's answer body on the old connection: %v", err)
	}
	return response.StatusCode, body, sent
}
