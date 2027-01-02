package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type storedRegistration struct {
	absent           bool
	clientInstanceID string
	lastSeen         time.Time
}

type askedRoute struct {
	method, path, query, bearer string
	requests                    int
}

type listenerRecording struct {
	read, delete askedRoute
	entryRemoved bool
}

type listenerRecorder struct {
	mu       sync.Mutex
	held     storedRegistration
	recorded listenerRecording

	relaunched       *storedRegistration
	readStatus       int
	heldRead         chan struct{}
	arrived, settled chan struct{}
}

func (l *listenerRecorder) server(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(l.serveHTTP))
	t.Cleanup(server.Close)
	return server
}

func (l *listenerRecorder) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/legion/") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	l.mu.Lock()
	asked := &l.recorded.read
	if r.Method == http.MethodDelete {
		asked = &l.recorded.delete
	}
	asked.method, asked.path, asked.query, asked.bearer = r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
	asked.requests++
	if l.arrived != nil && l.recorded.read.requests+l.recorded.delete.requests == 1 {
		close(l.arrived)
	}
	if r.Method != http.MethodDelete {
		l.mu.Unlock()
		l.answerRead(w, r)
		return
	}
	defer l.mu.Unlock()
	l.answerDelete(w, r)
	if l.settled != nil && l.recorded.delete.requests == 1 {
		close(l.settled)
	}
}

func (l *listenerRecorder) snapshot() listenerRecording {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.recorded
}

func (l *listenerRecorder) answerRead(w http.ResponseWriter, r *http.Request) {
	if l.heldRead != nil {
		select {
		case <-l.heldRead:
		case <-r.Context().Done():
			return
		}
	}
	if l.readStatus != 0 {
		w.WriteHeader(l.readStatus)
		_, _ = io.WriteString(w, `{"error":"the session registry did not answer"}`)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	defer func() {
		if l.relaunched != nil {
			l.held = *l.relaunched
		}
	}()
	session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
	if l.held.absent {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":"no live session %s"}`, session)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if l.held.clientInstanceID == "" {
		_, _ = fmt.Fprintf(w, `{"session_id":%q,"last_seen":%d}`, session, l.held.lastSeen.UnixMilli())
		return
	}
	_, _ = fmt.Fprintf(w, `{"session_id":%q,"client_instance_id":%q,"last_seen":%d}`,
		session, l.held.clientInstanceID, l.held.lastSeen.UnixMilli())
}

func (l *listenerRecorder) answerDelete(w http.ResponseWriter, r *http.Request) {
	conditions, _ := url.ParseQuery(r.URL.RawQuery)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if named := conditions.Get("client_instance_id"); named != "" && l.held.clientInstanceID != "" && named != l.held.clientInstanceID {
		_, _ = io.WriteString(w, `{"deleted":false,"reason":"the registration belongs to another client instance"}`)
		return
	}
	millis, _ := strconv.ParseInt(conditions.Get("if_not_registered_after"), 10, 64)
	if millis > 0 && l.held.lastSeen.UnixMilli() > millis {
		_, _ = io.WriteString(w, `{"deleted":false,"reason":"the registration was written after the moment the delete belongs to"}`)
		return
	}
	l.recorded.entryRemoved = true
	_, _ = io.WriteString(w, `{"deleted":true}`)
}

func (r listenerRecording) deleteConditions(t *testing.T) url.Values {
	t.Helper()
	conditions, err := url.ParseQuery(r.delete.query)
	if err != nil {
		t.Fatalf("parse the delete's query %q: %v", r.delete.query, err)
	}
	return conditions
}

func bufferedLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, nil))
}

func TestCleanSessionStopDeletesARegistrationWrittenBeforeTheProbesMoment(t *testing.T) {
	t.Parallel()
	listener := &listenerRecorder{
		held:    storedRegistration{clientInstanceID: "inst_dead", lastSeen: time.Now().Add(-500 * time.Millisecond)},
		settled: make(chan struct{}),
	}
	server := listener.server(t)
	var inFlight sessionStopsInFlight
	defer inFlight.wait()
	stop := cleanSessionStop(&inFlight, nil, server.URL, listenerCredential{bearer: "envoy-token"}, quietLogger())

	stop("ses_dead")

	select {
	case <-listener.settled:
	case <-time.After(5 * time.Second):
		t.Fatal("the clean stop never reached the listener's session route")
	}
	if recorded := listener.snapshot(); !recorded.entryRemoved {
		t.Fatalf("the listener kept the registration asked for with %q, want the dead process's last heartbeat deleted rather than taken for a successor's",
			recorded.delete.query)
	}
}

func TestCleanSessionStopNamesTheEntrysInstanceAndTheProbesMoment(t *testing.T) {
	t.Parallel()
	listener := &listenerRecorder{held: storedRegistration{clientInstanceID: "inst_dead", lastSeen: time.Now().Add(-time.Second)}}
	server := listener.server(t)
	var logged bytes.Buffer
	stop := sessionStop{sessions: notify.New(server.URL, "envoy-token"), log: bufferedLogger(&logged)}
	goneAt := time.Now()

	stop.send("ses_dead", goneAt)

	recorded := listener.snapshot()
	if recorded.read.method != http.MethodGet || recorded.read.path != "/v1/registry/ses_dead" || recorded.read.requests != 1 {
		t.Fatalf("the registry was asked %s %s %d times, want one read of the dead session's entry",
			recorded.read.method, recorded.read.path, recorded.read.requests)
	}
	if recorded.delete.method != http.MethodDelete || recorded.delete.path != "/v1/sessions/ses_dead" ||
		recorded.delete.bearer != "Bearer envoy-token" || recorded.delete.requests != 1 {
		t.Fatalf("the listener was asked %s %s with %q %d times, want one DELETE of the session's key with the bearer",
			recorded.delete.method, recorded.delete.path, recorded.delete.bearer, recorded.delete.requests)
	}
	conditions := recorded.deleteConditions(t)
	if got := conditions.Get("client_instance_id"); got != "inst_dead" {
		t.Fatalf("the delete named client instance %q, want the one the registry answered, inst_dead", got)
	}
	if got := conditions.Get("if_not_registered_after"); got != strconv.FormatInt(goneAt.UnixMilli(), 10) {
		t.Fatalf("the delete named the moment %q, want the probe's own, %d", got, goneAt.UnixMilli())
	}
	if !strings.Contains(logged.String(), "the Envoy session of a role whose process is gone was stopped") {
		t.Fatalf("logged %q, want the stop reported done", logged.String())
	}
}

func TestCleanSessionStopReportsARelaunchsRegistrationTheListenerKept(t *testing.T) {
	t.Parallel()
	listener := &listenerRecorder{
		held:       storedRegistration{clientInstanceID: "inst_dead", lastSeen: time.Now().Add(-time.Second)},
		relaunched: &storedRegistration{clientInstanceID: "inst_relaunched", lastSeen: time.Now()},
	}
	server := listener.server(t)
	var logged bytes.Buffer
	stop := sessionStop{sessions: notify.New(server.URL, "envoy-token"), log: bufferedLogger(&logged)}

	stop.send("ses_relaunched", time.Now())

	recorded := listener.snapshot()
	if recorded.entryRemoved {
		t.Fatal("the relaunch's registration was deleted by a stop that belonged to the process it replaced")
	}
	if recorded.delete.requests != 1 {
		t.Fatalf("the listener was asked %d deletes, want the one stop, judged there", recorded.delete.requests)
	}
	if !strings.Contains(logged.String(), "the Envoy listener kept the registration of a dead role's session") {
		t.Fatalf("logged %q, want the kept registration reported", logged.String())
	}
	if strings.Contains(logged.String(), "the Envoy session of a role whose process is gone was stopped") {
		t.Fatalf("logged %q, want no claim that a registration the listener kept was stopped", logged.String())
	}
}

func TestCleanSessionStopKeepsARelaunchThatRegisteredBeforeItsRead(t *testing.T) {
	t.Parallel()
	goneAt := time.Now()
	listener := &listenerRecorder{held: storedRegistration{clientInstanceID: "inst_relaunched", lastSeen: goneAt.Add(2 * time.Second)}}
	server := listener.server(t)
	var logged bytes.Buffer
	stop := sessionStop{sessions: notify.New(server.URL, "envoy-token"), log: bufferedLogger(&logged)}

	stop.send("ses_released", goneAt)

	recorded := listener.snapshot()
	if recorded.entryRemoved {
		t.Fatalf("the relaunch's registration was removed by the delete %q, which belonged to the process before it", recorded.delete.query)
	}
	if recorded.delete.requests != 1 {
		t.Fatalf("the listener was asked %d deletes, want the one stop, judged there", recorded.delete.requests)
	}
	conditions := recorded.deleteConditions(t)
	if got := conditions.Get("client_instance_id"); got != "inst_relaunched" {
		t.Fatalf("the delete named client instance %q, want the one the read answered, inst_relaunched", got)
	}
	if got := conditions.Get("if_not_registered_after"); got != strconv.FormatInt(goneAt.UnixMilli(), 10) {
		t.Fatalf("the delete named the moment %q, want the stop's own, %d", got, goneAt.UnixMilli())
	}
	kept := slices.IndexFunc(strings.Split(logged.String(), "\n"), func(line string) bool {
		return strings.Contains(line, "the Envoy listener kept the registration of a dead role's session") &&
			strings.Contains(line, "the registration was written after the moment the delete belongs to")
	})
	if kept < 0 {
		t.Fatalf("logged %q, want the registration reported kept for being written after the moment", logged.String())
	}
}

func TestCleanSessionStopKeptLineCarriesTheListenersOwnReason(t *testing.T) {
	t.Parallel()
	listener := &listenerRecorder{
		held:       storedRegistration{clientInstanceID: "inst_dead", lastSeen: time.Now().Add(-time.Second)},
		relaunched: &storedRegistration{clientInstanceID: "inst_relaunched", lastSeen: time.Now().Add(-time.Second)},
	}
	server := listener.server(t)
	var logged bytes.Buffer
	stop := sessionStop{sessions: notify.New(server.URL, "envoy-token"), log: bufferedLogger(&logged)}

	stop.send("ses_relaunched", time.Now())

	if !strings.Contains(logged.String(), "the registration belongs to another client instance") {
		t.Fatalf("logged %q, want the listener's own reason for keeping the registration", logged.String())
	}
	if !strings.Contains(logged.String(), "the Envoy listener kept the registration of a dead role's session") {
		t.Fatalf("logged %q, want the kept registration reported as kept", logged.String())
	}
}

func TestCleanSessionStopDeletesOnTheMomentAloneWhenTheEntryNamesNoInstance(t *testing.T) {
	t.Parallel()
	listener := &listenerRecorder{held: storedRegistration{lastSeen: time.Now().Add(-time.Second)}}
	server := listener.server(t)
	var logged bytes.Buffer
	stop := sessionStop{sessions: notify.New(server.URL, "envoy-token"), log: bufferedLogger(&logged)}
	goneAt := time.Now()

	stop.send("ses_old_client", goneAt)

	recorded := listener.snapshot()
	conditions := recorded.deleteConditions(t)
	if _, named := conditions["client_instance_id"]; named {
		t.Fatalf("the delete named client instance %q, want no instance parameter at all for an entry that carries none",
			conditions.Get("client_instance_id"))
	}
	if got := conditions.Get("if_not_registered_after"); got != strconv.FormatInt(goneAt.UnixMilli(), 10) {
		t.Fatalf("the delete named the moment %q, want the probe's own, %d", got, goneAt.UnixMilli())
	}
	if !recorded.entryRemoved {
		t.Fatal("the registration of a process that named no instance was kept, want it deleted on the moment alone")
	}
	if !strings.Contains(logged.String(), "the Envoy session of a role whose process is gone was stopped") {
		t.Fatalf("logged %q, want the stop reported done", logged.String())
	}
}

func TestCleanSessionStopSendsNoDeleteWhenTheListenerHoldsNoRegistration(t *testing.T) {
	t.Parallel()
	listener := &listenerRecorder{held: storedRegistration{absent: true}}
	server := listener.server(t)
	var logged bytes.Buffer
	stop := sessionStop{sessions: notify.New(server.URL, "envoy-token"), log: bufferedLogger(&logged)}

	stop.send("ses_already_gone", time.Now())

	if got := listener.snapshot().delete.requests; got != 0 {
		t.Fatalf("the listener was asked %d deletes, want none for a session it holds no registration of", got)
	}
	if !strings.Contains(logged.String(), "the Envoy listener answered no registration of a dead role's session, so none was stopped") {
		t.Fatalf("logged %q, want the absent registration reported", logged.String())
	}
}

func TestCleanSessionStopSendsNoDeleteWhenTheListenerRefusesTheRead(t *testing.T) {
	t.Parallel()
	listener := &listenerRecorder{readStatus: http.StatusInternalServerError}
	server := listener.server(t)
	var logged bytes.Buffer
	stop := sessionStop{sessions: notify.New(server.URL, "envoy-token"), log: bufferedLogger(&logged)}

	stop.send("ses_dead", time.Now())

	recorded := listener.snapshot()
	if recorded.read.requests != 1 || recorded.delete.requests != 0 {
		t.Fatalf("the listener was asked %d reads and %d deletes, want the one read and no delete at all",
			recorded.read.requests, recorded.delete.requests)
	}
	if !strings.Contains(logged.String(), "the Envoy listener did not answer what a dead role's session registration is") {
		t.Fatalf("logged %q, want the unanswered read reported", logged.String())
	}
}

func TestCleanSessionStopEndsAtItsOwnBudgetWhenTheListenerNeverAnswers(t *testing.T) {
	t.Parallel()
	const budget = 300 * time.Millisecond
	listener := &listenerRecorder{heldRead: make(chan struct{}), arrived: make(chan struct{})}
	server := listener.server(t)
	var logged bytes.Buffer
	stop := sessionStop{sessions: notify.New(server.URL, ""), log: bufferedLogger(&logged), budget: budget}

	began := time.Now()
	stop.send("ses_hung", time.Now())
	took := time.Since(began)

	select {
	case <-listener.arrived:
	default:
		t.Fatal("the stop's read never reached the listener")
	}
	if took < budget || took > budget+3*time.Second {
		t.Fatalf("the stop ended %s after it began, want it ended by its own budget of %s", took, budget)
	}
	recorded := listener.snapshot()
	if recorded.read.requests != 1 || recorded.delete.requests != 0 {
		t.Fatalf("the listener was asked %d reads and %d deletes, want the one read and no delete after a read nobody answered",
			recorded.read.requests, recorded.delete.requests)
	}
	unanswered := slices.ContainsFunc(strings.Split(logged.String(), "\n"), func(line string) bool {
		return strings.Contains(line, "level=WARN") &&
			strings.Contains(line, "the Envoy listener did not answer what a dead role's session registration is")
	})
	if !unanswered {
		t.Fatalf("logged %q, want the unanswered read reported at WARN", logged.String())
	}
}

func TestCleanSessionStopRunsOffTheMachinesDecision(t *testing.T) {
	t.Parallel()
	listener := &listenerRecorder{
		held:     storedRegistration{clientInstanceID: "inst_dead", lastSeen: time.Now().Add(-time.Second)},
		heldRead: make(chan struct{}),
		arrived:  make(chan struct{}),
		settled:  make(chan struct{}),
	}
	server := listener.server(t)
	var inFlight sessionStopsInFlight
	stop := cleanSessionStop(&inFlight, nil, server.URL, listenerCredential{bearer: "envoy-token"}, quietLogger())

	returned := make(chan struct{})
	go func() {
		stop("ses_dead")
		close(returned)
	}()

	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("the clean stop held the machine's decision until the listener answered")
	}
	select {
	case <-listener.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the clean stop never reached the listener")
	}
	close(listener.heldRead)
	inFlight.wait()
	select {
	case <-listener.settled:
	default:
		t.Fatal("the clean stop was counted done before the listener answered its delete")
	}
}

func TestNoCleanSessionStopWithoutAListener(t *testing.T) {
	t.Parallel()
	if stop := cleanSessionStop(&sessionStopsInFlight{}, nil, "", listenerCredential{}, quietLogger()); stop != nil {
		t.Fatal("a daemon with no Envoy listener was given a clean stop to call")
	}
}

func TestCleanSessionStopSentAfterTheFinalWaitBeganStillDeletesTheRegistration(t *testing.T) {
	t.Parallel()
	listener := &listenerRecorder{
		held:     storedRegistration{clientInstanceID: "inst_dead", lastSeen: time.Now().Add(-time.Second)},
		heldRead: make(chan struct{}),
		arrived:  make(chan struct{}),
		settled:  make(chan struct{}),
	}
	server := listener.server(t)
	var inFlight sessionStopsInFlight
	stop := cleanSessionStop(&inFlight, nil, server.URL, listenerCredential{bearer: "envoy-token"}, quietLogger())
	inFlight.wait()

	stop("ses_dead")
	select {
	case <-listener.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the clean stop sent after the final wait began never reached the listener")
	}
	close(listener.heldRead)
	select {
	case <-listener.settled:
	case <-time.After(5 * time.Second):
		t.Fatal("the clean stop sent after the final wait began sent no delete")
	}
	if recorded := listener.snapshot(); !recorded.entryRemoved {
		t.Fatalf("the listener kept the registration asked for with %q, want the ended process's registration deleted",
			recorded.delete.query)
	}
}

func TestSessionStopsInFlightWaitsForEveryStopStartedBeforeTheFinalWait(t *testing.T) {
	t.Parallel()
	var stops sessionStopsInFlight
	if !stops.start() || !stops.start() {
		t.Fatal("a stop started before the final wait was not counted")
	}
	returned := make(chan struct{})
	go func() {
		stops.wait()
		close(returned)
	}()
	awaitFinalWaitBegun(t, &stops)

	stops.end()
	select {
	case <-returned:
		t.Fatal("the final wait returned with a stop it counted still in flight")
	case <-time.After(100 * time.Millisecond):
	}
	stops.end()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("the final wait did not return once every stop it counted had ended")
	}
}

func TestSessionStopsInFlightDoesNotWaitForAStopStartedAfterTheFinalWaitBegan(t *testing.T) {
	t.Parallel()
	var stops sessionStopsInFlight
	if !stops.start() {
		t.Fatal("a stop started before the final wait was not counted")
	}
	returned := make(chan struct{})
	go func() {
		stops.wait()
		close(returned)
	}()
	awaitFinalWaitBegun(t, &stops)

	if stops.start() {
		t.Fatal("a stop started once the final wait had begun was counted, so the wait would wait for it")
	}
	stops.end()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("the final wait did not return once the stop it counted ended: it waited for the stop started after it began")
	}
}

func TestSessionStopsInFlightTakesAStopStartedFromZeroBesideTheFinalWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var stops sessionStopsInFlight
		returned := make(chan struct{})
		go func() {
			time.Sleep(20 * time.Millisecond)
			stops.wait()
			close(returned)
		}()
		counted := stops.start()
		synctest.Sleep(200 * time.Millisecond)
		if counted {
			select {
			case <-returned:
				t.Fatal("the final wait returned with the stop it counted still in flight")
			default:
			}
			stops.end()
		}
		select {
		case <-returned:
		case <-time.After(5 * time.Second):
			t.Fatal("the final wait did not return once the stop started beside it had ended")
		}
	})
}

func TestCleanSessionStopFitsTwiceInTheStopBudget(t *testing.T) {
	t.Parallel()
	if 2*cleanSessionStopBudget > stopBudget {
		t.Fatalf("cleanSessionStopBudget is %s, more than half of stopBudget's %s: a clean stop sent in the first half of the daemon's stop budget could still be in flight when that budget runs out",
			cleanSessionStopBudget, stopBudget)
	}
}

func awaitFinalWaitBegun(t *testing.T, stops *sessionStopsInFlight) {
	t.Helper()
	testwait.Eventually(t, "the final wait to begin", func() bool {
		if stops.start() {
			stops.end()
			return false
		}
		return true
	})
}

// The daemon asks Envoy's read service about a session first, and the listener only for a session that the service does
// not serve. A service that says nothing leaves the session as it is.
func TestTheDaemonAsksTheListenerOnlyForASessionThatTheReadServiceDoesNotServe(t *testing.T) {
	t.Parallel()
	goneAt := time.Now()
	live := native.DaemonSessionState{Status: native.DaemonSessionHere, AbsenceKnown: true,
		Entries: []native.DaemonSessionEntry{{ClientInstanceID: "inst_native", Revision: 7, StoredAt: goneAt.Add(-time.Second)}}}
	for _, tc := range []struct {
		name       string
		state      *native.DaemonSessionState
		registered bool
		reads      int
		deletes    int
		logged     string
	}{
		{name: "the service holds a live process", state: &live, registered: true,
			logged: "the Envoy session of a role whose process is gone was stopped"},
		{name: "the service holds no process", state: &native.DaemonSessionState{Status: native.DaemonSessionHere, AbsenceKnown: true},
			logged: "Envoy's read service names no live process of a dead role's session"},
		{name: "the service does not serve the session", state: &native.DaemonSessionState{Status: native.DaemonSessionNotHere}, registered: true,
			reads: 2, deletes: 1, logged: "the Envoy session of a role whose process is gone was stopped"},
		{name: "the service is silent", logged: "Envoy's read service did not confirm the clean stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := &listenerRecorder{held: storedRegistration{clientInstanceID: "inst_listener", lastSeen: goneAt.Add(-time.Second)}}
			_, url := testnats.StartInProcess(t)
			conn, answering := testnats.Connect(t, url), testnats.Connect(t, url)
			for _, verb := range []string{native.DaemonSessionReadVerb, native.DaemonSessionStopVerb} {
				subject, err := native.DaemonSessionSubject(verb, "legion")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := answering.Subscribe(subject, func(msg *nats.Msg) {
					id := msg.Reply[strings.LastIndex(msg.Reply, ".")+1:]
					answer, err := native.EncodeDaemonSessionStopAnswer(native.SessionCallAnswer[native.DaemonSessionStop]{RequestID: id,
						Result: &native.DaemonSessionStop{Status: native.DaemonStopStopped}})
					if verb == native.DaemonSessionReadVerb && tc.state != nil {
						answer, err = native.EncodeDaemonSessionReadAnswer(native.SessionCallAnswer[native.DaemonSessionState]{RequestID: id, Result: tc.state})
					}
					if err != nil {
						t.Errorf("encode the answer on %s: %v", subject, err)
					}
					if tc.state != nil {
						_ = msg.Respond(answer)
					}
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := answering.Flush(); err != nil {
				t.Fatal(err)
			}
			service, err := notify.NewSessionService("LEGION", func() *nats.Conn { return conn }, time.Now)
			if err != nil {
				t.Fatal(err)
			}
			var logged bytes.Buffer
			publisher := notify.New(listener.server(t).URL, "envoy-token")
			asking, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			registration, err := plan{sessionService: service}.readSession(publisher)(asking, "ses_dead")
			if (err != nil) != (tc.state == nil) || registration.Registered != tc.registered {
				t.Fatalf("the session reads %+v, %v; want registered %t, and an error only from a silent service", registration, err, tc.registered)
			}
			sessionStop{service: service, sessions: publisher, log: bufferedLogger(&logged), budget: 2 * time.Second}.send("ses_dead", goneAt)
			if recorded := listener.snapshot(); recorded.read.requests != tc.reads || recorded.delete.requests != tc.deletes {
				t.Fatalf("the listener got %d reads and %d deletes, want %d and %d", recorded.read.requests, recorded.delete.requests, tc.reads, tc.deletes)
			}
			if !strings.Contains(logged.String(), tc.logged) {
				t.Fatalf("the stop logged %q, want %q", logged.String(), tc.logged)
			}
		})
	}
}
