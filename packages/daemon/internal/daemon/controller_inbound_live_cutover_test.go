//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const cutoverOldListenerEnv = "CONTROLLER_INBOUND_CUTOVER_OLD_LISTENER"

func init() {
	controllerInboundScenarios["cutover"] = testControllerInboundLiveCutover
}

func testControllerInboundLiveCutover(t *testing.T) {
	old := os.Getenv(cutoverOldListenerEnv)
	if old == "" {
		t.Fatalf("%s must name the pre-origin listener built from 43098de1", cutoverOldListenerEnv)
	}
	// Keep the URL in the daemon's proofs and the panes' environment fixed across the listener
	// replacement. Both processes use the same JetStream; only one may drain it at a time.
	var target atomic.Pointer[httputil.ReverseProxy]
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		p := target.Load()
		if p == nil {
			http.Error(w, "listener is starting", http.StatusServiceUnavailable)
			return
		}
		p.ServeHTTP(w, req)
	}))
	t.Cleanup(front.Close)
	pointAt := func(listenerURL string) {
		upstream, err := url.Parse(listenerURL)
		if err != nil {
			t.Fatal(err)
		}
		target.Store(httputil.NewSingleHostReverseProxy(upstream))
	}
	broker := sharedScratchBroker()
	issuer, identity := firstMessageIdentity(t)
	opts := rigOptions{script: controllerInboundScript, model: rigModelStandin, project: "CUTOVER", dispatch: true,
		listenerBinary: old, checkoutListenerGrant: true,
		dispatchEnv: []string{"DISPATCH_IDENTITY=cookie", "DISPATCH_DEV_SIGNIN=1", "DISPATCH_INSECURE_COOKIE=1",
			"ENVOY_URL=" + front.URL, "ENVOY_ACCOUNT_TOKEN_FILE=" + identity},
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal,
			"ENVOY_PUBLIC_URL=" + front.URL, "ENVOY_AGENT_SECRETS_URL=" + broker.url,
			"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + broker.accountFile},
	}
	r := &controllerInboundRig{rig: startRig(t, opts)}
	if r.listener == nil || r.scratch == nil || os.Getenv("LEGION_E2E_RIG_DISPATCH_BINARY") == "" {
		t.Fatal("the cutover needs real listeners and checkout Dispatch")
	}
	pointAt(r.listenerURL)
	r.person = controllerInboundSignIn(t, r.scratch.base)
	r.person.request(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Controller cutover"}, http.StatusCreated, nil)
	r.rootIssue = createControllerFeedIssue(t, r, r.cfg.Project, "Hold a slot before returning it", map[string]any{"labels": []string{"legion"}, "repo": liveRepo})
	patchControllerFeedIssue(t, r, r.rootIssue, "status", "in_progress")
	r.architect = r.token(r.rootIssue, claim.RoleArchitect)
	r.seed(rigSeed{issue: r.rootIssue, phase: phase.Admitted, role: claim.RoleArchitect, task: "Acknowledge the cutover fixture."})
	r.controller = claim.ControllerToken(r.project)
	r.cfg.DispatchURL, r.cfg.DispatchTokenFile, r.cfg.DispatchTokenBroker = r.scratch.base, r.rt.dispatchTokenFile, true
	r.cfg.EnvoyURL, r.rt.envoyURL = front.URL, front.URL
	r.cfg.ControllerLaunch, r.cfg.ControllerP0 = config.ControllerLaunchDaemon, false
	r.cfg.AdmissionCap = 2
	r.cfg.ControllerWakeInterval = 60 * time.Second
	serveFirstMessageGitHub(t, r.rig, r.rootIssue, firstMessageLiveRepository)
	r.boot()
	r.controllerSession()
	architect := r.inboundRoleSession(r.architect)
	r.awaitInboundIdle(r.controller)
	requireControllerFeedPublication(t, r, r.cfg.Project)

	cutoverBoardWakes(t, r, architect)
	cutoverQueuedTick(t, r)
	// The restart build does not have origin stamps or a withdrawal route. The assertions
	// above must fail on what it sent, not on a request to a route it never had.
	if t.Failed() {
		return
	}

	checkout := os.Getenv(testenvoy.PinnedListenerEnv)
	if checkout == "" || checkout == old {
		t.Fatal("the stamped part of the cutover needs a separate checkout listener binary")
	}
	credentials := rankCredentials{t: t}
	_, daemonProof := credentials.scoped(r.cfg.Project)
	predecessor := r.observe(r.controller)
	cutoverStopReading(t, r)
	legacy := cutoverPublish(t, r, daemonProof, predecessor.session, "tick", "Cutover legacy tick, no origin stamp.")
	if legacy.originKey != "" || legacy.originSession != "" {
		t.Fatalf("legacy setup: pre-origin listener stamped %+v", legacy)
	}

	r.listener.Stop(t)
	r.listener = testenvoy.Start(t, checkout, r.nats.url, testenvoy.Options{
		MachineID: r.nats.grants.Machine, NATSSeedFile: r.nats.listenerSeedFile, SessionAge: rigSessionAge, Env: opts.listenerEnv,
	})
	r.listenerURL = r.listener.BaseURL()
	pointAt(r.listenerURL)
	stamped := cutoverPublish(t, r, daemonProof, predecessor.session, "tick", "Cutover stamped retired tick.")
	stalled := cutoverPublish(t, r, daemonProof, predecessor.session, "tree-stalled", "Cutover unwithdrawn stalled tree.")
	shared := cutoverPublish(t, r, nil, predecessor.session, "tick", "Cutover tick sent under the shared bearer.")
	if shared.originSession != "" {
		t.Fatalf("shared bearer setup: the listener attributed %s to session %q", shared.key, shared.originSession)
	}
	for _, notice := range []cutoverPublication{stamped, stalled} {
		if notice.originKey != notice.key || notice.originSession != dispatch.DaemonSession(r.cfg.Project) || notice.sourceSession != "" {
			t.Fatalf("ingress: %s's forward has key=%q origin=(%q, %q) sender=%q; want the original key and broker-proven daemon, with no sender in the body", notice.marker, notice.dedupeKey, notice.originKey, notice.originSession, notice.sourceSession)
		}
	}
	_, agentProof := credentials.mint(ciphertest.Introspection{
		Session: "cutover-addressed-sender", Person: controllerInboundPerson,
		ProjectScope: "named", Projects: []string{r.cfg.Project},
	})
	direct := cutoverSend(t, r, agentProof, predecessor.session, "Cutover addressed message with no sending session.")
	if direct.sourceSession != "" || direct.originSession == dispatch.DaemonSession(r.cfg.Project) {
		t.Fatalf("direct setup: expected a broker-proven addressed envelope with no source session, got %+v", direct)
	}

	cutoverSuspendAndForget(t, r, predecessor.session, true)
	for _, frame := range []cutoverFrame{legacy.cutoverFrame, stamped.cutoverFrame, stalled.cutoverFrame, shared.cutoverFrame, direct} {
		for _, input := range predecessor.snapshot(t) {
			if input.EventID == frame.eventID {
				t.Fatalf("unread setup: predecessor %s took %s before takeover", predecessor.session, frame.marker)
			}
		}
	}
	r.d.stop()
	// These rows describe publications by the older producer, not queued work. Restore them
	// while the daemon is stopped so only its upgrade pass decides which keys to withdraw.
	for _, notice := range []cutoverPublication{legacy, stamped, stalled, shared} {
		if err := store.RetainControllerNotice(t.Context(), r.st.Pool(), r.cfg.Project, notice.rowID, r.cfg.Project, notice.payload, notice.at); err != nil {
			t.Fatalf("restore publication %q: %v", notice.key, err)
		}
	}
	marked := func(ctx context.Context) (bool, error) {
		var found bool
		err := r.st.Pool().QueryRow(ctx, `select exists(select 1 from processed_events
			where source = 'controller-notice-withdrawn' and event_id = $1)`, stamped.key).Scan(&found)
		return found, err
	}
	r.bootWith(func(o *overrides) {
		o.listenerTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			req = req.Clone(req.Context())
			daemonProof(req)
			if req.URL.Path == "/v1/messages/withdraw" {
				if found, err := marked(req.Context()); err != nil || found {
					t.Errorf("published-tick: marked = %t, %v before the listener answered", found, err)
				}
			}
			return http.DefaultTransport.RoundTrip(req)
		})
		o.beforeServingLatched = func(ctx context.Context) {
			if found, err := marked(ctx); err != nil || !found {
				t.Errorf("published-tick: marked = %t, %v as boot made the API ready", found, err)
			}
		}
	})
	// Boot health follows the first withdrawal pass even if no keys were withdrawn. Do not
	// wait for a withdrawal mark here: the omit-withdrawal control must actually take the role.
	cutoverAwaitUnclaimed(t, r, predecessor.session)
	successor := cutoverStartSuccessor(t, r, predecessor.session)
	positives := []cutoverFrame{legacy.cutoverFrame, stalled.cutoverFrame, shared.cutoverFrame, direct}
	for _, frame := range positives {
		cutoverAwaitModel(t, r, successor, frame.eventID, frame.marker)
	}
	cutoverAwaitWithdrawal(t, r, successor, stamped)
	for _, notice := range []cutoverPublication{legacy, stamped, shared} {
		var withdrawn bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from processed_events where source = 'controller-notice-withdrawn' and event_id = $1)`, notice.key).Scan(&withdrawn); err != nil || !withdrawn {
			t.Fatalf("withdrawal of %q was not recorded: %v", notice.key, err)
		}
	}
	// Check the kept copies of the deliverable notices. A withdrawn notice can end at
	// takeover before it ever reaches the kept lane; its report above proves that path.
	kept := r.nats.storedOn("notifications.envoy.kept.role." + string(r.controller))
	for _, notice := range []cutoverPublication{legacy, stalled, shared} {
		copy := cutoverFindFrame(t, kept, func(frame cutoverFrame) bool { return frame.eventID == notice.eventID })
		if copy.dedupeKey == "" || copy.dedupeKey == notice.dedupeKey || copy.dedupeKey == notice.key || copy.originKey != notice.originKey || copy.originSession != notice.originSession {
			t.Errorf("takeover: %s did not get a distinct kept key with the same origin: %+v", notice.marker, copy)
		}
	}
	r.awaitInboundIdle(r.controller)
	for _, positive := range positives {
		count := 0
		for _, input := range successor.snapshot(t) {
			if input.Card && input.EventID == positive.eventID {
				count++
			}
		}
		if count != 1 {
			t.Errorf("takeover: %s appeared in %s's transcript %d times, want once", positive.marker, successor.session, count)
		}
	}
	if frame := cutoverFindFrame(t, r.storedFor(successor.session), func(frame cutoverFrame) bool { return frame.eventID == stamped.eventID }); frame.eventID != "" {
		t.Errorf("published-tick: withdrawn notice %q also reached successor %s's inbox", stamped.key, successor.session)
	}
}

func cutoverBoardWakes(t *testing.T, r *controllerInboundRig, architect string) {
	t.Helper()
	observer := r.observe(r.controller)
	triage := createControllerFeedIssue(t, r, r.cfg.Project, "A session labels this triage issue", nil)
	todo := createControllerFeedIssue(t, r, r.cfg.Project, "This todo has no Legion label", nil)
	patch := func(client controllerInboundClient, key string, body map[string]any, want string) {
		t.Helper()
		var changed scratchIssue
		client.request(t, http.MethodPatch, "/api/v2/issues/"+key, body, http.StatusOK, &changed)
		if changed.Status != want || changed.LastSeq <= 0 {
			t.Fatalf("Dispatch write of %s returned status=%q sequence=%d, want %s with a sequence", key, changed.Status, changed.LastSeq, want)
		}
		r.await("the daemon to apply Dispatch's write of "+key, paneReady, func() bool {
			var status string
			var seq int64
			err := r.st.Pool().QueryRow(t.Context(), `select status, dispatch_seq from dispatch_issues where key = $1`, key).Scan(&status, &seq)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			return err == nil && status == want && seq >= changed.LastSeq
		})
	}
	patch(r.agent(architect), triage, map[string]any{"labels": []string{"legion"}}, "triage")
	patch(r.person, todo, map[string]any{"status": "todo"}, "todo")
	// The old todo producer delays its publication by 30 seconds. Wait for an applied
	// interval tick after that due time, not for a quiet wall-clock interval in the inbox.
	var after time.Time
	if err := r.st.Pool().QueryRow(t.Context(), `select clock_timestamp() + interval '30 seconds'`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	var slot bool
	if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from slots where issue = $1)`, r.rootIssue).Scan(&slot); err != nil || !slot {
		t.Fatalf("slot-free setup: %s held no slot before it moved: %v", r.rootIssue, err)
	}
	patch(r.person, r.rootIssue, map[string]any{"status": "backlog"}, "backlog")
	r.await("the slot to be released without replacement", paneReady, func() bool {
		var slots int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from slots
			join issues on issues.key = slots.issue where issues.project = $1`, r.cfg.Project).Scan(&slots); err != nil {
			t.Fatal(err)
		}
		return slots == 0
	})
	r.await("an interval tick to commit after the board writes and the old todo due time", paneReady, func() bool {
		var tick bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from processed_events
			where source = 'controller' and processed_at >= $2 and
			(event_id like 'controller-tick:' || $1 || ':%' or event_id like 'reconcile-tick:' || $1 || ':%'))`, r.cfg.Project, after).Scan(&tick); err != nil {
			t.Fatal(err)
		}
		return tick
	})
	r.await("the old-shape board notice rows to finish if they were queued", paneReady, func() bool {
		var pending bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from outbox where kind = 'controller_notice'
			and issue = any($1) and payload->>'kind' in ('tick', 'triage', 'todo', 'slot-free'))`, []string{r.cfg.Project, r.rootIssue, triage, todo}).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return !pending
	})
	fence := cutoverSend(t, r, nil, observer.session, "Cutover board fence after the interval and outbox settled.")
	cutoverAwaitModel(t, r, observer, fence.eventID, fence.marker)
	for _, wake := range []struct{ kind, issue string }{{"triage", triage}, {"todo", todo}, {"slot-free", r.rootIssue}, {"tick", r.cfg.Project}} {
		copies := make(map[string]bool)
		for _, notice := range r.noticesFor(observer.session, wake.kind) {
			event := rigEventID(notice.data)
			input := observer.await(t, func(input controllerInboundInput) bool {
				return input.Card && input.EventID == event && (input.StartedTurn || r.standin.turnsHolding(event) > 0)
			})
			copies[event] = true
			t.Errorf("board-%s: notice %s reached controller model input: %q", wake.kind, event, input.Text)
		}
		for _, input := range observer.snapshot(t) {
			if input.Card && !copies[input.EventID] && strings.Contains(input.Text, wake.kind+" on "+wake.issue) {
				t.Errorf("board-%s: controller transcript has a wake without a matching inbox frame: %q", wake.kind, input.Text)
			}
		}
	}
	if got := r.controllerSession(); got != observer.session {
		t.Fatalf("board fence: controller changed from %s to %s", observer.session, got)
	}
	t.Logf("board setup settled for %s: triage %s, todo %s, release of %s, committed interval tick", observer.session, triage, todo, r.rootIssue)
}

func cutoverQueuedTick(t *testing.T, r *controllerInboundRig) {
	t.Helper()
	previous := r.controllerSession()
	cutoverSuspendAndForget(t, r, previous, false)
	at := time.Now().Truncate(time.Microsecond)
	row, err := record.NewOutboxRow(r.cfg.Project, record.ControllerNotice{Kind: "tick", Reason: "Cutover queued old tick."}, at)
	if err != nil {
		t.Fatal(err)
	}
	row.CreatedAt = at
	var id int64
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil || id == 0 {
		t.Fatalf("queue historical controller_notice: id=%d, error=%v", id, err)
	}
	key := record.OutboxPublishKey(id, at)
	var waiting bool
	r.await("the old tick to finish or enter the no-holder retry", paneReady, func() bool {
		var lastError string
		err := r.st.Pool().QueryRow(t.Context(), `select coalesce(last_error, '') from outbox where id = $1`, id).Scan(&lastError)
		if errors.Is(err, pgx.ErrNoRows) {
			return true
		}
		if err != nil {
			t.Fatal(err)
		}
		waiting = strings.Contains(lastError, "waits for a controller to register") ||
			strings.Contains(lastError, "waits for controller session")
		return waiting
	})
	cutoverAwaitUnclaimed(t, r, "")
	successor := cutoverStartSuccessor(t, r, previous)
	if waiting {
		// The converter control must show the old row actually reaching a new model, not
		// merely take a failure because a retry happened while the role was absent.
		frame := cutoverAwaitStored(t, r, successor.session, func(frame cutoverFrame) bool { return strings.Contains(frame.payload, key) })
		cutoverAwaitModel(t, r, successor, frame.eventID, "Cutover queued old tick.")
		t.Errorf("queued-tick: row %d waited without a holder, then reached %s's model instead of finishing unsent", id, successor.session)
		return
	}
	_, retained, err := store.PublishedControllerNotice(t.Context(), r.st.Pool(), r.cfg.Project, id, key, time.Now())
	if err != nil || retained {
		t.Fatalf("queued-tick: row %d did not finish unsent with the role unclaimed (retained=%t): %v", id, retained, err)
	}
	t.Logf("queued-tick: row %d finished while the role had no holder and left no published notice", id)
	fence := cutoverSend(t, r, nil, successor.session, "Cutover fence after the queued tick finished unsent.")
	cutoverAwaitModel(t, r, successor, fence.eventID, fence.marker)
	if frame := cutoverFindFrame(t, r.storedFor(successor.session), func(frame cutoverFrame) bool { return strings.Contains(frame.payload, key) }); frame.eventID != "" {
		t.Errorf("queued-tick: finished row %d nevertheless reached successor %s", id, successor.session)
	}
}

// A takeover can replace the known gone predecessor before the role reaper erases its claim.
// The queued-row scenario instead requires an empty claim so it can prove both old and new
// daemons reached their respective unsent outcomes before a holder existed.
func cutoverAwaitUnclaimed(t *testing.T, r *controllerInboundRig, gone string) {
	t.Helper()
	r.await("the suspended controller's role to have no live holder", paneReady, func() bool {
		held, found := r.heldClaim(r.controller)
		holder, state, err := r.roleHolder(r.controller)
		available := holder == "" && state == "" || gone != "" && holder == gone && state == "gone"
		return found && held.State == string(supervise.StateSuspended) && !held.SuspensionHeld && available && err == nil
	})
}

func cutoverSuspendAndForget(t *testing.T, r *controllerInboundRig, previous string, takingOver bool) {
	t.Helper()
	controllerFeedOperator(t, r, "suspend", nil)
	var gone string
	if takingOver {
		gone = previous
	}
	cutoverAwaitUnclaimed(t, r, gone)
	controllerFeedOperator(t, r, "forget-session", map[string]string{"session": previous})
	if held, found := r.heldClaim(r.controller); !found || held.State != string(supervise.StateSuspended) || held.Session != "" {
		t.Fatalf("forgotten controller %s did not leave a suspended claim with no session: %+v", previous, held)
	}
}

func cutoverStartSuccessor(t *testing.T, r *controllerInboundRig, previous string) controllerInboundObserver {
	t.Helper()
	// The operator already forgot the previous session. Resume starts a new one now
	// rather than waiting for two keeper sweeps after retiring the claim.
	controllerFeedOperator(t, r, "resume", nil)
	var successor string
	r.await("a new controller to claim the role after "+previous, paneReady, func() bool {
		holder, state, err := r.roleHolder(r.controller)
		successor = holder
		return err == nil && holder != "" && holder != previous && state == notify.StateLive
	})
	r.awaitInboundIdle(r.controller)
	observer := r.observe(r.controller)
	if observer.session != successor {
		t.Fatalf("controller claimed as %s, transcript belongs to %s", successor, observer.session)
	}
	return observer
}

func cutoverStopReading(t *testing.T, r *controllerInboundRig) {
	t.Helper()
	r.awaitInboundIdle(r.controller)
	pane := r.rt.current(r.controller)
	if pane == nil || !pane.running() {
		t.Fatal("unread setup: no running controller pane")
	}
	pid := rigChildRunning(pane.pid, r.omp)
	if pid == 0 {
		t.Fatal("unread setup: no Oh My Pi process in the running pane")
	}
	started, _, err := startTicks(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if current, _, _ := startTicks(pid); current == started {
			_ = syscall.Kill(pid, syscall.SIGCONT)
		}
	})
}

type cutoverFrame struct {
	eventID, dedupeKey, originKey, originSession, sourceSession, payload, marker string
}

type cutoverPublication struct {
	cutoverFrame
	key     string
	rowID   int64
	at      time.Time
	payload []byte
}

func cutoverFindFrame(t *testing.T, messages []storedMessage, match func(cutoverFrame) bool) cutoverFrame {
	t.Helper()
	for _, message := range messages {
		var envelope struct {
			EventID       string `json:"event_id"`
			DedupeKey     string `json:"dedupe_key"`
			OriginKey     string `json:"origin_key"`
			OriginSession string `json:"origin_session"`
			SourceSession string `json:"source_session"`
			Payload       string `json:"payload"`
			Summary       string `json:"payload_summary"`
		}
		if err := json.Unmarshal(message.data, &envelope); err != nil {
			t.Fatalf("decode stored envelope at sequence %d: %v", message.seq, err)
		}
		f := cutoverFrame{envelope.EventID, envelope.DedupeKey, envelope.OriginKey, envelope.OriginSession, envelope.SourceSession, envelope.Payload, envelope.Summary}
		if match(f) {
			return f
		}
	}
	return cutoverFrame{}
}

func cutoverAwaitStored(t *testing.T, r *controllerInboundRig, session string, match func(cutoverFrame) bool) cutoverFrame {
	t.Helper()
	var stored cutoverFrame
	r.await("the listener to store the requested envelope in "+session+"'s inbox", paneReady, func() bool {
		stored = cutoverFindFrame(t, r.storedFor(session), match)
		return stored.eventID != ""
	})
	return stored
}

func cutoverPublish(t *testing.T, r *controllerInboundRig, present func(*http.Request), holder, kind, marker string) cutoverPublication {
	t.Helper()
	var id int64
	if err := r.st.Pool().QueryRow(t.Context(), `select nextval(pg_get_serial_sequence('outbox', 'id'))`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Truncate(time.Microsecond)
	key := record.OutboxPublishKey(id, at)
	class, ok := record.ControllerNoticeClass(record.NoticeKind(kind))
	if !ok || class == record.ClassAlert {
		t.Fatalf("%s has no controller notice wire class", kind)
	}
	payload, err := json.Marshal(markedNotice{Notice: record.Notice{Kind: record.NoticeKind(kind), Reason: marker}, Origin: "daemon", Class: class, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	text := string(payload)
	cutoverPost(t, r, "/v1/messages/publish", present, listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{Message: marker, Payload: &text, DedupeKey: key, Handoff: new(false)},
		Topic:       notify.RoleTopicPrefix + string(r.controller), Keep: new(false),
	})
	stored := cutoverAwaitStored(t, r, holder, func(frame cutoverFrame) bool { return frame.marker == marker })
	if stored.dedupeKey == "" || stored.dedupeKey == key {
		t.Fatalf("publication %q did not reach the predecessor as a role forward: %+v", key, stored)
	}
	return cutoverPublication{cutoverFrame: stored, key: key, rowID: id, at: at, payload: payload}
}

func cutoverSend(t *testing.T, r *controllerInboundRig, present func(*http.Request), session, marker string) cutoverFrame {
	t.Helper()
	cutoverPost(t, r, "/v1/messages/send", present, listenerwire.SendRequest{
		TargetSession: session, MessageBody: listenerwire.MessageBody{Message: marker, Handoff: new(false)},
	})
	return cutoverAwaitStored(t, r, session, func(frame cutoverFrame) bool { return frame.marker == marker })
}

func cutoverPost(t *testing.T, r *controllerInboundRig, route string, present func(*http.Request), body any) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.cfg.EnvoyURL+route, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if present == nil {
		req.Header.Set("Authorization", "Bearer "+r.listenerToken)
	} else {
		present(req)
	}
	res, err := rigListenerClient.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", route, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read %s response: %v", route, err)
	}
	// A paused pane cannot confirm a message. The listener's stored forward, not a
	// positive HTTP receipt, is the next assertion in both publish and send.
	var refusal struct{ Reason string }
	_ = json.Unmarshal(raw, &refusal)
	if res.StatusCode != http.StatusOK && !(res.StatusCode == http.StatusGatewayTimeout && refusal.Reason == notify.ReasonReceiptTimeout) {
		t.Fatalf("%s answered %d: %s", route, res.StatusCode, raw)
	}
}

func cutoverAwaitModel(t *testing.T, r *controllerInboundRig, observer controllerInboundObserver, event, marker string) {
	t.Helper()
	observer.await(t, func(input controllerInboundInput) bool {
		return input.Card && input.EventID == event && strings.Contains(input.Text, marker) &&
			(input.StartedTurn || r.standin.turnsHolding(event) > 0)
	})
}

func cutoverAwaitWithdrawal(t *testing.T, r *controllerInboundRig, observer controllerInboundObserver, stamped cutoverPublication) {
	t.Helper()
	reports := "notifications.legion." + r.cfg.Project + ".reports"
	var delivered bool
	var returned int
	var reportSeq uint64
	if !testwait.Holds(paneReady, 250*time.Millisecond, func() bool {
		delivered = r.standin.turnsHolding(stamped.marker) > 0
		returned = 0
		for _, stored := range r.nats.storedOn(reports) {
			var letter struct {
				SourceEventID   string `json:"source_event_id"`
				SourceDedupeKey string `json:"source_dedupe_key"`
				DedupeKey       string `json:"dedupe_key"`
			}
			if err := json.Unmarshal(stored.data, &letter); err != nil {
				t.Fatal(err)
			}
			if letter.SourceEventID != stamped.eventID || !strings.HasPrefix(letter.DedupeKey, "envoy.dead-letter.") {
				continue
			}
			if letter.SourceDedupeKey != stamped.key || !strings.HasPrefix(letter.DedupeKey, "envoy.dead-letter.withdrawn.") {
				t.Fatalf("published-tick: incorrect withdrawal report for %s: %+v", stamped.eventID, letter)
			}
			returned++
			reportSeq = stored.seq
		}
		return delivered || returned > 0
	}) {
		t.Fatalf("published-tick: no model delivery or withdrawal report for original key %q on %s", stamped.key, reports)
	}
	if delivered {
		t.Fatalf("published-tick: retired publication %q reached successor %s's model", stamped.key, observer.session)
	}
	if returned != 1 {
		t.Fatalf("published-tick: original publication %q produced %d withdrawal reports, want one", stamped.key, returned)
	}
	// The harness's ordered stream reader proves storage, not receipt by the daemon.
	// Find the durable that consumes this project's report subject and read its ack floor.
	stream, err := r.nats.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	r.await("the daemon to acknowledge the withdrawal report for "+stamped.key, paneReady, func() bool {
		listed := stream.ListConsumers(t.Context())
		var acknowledged bool
		for consumer := range listed.Info() {
			cfg := consumer.Config
			if cfg.Durable != "" && cfg.AckPolicy == jetstream.AckExplicitPolicy &&
				(cfg.FilterSubject == reports || slices.Contains(cfg.FilterSubjects, reports)) {
				acknowledged = acknowledged || consumer.AckFloor.Stream >= reportSeq
			}
		}
		if err := listed.Err(); err != nil {
			t.Fatal(err)
		}
		return acknowledged
	})
	t.Logf("published-tick: daemon acknowledged report at stream sequence %d for original key %q", reportSeq, stamped.key)
}
