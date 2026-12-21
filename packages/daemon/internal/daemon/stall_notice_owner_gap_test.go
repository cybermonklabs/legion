//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"google.golang.org/api/option"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const ownerGapHead = "1111111111111111111111111111111111111111"
const ownerGapReplacement = "2222222222222222222222222222222222222222"
const ownerGapPR = 86
const ownerGapSessionBearer = "stall-owner-gap-session-fixture"

// These tests use a receipt-capable listener. A role publishes nothing as a test shortcut:
// it takes the actual frame sent by the listener, then answers its relay reply subject.
// The daemon consumes the resulting notice report from JetStream without an injected fact.
type ownerGapRig struct {
	*pauseDaemonRig
	key, listener string
	conn          *nats.Conn
	reports       *nats.Subscription
	github        *liveGitHub
	mu            sync.Mutex
	publishes     []ownerGapPublish
	refuse        map[string][]ownerGapRefusal
	retryHeld     map[string]bool
	fact          int
	answer        string
	batches       int
	readAt        time.Time
}

type ownerGapPublish struct {
	Topic string `json:"topic"`
	Key   string `json:"dedupe_key"`
}

type ownerGapRefusal struct {
	status int
	body   string
}

func newOwnerGapRig(t *testing.T) *ownerGapRig {
	t.Helper()
	p := newPauseDaemonRig(t, nil)
	r := &ownerGapRig{pauseDaemonRig: p, key: p.issue(1), refuse: map[string][]ownerGapRefusal{},
		retryHeld: map[string]bool{}, answer: "fixture", readAt: time.Now().UTC().Truncate(time.Microsecond).Add(-10 * time.Minute)}
	r.waitFor = func(what string, holds func() bool) {
		testwait.WithinPolling(t, 15*time.Second, 20*time.Millisecond, what, holds)
	}
	r.conn = testnats.Connect(t, p.cfg.NatsURLs[0])
	var err error
	r.reports, err = r.conn.SubscribeSync("notifications.legion." + p.cfg.Project + ".reports")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	var forward http.Handler
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/publish" {
			data, err := io.ReadAll(req.Body)
			var sent ownerGapPublish
			if err != nil || json.Unmarshal(data, &sent) != nil {
				t.Error("cannot read the daemon's publish request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(data))
			r.mu.Lock()
			r.publishes = append(r.publishes, sent)
			answers := r.refuse[sent.Key]
			if len(answers) > 0 {
				r.refuse[sent.Key] = answers[1:]
				if answers[0].status == http.StatusGatewayTimeout {
					r.retryHeld[sent.Key] = true
				}
			}
			r.mu.Unlock()
			if len(answers) > 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(answers[0].status)
				_, _ = io.WriteString(w, answers[0].body)
				return
			}
		}
		forward.ServeHTTP(w, req)
	}))
	// The production daemon signs the proxy origin it calls; the listener
	// verifies it and the scratch broker's daemon identity before owing a receipt.
	origin := "http://" + proxy.Listener.Addr().String()
	broker := sharedScratchBroker()
	r.listener = startOwnerGapListener(t, p.cfg.NatsURLs[0], origin, broker)
	upstream, err := url.Parse(r.listener)
	if err != nil {
		t.Fatal(err)
	}
	forward = httputil.NewSingleHostReverseProxy(upstream)
	proxy.Start()
	t.Cleanup(proxy.Close)
	p.cfg.EnvoyURL = proxy.URL
	useScratchBrokerListener(&p.cfg)
	r.github = &liveGitHub{t: t, key: r.key, number: ownerGapPR, base: "main", sha: ownerGapHead, mergeState: "clean"}
	p.o.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: r.serveGitHub})
	p.o.entrySweep = time.Hour
	p.o.holdOutbox = func(row record.OutboxRow) bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.retryHeld[record.OutboxKey(row.ID)]
	}
	// Keep producer-created rows in the future on the outbox's wall clock. Tests release
	// a particular row only after checking the precondition that it is still the same row.
	p.clock.advance(5 * time.Minute)
	return r
}

func startOwnerGapListener(t *testing.T, natsURL, proofOrigin string, broker *scratchBroker) string {
	t.Helper()
	testbuild.ProvisionFixtureBuckets(t, natsURL)
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
	held, port := heldSocket(t)
	defer held.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	cmd := exec.Command(binary)
	cmd.Env = append(broker.listenerEnv(proofOrigin), "PATH="+os.Getenv("PATH"), "HOME="+t.TempDir(),
		"ENVOY_LISTEN_FD=3", "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=stall-owner-gap", "NATS_URLS="+natsURL,
		"ENVOY_API_TOKEN="+ownerGapSessionBearer)
	cmd.ExtraFiles = []*os.File{held}
	log := sessionsLog(t, t.TempDir(), "stall-owner-listener.log", nil)
	cmd.Stdout, cmd.Stderr = log, log
	startSessionsProcess(t, "the receipt-capable Envoy listener", cmd)
	sessionsAwait(t, "the listener's /healthz to answer healthy", 30*time.Second, func() bool {
		response, err := pollClient.Get(base + "/healthz")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		return json.NewDecoder(response.Body).Decode(&health) == nil && health.Status == "healthy"
	})
	return base
}

func (r *ownerGapRig) putPR(change func(*record.PullRequest)) {
	r.t.Helper()
	pr := &record.PullRequest{Issue: r.key, Repo: liveRepo, Number: ownerGapPR,
		Base: "main", Branch: "legion/" + r.key, HeadSHA: ownerGapHead, State: record.PullRequestOpen,
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
		Failing: []string{}, CheckRuns: []record.AttemptRun{}}
	if change != nil {
		change(pr)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, *pr)
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *ownerGapRig) pr() record.PullRequest {
	r.t.Helper()
	got, err := issueRecord(r.ctx, r.pool, r.records, r.key, "")
	if err != nil {
		r.t.Fatal(err)
	}
	pr := got.pullRequest()
	if pr == nil {
		r.t.Fatalf("%s has no pull request", r.key)
	}
	return *pr
}

func (r *ownerGapRig) apply(f intake.Fact) {
	r.t.Helper()
	r.fact++
	r.applyFact("stall-owner-gap", fmt.Sprintf("fact-%d", r.fact), f)
}

func (r *ownerGapRig) read(answer record.Mergeability, checks record.HeadChecks, required bool) intake.PullRequestMergeability {
	r.t.Helper()
	// Capture successive answers far enough apart for confirmation, but before a
	// later real startup read. The daemon's workflow clock drives row scheduling.
	r.readAt = r.readAt.Add(time.Minute)
	if recorded := r.pr().StateReadAt; !r.readAt.After(recorded) {
		r.readAt = recorded.Add(time.Minute)
	}
	state := record.MergeStateClean
	if answer == record.MergeabilityConflicting {
		state = record.MergeStateDirty
	}
	rules := &record.BaseRules{}
	if required {
		rules.Required = []string{"ci"}
	}
	return intake.PullRequestMergeability{Repo: liveRepo, Number: ownerGapPR, Base: "main", HeadSHA: ownerGapHead,
		ReadAt: r.readAt, Mergeable: answer, MergeState: state, HeadChecks: checks, Rules: rules}
}

func (r *ownerGapRig) confirm(required bool, checks record.HeadChecks) {
	r.t.Helper()
	r.apply(r.read(record.MergeabilityConflicting, checks, required))
	if pr := r.pr(); pr.ConflictRead == nil || pr.ConflictingHead != "" {
		r.t.Fatalf("first conflict read = %+v; want a first read at A but not a confirmation", pr)
	}
	r.apply(r.read(record.MergeabilityConflicting, checks, required))
	if got := r.pr().ConflictingHead; got != ownerGapHead {
		r.t.Fatalf("confirmed head = %q, want %s", got, ownerGapHead)
	}
}

func (r *ownerGapRig) claimSeed(role claim.Role) supervise.Claim {
	c := r.running(r.key, role, supervise.StateIdle)
	c.Session = "ses_stall_" + string(role)
	return c
}

func (r *ownerGapRig) bootAt(issue record.Issue, roles ...claim.Role) {
	r.t.Helper()
	var claims []supervise.Claim
	for _, role := range roles {
		claims = append(claims, r.claimSeed(role))
	}
	r.bootWithClaims(issue, claims...)
}

func (r *ownerGapRig) bootWithClaims(issue record.Issue, claims ...supervise.Claim) {
	r.t.Helper()
	r.seed(issue, claims...)
	// Boot before recording the scenario's pull request. The read under test
	// on a restart then runs against an existing pull request and its marks.
	r.boot()
	r.eventually("the initial startup read pass to finish", func() bool { return len(r.lines("boot_read_summary")) == 1 })
	r.putPR(nil)
}

func (r *ownerGapRig) subscribe(role claim.Role, session string) *nats.Subscription {
	r.t.Helper()
	sub, err := r.conn.SubscribeSync("notifications.envoy.deliver." + session)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.conn.Flush(); err != nil {
		r.t.Fatal(err)
	}
	r.announce(role, session)
	return sub
}

func (r *ownerGapRig) announce(role claim.Role, session string) {
	r.t.Helper()
	r.sessionCall("/v1/interests/subscribe", map[string]any{
		"session_id": session, "self_subscribed": true, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": session},
	})
	r.sessionCall("/v1/roles/set", map[string]any{"session_id": session, "role": string(r.token(r.key, role))})
}

func (r *ownerGapRig) sessionCall(path string, body any) {
	r.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(r.t.Context(), http.MethodPost, r.listener+path, bytes.NewReader(data))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+ownerGapSessionBearer)
	response, err := pollClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		body, _ := io.ReadAll(response.Body)
		r.t.Fatalf("session %s: %s: %s", path, response.Status, body)
	}
}

type ownerGapRow struct {
	id      int64
	kind    string
	payload []byte
}

func (r *ownerGapRig) rows() []ownerGapRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind::text, payload from outbox where issue = $1 and (
		(kind = 'role_message' and payload ? 'conflict') or kind = 'merge_forward' or
		(kind = 'notice' and payload->>'kind' in ('checks-red', 'review-stuck'))) order by id`, r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var result []ownerGapRow
	for rows.Next() {
		var row ownerGapRow
		if err := rows.Scan(&row.id, &row.kind, &row.payload); err != nil {
			r.t.Fatal(err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return result
}

func (r *ownerGapRig) row(kind string, role claim.Role, at phase.Phase, head string) ownerGapRow {
	r.t.Helper()
	var matches []ownerGapRow
	for _, row := range r.rows() {
		var payload struct {
			Kind     string                   `json:"kind"`
			Step     string                   `json:"step"`
			Role     string                   `json:"role"`
			Head     string                   `json:"head"`
			Phase    phase.Phase              `json:"phase"`
			Conflict *record.ConflictDelivery `json:"conflict"`
		}
		if err := json.Unmarshal(row.payload, &payload); err != nil {
			r.t.Fatal(err)
		}
		name, to, when, sha := row.kind, payload.Role, payload.Phase, payload.Head
		switch row.kind {
		case "role_message":
			name = "conflict"
			if payload.Conflict == nil || payload.Conflict.Repo != liveRepo || payload.Conflict.Number != ownerGapPR {
				r.t.Fatalf("row %d does not name this issue's conflict: %s", row.id, row.payload)
			}
			to, when, sha = string(role), payload.Conflict.Phase, payload.Conflict.Head
			if payload.Role != string(r.token(r.key, role)) {
				continue
			}
		case "merge_forward":
			name = payload.Step
		case "notice":
			name = payload.Kind
			// Notice.Role describes whose work the architect is told about, not the addressee.
			to = string(claim.RoleArchitect)
			if strings.Contains(string(row.payload), head) {
				sha = head
			}
		}
		if name == kind && to == string(role) && when == at && sha == head {
			matches = append(matches, row)
		}
	}
	if len(matches) != 1 {
		for _, row := range r.rows() {
			r.t.Logf("row %d %s %s", row.id, row.kind, row.payload)
		}
		r.t.Fatalf("have %d %s rows for %s in %s at %s, want one", len(matches), kind, role, at, head)
	}
	return matches[0]
}

func (r *ownerGapRig) release(row ownerGapRow) {
	r.t.Helper()
	r.eventually(fmt.Sprintf("row %d not to hold an outbox lease", row.id), func() bool {
		return r.count(`select count(*) from outbox where id = $1 and lease_token <> ''`, row.id) == 0
	})
	r.mu.Lock()
	delete(r.retryHeld, record.OutboxKey(row.id))
	r.mu.Unlock()
	result, err := r.pool.Exec(r.ctx, `update outbox set next_at = $2 where id = $1`, row.id, r.dueNow().Add(-time.Second))
	if err != nil || result.RowsAffected() != 1 {
		r.t.Fatalf("make the original row %d due: %v (%v)", row.id, result, err)
	}
}

func (r *ownerGapRig) awaitEnd(row ownerGapRow) {
	r.t.Helper()
	r.eventually(fmt.Sprintf("original outbox row %d to finish", row.id), func() bool {
		return r.count(`select count(*) from outbox where id = $1`, row.id) == 0
	})
}

func (r *ownerGapRig) framesFor(sub *nats.Subscription, row ownerGapRow, role claim.Role, words ...string) string {
	r.t.Helper()
	wait, cancel := context.WithTimeout(r.t.Context(), 15*time.Second)
	defer cancel()
	for {
		msg, err := sub.NextMsgWithContext(wait)
		if err != nil {
			r.t.Fatalf("receive row %d as %s: %v", row.id, role, err)
		}
		if msg.Header.Get("Envoy-Probe") == "1" {
			if err := msg.Respond([]byte("done")); err != nil {
				r.t.Fatal(err)
			}
			continue
		}
		var frame struct {
			ID      string `json:"event_id"`
			Topic   string `json:"topic"`
			Message string `json:"message"`
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal(msg.Data, &frame); err != nil || frame.ID == "" {
			r.t.Fatalf("relay frame has no event identity: %s: %v", msg.Data, err)
		}
		if err := msg.Respond([]byte("received")); err != nil {
			r.t.Fatal(err)
		}
		matches := strings.HasSuffix(frame.Topic, string(r.token(r.key, role)))
		for _, word := range words {
			matches = matches && strings.Contains(frame.Message+frame.Payload, word)
		}
		if matches {
			// Let the daemon finish handling the HTTP store answer before
			// replying done. A store is not a take.
			r.eventually("the stored frame's row to wait for its receipt", func() bool {
				if n := r.count(`select count(*) from outbox where id = $1`, row.id); n == 0 {
					r.t.Fatalf("row %d ended on storage before the recipient took its frame", row.id)
				}
				return r.count(`select count(*) from outbox where id = $1 and lease_token = ''`, row.id) == 1
			})
		}
		if err := msg.Respond([]byte("done")); err != nil {
			r.t.Fatal(err)
		}
		if matches {
			return frame.ID
		}
	}
}

func (r *ownerGapRig) take(sub *nats.Subscription, row ownerGapRow, role claim.Role, session string, words ...string) {
	r.t.Helper()
	if row.kind != "notice" || !bytes.Contains(row.payload, []byte(`"review-stuck"`)) {
		words = append([]string{ownerGapHead}, words...)
	}
	event := r.framesFor(sub, row, role, words...)
	wait, cancel := context.WithTimeout(r.t.Context(), 15*time.Second)
	defer cancel()
	for {
		msg, err := r.reports.NextMsgWithContext(wait)
		if err != nil {
			r.t.Fatalf("no listener receipt for row %d's event %s: %v", row.id, event, err)
		}
		var report struct {
			EventID         string `json:"event_id"`
			SourceDedupeKey string `json:"source_dedupe_key"`
			SourceEventID   string `json:"source_event_id"`
			DedupeKey       string `json:"dedupe_key"`
			Source, Payload string
		}
		if err := json.Unmarshal(msg.Data, &report); err != nil {
			r.t.Fatal(err)
		}
		if report.SourceEventID != event {
			continue
		}
		if report.EventID == "" || report.SourceDedupeKey != record.OutboxKey(row.id) ||
			report.Source != "envoy" || !strings.HasPrefix(report.DedupeKey, "envoy.receipt.") ||
			!strings.Contains(report.Payload, "Session "+session+", which holds role "+string(r.token(r.key, role))) {
			r.t.Fatalf("receipt for row %d's event %s = %s, want the real take of its key by %s", row.id, event, msg.Data, session)
		}
		r.awaitEnd(row)
		if n := r.count(`select count(*) from processed_events where source = $1 and event_id = $2`, report.Source, report.EventID); n != 1 {
			r.t.Fatalf("listener receipt %s for row %d (event %s, key %s) has %d processed-event marks, want one", report.EventID, row.id, event, report.SourceDedupeKey, n)
		}
		r.t.Logf("listener receipt %s for row %d (event %s, key %s) was processed and the row ended", report.EventID, row.id, event, report.SourceDedupeKey)
		return
	}
}

func (r *ownerGapRig) sends(row ownerGapRow) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, sent := range r.publishes {
		if sent.Key == record.OutboxKey(row.id) {
			n++
		}
	}
	return n
}

func (r *ownerGapRig) credit(role claim.Role, at phase.Phase, launch uint64) record.ConflictNoticeState {
	r.t.Helper()
	got := r.pr().ConflictNotice
	if got == nil || got.Head != ownerGapHead || got.Phase != at || got.Owner != r.token(r.key, role) ||
		got.Delivered != (launch > 0) || got.SentLaunch != launch {
		r.t.Fatalf("notice credit = %+v, want %s at %s in %s, told at launch %d", got, role, ownerGapHead, at, launch)
	}
	return *got
}

func (r *ownerGapRig) standing(at phase.Phase) *record.Issue {
	r.t.Helper()
	issue := r.recordOf(r.key)
	if issue == nil || issue.Phase != at {
		r.t.Fatalf("issue = %+v, want phase %s", issue, at)
	}
	return issue
}

func (r *ownerGapRig) requireRows(want int, allowArchitectChecksRed ...bool) {
	r.t.Helper()
	rows := r.rows()
	if len(allowArchitectChecksRed) != 0 && allowArchitectChecksRed[0] {
		// Merging also informs the architect about checks. That is not an
		// implementer ask or a repeated ask for either merger launch.
		rows = slices.DeleteFunc(rows, func(row ownerGapRow) bool {
			var n record.Notice
			return row.kind == "notice" && json.Unmarshal(row.payload, &n) == nil &&
				n.Kind == "checks-red" && n.Role == claim.RoleArchitect && n.Phase == phase.Merging
		})
	}
	if len(rows) != want {
		for _, row := range rows {
			r.t.Logf("row %d %s %s", row.id, row.kind, row.payload)
		}
		r.t.Fatalf("have %d conflict rows, want %d", len(rows), want)
	}
}

func TestStallOwnerGapHeldTester(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	issue := r.root(r.key, phase.Held)
	issue.Hold = &record.Hold{From: phase.Testing, Reason: record.HoldEscalated}
	r.bootAt(issue, claim.RoleTester)
	c := r.claim(r.token(r.key, claim.RoleTester))
	sub := r.subscribe(claim.RoleTester, c.Session)
	r.confirm(true, record.HeadChecksConcluded)
	r.requireRows(1)
	row := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	r.release(row)
	r.take(sub, row, claim.RoleTester, c.Session, "conflicts with main", "No merge forward request")
	r.credit(claim.RoleTester, phase.Testing, c.Generation)
	got := r.standing(phase.Held)
	if got.Hold == nil || got.Hold.From != phase.Testing || got.Hold.Reason != record.HoldEscalated || r.pr().MergeForward != nil {
		t.Fatalf("hold/merge ask after the tester took the notice = %+v/%+v", got.Hold, r.pr().MergeForward)
	}
	r.requireRows(0)
}

func TestStallOwnerGapRestartCredit(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.bootAt(r.root(r.key, phase.Testing), claim.RoleTester)
	c := r.claim(r.token(r.key, claim.RoleTester))
	sub := r.subscribe(claim.RoleTester, c.Session)
	r.confirm(true, record.HeadChecksConcluded)
	row := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	r.release(row)
	r.take(sub, row, claim.RoleTester, c.Session, "No merge forward request")
	want := r.credit(claim.RoleTester, phase.Testing, c.Generation)
	r.github.mu.Lock()
	r.github.conflicting, r.github.mergeState = true, "dirty"
	r.github.mu.Unlock()
	r.setGitHubAnswer("")
	before := r.pr().StateReadAt
	r.clock.advance(time.Minute)
	r.restart()
	r.eventually("startup to reread the still-conflicting head after restart", func() bool {
		pr := r.pr()
		return pr.StateReadAt.After(before) && pr.Mergeability == record.MergeabilityConflicting
	})
	if got := r.credit(claim.RoleTester, phase.Testing, c.Generation); got != want || r.sends(row) != 1 {
		t.Fatalf("restart changed original notice credit or sent it again: got %+v, want %+v, sends %d", got, want, r.sends(row))
	}
	r.requireRows(0)
}

func TestStallOwnerGapCapturedReads(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.bootAt(r.root(r.key, phase.Testing), claim.RoleTester, claim.RoleReviewer)
	r.live(claim.RoleReviewer)
	c := r.claim(r.token(r.key, claim.RoleTester))
	sub := r.subscribe(claim.RoleTester, c.Session)
	r.apply(r.read(record.MergeabilityConflicting, record.HeadChecksUnread, true))
	mature := r.read(record.MergeabilityConflicting, record.HeadChecksUnread, true)
	later := r.read(record.MergeabilityConflicting, record.HeadChecksUnread, true)
	r.apply(mature)
	row := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	r.release(row)
	r.take(sub, row, claim.RoleTester, c.Session, "No merge forward request")
	want := r.credit(claim.RoleTester, phase.Testing, c.Generation)
	r.apply(later)
	if got := r.credit(claim.RoleTester, phase.Testing, c.Generation); got != want || !r.pr().StateReadAt.Equal(later.ReadAt.Truncate(time.Microsecond)) || r.sends(row) != 1 {
		t.Fatalf("the later captured read did not apply without retelling: credit %+v, read %s, original sends %d", got, r.pr().StateReadAt, r.sends(row))
	}
	r.requireRows(0)
	r.complete(claim.RoleTester, "pass")
	r.standing(phase.Reviewing)
	r.apply(r.read(record.MergeabilityConflicting, record.HeadChecksUnread, true))
	r.requireRows(0)
	if got := r.credit(claim.RoleTester, phase.Testing, c.Generation); got != want {
		t.Fatalf("the reviewing phase changed the original tester's take credit: %+v; want %+v", got, want)
	}
}

func TestStallOwnerGapCleanRestart(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.bootAt(r.root(r.key, phase.Testing), claim.RoleTester)
	c := r.claim(r.token(r.key, claim.RoleTester))
	sub := r.subscribe(claim.RoleTester, c.Session)
	r.confirm(true, record.HeadChecksConcluded)
	old := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	r.apply(r.read(record.MergeabilityMergeable, record.HeadChecksConcluded, true))
	cleanAt := r.pr().StateReadAt
	r.setGitHubAnswer("")
	r.restart()
	r.eventually("the actual startup read to refresh clean evidence at the same head", func() bool {
		pr := r.pr()
		return pr.StateReadAt.After(cleanAt) && pr.Mergeability == record.MergeabilityMergeable
	})
	pr := r.pr()
	r.setGitHubAnswer("fixture")
	if pr.ConflictNotice != nil || pr.ConflictingHead != "" || pr.HeadSHA != ownerGapHead {
		t.Fatalf("record after boot with clean evidence = %+v", pr)
	}
	r.release(old)
	r.awaitEnd(old)
	if sends := r.sends(old); sends != 0 {
		t.Fatalf("stale row %d published %d times", old.id, sends)
	}
	r.confirm(true, record.HeadChecksConcluded)
	newRow := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	if newRow.id == old.id {
		t.Fatalf("a fresh confirmation reused stale row %d", old.id)
	}
	r.release(newRow)
	r.take(sub, newRow, claim.RoleTester, c.Session, "No merge forward request")
	r.requireRows(0)
}

func TestStallOwnerGapTransientAttempt(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.bootAt(r.root(r.key, phase.Testing), claim.RoleTester)
	c := r.claim(r.token(r.key, claim.RoleTester))
	sub := r.subscribe(claim.RoleTester, c.Session)
	r.confirm(true, record.HeadChecksConcluded)
	row := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	r.refuseOnce(row, "504-delivery-failed")
	r.release(row)
	r.eventually("the first failed attempt to leave the original row waiting", func() bool {
		return r.sends(row) == 1 && r.count(`select count(*) from outbox where id = $1 and attempts = 1 and lease_token = ''`, row.id) == 1
	})
	r.credit(claim.RoleTester, phase.Testing, 0)
	r.release(row)
	r.take(sub, row, claim.RoleTester, c.Session, "No merge forward request")
	r.credit(claim.RoleTester, phase.Testing, c.Generation)
	if sends := r.sends(row); sends != 2 {
		t.Fatalf("original row %d made %d attempts, want one failure and one take", row.id, sends)
	}
	r.requireRows(0)
}

func (r *ownerGapRig) plan(roles ...string) {
	r.t.Helper()
	defs := stepplan.BuiltinRoles()
	steps := make([]record.PlanStep, len(roles))
	for i, role := range roles {
		name, agent, _ := strings.Cut(role, ":")
		steps[i] = record.PlanStep{Issue: r.key, Generation: 1, Task: "a", Position: i + 1,
			Role: name, AgentKey: agent, Type: defs[name].Type}
	}
	err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		p := record.PlanVersion{Issue: r.key, Generation: 1, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: "owner-gap-plan", GivenBy: r.token(r.key, claim.RoleArchitect), GivenAt: r.clock.Now()}
		task := record.PlanTask{Issue: r.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		return r.records.PutPlan(ctx, tx, p, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *ownerGapRig) complete(role claim.Role, verdict string) {
	r.t.Helper()
	fact, err := routeFact(r.ctx, r.pool, intake.HandoffComplete{Issue: r.key, Role: role,
		Claim: r.token(r.key, role), Generation: 1, Commit: ownerGapHead, Verdict: verdict,
		Summary: "Finished " + string(role), HandoffRecord: "owner-gap-" + string(role), HandoffVersion: 1})
	if err != nil {
		r.t.Fatal(err)
	}
	r.apply(fact)
}

func (r *ownerGapRig) review() record.PhaseRow {
	r.t.Helper()
	pr := r.pr()
	row, err := store.ReadOnly(r.ctx, r.pool, "read the technical review", func(ctx context.Context, tx pgx.Tx) (record.PhaseRow, error) {
		row, found, err := workflow.ConflictReviewer(ctx, r.records, tx, pr)
		if err == nil && !found {
			err = fmt.Errorf("no review round for %s", r.key)
		}
		return row, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return row
}

func (r *ownerGapRig) live(role claim.Role) (supervise.Claim, *nats.Subscription) {
	r.t.Helper()
	c := r.claim(r.token(r.key, role))
	return c, r.subscribe(role, c.Session)
}

func TestStallOwnerGapAwaitingChildren(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	child := r.issue(2)
	r.board.place(child, "todo", r.key, true)
	// The wait holds the start of the stored task, not the issue by itself.
	r.plan("planner", "implementer", "tester", "reviewer", "acceptance:owner")
	issue := r.root(r.key, phase.AwaitingChildren)
	issue.SetChildrenWait(&record.ChildrenWait{Start: phase.Reviewing, Task: "Review the widget.", Reason: "The child is open.",
		Since: r.clock.Now(), Children: []string{child}})
	r.bootAt(issue, claim.RoleArchitect)
	c, sub := r.live(claim.RoleArchitect)
	r.confirm(true, record.HeadChecksConcluded)
	r.requireRows(1)
	row := r.row("conflict", claim.RoleArchitect, phase.AwaitingChildren, ownerGapHead)
	r.release(row)
	r.take(sub, row, claim.RoleArchitect, c.Session, "No merge forward request")
	r.credit(claim.RoleArchitect, phase.AwaitingChildren, c.Generation)
	wait := r.standing(phase.AwaitingChildren).ChildrenWait
	if wait == nil || wait.Owner.String() != "a" || wait.Start != phase.Reviewing || !slices.Equal(wait.Children, []string{child}) || r.pr().MergeForward != nil {
		t.Fatalf("children wait or merge ask changed: %+v/%+v", wait, r.pr().MergeForward)
	}
	r.requireRows(0)
}

func TestStallOwnerGapPlannerBeforeImplementer(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.plan("planner", "implementer", "reviewer")
	r.bootAt(r.root(r.key, phase.Planning), claim.RolePlanner, claim.RoleImplementer)
	c, sub := r.live(claim.RolePlanner)
	r.confirm(true, record.HeadChecksConcluded)
	r.requireRows(1)
	row := r.row("conflict", claim.RolePlanner, phase.Planning, ownerGapHead)
	r.release(row)
	r.take(sub, row, claim.RolePlanner, c.Session, "No merge forward request")
	r.credit(claim.RolePlanner, phase.Planning, c.Generation)
	if r.pr().MergeForward != nil || r.standing(phase.Planning).Hold != nil {
		t.Fatal("a missing check during pre-implementation planning asked for a merge or held the planner")
	}
	r.requireRows(0)
}

func (r *ownerGapRig) acceptingConflict() ownerGapRow {
	r.t.Helper()
	r.plan("implementer", "tester", "reviewer", "acceptance:owner", "planner")
	r.bootAt(r.root(r.key, phase.Accepting), claim.RoleArchitect, claim.RoleImplementer)
	r.confirm(true, record.HeadChecksConcluded)
	r.requireRows(2)
	r.row("ask", claim.RoleImplementer, phase.Accepting, ownerGapHead)
	return r.row("checks-red", claim.RoleArchitect, phase.Accepting, ownerGapHead)
}

func TestStallOwnerGapNonfinalAcceptance(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	row := r.acceptingConflict()
	c, sub := r.live(claim.RoleArchitect)
	r.release(row)
	r.take(sub, row, claim.RoleArchitect, c.Session, "checks-red", "stays in accepting")
	r.requireRows(1)
	r.row("ask", claim.RoleImplementer, phase.Accepting, ownerGapHead)
	if got := r.standing(phase.Accepting); got.Hold != nil || r.pr().ConflictNotice != nil {
		t.Fatalf("nonfinal acceptance has a hold or ordinary conflict notice: %+v / %+v", got.Hold, r.pr().ConflictNotice)
	}
}

func (r *ownerGapRig) readyAt(role claim.Role, c supervise.Claim) {
	r.t.Helper()
	r.apply(intake.ClaimReady{Issue: r.key, Role: role, Claim: c.Token, Launch: c.Generation})
}

func (r *ownerGapRig) relaunch(role claim.Role, original supervise.Claim) (supervise.Claim, *nats.Subscription) {
	r.t.Helper()
	m := r.machine(original.Token)
	// A normal respawn keeps its session. A missing resume file makes the
	// supervisor start a fresh session on the next launch instead.
	r.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	if err := endedAndRetried(m, false); err != nil {
		r.t.Fatal(err)
	}
	c := m.Claim()
	if c.Generation != original.Generation+1 || c.State != supervise.StateLaunching || c.Session != "" {
		r.t.Fatalf("%s's new launch = %d/%s/%q, want %d launching a fresh session", role, c.Generation, c.State, c.Session, original.Generation+1)
	}
	session := fmt.Sprintf("ses_stall_%s_%d", role, c.Generation)
	r.handle(c.Token, supervise.StreamHello{Claim: c.Token, Generation: c.Generation})
	r.handle(c.Token, supervise.RequestRegister{Claim: c.Token, Generation: c.Generation, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
	return r.claim(c.Token), r.subscribe(role, session)
}

func (r *ownerGapRig) askCredit(role claim.Role, from phase.Phase, launch uint64) {
	r.t.Helper()
	ask := r.pr().MergeForward
	if ask == nil || ask.Head != ownerGapHead || ask.Asked() != role || ask.Phase != from ||
		ask.SentLaunch != launch || ask.Withdrawn || ask.Landed != "" {
		r.t.Fatalf("ask = %+v, want open ask for %s from %s at head %s credited to launch %d", ask, role, from, ownerGapHead, launch)
	}
}

func TestStallOwnerGapMergerReadiness(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.bootAt(r.root(r.key, phase.Merging), claim.RoleMerger, claim.RoleImplementer)
	one, sub := r.live(claim.RoleMerger)
	r.confirm(true, record.HeadChecksConcluded)
	r.requireRows(1, true)
	first := r.row("ask", claim.RoleMerger, phase.Merging, ownerGapHead)
	r.release(first)
	r.take(sub, first, claim.RoleMerger, one.Session, "Merge main forward", "stays in merging")
	r.askCredit(claim.RoleMerger, phase.Merging, one.Generation)
	r.readyAt(claim.RoleMerger, one)
	r.requireRows(0, true)
	two, sub := r.relaunch(claim.RoleMerger, one)
	r.readyAt(claim.RoleMerger, two)
	r.readyAt(claim.RoleMerger, two)
	r.requireRows(1, true)
	second := r.row("ask", claim.RoleMerger, phase.Merging, ownerGapHead)
	if first.id == second.id || one.Session == two.Session {
		t.Fatalf("new launch reused the ended row or old session: %+v / %+v", one, two)
	}
	r.release(second)
	r.take(sub, second, claim.RoleMerger, two.Session, "Merge main forward", "stays in merging")
	r.askCredit(claim.RoleMerger, phase.Merging, two.Generation)
	r.readyAt(claim.RoleMerger, two)
	r.requireRows(0, true)
	if r.sends(first) != 1 || r.sends(second) != 1 {
		t.Fatalf("ask sends for launches 1/2: %d/%d, want 1/1", r.sends(first), r.sends(second))
	}
}

func TestStallOwnerGapUnknownChecks(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	seed := r.claimSeed(claim.RoleReviewer)
	seed.ReviewLaunchHead, seed.ReviewLaunchGeneration = ownerGapHead, seed.Generation
	r.bootWithClaims(r.root(r.key, phase.Reviewing), seed, r.claimSeed(claim.RoleImplementer), r.claimSeed(claim.RoleArchitect))
	c, sub := r.live(claim.RoleReviewer)
	r.complete(claim.RoleReviewer, "")
	// Completion without a deciding review tells the architect independently.
	r.requireRows(1)
	stuck := r.row("review-stuck", claim.RoleArchitect, phase.Reviewing, ownerGapHead)
	architect, architectSub := r.live(claim.RoleArchitect)
	r.release(stuck)
	r.take(architectSub, stuck, claim.RoleArchitect, architect.Session, "review-stuck", "with no review that decides it")
	r.confirm(true, record.HeadChecksUnread)
	review := r.review()
	if review.HandoffRecord != "owner-gap-reviewer" || review.HandoffVersion != 1 || r.pr().HeadChecks != record.HeadChecksUnread {
		t.Fatalf("confirmation lost the technical review or no longer has unread checks: %+v", review)
	}
	r.requireRows(1)
	row := r.row("conflict", claim.RoleReviewer, phase.Reviewing, ownerGapHead)
	r.release(row)
	r.take(sub, row, claim.RoleReviewer, c.Session, "No merge forward request")
	r.credit(claim.RoleReviewer, phase.Reviewing, c.Generation)
	if r.pr().MergeForward != nil || r.review().HandoffRecord != review.HandoffRecord {
		t.Fatal("unread checks after the reviewer's receipt asked for a merge or lost the handoff")
	}
	r.requireRows(0)
}

func TestStallOwnerGapDeferredReviewRestart(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.bootAt(r.root(r.key, phase.Reviewing), claim.RoleReviewer, claim.RoleArchitect)
	c, sub := r.live(claim.RoleArchitect)
	r.confirm(false, record.HeadChecksUnread)
	r.complete(claim.RoleReviewer, "")
	before := r.review()
	if before.Decision == nil || before.Decision.DeferredStuck == nil || before.Decision.DeferredStuck.Head != ownerGapHead {
		t.Fatalf("the technical handoff did not record a deferred wait for this head: %+v", before)
	}
	bound := before.CompletedAt.Add(classify.NullMergeableTellAfter)
	r.setGitHubAnswer("unknown")
	r.clock.advance(time.Second)
	readAt := r.pr().StateReadAt
	r.restart()
	r.eventually("the daemon's boot read to receive an unknown answer for the continuing wait", func() bool {
		pr := r.pr()
		return pr.StateReadAt.After(readAt) && pr.Mergeability == record.MergeabilityUnknown
	})
	if got := r.review(); got.Decision == nil || got.Decision.DeferredStuck == nil ||
		*got.Decision.DeferredStuck != *before.Decision.DeferredStuck || got.HandoffRecord != before.HandoffRecord {
		t.Fatalf("the restart or unknown answer replaced the deferred wait: %+v", got)
	}
	r.clock.advanceTo(bound.Add(-time.Microsecond))
	r.apply(intake.EntrySweep{})
	if got := r.review(); got.Decision == nil || got.Decision.DeferredStuck == nil {
		t.Fatalf("sweep before the original deadline consumed the wait: %+v", got)
	}
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'review-stuck'`, r.key); n != 0 {
		t.Fatalf("pre-deadline review-stuck rows = %d, want none", n)
	}
	r.clock.advanceTo(bound)
	r.apply(intake.EntrySweep{})
	row := r.row("review-stuck", claim.RoleArchitect, phase.Reviewing, "")
	r.release(row)
	r.take(sub, row, claim.RoleArchitect, c.Session, "review-stuck", "the wait for a merge-state answer expired")
	r.clock.advance(time.Minute)
	r.apply(intake.EntrySweep{})
	if got := r.review(); got.Decision != nil && got.Decision.DeferredStuck != nil || r.pr().MergeForward != nil || r.sends(row) != 1 {
		t.Fatalf("expiry retained a wait, made a merge ask or repeated original row %d: %+v", row.id, got)
	}
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'review-stuck'`, r.key); n != 0 {
		t.Fatalf("post-deadline review-stuck rows = %d, want none after one take", n)
	}
}

func TestStallOwnerGapReviewHold(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	seed := r.claimSeed(claim.RoleReviewer)
	seed.ReviewLaunchHead, seed.ReviewLaunchGeneration = ownerGapHead, seed.Generation
	r.bootWithClaims(r.root(r.key, phase.Reviewing), seed, r.claimSeed(claim.RoleImplementer), r.claimSeed(claim.RoleArchitect))
	reviewer, reviewSub := r.live(claim.RoleReviewer)
	implementer, implSub := r.live(claim.RoleImplementer)
	r.confirm(true, record.HeadChecksUnread)
	r.complete(claim.RoleReviewer, "")
	r.apply(r.read(record.MergeabilityConflicting, record.HeadChecksConcluded, true))
	ask := r.row("ask", claim.RoleImplementer, phase.Reviewing, ownerGapHead)
	hold := r.row("hold", claim.RoleReviewer, phase.Reviewing, ownerGapHead)
	r.release(ask)
	r.take(implSub, ask, claim.RoleImplementer, implementer.Session, "Merge main forward", "stays in reviewing")
	r.askCredit(claim.RoleImplementer, phase.Reviewing, implementer.Generation)
	if got := r.sends(hold); got != 0 {
		t.Fatalf("reviewer hold published %d times during the implementer's own take", got)
	}
	r.release(hold)
	r.take(reviewSub, hold, claim.RoleReviewer, reviewer.Session, "Do not complete your phase", "stays in reviewing")
	if r.sends(ask) != 1 || r.sends(hold) != 1 {
		t.Fatalf("ask/hold sends = %d/%d, want separable single sends (one true receipt each)", r.sends(ask), r.sends(hold))
	}
}

func TestStallOwnerGapAskOrigin(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.plan("implementer", "planner")
	r.bootAt(r.root(r.key, phase.Planning), claim.RolePlanner, claim.RoleImplementer)
	one, sub := r.live(claim.RoleImplementer)
	r.confirm(true, record.HeadChecksConcluded)
	first := r.row("ask", claim.RoleImplementer, phase.Planning, ownerGapHead)
	r.release(first)
	r.take(sub, first, claim.RoleImplementer, one.Session, "stays in planning")
	r.askCredit(claim.RoleImplementer, phase.Planning, one.Generation)
	// The ask holds the planner's completion. Place the existing issue at
	// retro to exercise replay, not a planner completing through the hold.
	issue := r.standing(phase.Planning)
	issue.Phase, issue.Status = phase.Retro, "retro"
	putOutboxIssue(t, r.pool, r.records, *issue)
	r.standing(phase.Retro)
	two, sub := r.relaunch(claim.RoleImplementer, one)
	r.readyAt(claim.RoleImplementer, two)
	second := r.row("ask", claim.RoleImplementer, phase.Retro, ownerGapHead)
	r.release(second)
	r.take(sub, second, claim.RoleImplementer, two.Session, "stays in retro")
	r.askCredit(claim.RoleImplementer, phase.Planning, two.Generation)
	if r.pr().ConflictNotice != nil || r.sends(first) != 1 || r.sends(second) != 1 {
		t.Fatal("the planning-origin ask was repeated or replaced with an ordinary notice")
	}
}

func (r *ownerGapRig) setGitHubAnswer(answer string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

func (r *ownerGapRig) serveGitHub(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	answer := r.answer
	r.mu.Unlock()
	if answer == "fixture" && (req.URL.Path == "/graphql" ||
		strings.HasPrefix(req.URL.Path, "/repos/"+liveRepo+"/pulls")) {
		// In cases that supply captured read facts, a concurrent automatic read
		// must not race those facts. Restart and base-push cases enable real answers.
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if req.Method == http.MethodPost && req.URL.Path == "/graphql" {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			r.t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(data))
		if asked, batch := liveBatchQuery(req); batch {
			r.mu.Lock()
			r.batches++
			r.mu.Unlock()
			if answer == "unknown" {
				node := liveBatchNode(ownerGapPR, ownerGapHead, "legion/"+r.key, "main", true, "unknown")
				node["mergeable"] = "UNKNOWN"
				_, _ = io.WriteString(w, liveBatchAnswer(r.t, asked, map[int]map[string]any{ownerGapPR: node}))
				return
			}
		}
		req.Body = io.NopCloser(bytes.NewReader(data))
	}
	if answer == "unknown" && req.Method == http.MethodGet && req.URL.Path == fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, ownerGapPR) {
		r.github.write(w, map[string]any{"number": ownerGapPR, "state": "open", "mergeable": nil,
			"mergeable_state": "unknown", "base": map[string]string{"ref": "main", "sha": liveBaseSHA},
			"head": map[string]string{"ref": "legion/" + r.key, "sha": ownerGapHead}})
		return
	}
	r.github.ServeHTTP(w, req)
}

func (r *ownerGapRig) holdDuringPause(row ownerGapRow) {
	r.t.Helper()
	r.release(row)
	// Unlike a single read just after release, this check would see a due lane
	// claim the row if it ignored the pause.
	time.Sleep(2 * pauseRigOutboxSweep)
	if n := r.count(`select count(*) from outbox where id = $1 and lease_token = '' and attempts = 0 and next_at <= now()`, row.id); n != 1 || r.sends(row) != 0 {
		r.t.Fatalf("due row %d did not stay unattempted under pause: rows %d, sends %d", row.id, n, r.sends(row))
	}
}

func (r *ownerGapRig) resumeNoticeHolder(was supervise.Claim, since int) supervise.Claim {
	r.t.Helper()
	r.runPacing(since, 1, func(launch waveLaunch) {
		if launch.claim == was.Token {
			r.ready(was.Token)
		}
	}, func(api.State) {})
	c := r.claim(was.Token)
	if c.Generation <= was.Generation || c.Session != was.Session {
		r.t.Fatalf("resumed %s generation/session = %d/%q, want a later launch of %d/%q", c.Role, c.Generation, c.Session, was.Generation, was.Session)
	}
	// The stop cleared the real listener's registration. The fixture's
	// worker ready event alone does not restore that session's Envoy role.
	r.announce(c.Role, c.Session)
	return c
}

func TestStallOwnerGapPauseRestart(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	seed := r.claimSeed(claim.RoleTester)
	// The fixture starts with a running tester of the same profile that the resume will use.
	seed.LaunchProfile = "rebuilt"
	r.bootWithClaims(r.root(r.key, phase.Testing), seed)
	c, sub := r.live(claim.RoleTester)
	r.confirm(true, record.HeadChecksConcluded)
	row := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	pause := r.pauseProject()
	r.holdDuringPause(row)
	r.github.mu.Lock()
	r.github.conflicting, r.github.mergeState = true, "dirty"
	r.github.mu.Unlock()
	r.setGitHubAnswer("")
	r.restart()
	r.holdDuringPause(row)
	if got := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead); got.id != row.id || r.sends(row) != 0 {
		t.Fatalf("pause %d did not keep the unattempted original across boot: original %d, got %d, sends %d", pause.ID, row.id, got.id, r.sends(row))
	}
	r.credit(claim.RoleTester, phase.Testing, 0)
	starts := len(r.rt.launches())
	r.resumeProject()
	c = r.resumeNoticeHolder(c, starts)
	r.take(sub, row, claim.RoleTester, c.Session, "No merge forward request")
	r.credit(claim.RoleTester, phase.Testing, c.Generation)
	r.requireRows(0)
}

func TestStallOwnerGapPauseOwnerChange(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.bootAt(r.root(r.key, phase.Testing), claim.RoleTester, claim.RoleReviewer)
	r.live(claim.RoleTester)
	reviewer, sub := r.live(claim.RoleReviewer)
	r.confirm(true, record.HeadChecksConcluded)
	old := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead)
	r.pauseProject()
	r.holdDuringPause(old)
	if got := r.row("conflict", claim.RoleTester, phase.Testing, ownerGapHead); got.id != old.id || r.sends(old) != 0 {
		t.Fatalf("the pause changed or published the tester's original row %d: got %d, sends %d", old.id, got.id, r.sends(old))
	}
	// Keep the row future-due across resume so the handoff, not an outbox race,
	// decides where the notice goes.
	if result, err := r.pool.Exec(r.ctx, `update outbox set next_at = $2 where id = $1`, old.id, r.clock.Now()); err != nil || result.RowsAffected() != 1 {
		t.Fatalf("delay the original row until after the handoff: %v (%v)", result, err)
	}
	r.resumeProject()
	r.complete(claim.RoleTester, "pass")
	r.standing(phase.Reviewing)
	next := r.row("conflict", claim.RoleReviewer, phase.Reviewing, ownerGapHead)
	r.release(old)
	r.awaitEnd(old)
	if sends := r.sends(old); sends != 0 {
		t.Fatalf("the old tester row published %d times after the reviewer took the phase", sends)
	}
	// The resumed reviewer must read A from GitHub before it can take the
	// notice. The captured facts have already put the issue in reviewing.
	r.github.mu.Lock()
	r.github.conflicting, r.github.mergeState = true, "dirty"
	r.github.mu.Unlock()
	r.setGitHubAnswer("")
	starts := len(r.rt.launches())
	r.release(next)
	reviewer = r.resumeNoticeHolder(reviewer, starts)
	r.take(sub, next, claim.RoleReviewer, reviewer.Session, "No merge forward request")
	r.credit(claim.RoleReviewer, phase.Reviewing, reviewer.Generation)
	r.requireRows(0)
}

// The old unknown-to-follow trajectory is superseded by #6334. A fresh base
// push is new debt even though an unknown answer did not keep the first debt.
func TestStallOwnerGapMergingUnknown(t *testing.T) {
	t.Parallel()
	r := newOwnerGapRig(t)
	r.o.mergeStateRetry = 20 * time.Millisecond
	r.bootAt(r.root(r.key, phase.Merging), claim.RoleMerger, claim.RoleImplementer)
	merger, sub := r.live(claim.RoleMerger)
	batches := func() int {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.batches
	}
	initial := batches()
	before := r.pr().StateReadAt
	r.setGitHubAnswer("unknown")
	r.apply(intake.BasePush{Repo: liveRepo, Branch: "main", After: "3333333333333333333333333333333333333333"})
	r.eventually("the first base push to store its unknown answer", func() bool {
		pr := r.pr()
		return pr.HeadSHA == ownerGapHead && pr.StateReadAt.After(before) && pr.BaseMoved == "" && pr.Mergeability == record.MergeabilityUnknown
	})
	r.setGitHubAnswer("")
	r.github.mu.Lock()
	r.github.conflicting, r.github.mergeState = true, "dirty"
	r.github.mu.Unlock()
	// The test's ladder delay is 20 ms. This window covers the ladder and follow
	// cut; a second query (including one that has not applied) fails the bound.
	time.Sleep(500 * time.Millisecond)
	if got := batches(); got != initial+1 || r.pr().ConflictRead != nil {
		t.Fatalf("a one-shot merging read followed unknown: batch count %d → %d, want one read and no conflict", initial, got)
	}
	r.requireRows(0)
	r.apply(intake.BasePush{Repo: liveRepo, Branch: "main", After: "4444444444444444444444444444444444444444"})
	r.eventually("a fresh base push to record the first conflict of A", func() bool {
		pr := r.pr()
		return pr.ConflictRead != nil && pr.ConflictingHead == "" && pr.HeadSHA == ownerGapHead
	})
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'conflict_confirm'`, r.key); n != 1 {
		t.Fatalf("fresh conflict queued %d confirmations, want one", n)
	}
	testwait.WithinPolling(t, 90*time.Second, 25*time.Millisecond, "the durable confirmation read to confirm the current head", func() bool {
		return r.pr().ConflictingHead == ownerGapHead
	})
	r.requireRows(1, true)
	ask := r.row("ask", claim.RoleMerger, phase.Merging, ownerGapHead)
	r.release(ask)
	r.take(sub, ask, claim.RoleMerger, merger.Session, ownerGapHead, "Merge main forward")
	r.askCredit(claim.RoleMerger, phase.Merging, merger.Generation)
	r.requireRows(0, true)
}

func (r *ownerGapRig) issueFallback() (*pubsubStandin, func() []string) {
	r.t.Helper()
	topic := &pubsubStandin{}
	sink := httptest.NewServer(topic)
	r.t.Cleanup(sink.Close)
	var err error
	r.o.noticeAlerts, err = alertline.NewRoute(r.ctx, slog.New(slog.NewJSONHandler(r.logs, nil)), r.cfg.Project,
		"projects/scratch-project/topics/alerts-to-slack", option.WithEndpoint(sink.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		r.t.Fatal(err)
	}
	// Keep the boot/listing fixture. The issue-message write itself goes
	// through the real Dispatch server and is read back from its database.
	var messagePost http.Handler
	board, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		r.t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(board)
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/api/v1/issues/"+r.key+"/messages" {
			messagePost.ServeHTTP(w, req)
			return
		}
		forward.ServeHTTP(w, req)
	}))
	origin := "http://" + proxy.Listener.Addr().String()
	scratch := startScratchDispatchOn(r.t, scratchDispatchOptions{env: []string{"DISPATCH_PROOF_ORIGINS=" + origin}})
	dispatchCall(r.t, scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": r.cfg.Project, "name": "Conflict notice delivery",
	}, nil)
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(r.t, scratch.base, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": "The architect cannot take this notice",
	}, &created)
	if created.Key != r.key {
		r.t.Fatalf("scratch Dispatch created %s rather than the daemon's %s", created.Key, r.key)
	}
	issuePage, err := url.Parse(scratch.base)
	if err != nil {
		r.t.Fatal(err)
	}
	messagePost = httputil.NewSingleHostReverseProxy(issuePage)
	proxy.Start()
	r.t.Cleanup(proxy.Close)
	r.cfg.DispatchURL = proxy.URL
	return topic, func() []string {
		var threads []struct {
			Message struct {
				ID   string `json:"id"`
				Body string `json:"body"`
			} `json:"message"`
		}
		dispatchCall(r.t, scratch.base, http.MethodGet, "/api/v1/issues/"+r.key+"/messages", nil, &threads)
		bodies := make([]string, len(threads))
		for i, thread := range threads {
			if thread.Message.ID == "" {
				r.t.Fatalf("Dispatch returned a message with no persisted ID: %+v", thread)
			}
			bodies[i] = thread.Message.Body
		}
		return bodies
	}
}

func (r *ownerGapRig) refuseOnce(row ownerGapRow, capture string) {
	r.t.Helper()
	data, err := os.ReadFile("../notify/testdata/publish/" + capture + ".json")
	if err != nil {
		r.t.Fatal(err)
	}
	var wire struct {
		Response struct {
			Status int    `json:"status"`
			Body   string `json:"body"`
		} `json:"response"`
	}
	if err := json.Unmarshal(data, &wire); err != nil || wire.Response.Status < 400 || wire.Response.Body == "" {
		r.t.Fatalf("fixture %s has no refusal response: %+v, %v", capture, wire, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refuse[record.OutboxKey(row.id)] = []ownerGapRefusal{{wire.Response.Status, wire.Response.Body}}
}

func TestStallOwnerGapPermanentRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, fixture string }{
		{"capability", "403-capability"},
		{"grant", "403-publish-denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOwnerGapRig(t)
			alerts, posts := r.issueFallback()
			row := r.acceptingConflict()
			r.live(claim.RoleArchitect)
			implementer, sub := r.live(claim.RoleImplementer)
			ask := r.row("ask", claim.RoleImplementer, phase.Accepting, ownerGapHead)
			r.release(ask)
			r.take(sub, ask, claim.RoleImplementer, implementer.Session, ownerGapHead, "stays in accepting")
			r.askCredit(claim.RoleImplementer, phase.Accepting, implementer.Generation)
			r.refuseOnce(row, tc.fixture)
			r.release(row)
			r.awaitEnd(row)
			if got := posts(); len(got) != 1 || !strings.Contains(got[0], ownerGapHead) || !strings.Contains(got[0], "architect") || !strings.Contains(got[0], "checks-red") {
				t.Fatalf("the original architect notice on the issue page = %q; want it once", got)
			}
			if attempts, got := alerts.state(); attempts != 1 || len(got) != 1 ||
				!strings.Contains(got[0]["key"], fmt.Sprintf("outbox/%d", row.id)) ||
				!strings.Contains(got[0]["instructions"], ownerGapHead) {
				t.Fatalf("alerts after terminal refusal = %d/%+v; want one alert of row %d at A", attempts, got, row.id)
			}
			r.mu.Lock()
			for _, sent := range r.publishes {
				if sent.Key == record.OutboxKey(row.id) && !strings.HasSuffix(sent.Topic, string(r.token(r.key, claim.RoleArchitect))) {
					t.Errorf("another role carried refused notice row %d: %+v", row.id, sent)
				}
			}
			r.mu.Unlock()
			if r.sends(row) != 1 || r.pr().ConflictNotice != nil {
				t.Fatal("a permanent refusal retried or falsely wrote ordinary role receipt credit")
			}
			r.askCredit(claim.RoleImplementer, phase.Accepting, implementer.Generation)
			r.requireRows(0)
		})
	}
}

func TestStallOwnerGapKeptArchitectHead(t *testing.T) {
	t.Parallel()
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprintf("replace=%t", replace), func(t *testing.T) {
			r := newOwnerGapRig(t)
			row := r.acceptingConflict()
			c, sub := r.live(claim.RoleArchitect)
			r.refuseOnce(row, "504-delivery-failed")
			r.release(row)
			r.eventually("the failed attempt to retain the original architect row", func() bool {
				return r.sends(row) == 1 && r.count(`select count(*) from outbox where id = $1 and attempts = 1 and lease_token = ''`, row.id) == 1
			})
			if !replace {
				r.release(row)
				r.take(sub, row, claim.RoleArchitect, c.Session, ownerGapHead, "checks-red", "stays in accepting")
				if r.sends(row) != 2 {
					t.Fatal("still-current A did not retry and reach its architect once")
				}
				return
			}
			r.github.mu.Lock()
			r.github.sha, r.github.conflicting, r.github.mergeState = ownerGapReplacement, false, "clean"
			r.github.mu.Unlock()
			r.setGitHubAnswer("")
			r.apply(intake.PullRequestSynchronized{Repo: liveRepo, Number: ownerGapPR, Base: "main",
				Branch: "legion/" + r.key, HeadSHA: ownerGapReplacement, Before: ownerGapHead})
			r.eventually("replacement B to be recorded clean", func() bool {
				pr := r.pr()
				return pr.HeadSHA == ownerGapReplacement && pr.Mergeability == record.MergeabilityMergeable
			})
			r.release(row)
			r.eventually("the stale original to end without a second send", func() bool {
				if sends := r.sends(row); sends > 1 {
					t.Fatalf("stale row %d published again after B replaced A (%d total attempts)", row.id, sends)
				}
				return r.count(`select count(*) from outbox where id = $1`, row.id) == 0
			})
			if sends := r.sends(row); sends != 1 || r.pr().ConflictNotice != nil {
				t.Fatalf("after A lost its debt, its original row published again or set credit: %d total attempts (want 1)", sends)
			}
		})
	}
}
