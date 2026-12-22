package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Each issue has its own lane. The volume report's unique words do not occur in its
// notice identity, so a replay of the old text is distinguishable from a loss report.
func shutdownWords(issue string) string { return "words-only-in-volume-report-" + issue }

func shutdownVolume(issue, pod string) intake.VolumeNearFull {
	return intake.VolumeNearFull{Issue: issue, PodUID: pod, Report: record.VolumeNearFull{
		Trimmer: "shutdown-trimmer", Episode: 1, RaisedBy: "first", UsedBytes: 970, FreeBytes: 30,
		StopReason: shutdownWords(issue),
	}}
}

type shutdownSend struct {
	issue, topic, session string
	accepted              time.Time
	returned              bool
}

// shutdownProxy is one phase of the shutdown front (shutdownFront.arm): the issues whose publishes
// it records, those of them it holds, and whether it holds the request before the listener sees it
// or the listener's answer after the listener took it. Neither hold invents an Envoy answer.
// refused names the issues whose publishes it answers itself as the listener answers a role no
// live session holds (404 unclaimed), keeping nothing, as a role's holder that does not take a
// message leaves it.
type shutdownProxy struct {
	issues, held, refused []string
	holdAnswer            bool
	release               chan struct{}
	mu                    sync.Mutex
	sends                 []*shutdownSend
}

// shutdownFront is the one address every daemon of a proof reaches the listener at. It is the
// listener's ENVOY_PUBLIC_URL, the origin each DPoP proof of the daemon's broker token names, so it
// forwards the daemon's calls to the listener unchanged and the listener takes the daemon's token,
// which alone may ask it to keep a copy of a notice; the phase armed now records, and holds, the
// publishes of the issues it names.
type shutdownFront struct {
	url     string
	current atomic.Pointer[shutdownProxy]
}

type shutdownSendContextKey struct{}

// shutdownSending is a recorded publish on its way to the listener, and the phase that recorded it.
type shutdownSending struct {
	phase *shutdownProxy
	send  *shutdownSend
}

// startShutdownFront serves the front on socket, forwarding to the listener at upstream, with a
// phase that records nothing armed.
func startShutdownFront(t *testing.T, socket net.Listener, upstream string) *shutdownFront {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	f := &shutdownFront{url: "http://" + socket.Addr().String()}
	f.arm(nil, nil, false)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(resp *http.Response) error {
		sending, _ := resp.Request.Context().Value(shutdownSendContextKey{}).(shutdownSending)
		if sending.send != nil && resp.StatusCode/100 == 2 {
			p := sending.phase
			p.mu.Lock()
			sending.send.accepted = time.Now()
			p.mu.Unlock()
			if p.holdAnswer && slices.Contains(p.held, sending.send.issue) {
				select {
				case <-p.release:
				case <-resp.Request.Context().Done():
					return resp.Request.Context().Err()
				}
			}
		}
		return nil
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || (req.URL.Path != "/v1/messages/publish" && req.URL.Path != "/v1/messages/send") {
			proxy.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		var wire struct {
			Topic   string `json:"topic"`
			Session string `json:"target_session"`
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		p := f.current.Load()
		for _, issue := range p.issues {
			if !bytes.Contains(body, []byte(shutdownWords(issue))) {
				continue
			}
			send := &shutdownSend{issue: issue, topic: wire.Topic, session: wire.Session}
			p.mu.Lock()
			p.sends = append(p.sends, send)
			p.mu.Unlock()
			defer func() {
				p.mu.Lock()
				send.returned = true
				p.mu.Unlock()
			}()
			if slices.Contains(p.refused, issue) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"error":"no holder for role `+wire.Topic+`","reason":"unclaimed","claim_revision":0}`+"\n")
				return
			}
			if !p.holdAnswer && slices.Contains(p.held, issue) {
				select {
				case <-p.release:
				case <-req.Context().Done():
					return
				}
				if req.Context().Err() != nil {
					return
				}
			}
			req = req.WithContext(context.WithValue(req.Context(), shutdownSendContextKey{}, shutdownSending{phase: p, send: send}))
			break
		}
		proxy.ServeHTTP(w, req)
	}))
	_ = server.Listener.Close()
	server.Listener = socket
	server.Start()
	t.Cleanup(server.Close)
	return f
}

// arm makes a phase of issues current and answers it: held names the issues whose publishes it
// holds until its release closes, before the listener sees them or, with holdAnswer, after the
// listener took them and before the daemon reads the answer. A daemon that boots after it reaches
// the listener through it.
func (f *shutdownFront) arm(issues, held []string, holdAnswer bool) *shutdownProxy {
	p := &shutdownProxy{issues: issues, held: held, holdAnswer: holdAnswer, release: make(chan struct{})}
	f.current.Store(p)
	return p
}

// armRefusing makes a phase of issues current whose publishes of refused it answers 404 unclaimed
// (shutdownProxy.refused), and answers it.
func (f *shutdownFront) armRefusing(issues, refused []string) *shutdownProxy {
	p := &shutdownProxy{issues: issues, refused: refused, release: make(chan struct{})}
	f.current.Store(p)
	return p
}

func (p *shutdownProxy) observed(issue string, accepted bool) []shutdownSend {
	p.mu.Lock()
	defer p.mu.Unlock()
	var seen []shutdownSend
	for _, s := range p.sends {
		if s.issue == issue && (!accepted || !s.accepted.IsZero()) {
			seen = append(seen, *s)
		}
	}
	return seen
}

type noticeShutdownRig struct {
	*personHandoverRig
	listener   *idleRigListener
	front      *shutdownFront
	controller *idleRigController
	agents     *idleWakeRig
}

// newNoticeShutdownRig starts the listener behind the shutdown front, whose origin is the
// listener's public URL and the daemon's envoy_url, and has the daemon present its own broker
// token there, as a deployed daemon does. The rig's own clients (the controller, the recipients)
// reach the listener directly.
func newNoticeShutdownRig(t *testing.T) *noticeShutdownRig {
	t.Helper()
	r := newPersonHandoverRig(t, 4)
	natsURL := r.cfg.NatsURLs[0]
	socket, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + socket.Addr().String()
	listener := startIdleRigListener(t, natsURL, "notice-shutdown", "ENVOY_PUBLIC_URL="+origin)
	front := startShutdownFront(t, socket, listener.url)
	r.cfg.EnvoyURL = front.url
	useScratchBrokerListener(&r.cfg)
	project, err := claim.ProjectToken(r.cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	agents := &idleWakeRig{t: t, natsURL: natsURL, listener: listener, project: project}
	const session = "ses_notice_shutdown_controller"
	registerProjectControllerAs(t, r.cfg.PostgresDSN, r.cfg.Project, session)
	controller := agents.startController(session, true)
	controller.holdRole()
	rig := &noticeShutdownRig{personHandoverRig: r, listener: listener, front: front, controller: controller, agents: agents}
	rig.controllerCanary("before")
	return rig
}

// issueAndRecipient records a root issue whose architect's claim is idle between turns, its
// process up (workingPane, which the fake runtime's probe answers alive) and its session the
// recipient's, so the notice core sees a running holder and publishes each notice to the
// architect's role topic with a kept copy, rather than writing it on the issue as it does for a
// role no claim holds. The claim is in a state every release keeps (no release, suspension or
// relaunch is asked of it), so the proof reads the same holder on a base before the carrier. The
// architect's session is a real Envoy session registered for that role, which receives the copy.
func (r *noticeShutdownRig) issueAndRecipient(title string) (string, *idleRigController) {
	r.t.Helper()
	return r.issueAndRecipientReading(title, true)
}

// issueAndRecipientReading is issueAndRecipient whose recipient answers its relay frames where
// reads is set, and, where it is not, takes none, so Envoy never has its receipt.
func (r *noticeShutdownRig) issueAndRecipientReading(title string, reads bool) (string, *idleRigController) {
	r.t.Helper()
	issue := r.create(asSession, title, map[string]any{"labels": []string{"legion"}})
	shown := r.setStatus(issue.Key, "in_progress")
	role := r.architectToken(issue.Key)
	recipient := r.agents.startController("ses_shutdown_"+strings.ToLower(issue.Key), reads)
	recipient.beat(nil)
	if err := recipient.post("/v1/roles/set", map[string]string{"role": string(role), "session_id": recipient.session}); err != nil {
		r.t.Fatalf("register %s's recipient on Envoy: %v", issue.Key, err)
	}
	root := startedAgainIssue(r.cfg, issue.Key, issue.Key, phase.Admitted)
	root.Repo, root.GitHubRepo = "acme/widgets", "acme/widgets"
	root.Status, root.DispatchStatus, root.Rank, root.LastDispatchSeq = shown.Status, shown.Status, "V", shown.LastSeq
	architect := supervise.Claim{Token: role, Project: r.agents.project, Tree: issue.Key, Issue: issue.Key, Role: claim.RoleArchitect,
		Generation: 1, ServingGeneration: 1, State: supervise.StateIdle, Session: recipient.session, Locator: workingPane(role),
		PluginContract: api.DaemonAPIVersion()}
	seedWorkflowTree(r.t, r.cfg.PostgresDSN, r.agents.project, root, architect)
	return issue.Key, recipient
}

func (r *noticeShutdownRig) committed(issue, pod string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select coalesce(sum(notices), 0) from pod_volume_notices
		where issue=$1 and pod_uid=$2`, issue, pod).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}

// raisesKept is whether the database keeps notices outside the outbox (message_raises): the
// proof reads the outbox alone where it does not, as on a base before the carrier.
func (r *noticeShutdownRig) raisesKept() bool {
	r.t.Helper()
	var kept bool
	if err := r.pool.QueryRow(r.t.Context(), `select to_regclass('message_raises') is not null`).Scan(&kept); err != nil {
		r.t.Fatal(err)
	}
	return kept
}

// standingNotices is how many of issue's volume-near-full notices the database still holds,
// waiting or running, wherever it keeps them, and how many of those keep the volume report's words
// in a durable record: an outbox row's payload, or anything of a raise's identity row.
func (r *noticeShutdownRig) standingNotices(issue string) (rows, withWords int) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.t.Context(), `select count(*), count(*) filter (where strpos(payload::text, $2)>0)
		from outbox where issue=$1 and kind='notice' and payload->>'kind'='volume-near-full'`, issue, shutdownWords(issue)).Scan(&rows, &withWords); err != nil {
		r.t.Fatal(err)
	}
	if !r.raisesKept() {
		return rows, withWords
	}
	var raised, raisedWords int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*), count(*) filter (where strpos(r::text, $2)>0)
		from message_raises r where issue=$1 and kind='notice' and sub_kind='volume-near-full'`, issue, shutdownWords(issue)).Scan(&raised, &raisedWords); err != nil {
		r.t.Fatal(err)
	}
	return rows + raised, withWords + raisedWords
}

func (r *noticeShutdownRig) awaitSettled(issues ...string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, outboxLease+45*time.Second, 50*time.Millisecond, "the killed daemon's committed notices to be settled", func() bool {
		for _, key := range issues {
			rows, _ := r.standingNotices(key)
			if rows != 0 {
				return false
			}
		}
		return true
	})
}

// This is only a routing observation. The pinned daemon has no configured test alert endpoint.
func shutdownAlertKeys(p *shutdownProcess, issue string) []string {
	var keys []string
	for line := range strings.Lines(p.log.String()) {
		var entry struct {
			Message string `json:"msg"`
			Issue   string `json:"issue"`
			Key     string `json:"key"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == "legion alert" && entry.Issue == issue {
			keys = append(keys, entry.Key)
		}
	}
	return keys
}

func (r *noticeShutdownRig) raise(p *shutdownProcess, issue, pod string) {
	r.t.Helper()
	if err := p.input.Encode(shutdownVolume(issue, pod)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *noticeShutdownRig) controllerCanary(when string) {
	r.t.Helper()
	canary := "controller subscription control " + when + " notice shutdown"
	topic := notify.RoleTopicPrefix + r.agents.controllerRole()
	payload := map[string]string{"kind": "shutdown-fixture-canary"}
	if got, err := notify.New(r.listener.url, "").Publish(r.t.Context(), topic, canary, payload, "shutdown-control-"+when); err != nil || got != r.controller.session {
		r.t.Fatalf("Envoy's controller subscription control = %q, %v; want %s", got, err, r.controller.session)
	}
	r.controller.awaitGivenOnce(canary)
}

func awaitShutdownWords(t *testing.T, recipient *idleRigController, issue string) {
	t.Helper()
	var count int
	testwait.Eventually(t, "the architect's real relay frame for "+issue, func() bool {
		recipient.mu.Lock()
		defer recipient.mu.Unlock()
		count = 0
		for _, frame := range recipient.frames {
			if strings.Contains(frame.Payload, shutdownWords(issue)) || strings.Contains(frame.PayloadSummary, shutdownWords(issue)) {
				count++
			}
		}
		return count != 0
	})
	if count != 1 {
		t.Fatalf("architect got %d frames carrying the original words for %s; want one", count, issue)
	}
}

func (r *noticeShutdownRig) noControllerCopy(issues ...string) {
	r.t.Helper()
	r.controller.mu.Lock()
	defer r.controller.mu.Unlock()
	for _, f := range r.controller.frames {
		for _, issue := range issues {
			if strings.Contains(f.PayloadSummary, issue) || strings.Contains(f.Payload, issue) {
				r.t.Errorf("the controller got a copy for %s: %+v", issue, f)
			}
		}
	}
}

func (r *noticeShutdownRig) requireInFlight(proxy *shutdownProxy, pod string, issues ...string) {
	r.t.Helper()
	testwait.Eventually(r.t, "both raises to commit and at least one to reach the pre-Envoy gate", func() bool {
		inFlight := false
		for _, issue := range issues {
			if r.committed(issue, pod) != 1 || !r.processed(shutdownFactSource, issue) {
				return false
			}
			for _, send := range proxy.observed(issue, false) {
				if !send.accepted.IsZero() {
					r.t.Fatalf("%s was accepted before the signal: %+v", issue, send)
				}
				inFlight = inFlight || !send.returned
			}
		}
		// One sender may serialize both raises. The other committed notice can still be queued.
		return inFlight
	})
}

func TestCommittedNoticesDrainOnSIGTERM(t *testing.T) {
	t.Parallel()
	r := newNoticeShutdownRig(t)
	a, ra := r.issueAndRecipient("First volume warning during deploy")
	b, rb := r.issueAndRecipient("Second filesystem update awaiting delivery")
	issues := []string{a, b}
	proxy := r.front.arm(issues, issues, false)
	socket := takeHeldSocket(t, fmt.Sprintf("127.0.0.1:%d", r.cfg.Port))
	first := bootShutdownProcess(t, r.cfg, socket, r.github)
	for _, key := range issues {
		r.raise(first, key, "shutdown-pod")
	}
	r.requireInFlight(proxy, "shutdown-pod", issues...)
	sent := first.signal(t, syscall.SIGTERM)
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the daemon's serving context to observe SIGTERM", func() bool {
		select {
		case <-first.done:
			t.Fatalf("daemon exited while Envoy was still held: %v", first.result)
		default:
		}
		return logLine(first.log.String(), shutdownServingEnd) != ""
	})
	// Exercise the drain after serving has stopped, not a race with a fast answer to SIGTERM.
	keepHeld := time.NewTimer(200 * time.Millisecond)
	defer keepHeld.Stop()
	select {
	case <-first.done:
		t.Fatalf("daemon exited on SIGTERM before Envoy was allowed to accept either committed notice: %v", first.result)
	case <-keepHeld.C:
	}
	close(proxy.release)
	first.awaitExit(t, sent)
	if first.result != nil {
		t.Fatalf("SIGTERM did not exit cleanly: %v", first.result)
	}
	for i, key := range issues {
		got := proxy.observed(key, true)
		if len(got) != 1 || got[0].accepted.Before(sent) || got[0].accepted.After(first.ended) {
			t.Errorf("real Envoy acceptances for %s = %+v (signal %v, exit %v); want one between SIGTERM and exit", key, got, sent, first.ended)
			continue
		}
		recipient := []*idleRigController{ra, rb}[i]
		if got[0].topic != notify.RoleTopicPrefix+string(r.architectToken(key)) && got[0].session != recipient.session {
			t.Errorf("Envoy accepted %s for topic %q and session %q; want its architect", key, got[0].topic, got[0].session)
		}
		awaitShutdownWords(t, recipient, key)
		if bodies := r.messages(key); len(bodies) != 0 {
			t.Errorf("%s got issue-page messages after a successful drain: %q", key, bodies)
		}
	}
	r.controllerCanary("after")
	r.noControllerCopy(issues...)
}

// Stop the insert statement, not COMMIT. After the child dies and the test unlocks it,
// PostgreSQL can finish that statement but there is no client left to send COMMIT. The trigger
// stands on the table the notice's insert writes: the outbox before the carrier, and the raise's
// identity table where the database has one.
func (r *noticeShutdownRig) holdUncommitted(issue string) (pgx.Tx, int32) {
	r.t.Helper()
	ctx := r.t.Context()
	if _, err := r.pool.Exec(ctx, `create function test_pause_shutdown_notice() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(442912, 1);
			return new;
		end $$;
		create trigger test_pause_shutdown_notice after insert on outbox for each row
		when (new.kind='notice' and new.payload->'volume'->>'podUid'='shutdown-uncommitted')
		execute function test_pause_shutdown_notice()`); err != nil {
		r.t.Fatal(err)
	}
	if r.raisesKept() {
		if _, err := r.pool.Exec(ctx, `create trigger test_pause_shutdown_raise after insert on message_raises for each row
			when (new.kind='notice' and new.issue='`+issue+`')
			execute function test_pause_shutdown_notice()`); err != nil {
			r.t.Fatal(err)
		}
	}
	lock, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	var holder int32
	if _, err := lock.Exec(ctx, `select pg_advisory_xact_lock(442912, 1)`); err != nil {
		_ = lock.Rollback(ctx)
		r.t.Fatal(err)
	}
	if err := lock.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holder); err != nil {
		_ = lock.Rollback(ctx)
		r.t.Fatal(err)
	}
	return lock, holder
}

func TestSIGKILLRecoversOnlyUnsettledCommittedNoticeIdentities(t *testing.T) {
	t.Parallel()
	r := newNoticeShutdownRig(t)
	settled, existing := r.issueAndRecipient("Completed relay before the stop")
	a, _ := r.issueAndRecipient("Unforwarded volume report")
	b, _ := r.issueAndRecipient("Pending filesystem warning")
	uncommitted, _ := r.issueAndRecipient("Transaction still writing")
	issues := []string{settled, a, b, uncommitted}
	held := []string{a, b}
	firstProxy := r.front.arm(issues, nil, false)
	socket := takeHeldSocket(t, fmt.Sprintf("127.0.0.1:%d", r.cfg.Port))
	first := bootShutdownProcess(t, r.cfg, socket, r.github, held...)
	r.raise(first, settled, "shutdown-pod")
	awaitShutdownWords(t, existing, settled)
	testwait.Eventually(t, "the delivered control to settle before SIGKILL", func() bool {
		rows, _ := r.standingNotices(settled)
		return rows == 0 && r.committed(settled, "shutdown-pod") == 1 && r.processed(shutdownFactSource, settled) && len(firstProxy.observed(settled, true)) == 1
	})
	for _, key := range held {
		r.raise(first, key, "shutdown-pod")
		testwait.Eventually(t, "the committed notice of "+key+" to reach the pre-attempt hold", func() bool {
			return heldBeforeAttempt(first, key) && r.committed(key, "shutdown-pod") == 1 && r.processed(shutdownFactSource, key)
		})
	}
	lock, holder := r.holdUncommitted(uncommitted)
	defer func() { _ = lock.Rollback(t.Context()) }()
	r.raise(first, uncommitted, "shutdown-uncommitted")
	testwait.Eventually(t, "the third notice's write to wait on its pre-commit lock", func() bool {
		var blocked bool
		if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from pg_stat_activity
			where datname=current_database() and $1::int=any(pg_blocking_pids(pid))
			and (query ilike '%insert into outbox%' or query ilike '%insert into message_raises%'))`, holder).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked
	})
	if r.committed(uncommitted, "shutdown-uncommitted") != 0 || r.processed(shutdownFactSource, uncommitted) || len(firstProxy.observed(uncommitted, false)) != 0 {
		t.Fatal("the held transaction became visible outside its connection before COMMIT")
	}
	for _, key := range held {
		if got := firstProxy.observed(key, false); len(got) != 0 {
			t.Fatalf("before SIGKILL, %s already tried to publish: %+v; want a committed but unattempted raise", key, got)
		}
	}
	r.noControllerCopy(issues...)
	first.kill(t)
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Read the persisted words before replacement; otherwise a fast replay can empty the table.
	for _, key := range []string{a, b} {
		if rows, words := r.standingNotices(key); words != 0 {
			t.Errorf("after SIGKILL %s has %d of %d durable records containing the original words; want zero", key, words, rows)
		}
	}
	proxy := r.front.arm(issues, nil, false)
	second := bootShutdownProcess(t, r.cfg, socket, r.github)
	r.awaitSettled(held...)
	alertKeys := map[string]string{}
	for _, key := range issues {
		if got := proxy.observed(key, true); len(got) != 0 {
			t.Errorf("the replacement got Envoy to accept the original words for %s %d times; want none after SIGKILL", key, len(got))
		}
		want := 0
		if key == a || key == b {
			want = 1
		}
		bodies := r.messages(key)
		if len(bodies) != want || (want == 1 && (!strings.Contains(bodies[0], "volume-near-full") || strings.Contains(bodies[0], shutdownWords(key)))) {
			t.Errorf("issue-page messages for %s after restart = %q; want %d loss reports and no original words", key, bodies, want)
		}
		alerts := shutdownAlertKeys(second, key)
		for _, alertKey := range alerts {
			if alertKey == "" {
				t.Errorf("the alert for %s has no stable key", key)
			} else if prior, ok := alertKeys[alertKey]; ok && prior != key {
				t.Errorf("the alert key %q was reused for both %s and %s", alertKey, prior, key)
			}
			alertKeys[alertKey] = key
		}
		if len(alerts) != want {
			t.Errorf("alert-route entries for %s after restart = %d; want %d", key, len(alerts), want)
		}
	}
	if r.committed(uncommitted, "shutdown-uncommitted") != 0 || r.processed(shutdownFactSource, uncommitted) || len(proxy.observed(uncommitted, false)) != 0 {
		t.Error("restart treated the rolled-back transaction as a committed raise")
	}
	r.controllerCanary("after")
	r.noControllerCopy(issues...)
}

func TestSIGKILLAfterEnvoyTakesNoticeBeforeDaemonReadsAnswer(t *testing.T) {
	t.Parallel()
	r := newNoticeShutdownRig(t)
	issue, recipient := r.issueAndRecipient("Envoy stores an unanswered volume notice")
	issues := []string{issue}
	gate := r.front.arm(issues, issues, true)
	socket := takeHeldSocket(t, fmt.Sprintf("127.0.0.1:%d", r.cfg.Port))
	first := bootShutdownProcess(t, r.cfg, socket, r.github)
	r.raise(first, issue, "shutdown-pod")
	awaitShutdownWords(t, recipient, issue)
	testwait.Eventually(t, "Envoy's actual successful response to wait unread in the proxy", func() bool {
		sends := gate.observed(issue, true)
		rows, _ := r.standingNotices(issue)
		return len(sends) != 0 && !sends[len(sends)-1].returned && rows == 1 &&
			r.committed(issue, "shutdown-pod") == 1 && r.processed(shutdownFactSource, issue)
	})
	// Release is never closed. The first daemon cannot have read the publish response.
	first.kill(t)
	if rows, words := r.standingNotices(issue); words != 0 {
		t.Errorf("after SIGKILL behind an unread Envoy answer, %d of %d durable records still contain the words; want zero", words, rows)
	}
	proxy := r.front.arm(issues, nil, false)
	second := bootShutdownProcess(t, r.cfg, socket, r.github)
	r.awaitSettled(issue)
	if sent := proxy.observed(issue, false); len(sent) != 0 {
		t.Errorf("the replacement tried to send the already-taken words %d times; want no replay", len(sent))
	}
	if messages, alerts := r.messages(issue), shutdownAlertKeys(second, issue); len(messages) != 0 || len(alerts) != 0 {
		t.Errorf("the notice Envoy already took got false loss reports: issue=%q alert keys=%v", messages, alerts)
	}
	r.controllerCanary("after")
	r.noControllerCopy(issue)
}

// heldBeforeAttempt is whether the child's hold has kept a notice of issue from its first attempt
// (shutdownHeld): the notice committed, and nothing has tried to publish it.
func heldBeforeAttempt(p *shutdownProcess, issue string) bool {
	for line := range strings.Lines(p.log.String()) {
		var entry struct {
			Message  string `json:"msg"`
			Issue    string `json:"issue"`
			Attempts int    `json:"attempts"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == shutdownHeld && entry.Issue == issue && entry.Attempts == 0 {
			return true
		}
	}
	return false
}
