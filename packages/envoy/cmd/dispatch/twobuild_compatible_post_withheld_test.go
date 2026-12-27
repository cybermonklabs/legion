//go:build twobuild

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	withheldEdge       = "withheld-edge"
	withheldSecondEdge = "withheld-edge-second"
	withheldShared     = "withheld-shared"

	withheldReader       = "reader@example.com"
	withheldEdgeSeries   = "envoy_edge_github_withheld_total"
	withheldSharedSeries = "envoy_private_frames_withheld_total"
	withheldRefusedLine  = "report of a delivery attempt; the frame is acknowledged and not reported again"

	notHeld    = listenerwire.ReportProjectNotHeld
	notNamed   = listenerwire.ReportPrivateProjectNotNamed
	unreadable = listenerwire.ReportDispatchProjectUnread
)

type sentReport struct {
	listenerwire.DeliveryReport
	status int
	answer string
}

type reportLeg struct {
	server *httptest.Server

	mu      sync.Mutex
	losing  bool
	sent    []sentReport
	changed chan struct{}
}

func startReportLeg(t *testing.T, target string) *reportLeg {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	leg, proxy := &reportLeg{changed: make(chan struct{})}, httputil.NewSingleHostReverseProxy(upstream)
	leg.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		var sent sentReport
		if err != nil || json.Unmarshal(body, &sent.DeliveryReport) != nil {
			http.Error(w, "this is no delivery report", http.StatusBadRequest)
			return
		}
		if leg.isLosing() {
			leg.record(sent)
			if connection, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = connection.Close()
			}
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		answer := httptest.NewRecorder()
		proxy.ServeHTTP(answer, r)
		sent.status, sent.answer = answer.Code, answer.Body.String()
		leg.record(sent)
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(answer.Code)
		_, _ = io.WriteString(w, sent.answer)
	}))
	t.Cleanup(leg.server.Close)
	return leg
}

func (l *reportLeg) isLosing() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.losing
}

func (l *reportLeg) loses(losing bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.losing = losing
}

func (l *reportLeg) record(sent sentReport) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = append(l.sent, sent)
	close(l.changed)
	l.changed = make(chan struct{})
}

func (l *reportLeg) ofLocked(s *copiesSession) []sentReport {
	var sent []sentReport
	for _, one := range l.sent {
		if one.SessionID == s.id {
			sent = append(sent, one)
		}
	}
	return sent
}

func (l *reportLeg) of(s *copiesSession) []sentReport {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ofLocked(s)
}

func (l *reportLeg) await(s *copiesSession, what string, enough func(sent []sentReport) bool) []sentReport {
	s.c.t.Helper()
	return testwait.UntilChanged(s.c.t, "the listener to send "+what+" for "+s.label, func() ([]sentReport, bool, <-chan struct{}) {
		l.mu.Lock()
		defer l.mu.Unlock()
		sent := l.ofLocked(s)
		return sent, enough(sent), l.changed
	})
}

type heldAnswer struct {
	issue, target string
	attempt       int
	stored        chan struct{}
	let           chan struct{}
	reached       chan bool
}

func (h *heldAnswer) release(t *testing.T) {
	t.Helper()
	close(h.let)
	if !testwait.Receive(t, "the held answer to go on to Dispatch", h.reached) {
		t.Fatal("Dispatch stopped waiting for the held answer, so it records no outcome after the report")
	}
}

type listenerLeg struct {
	mu     sync.Mutex
	silent string
	held   *heldAnswer
}

func (l *listenerLeg) saysNothingOf(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.silent = session
}

func (l *listenerLeg) hold(issue, target string, attempt int) *heldAnswer {
	held := &heldAnswer{
		issue: issue, target: target, attempt: attempt,
		stored: make(chan struct{}), let: make(chan struct{}), reached: make(chan bool, 1),
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held = held
	return held
}

func (l *listenerLeg) isSilent(path string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.silent != "" && path == "/v1/registry/"+l.silent
}

func (l *listenerLeg) take(path string, body []byte) *heldAnswer {
	send, delivers := dispatchSendOf(path, body)
	l.mu.Lock()
	defer l.mu.Unlock()
	held := l.held
	if !delivers || held == nil || send.issue != held.issue || send.target != held.target || send.attempt != held.attempt {
		return nil
	}
	l.held = nil
	return held
}

func (l *listenerLeg) RoundTrip(request *http.Request) (*http.Response, error) {
	if l.isSilent(request.URL.Path) {
		answer := httptest.NewRecorder()
		writeListenerError(answer, http.StatusServiceUnavailable, listenerwire.APIError{Error: "the message bus did not answer"})
		response := answer.Result()
		response.Request = request
		return response, nil
	}
	if request.Body == nil {
		return http.DefaultTransport.RoundTrip(request)
	}
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	held := l.take(request.URL.Path, body)
	forwarded := request.Clone(request.Context())
	forwarded.Body = io.NopCloser(bytes.NewReader(body))
	response, err := http.DefaultTransport.RoundTrip(forwarded)
	if err != nil || held == nil {
		return response, err
	}
	answer, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		return nil, err
	}
	close(held.stored)
	select {
	case <-held.let:
	case <-request.Context().Done():
	}
	err = request.Context().Err()
	held.reached <- err == nil
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(answer))
	return response, nil
}

type brokerListener struct {
	*listenertest.Listener
	machine string
}

type withheldRig struct {
	*copiesRig
	broker               *ciphertokentest.StubBroker
	caller               *ciphertokentest.Caller
	reported             *reportLeg
	answered             *listenerLeg
	held                 *withheldCase
	edge, second, shared *brokerListener
}

func withheldAccount(machine string) string { return "system:serviceaccount:withheld:" + machine }

func awaitServing(t *testing.T, listener *listenertest.Listener) {
	t.Helper()
	testwait.Until(t, "the listener to answer /readyz 200", func() (string, bool) {
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited during its start:\n%s", listener.Output.String())
		default:
		}
		response, err := dispatchTestClient.Get(listener.URL + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return fmt.Sprintf("%d %s", response.StatusCode, body), response.StatusCode == http.StatusOK
	})
}

func withheldRigOn(t *testing.T, rig *copiesRig) *withheldRig {
	t.Helper()
	// /healthz answers 200 while /v1 still refuses every registration.
	awaitServing(t, rig.listener)
	leg := &listenerLeg{}
	rig.front.proxy.Transport = leg
	return &withheldRig{
		copiesRig: rig, broker: ciphertokentest.NewStubBroker(t), caller: ciphertokentest.NewCaller(t),
		reported: startReportLeg(t, rig.reports.server.URL), answered: leg,
	}
}

func newWithheldRig(t *testing.T) *withheldRig {
	t.Helper()
	w := withheldRigOn(t, newCopiesServers(t))
	w.letsACasePutOffASend(t)
	env := w.dispatchEnv(t)
	for _, machine := range []string{withheldEdge, withheldSecondEdge, withheldShared} {
		env["DISPATCH_LISTENER_ACCOUNTS"] += "," + machine + "/" + withheldAccount(machine)
	}
	process := startDispatchProcessWith(t, databaseURLOf(t, w.database), dispatchOptions{
		NATSURL: w.outbox.URL(), SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env,
	})
	process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	w.serves(process)
	return w
}

func (w *withheldRig) startBrokerListener(t *testing.T, machine string, edgeProjects ...string) *brokerListener {
	t.Helper()
	env := []string{
		"ENVOY_AGENT_SECRETS_URL=" + w.broker.Server.URL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + writeFile(t, machine+"-at-broker", "listener-account-token"),
		"ENVOY_DISPATCH_URL=" + w.reported.server.URL,
		"ENVOY_DISPATCH_ACCOUNT_TOKEN_FILE=" + writeFile(t, machine+"-at-dispatch", w.identity(t, withheldAccount(machine), copiesAtDispatch)),
	}
	if len(edgeProjects) > 0 {
		env = append(env, "ENVOY_EDGE_PROJECTS="+strings.Join(edgeProjects, ","))
		for _, project := range edgeProjects {
			w.broker.Repositories(project)
		}
	}
	listener := listenertest.Start(t, listenertest.Options{
		Binary: w.binary, NATSURL: w.natsURL, MachineID: machine, PublicURL: true, Env: env,
	})
	awaitServing(t, listener)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of %s:\n%s", machine, listener.Output.String())
		}
	})
	return &brokerListener{Listener: listener, machine: machine}
}

func (w *withheldRig) as(t *testing.T, s *copiesSession, at *brokerListener, project, method, path string, body any) (int, []byte) {
	t.Helper()
	token := "access-token-of-" + s.id + "-in-" + project
	w.broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: s.id, Person: withheldReader, ProjectScope: ciphertoken.ProjectScopePerson, Projects: []string{project},
		ValidFor: new(int64(8)), ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.caller.JKT(),
	})
	signed := w.caller.Signed(t, method, at.URL+path, token)
	request, err := http.NewRequestWithContext(testwait.Context(t), method, at.URL+path, strings.NewReader(jsonBody(t, body)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", signed.Header.Get("Authorization"))
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s at %s: %v", method, path, at.machine, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, answer
}

type withheldCase struct {
	*copiesCase
	w *withheldRig
}

func (w *withheldRig) newWithheldCase(t *testing.T) *withheldCase {
	t.Helper()
	return &withheldCase{copiesCase: w.newCase(t, true), w: w}
}

type withheldRow struct {
	name   string
	before func(c *withheldCase)
	run    func(c *withheldCase)
}

func (w *withheldRig) run(t *testing.T, machines []string, rows []withheldRow) {
	t.Helper()
	w.held = w.newWithheldCase(t)
	cases, projects := make([]*withheldCase, len(rows)), make([]string, len(rows))
	for index := range rows {
		cases[index] = w.newWithheldCase(t)
		projects[index] = cases[index].project
	}
	for _, machine := range machines {
		switch machine {
		case withheldEdge:
			w.edge = w.startBrokerListener(t, machine, w.held.project)
		case withheldSecondEdge:
			w.second = w.startBrokerListener(t, machine, projects...)
		case withheldShared:
			w.shared = w.startBrokerListener(t, machine)
		}
	}
	for index, row := range rows {
		if row.before != nil {
			row.before(cases[index])
		}
	}
	w.migrate(t)
	// One at a time: each row reads by how much a listener's counters rise.
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			cases[index].t, w.held.t = t, t
			row.run(cases[index])
		})
	}
}

func (c *withheldCase) part(name string, run func()) {
	c.t.Helper()
	whole := c.t
	whole.Run(name, func(t *testing.T) {
		c.t = t
		defer func() { c.t = whole }()
		run()
	})
}

func movesAMessage(c *withheldCase) {
	c.t.Helper()
	writesMessage(c.copiesCase)
}

func (c *withheldCase) records(s *copiesSession) {
	c.t.Helper()
	owner := c.owner()
	conn := testnats.Connect(owner, c.natsURL)
	owner.Cleanup(conn.Close)
	s.recorder, s.read = listenertest.StartStandIn(owner, conn, s.id, s.rule), 0
}

func (c *withheldCase) registers(s *copiesSession, at *brokerListener, project string) {
	c.t.Helper()
	s.starts++
	s.running, s.listener = true, at.Listener
	if status, answer := c.w.as(c.t, s, at, project, http.MethodPost, "/v1/interests/subscribe", s.registration()); status != http.StatusOK {
		c.t.Fatalf("the registration of %s at %s answered %d %s, want 200", s.label, at.machine, status, answer)
	}
	testwait.Until(c.t, "the listener that Dispatch asks to name "+at.machine+" as "+s.label+"'s", func() (string, bool) {
		status, answer := c.atListener(c.t, c.listener, http.MethodGet, "/v1/registry/"+s.id, map[string]any{})
		var read listenerwire.SessionInfo
		return string(answer), status == http.StatusOK && json.Unmarshal(answer, &read) == nil && read.MachineID == at.machine
	})
}

func (c *withheldCase) atTheEdge() *copiesSession {
	c.t.Helper()
	s := c.unstarted("S")
	c.records(s)
	c.registers(s, c.w.edge, c.w.held.project)
	// A relay that starts makes its session's consumer again, which would end a pause of it.
	s.expect("no frame yet")
	return s
}

func (c *withheldCase) claimsAt(s *copiesSession, at *brokerListener, role string, replaced *copiesSession) {
	c.t.Helper()
	status, answer := c.w.as(c.t, s, at, c.w.held.project, http.MethodPost, "/v1/roles/set", roleClaim(s, role, replaced))
	if status != http.StatusOK {
		c.t.Fatalf("the claim of role %s by %s at %s answered %d %s, want 200", c.names["role:"+role], s.label, at.machine, status, answer)
	}
}

func (c *withheldCase) consumer(s *copiesSession) *natsgo.ConsumerInfo {
	c.t.Helper()
	name, _ := bus.SessionConsumerName(s.id)
	info, err := c.js.ConsumerInfo(bus.Stream, name, natsgo.Context(testwait.Context(c.t)))
	if err != nil {
		c.t.Fatalf("read the consumer of %s: %v", s.label, err)
	}
	return info
}

func (c *withheldCase) pauses(s *copiesSession) (resume func()) {
	c.t.Helper()
	streams, err := jetstream.New(c.conn)
	if err != nil {
		c.t.Fatal(err)
	}
	name, _ := bus.SessionConsumerName(s.id)
	paused, err := streams.PauseConsumer(testwait.Context(c.t), bus.Stream, name, time.Now().Add(time.Hour))
	if err != nil || !paused.Paused {
		c.t.Fatalf("pause the consumer of %s: %+v, %v", s.label, paused, err)
	}
	return func() {
		c.t.Helper()
		if info := c.consumer(s); info.NumPending == 0 || info.NumAckPending != 0 {
			c.t.Fatalf("the paused consumer of %s holds %d frames and has handed on %d, want one held and none handed on",
				s.label, info.NumPending, info.NumAckPending)
		}
		if sent := c.w.reported.of(s); len(sent) != 0 {
			c.t.Fatalf("the listener reported %+v while its consumer was paused", sent)
		}
		resumed, err := streams.ResumeConsumer(testwait.Context(c.t), bus.Stream, name)
		if err != nil || resumed.Paused {
			c.t.Fatalf("resume the consumer of %s: %+v, %v", s.label, resumed, err)
		}
	}
}

func (c *withheldCase) requireStored(post, target string, number int, want string) {
	c.t.Helper()
	got := readCopiesRow[string](c.t, c.copiesRig, "a stored attempt", `
		select format('%s, %s, in %s', state, coalesce(error, 'no error'), coalesce(envelope_id, 'no envelope'))
		from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
	`, post, target, number)
	if got != want {
		c.t.Errorf("attempt %d at %s is stored as %q, want %q", number, c.names[target], got, want)
	}
}

func (c *withheldCase) attemptRow(post, target string, number int) string {
	c.t.Helper()
	return readCopiesRow[string](c.t, c.copiesRig, "a whole attempt", `
		select to_jsonb(d)::text from comment_deliveries d where comment_id = $1 and target = $2 and attempt = $3
	`, post, target, number)
}

func (c *withheldCase) frameOf(session, post string) (contracts.Envelope, uint64) {
	c.t.Helper()
	stored, err := c.js.GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(session))
	if err != nil {
		c.t.Fatalf("read the last frame stored for %s: %v", c.names["session:"+session], err)
	}
	var item contracts.Envelope
	c.decode("a stored frame", stored.Data, &item)
	if !strings.Contains(item.Payload, post) {
		c.t.Fatalf("the last frame stored for %s is no frame of %s: %s", c.names["session:"+session], post, stored.Data)
	}
	return item, stored.Sequence
}

func reportOf(s *copiesSession, post, target string, attempt int, mode, eventID, reason string) listenerwire.DeliveryReport {
	return listenerwire.DeliveryReport{
		SessionID: s.id, Post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: post},
		Target: target, Attempt: attempt, Mode: mode, EventID: eventID, Reason: reason,
	}
}

func (c *withheldCase) reportsOf(s *copiesSession, count int) []sentReport {
	c.t.Helper()
	return c.w.reported.await(s, strconv.Itoa(count)+" reports", func(sent []sentReport) bool { return len(sent) >= count })
}

func (c *withheldCase) requireReport(got sentReport, want listenerwire.DeliveryReport, status int, answer string) {
	c.t.Helper()
	if got.DeliveryReport != want {
		c.t.Errorf("the listener reports %+v, want %+v", got.DeliveryReport, want)
	}
	if got.status != status || !strings.Contains(got.answer, answer) {
		c.t.Errorf("the report is answered %d %s, want %d with %s", got.status, got.answer, status, answer)
	}
}

func (c *withheldCase) requireReports(s *copiesSession, want int) {
	c.t.Helper()
	if sent := c.w.reported.of(s); len(sent) != want {
		c.t.Errorf("the listener sent %d reports for %s, want %d: %+v", len(sent), s.label, want, sent)
	}
}

func (c *withheldCase) readsWithheld(post, target string, number int, sent, reason string) {
	c.t.Helper()
	read := c.attemptReads(post, target, number, "failed "+sent)
	if read.Error == nil || *read.Error != reason {
		c.t.Errorf("attempt %d at %s gives the error %v, want the counter's reason %q", number, c.names[target], read.Error, reason)
	}
	c.requireStored(post, target, number, "failed, "+reason+", in no envelope")
}

func withheldFrames(t *testing.T, at *brokerListener) map[string]int64 {
	t.Helper()
	response, err := dispatchTestClient.Get(at.URL + "/metrics")
	if err != nil {
		t.Fatalf("read the metrics of %s: %v", at.machine, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("the metrics of %s answered %d (%v)", at.machine, response.StatusCode, err)
	}
	counted := map[string]int64{}
	for line := range strings.Lines(string(body)) {
		for _, series := range []string{withheldEdgeSeries, withheldSharedSeries} {
			rest, isSeries := strings.CutPrefix(strings.TrimSpace(line), series+`{reason="`)
			if !isSeries {
				continue
			}
			reason, value, _ := strings.Cut(rest, `"} `)
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read the count in %q: %v", line, err)
			}
			counted[series+" "+reason] = count
		}
	}
	return counted
}

func (c *withheldCase) requireCounted(at *brokerListener, before, want map[string]int64) {
	c.t.Helper()
	rose := map[string]int64{}
	for series, count := range withheldFrames(c.t, at) {
		if count != before[series] {
			rose[series] = count - before[series]
		}
	}
	if !maps.Equal(rose, want) {
		c.t.Errorf("the withheld counters of %s rose by %v, want %v", at.machine, rose, want)
	}
}

func countedOnce(series, reason string) map[string]int64 {
	return map[string]int64{series + " " + reason: 1}
}

func (c *withheldCase) refusedOnce(s *copiesSession, at *brokerListener, before, want map[string]int64, reports int, reason, refusal string) {
	c.t.Helper()
	s.expect("a frame whose report Dispatch refuses")
	c.requireCounted(at, before, want)
	c.requireReports(s, reports)
	logged := testwait.Until(c.t, at.machine+" to log the refusal of its report for "+s.label, func() ([]string, bool) {
		var lines []string
		for line := range strings.Lines(at.Output.Lines(withheldRefusedLine)) {
			var record struct {
				Session string `json:"session_id"`
				Reason  string `json:"reason"`
				Error   string `json:"error"`
			}
			if json.Unmarshal([]byte(line), &record) == nil && record.Session == s.id {
				lines = append(lines, record.Reason+": "+record.Error)
			}
		}
		return lines, len(lines) > 0
	})
	if len(logged) != 1 || !strings.HasPrefix(logged[0], reason+": ") || !strings.Contains(logged[0], refusal) {
		c.t.Errorf("%s logs the refusals %q, want one under %s with %s", at.machine, logged, reason, refusal)
	}
}

func (c *withheldCase) withholdsComment(s *copiesSession, target, reason string) (post string) {
	c.t.Helper()
	reports := len(c.w.reported.of(s))
	held, release := c.reports.holdReports()
	defer release()
	post = c.comment("steer", target)
	testwait.Receive(c.t, "the listener's report of the withheld comment", held)
	c.attemptReads(post, target, 1, "sent steer")
	frame, _ := c.frameOf(s.id, post)
	c.requireStored(post, target, 1, "sent, no error, in "+frame.EventID)
	release()
	sent := c.reportsOf(s, reports+1)
	c.requireReport(sent[reports], reportOf(s, post, target, 1, "steer", frame.EventID, reason), http.StatusOK, `"recorded":1`)
	c.readsWithheld(post, target, 1, "steer", reason)
	return post
}

func (c *withheldCase) pressesRetry(s *copiesSession, post string) {
	c.t.Helper()
	if number := c.retry(post, s.target(), "steer"); number != 2 {
		c.t.Fatalf("the Retry has the number %d, want an attempt of its own, 2", number)
	}
}

func (c *withheldCase) retriesTheWithheld(s *copiesSession, post string, before map[string]int64) {
	c.t.Helper()
	s.expect("a frame of a project that its listener does not hold")
	c.requireCounted(c.w.edge, before, countedOnce(withheldEdgeSeries, notHeld))
	c.pressesRetry(s, post)
	c.readsWithheld(post, s.target(), 2, "steer duplicate", notHeld)
	s.expect("a Retry that the stream answers as a repeat")
	c.requireCounted(c.w.edge, before, countedOnce(withheldEdgeSeries, notHeld))
	c.requireReports(s, 1)
}

func (c *withheldCase) reportCoversBoth(s *copiesSession, post string, resume func()) (requireBoth func()) {
	c.t.Helper()
	resume()
	frame, _ := c.frameOf(s.id, post)
	c.requireReport(c.reportsOf(s, 1)[0], reportOf(s, post, s.target(), 1, "steer", frame.EventID, notHeld), http.StatusOK, `"recorded":2`)
	requireBoth = func() {
		c.t.Helper()
		c.readsWithheld(post, s.target(), 1, "steer", notHeld)
		c.readsWithheld(post, s.target(), 2, "steer duplicate", notHeld)
		c.requireReports(s, 1)
	}
	requireBoth()
	return requireBoth
}

func (c *withheldCase) reportLandsBeforeTheOutcome(s *copiesSession, post string, held *heldAnswer, resume func(), before map[string]int64) {
	c.t.Helper()
	testwait.Receive(c.t, "the listener to answer the first send", held.stored)
	c.pressesRetry(s, post)
	c.attemptReads(post, s.target(), 2, "sent steer duplicate")
	c.requireStored(post, s.target(), 1, "pending, no error, in no envelope")
	requireBoth := c.reportCoversBoth(s, post, resume)
	held.release(c.t)
	c.idle()
	requireBoth()
	s.expect("a frame whose late outcome comes after its report")
	c.requireCounted(c.w.edge, before, countedOnce(withheldEdgeSeries, notHeld))
}

func (c *withheldCase) release1Holds(s *copiesSession) (reply string, unsent *sendRule) {
	c.t.Helper()
	unsent = c.sending(s.target(), "steer", 1, sendUnavailable)
	reply = c.release1Reply("steer", s.target())
	c.tried(unsent, reply)
	c.requireStored(reply, s.target(), 1, "pending, no error, in no envelope")
	if c.release1NextTry(reply, s.target(), 1) {
		c.t.Fatal("the stream held the frame before the test sent it")
	}
	return reply, unsent
}

func TestWithheldSendReadsNotDelivered(t *testing.T) {
	t.Parallel()
	newWithheldRig(t).run(t, []string{withheldEdge}, []withheldRow{
		{name: "EW1/phase 1", run: func(c *withheldCase) {
			s := c.atTheEdge()
			before := withheldFrames(c.t, c.w.edge)
			c.retriesTheWithheld(s, c.withholdsComment(s, s.target(), notHeld), before)
		}},
		{name: "EW1/phase 2", before: movesAMessage, run: func(c *withheldCase) {
			s := c.atTheEdge()
			before := withheldFrames(c.t, c.w.edge)
			reply, unsent := c.release1Holds(s)
			frame, _ := c.frameOf(s.id, reply)
			c.requireReport(c.reportsOf(s, 1)[0], reportOf(s, reply, s.target(), 1, "steer", frame.EventID, notHeld), http.StatusOK, `"recorded":1`)
			c.readsWithheld(reply, s.target(), 1, "steer", notHeld)
			unsent.becomes(sendTaken)
			c.due(reply)
			c.retriesTheWithheld(s, reply, before)
		}},
		{name: "EW2/phase 1", run: func(c *withheldCase) {
			s := c.atTheEdge()
			before, resume := withheldFrames(c.t, c.w.edge), c.pauses(s)
			held := c.w.answered.hold(c.issue, s.target(), 1)
			post := c.comment("steer", s.target())
			c.reportLandsBeforeTheOutcome(s, post, held, resume, before)
		}},
		{name: "EW2/phase 2", before: movesAMessage, run: func(c *withheldCase) {
			s := c.atTheEdge()
			before, resume := withheldFrames(c.t, c.w.edge), c.pauses(s)
			reply, unsent := c.release1Holds(s)
			held := c.w.answered.hold(c.issue, s.target(), 1)
			unsent.becomes(sendTaken)
			c.due(reply)
			c.reportLandsBeforeTheOutcome(s, reply, held, resume, before)
		}},
		{name: "EW2/the first outcome is recorded before the report", run: func(c *withheldCase) {
			s := c.atTheEdge()
			before, resume := withheldFrames(c.t, c.w.edge), c.pauses(s)
			post := c.comment("steer", s.target())
			c.attemptReads(post, s.target(), 1, "sent steer")
			frame, _ := c.frameOf(s.id, post)
			c.requireStored(post, s.target(), 1, "sent, no error, in "+frame.EventID)
			c.pressesRetry(s, post)
			c.attemptReads(post, s.target(), 2, "sent steer duplicate")
			c.reportCoversBoth(s, post, resume)
			s.expect("a frame whose attempt had an envelope")
			c.requireCounted(c.w.edge, before, countedOnce(withheldEdgeSeries, notHeld))
		}},
	})
}

func (c *withheldCase) givenBack(s *copiesSession, post string, frame contracts.Envelope, before map[string]int64) {
	c.t.Helper()
	c.requireStored(post, s.target(), 1, "sent, no error, in "+frame.EventID)
	if info := c.consumer(s); info.NumAckPending != 1 {
		c.t.Errorf("the consumer of %s waits for %d acknowledgements after a report that Dispatch did not take, want 1", s.label, info.NumAckPending)
	}
	c.requireCounted(c.w.edge, before, nil)
}

func (c *withheldCase) comesAgain(s *copiesSession, post string, want listenerwire.DeliveryReport, before map[string]int64) {
	c.t.Helper()
	taken := func(sent []sentReport) bool {
		return slices.ContainsFunc(sent, func(one sentReport) bool { return one.status == http.StatusOK })
	}
	sent := c.w.reported.await(s, "a report that Dispatch takes", taken)
	c.readsWithheld(post, s.target(), 1, "steer", notHeld)
	s.expect("a frame that came again until its report landed")
	c.requireCounted(c.w.edge, before, countedOnce(withheldEdgeSeries, notHeld))
	c.requireReports(s, len(sent))
	for index, one := range sent {
		if one.DeliveryReport != want {
			c.t.Errorf("report %d is %+v, want the same exact attempt each time, %+v", index+1, one.DeliveryReport, want)
		}
	}
	c.requireReport(sent[len(sent)-1], want, http.StatusOK, `"recorded":1`)
}

func TestWithheldReportThatDispatchDoesNotTake(t *testing.T) {
	t.Parallel()
	newWithheldRig(t).run(t, []string{withheldEdge}, []withheldRow{
		{name: "EW3/refused", run: func(c *withheldCase) {
			s := c.atTheEdge()
			resume := c.pauses(s)
			post := c.comment("steer", s.target())
			c.attemptReads(post, s.target(), 1, "sent steer")
			frame, _ := c.frameOf(s.id, post)
			report := reportOf(s, post, s.target(), 1, "steer", frame.EventID, notHeld)
			unknown := report
			unknown.Reason = "not_admitted"
			row := c.attemptRow(post, s.target(), 1)
			asListener := func(machine string) http.Header {
				return http.Header{"Authorization": {"Bearer " + c.identity(c.t, withheldAccount(machine), copiesAtDispatch)}}
			}
			for _, refused := range []struct {
				name   string
				caller http.Header
				report listenerwire.DeliveryReport
				status int
				code   string
			}{
				{"a listener where S is not registered", asListener(withheldSecondEdge), report, http.StatusForbidden, "NOT_AUTHOR"},
				{"the token that sessions use", http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}, report, http.StatusForbidden, "SERVICE_CALLER_REQUIRED"},
				{"a person", asUser(dispatchTestLogin), report, http.StatusForbidden, "SERVICE_CALLER_REQUIRED"},
				{"a reason that no listener reports", asListener(withheldEdge), unknown, http.StatusBadRequest, "INVALID_BODY"},
			} {
				c.part(refused.name, func() {
					answer := c.dispatch.send(c.t, http.MethodPost, listenerwire.DeliveryReportRoute, jsonBody(c.t, refused.report), refused.caller)
					if answer.status != refused.status || !strings.Contains(string(answer.body), refused.code) {
						c.t.Errorf("the report is answered %s, want %d %s", answer, refused.status, refused.code)
					}
					if after := c.attemptRow(post, s.target(), 1); after != row {
						c.t.Errorf("the refused report changed the attempt from %s to %s", row, after)
					}
				})
			}
			resume()
			c.requireReport(c.reportsOf(s, 1)[0], report, http.StatusOK, `"recorded":1`)
			c.readsWithheld(post, s.target(), 1, "steer", notHeld)
		}},
		{name: "EW4/the report is lost", run: func(c *withheldCase) {
			s := c.atTheEdge()
			before := withheldFrames(c.t, c.w.edge)
			c.w.reported.loses(true)
			defer c.w.reported.loses(false)
			post := c.comment("steer", s.target())
			c.attemptReads(post, s.target(), 1, "sent steer")
			frame, _ := c.frameOf(s.id, post)
			want := reportOf(s, post, s.target(), 1, "steer", frame.EventID, notHeld)
			c.requireReport(c.reportsOf(s, 1)[0], want, 0, "")
			c.givenBack(s, post, frame, before)
			c.w.reported.loses(false)
			c.comesAgain(s, post, want, before)
		}},
		{name: "EW4/Dispatch answers 503", run: func(c *withheldCase) {
			s := c.atTheEdge()
			before, resume := withheldFrames(c.t, c.w.edge), c.pauses(s)
			post := c.comment("steer", s.target())
			c.attemptReads(post, s.target(), 1, "sent steer")
			frame, _ := c.frameOf(s.id, post)
			want := reportOf(s, post, s.target(), 1, "steer", frame.EventID, notHeld)
			c.w.answered.saysNothingOf(s.id)
			defer c.w.answered.saysNothingOf("")
			resume()
			c.requireReport(c.reportsOf(s, 1)[0], want, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
			c.givenBack(s, post, frame, before)
			c.w.answered.saysNothingOf("")
			c.comesAgain(s, post, want, before)
		}},
		{name: "EW4/Dispatch refuses the report", run: func(c *withheldCase) {
			s, other := c.atTheEdge(), c.session("U")
			before := withheldFrames(c.t, c.w.edge)
			post := c.comment("steer", other.target())
			c.attemptReads(post, other.target(), 1, "sent steer")
			stray, _ := c.frameOf(other.id, post)
			row := c.attemptRow(post, other.target(), 1)
			stray.Topic = contracts.LegacyAgentSubject(s.id)
			if _, err := c.js.Publish(stray.Topic, []byte(jsonBody(c.t, stray))); err != nil {
				c.t.Fatalf("store U's frame on S's subject: %v", err)
			}
			c.requireReport(c.reportsOf(s, 1)[0], reportOf(s, post, other.target(), 1, "steer", stray.EventID, notHeld), http.StatusForbidden, "NOT_AUTHOR")
			c.refusedOnce(s, c.w.edge, before, countedOnce(withheldEdgeSeries, notHeld), 1, notHeld, "NOT_AUTHOR")
			if after := c.attemptRow(post, other.target(), 1); after != row {
				c.t.Errorf("the refused report changed the attempt from %s to %s", row, after)
			}
		}},
	})
}

func TestWithheldFrameWhoseReportFindsNoRoute(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOf(t, openPinnedBuild(t, compatibleBasePredecessorVariable, compatibleBasePredecessor,
		"compatible-base predecessor", "compatibleBasePredecessor"))
	w := withheldRigOn(t, copiesServersOn(t, builds.database, builds.nats))
	env := w.dispatchEnv(t)
	delete(env, "DISPATCH_LISTENER_ACCOUNTS")
	w.serves(builds.startPrevious(t, env))
	w.held = w.newWithheldCase(t)
	c := w.newWithheldCase(t)
	w.edge = w.startBrokerListener(t, withheldEdge, w.held.project)
	t.Run("EW4/no route", func(t *testing.T) {
		c.t = t
		var health struct{ Commit string }
		getJSON(t, c.dispatch, "/healthz", &health)
		if health.Commit != compatibleBasePredecessor {
			t.Fatalf("Dispatch serves commit %q, want the predecessor %q", health.Commit, compatibleBasePredecessor)
		}
		if migrated := readCopiesRow[bool](t, c.copiesRig, "whether release 1 has migrated the database", `
			select exists (select 1 from information_schema.columns where table_name = 'comments' and column_name = 'send_key_form')
		`); migrated {
			t.Fatal("release 1 has migrated the database, want the predecessor's own schema")
		}
		s := c.atTheEdge()
		before := withheldFrames(t, w.edge)
		post := c.comment("steer", s.target())
		c.attemptReads(post, s.target(), 1, "sent steer")
		frame, _ := c.frameOf(s.id, post)
		c.requireReport(c.reportsOf(s, 1)[0], reportOf(s, post, s.target(), 1, "steer", frame.EventID, notHeld), http.StatusNotFound, "NO_ROUTE")
		c.refusedOnce(s, w.edge, before, countedOnce(withheldEdgeSeries, notHeld), 1, notHeld, "NO_ROUTE")
		c.requireStored(post, s.target(), 1, "sent, no error, in "+frame.EventID)
	})
}

func TestWithheldFrameThatChangedHands(t *testing.T) {
	t.Parallel()
	newWithheldRig(t).run(t, []string{withheldEdge, withheldShared}, []withheldRow{
		{name: "EW3/S replaced T", run: func(c *withheldCase) {
			replaced := c.unstarted("T")
			c.registers(replaced, c.w.shared, c.w.held.project)
			post := c.comment("steer", replaced.target())
			c.attemptReads(post, replaced.target(), 1, "sent steer")
			if status, answer := c.w.as(c.t, replaced, c.w.shared, c.w.held.project, http.MethodDelete, "/v1/sessions/"+replaced.id, map[string]any{}); status != http.StatusOK {
				c.t.Fatalf("the end of T's registration answered %d %s, want 200", status, answer)
			}
			replaced.running = false
			s := c.unstarted("S")
			c.registers(s, c.w.shared, c.w.held.project)
			c.claimsAt(s, c.w.shared, c.issueRole("X"), replaced)
			c.reportsWhatItTook(s, post, replaced.target(), "sent, no error")
		}},
		{name: "EW5/a role that S holds", run: func(c *withheldCase) {
			s := c.atTheEdge()
			role := c.w.held.issueRole("R")
			c.names["role:"+role] = "R"
			c.claimsAt(s, c.w.edge, role, nil)
			testwait.Until(c.t, "the listener that Dispatch asks to name S as R's holder", func() (string, bool) {
				holder := c.holderOf(role)
				return holder, holder == s.id
			})
			before := withheldFrames(c.t, c.w.edge)
			c.withholdsComment(s, "role:"+role, notHeld)
			s.expect("a mention of a role that it holds")
			c.requireCounted(c.w.edge, before, countedOnce(withheldEdgeSeries, notHeld))
			c.requireReports(s, 1)
		}},
		{name: "EW5/a kept copy that S drained", run: func(c *withheldCase) {
			role := c.issueRole("R")
			post := c.comment("steer", "role:"+role)
			c.attemptReads(post, "role:"+role, 1, "queued steer")
			if !c.namesAKeptCopy(post) {
				c.t.Fatal("the queued attempt names no kept copy, so there is none to drain")
			}
			s := c.unstarted("S")
			c.registers(s, c.w.shared, c.w.held.project)
			c.claimsAt(s, c.w.shared, role, nil)
			c.reportsWhatItTook(s, post, "role:"+role, "queued, no error")
			if c.namesAKeptCopy(post) {
				c.t.Error("the withheld attempt still names its kept copy")
			}
		}},
	})
}

func (c *withheldCase) namesAKeptCopy(post string) bool {
	c.t.Helper()
	return readCopiesRow[bool](c.t, c.copiesRig, "whether an attempt names a kept copy",
		`select kept_sequence is not null from comment_deliveries where comment_id = $1`, post)
}

func (c *withheldCase) reportsWhatItTook(s *copiesSession, post, target, stood string) {
	c.t.Helper()
	c.awaitStored(contracts.LegacyAgentSubject(s.id), post)
	frame, _ := c.frameOf(s.id, post)
	c.requireStored(post, target, 1, stood+", in "+frame.EventID)
	before := withheldFrames(c.t, c.w.edge)
	c.registers(s, c.w.edge, c.w.held.project)
	c.requireReport(c.reportsOf(s, 1)[0], reportOf(s, post, target, 1, "steer", frame.EventID, notHeld), http.StatusOK, `"recorded":1`)
	c.readsWithheld(post, target, 1, "steer", notHeld)
	c.records(s)
	s.expect("a frame that it took over")
	c.requireCounted(c.w.edge, before, countedOnce(withheldEdgeSeries, notHeld))
	c.requireReports(s, 1)
}

func TestWithheldBtwIsNamedOnTheClaimantsCopy(t *testing.T) {
	t.Parallel()
	newWithheldRig(t).run(t, []string{withheldEdge, withheldSecondEdge}, []withheldRow{
		{name: "EW5/phase 1", run: func(c *withheldCase) { movesToAListenerThatHoldsTheProject(c, commentsInBtw, false) }},
		{name: "EW5/phase 1, an earlier frame unacknowledged", run: func(c *withheldCase) {
			movesToAListenerThatHoldsTheProject(c, commentsInBtw, true)
		}},
		{name: "EW5/phase 2", before: movesAMessage, run: func(c *withheldCase) {
			movesToAListenerThatHoldsTheProject(c, repliesInBtwAsRelease1, false)
		}},
		{name: "EW5/phase 2, an earlier frame unacknowledged", before: movesAMessage, run: func(c *withheldCase) {
			movesToAListenerThatHoldsTheProject(c, repliesInBtwAsRelease1, true)
		}},
	})
}

func commentsInBtw(c *withheldCase, text, target string) string {
	c.t.Helper()
	return c.commentWith(map[string]any{"body": text}, "btw", target)
}

func repliesInBtwAsRelease1(c *withheldCase, text, target string) string {
	c.t.Helper()
	return c.release1Writes(release1Post{body: text, parent: c.post, mode: "btw", targets: []string{target}})
}

func movesToAListenerThatHoldsTheProject(c *withheldCase, writes func(c *withheldCase, text, target string) string, unread bool) {
	c.t.Helper()
	s, note := c.unstarted("S"), "An earlier note "+uuid.NewString()
	if unread {
		// The dot ends the machine id, which also begins the second edge listener's.
		atTheFirst := natsgrant.EdgeRelayReplyPrefix(withheldEdge) + "."
		s.rule = func(frame listenertest.Frame) []string {
			if strings.HasPrefix(frame.Msg.Reply, atTheFirst) {
				return listenertest.Received(frame)
			}
			return listenertest.Done(frame)
		}
	}
	c.records(s)
	c.registers(s, c.w.edge, c.w.held.project)
	if unread {
		c.tell(s, note)
		s.sees("message " + note)
	}
	c.claims(s)
	c.idle()
	text := c.newText()
	// A pass that sends btw owes its claimant no copy and would end with the event published. The
	// refused topic's frame keeps the event for a pass that reads the report.
	releaseTopic := c.copiesRig.holdCopies(c.t, c.topicSubject("comment.created"), text).refuseEach()
	releaseCopy := c.holdCopiesTo(s, text).refuseEach()
	post := writes(c, text, s.target())
	sent := c.reportsOf(s, 1)[0]
	frame, sequence := c.frameOf(s.id, post)
	c.requireReport(sent, reportOf(s, post, s.target(), 1, "btw", frame.EventID, notHeld), http.StatusOK, `"recorded":1`)
	c.readsWithheld(post, s.target(), 1, "btw", notHeld)
	if owed := readCopiesRow[bool](c.t, c.copiesRig, "whether a comment's event is still owed", `
		select published_at is null from events where type = 'comment.created' and payload ->> 'id' = $1
	`, post); !owed {
		c.t.Fatal("the pass over the comment's event has run, so S's copy cannot name what came later")
	}
	if unread {
		testwait.Until(c.t, "btw's frame to be acknowledged past the unread note", func() (string, bool) {
			info := c.consumer(s)
			return fmt.Sprintf("%d waiting above %d", info.NumAckPending, info.AckFloor.Stream), info.NumAckPending == 1 && info.AckFloor.Stream < sequence
		})
	} else {
		s.awaitDrained()
	}
	c.registers(s, c.w.second, c.project)
	if unread {
		for frame := s.next(); frame.is != "btw@S#1"; frame = s.next() {
			if frame.control == "" && frame.is != "message "+note {
				c.t.Fatalf("S is shown %q before btw comes back, want the unread note alone", frame.is)
			}
		}
	}
	releaseCopy()
	releaseTopic()
	c.due(post)
	s.expect("the claimant's copy names the btw that was withheld", "copy created [btw@S#1]")
	if number := c.retry(post, s.target(), "steer"); number != 2 {
		c.t.Errorf("the Retry in steer has the number %d, want 2", number)
	}
	c.attemptReads(post, s.target(), 2, "sent steer")
	s.expect("a Retry in steer", "steer@S#2 retry")
}

const (
	seedDirectPost = `
		insert into comments (id, author, body, reply_to, direct_session_id, broadcast_id, send_key_form)
		values ($1, $2, $3, $4, $5, $6, 'message')`
	seedDirectBroadcast = `insert into broadcasts (author, body, delivery) values ($1, $2, $3) returning id::text`
	seedDirectMention   = `insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, $2, $3, $4)`
	seedDirectAttempt   = `
		insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, session_id, state, claimed_at)
		select $1, $2, p.comment_attempt, p.post_attempt, $3, $4, 'pending', now()
		from public.reserve_post_attempt($1, $2) p
		returning attempt`
	seedDirectIntent = `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, dedupe_id, claimed_at)
		select 'comment', d.comment_id, d.target, d.attempt, 'agent:' || d.session_id, d.session_id, 'mention', d.delivery, $4, d.claimed_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = $3`
	readDirectPayload = `
		select jsonb_build_object(
			'id', c.id, 'issue_key', c.issue_key, 'artifact_id', c.artifact_id, 'artifact_name', '',
			'direct_session_id', c.direct_session_id, 'broadcast_id', c.broadcast_id, 'author', c.author,
			'body', c.body, 'body_truncated', false, 'reply_to', c.reply_to, 'answers', c.answers, 'ask_id', c.ask_id,
			'thread_root_id', coalesce(c.reply_to, c.id), 'created_at', c.created_at, 'edited_at', c.edited_at,
			'deleted_at', c.deleted_at, 'deleted_by', c.deleted_by, 'reply_block', null,
			'mentions', (
				select jsonb_agg(jsonb_build_object('target', m.target, 'delivery', m.delivery, 'session_id', m.resolved_session_id))
				from comment_mentions m where m.comment_id = c.id),
			'deliveries', (
				select coalesce(jsonb_agg(jsonb_build_object(
					'comment_id', d.comment_id, 'target', d.target, 'attempt', d.attempt, 'delivery', d.delivery,
					'session_id', d.session_id, 'envelope_id', d.envelope_id, 'duplicate', d.duplicate, 'state', d.state,
					'error', d.error, 'resolve_error', d.resolve_error, 'reply_id', d.reply_id, 'created_at', d.created_at
				) order by d.attempt), '[]')
				from comment_deliveries d where d.comment_id = c.id))
		from comments c where c.id = $1`
	directFixtureContract = "release 1 at b67f876929809c4255a89e989802181233a8b6ca and version 171 of its specification"
)

func logDirectFixture(t *testing.T) {
	t.Helper()
	statements := strings.Join([]string{
		seedDirectPost, seedDirectBroadcast, seedDirectMention, seedDirectAttempt, seedDirectIntent, readDirectPayload,
	}, "\n")
	t.Logf("the direct posts' rows and frames have sha256 %x and follow %s", sha256.Sum256([]byte(statements)), directFixtureContract)
}

type directPost struct {
	name, mode string
	asker      model.Actor
	replies    bool
	copied     bool
	carried    bool
	unrecorded bool
	eventless  bool
}

var (
	directReviewer = model.Actor{Kind: "system", ID: "dispatch-reviewer"}
	plainDirect    = directPost{name: "a direct post", mode: "steer", asker: release1Author}
	directPosts    = []directPost{
		plainDirect,
		{name: "a reply in its conversation", mode: "steer", asker: release1Author, replies: true},
		{name: "a broadcast's copy", mode: "steer", asker: release1Author, copied: true},
		{name: "an Ask Rewrite side question", mode: "btw", asker: directReviewer},
		{name: "a Define side question", mode: "btw", asker: directReviewer, unrecorded: true, eventless: true},
		{name: "the attempt of a carried direct message", mode: "aside", asker: release1Author, carried: true, eventless: true},
	}
)

func (c *withheldCase) seedsDirectPost(reader *copiesSession, seed directPost) (post string, attempt int) {
	c.t.Helper()
	target, key := reader.target(), ""
	var parent *string
	if seed.carried {
		post, key = c.post, model.MessageIdempotencyKey(c.post, seed.mode)
	} else {
		post = uuid.NewString()
		key = model.CommentMentionIdempotencyKey(post, target, seed.mode)
	}
	if seed.replies {
		root, _ := c.seedsDirectPost(reader, plainDirect)
		parent = &root
	}
	attempt = 1
	c.asRelease1(seed.name, post, func(ctx context.Context, tx pgx.Tx, _ *events.Broker) error {
		if !seed.carried {
			author, text := []byte(jsonBody(c.t, seed.asker)), c.newText()
			var broadcast *string
			if seed.copied {
				broadcast = new(string)
				if err := tx.QueryRow(ctx, seedDirectBroadcast, author, text, seed.mode).Scan(broadcast); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, seedDirectPost, post, author, text, parent, reader.id, broadcast); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, seedDirectMention, post, target, seed.mode, reader.id); err != nil {
				return err
			}
		}
		if seed.unrecorded {
			return nil
		}
		if err := tx.QueryRow(ctx, seedDirectAttempt, post, target, seed.mode, reader.id).Scan(&attempt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, seedDirectIntent, post, target, attempt, key)
		return err
	})
	c.versions[post] = []string{""}
	return post, attempt
}

type directFrame struct {
	event             model.Event
	payload, delivery map[string]any
	key               string
}

func (c *withheldCase) directFrameOf(reader *copiesSession, seed directPost, post string, attempt int) directFrame {
	c.t.Helper()
	payload := readCopiesRow[map[string]any](c.t, c.copiesRig, "a direct post's payload", readDirectPayload, post)
	if payload["direct_session_id"] != reader.id {
		c.t.Fatalf("the post is in the conversation of %v, want T's", payload["direct_session_id"])
	}
	frame := directFrame{
		event:    model.Event{Type: "comment.created", Actor: seed.asker, Notify: !seed.eventless, CreatedAt: time.Now().UTC(), Payload: payload},
		payload:  payload,
		delivery: map[string]any{"attempt": attempt, "mode": seed.mode, "comment_id": post, "target": reader.target()},
		key:      post + ":" + seed.mode,
	}
	if !seed.eventless {
		frame.event.ID, frame.event.Seq = 41, 7
	}
	return frame
}

func (c *withheldCase) framePayload(frame directFrame) string {
	c.t.Helper()
	return jsonBody(c.t, map[string]any{"event": frame.event, "delivery": frame.delivery})
}

func (c *withheldCase) sendsAsDispatch(reader *copiesSession, frame directFrame) (eventID string) {
	c.t.Helper()
	payload := c.framePayload(frame)
	request, err := http.NewRequestWithContext(testwait.Context(c.t), http.MethodPost, c.listener.URL+"/v1/messages/send", strings.NewReader(jsonBody(c.t, listenerwire.SendRequest{
		MessageBody:   listenerwire.MessageBody{Source: "dispatch", Message: "A direct post", Payload: &payload, IdempotencyKey: frame.key},
		TargetSession: reader.id,
	})))
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+c.identity(c.t, copiesDispatchSubject, copiesAtListener))
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		c.t.Fatalf("send a direct post's frame: %v", err)
	}
	defer response.Body.Close()
	var sent listenerwire.SendResponse
	if err := json.NewDecoder(response.Body).Decode(&sent); err != nil || response.StatusCode != http.StatusOK || sent.Duplicate {
		c.t.Fatalf("the send of a direct post's frame answered %d %+v (%v), want 200 and a new frame", response.StatusCode, sent, err)
	}
	return sent.EventID
}

func (c *withheldCase) publishesOnATopic(reader *copiesSession, frame directFrame) (eventID string) {
	c.t.Helper()
	payload := c.framePayload(frame)
	item := contracts.AgentSendEnvelope(reader.id, frame.key, contracts.Message{Source: "dispatch", Text: "A direct post", Payload: &payload})
	if _, err := c.js.Publish(c.w.held.topicSubject("comment.created"), []byte(jsonBody(c.t, item))); err != nil {
		c.t.Fatalf("store a direct post's frame on a topic that T follows: %v", err)
	}
	return item.EventID
}

func (c *withheldCase) becomesPrivate(reader *copiesSession) {
	c.t.Helper()
	if changed := c.exec(c.t, "make a project private",
		`update projects set visibility = 'private', owner = $2 where key = $1`, c.project, dispatchTestLogin); changed != 1 {
		c.t.Fatalf("%d projects became private, want one", changed)
	}
	role := c.issueRole("probe")
	testwait.Until(c.t, "the listener to read the project as private", func() (string, bool) {
		status, answer := c.w.as(c.t, reader, c.w.shared, c.w.held.project, http.MethodGet, "/v1/roles/"+role, map[string]any{})
		return fmt.Sprintf("%d %s", status, answer), status == http.StatusForbidden
	})
}

func directMessageToT(c *withheldCase) {
	c.t.Helper()
	c.s = c.unstarted("T", c.w.held.topic())
	c.records(c.s)
	c.registers(c.s, c.w.shared, c.w.held.project)
	c.post = c.createdPost(c.person(http.MethodPost, "/api/v1/agents/"+c.s.id+"/messages",
		map[string]any{"body": c.newText(), "delivery": "steer"}, http.StatusCreated))
	testwait.Until(c.t, "the direct message to be sent", func() (string, bool) {
		state := readCopiesRow[string](c.t, c.copiesRig, "a message's attempt", `select state from message_deliveries where message_id = $1`, c.post)
		return state, state == model.DeliveryStateSent
	})
	c.copiesRig.moved = append(c.copiesRig.moved, c.post)
}

func TestPrivateRulePassesDirectPostsToTheirOwnSession(t *testing.T) {
	t.Parallel()
	logDirectFixture(t)
	newWithheldRig(t).run(t, []string{withheldShared}, []withheldRow{{name: "EW6", before: directMessageToT, run: func(c *withheldCase) {
		reader, at := c.s, c.w.shared
		reader.expect("the base's own direct message", "unmarked steer@T#1")
		c.becomesPrivate(reader)
		for _, seed := range directPosts {
			c.part(seed.name, func() {
				before, reports := withheldFrames(c.t, at), len(c.w.reported.of(reader))
				post, attempt := c.seedsDirectPost(reader, seed)
				c.sendsAsDispatch(reader, c.directFrameOf(reader, seed, post, attempt))
				reader.expect("its own direct post", fmt.Sprintf("unmarked %s@T#%d", seed.mode, attempt))
				c.requireCounted(at, before, nil)
				c.requireReports(reader, reports)
				if !seed.unrecorded {
					c.requireStored(post, reader.target(), attempt, "pending, no error, in no envelope")
				}
			})
		}
		elsewhere := c.sessionID("U")
		for _, stray := range []struct {
			name    string
			change  func(frame directFrame)
			stores  func(reader *copiesSession, frame directFrame) string
			refused bool
		}{
			{name: "a mark of another session", stores: c.sendsAsDispatch, change: func(frame directFrame) {
				frame.payload["direct_session_id"] = elsewhere
			}},
			{name: "a target of another session", stores: c.sendsAsDispatch, refused: true, change: func(frame directFrame) {
				frame.delivery["target"] = "session:" + elsewhere
			}},
			{name: "a payload key outside the list", stores: c.sendsAsDispatch, change: func(frame directFrame) {
				frame.payload["thread_logins"] = []string{}
			}},
			{name: "a subject that is not T's own", stores: c.publishesOnATopic, change: func(directFrame) {}},
		} {
			c.part(stray.name, func() {
				before, reports := withheldFrames(c.t, at), len(c.w.reported.of(reader))
				post, attempt := c.seedsDirectPost(reader, plainDirect)
				c.requireStored(post, reader.target(), attempt, "pending, no error, in no envelope")
				frame := c.directFrameOf(reader, plainDirect, post, attempt)
				stray.change(frame)
				eventID := stray.stores(reader, frame)
				target, _ := frame.delivery["target"].(string)
				want := reportOf(reader, post, target, attempt, "steer", eventID, unreadable)
				got := c.reportsOf(reader, reports+1)[reports]
				if stray.refused {
					c.requireReport(got, want, http.StatusForbidden, "NOT_AUTHOR")
					c.refusedOnce(reader, at, before, countedOnce(withheldSharedSeries, unreadable), reports+1, unreadable, "NOT_AUTHOR")
					c.requireStored(post, reader.target(), attempt, "pending, no error, in no envelope")
					return
				}
				c.requireReport(got, want, http.StatusOK, `"recorded":1`)
				reader.expect("a frame that differs from a direct post to it")
				c.requireCounted(at, before, countedOnce(withheldSharedSeries, unreadable))
				c.requireReports(reader, reports+1)
				c.requireStored(post, reader.target(), attempt, "failed, "+unreadable+", in no envelope")
			})
		}
		c.part("a comment on an issue of the private project", func() {
			before, reports := withheldFrames(c.t, at), len(c.w.reported.of(reader))
			c.withholdsComment(reader, reader.target(), notNamed)
			reader.expect("a comment of a private project that its token does not name")
			c.requireCounted(at, before, countedOnce(withheldSharedSeries, notNamed))
			c.requireReports(reader, reports+1)
		})
	}}})
}

func (c *withheldCase) onAnOlderHost() *copiesSession {
	c.t.Helper()
	s := c.unstarted("S")
	s.once = false
	c.records(s)
	c.registers(s, c.w.shared, c.w.held.project)
	return s
}

func (c *withheldCase) requireAnswered(s *copiesSession, post string) {
	c.t.Helper()
	if answer := c.answers(s, post, s.target(), 1, map[string]any{"body": "I read it."}); answer.status != http.StatusCreated {
		c.t.Fatalf("S's answer: %s, want 201", answer)
	}
	c.idle()
}

func (c *withheldCase) messageAttempt(post string, number int) copiesAttempt {
	c.t.Helper()
	type threadPost struct {
		ID         string          `json:"id"`
		Deliveries []copiesAttempt `json:"deliveries"`
	}
	var thread struct {
		Message threadPost   `json:"message"`
		Replies []threadPost `json:"replies"`
	}
	c.decode("a message's thread", c.dispatch.call(c.t, http.MethodGet, "/api/v1/messages/"+post, "", http.StatusOK), &thread)
	posts := append(thread.Replies, thread.Message)
	in := slices.IndexFunc(posts, func(one threadPost) bool { return one.ID == post })
	if in < 0 {
		c.t.Fatalf("the thread has the posts %+v, want %s among them", posts, post)
	}
	at := slices.IndexFunc(posts[in].Deliveries, func(one copiesAttempt) bool { return one.Attempt == number })
	if at < 0 {
		c.t.Fatalf("the message has the attempts %+v, want number %d among them", posts[in].Deliveries, number)
	}
	return posts[in].Deliveries[at]
}

func TestWithheldReportsLeaveCardsAndAnswersAsTheyStand(t *testing.T) {
	t.Parallel()
	newWithheldRig(t).run(t, []string{withheldEdge, withheldShared}, []withheldRow{
		{name: "EW7/a btw that S is shown as the card", run: func(c *withheldCase) {
			s := c.onAnOlderHost()
			atEdge, atShared := withheldFrames(c.t, c.w.edge), withheldFrames(c.t, c.w.shared)
			post := c.comment("btw", s.target())
			c.attemptReads(post, s.target(), 1, "sent btw")
			frame, _ := c.frameOf(s.id, post)
			s.expect("btw as the card", "btw@S#1")
			c.requireReport(c.reportsOf(s, 1)[0], reportOf(s, post, s.target(), 1, "btw", frame.EventID, listenerwire.ReportBtwShownAsComment), http.StatusOK, `"recorded":1`)
			c.attemptReads(post, s.target(), 1, "sent btw with the line")
			c.requireStored(post, s.target(), 1, "sent, no error, in "+frame.EventID)
			c.requireCounted(c.w.edge, atEdge, nil)
			c.requireCounted(c.w.shared, atShared, nil)
		}},
		{name: "EW7/a card whose attempt has an answer", run: func(c *withheldCase) {
			s := c.onAnOlderHost()
			atShared := withheldFrames(c.t, c.w.shared)
			held, release := c.reports.holdReports()
			defer release()
			post := c.comment("btw", s.target())
			testwait.Receive(c.t, "the listener's report of the card", held)
			c.requireAnswered(s, post)
			c.attemptReads(post, s.target(), 1, "sent btw answered")
			row := c.attemptRow(post, s.target(), 1)
			release()
			if sent := c.reportsOf(s, 1)[0]; sent.Reason != listenerwire.ReportBtwShownAsComment || sent.status != http.StatusOK || !strings.Contains(sent.answer, `"recorded":0`) {
				c.t.Errorf("the card's report is %+v, want it taken with nothing recorded", sent)
			}
			c.unchanged(post, s, row)
			c.requireCounted(c.w.shared, atShared, nil)
		}},
		{name: "EW7/a withheld frame whose attempt has an answer", run: func(c *withheldCase) {
			s := c.atTheEdge()
			before, resume := withheldFrames(c.t, c.w.edge), c.pauses(s)
			post := c.comment("steer", s.target())
			c.attemptReads(post, s.target(), 1, "sent steer")
			frame, _ := c.frameOf(s.id, post)
			c.requireAnswered(s, post)
			c.attemptReads(post, s.target(), 1, "sent steer answered")
			row := c.attemptRow(post, s.target(), 1)
			resume()
			c.requireReport(c.reportsOf(s, 1)[0], reportOf(s, post, s.target(), 1, "steer", frame.EventID, notHeld), http.StatusOK, `"recorded":0`)
			c.unchanged(post, s, row)
			s.expect("a frame that it had answered")
			c.requireCounted(c.w.edge, before, countedOnce(withheldEdgeSeries, notHeld))
		}},
		{name: "EW7/a Retry in btw through the message route", before: movesAMessage, run: func(c *withheldCase) {
			other, s := c.session("T"), c.onAnOlderHost()
			atShared := withheldFrames(c.t, c.w.shared)
			reply := c.release1Reply("btw", other.target(), s.target())
			c.attemptReads(reply, other.target(), 1, "sent btw")
			c.attemptReads(reply, s.target(), 1, "sent btw with the line")
			if pair := readCopiesRow[string](c.t, c.copiesRig, "the two numbers of an attempt", `
				select format('%s on the comment, %s on the message', attempt, post_attempt)
				from comment_deliveries where comment_id = $1 and target = $2
			`, reply, s.target()); pair != "1 on the comment, 2 on the message" {
				c.t.Fatalf("S's attempt is %s, want 1 and 2", pair)
			}
			c.unmentions(reply, other.target())
			if target := readCopiesRow[string](c.t, c.copiesRig, "a message's target", `select target from messages where id = $1`, reply); target != s.target() {
				c.t.Fatalf("the message's target is %s, want S", target)
			}
			s.expect("btw as the card", "btw@S#1")
			if number := c.messageRetry(reply, "btw"); number != 3 {
				c.t.Fatalf("the Retry has the number %d on the message, want 3", number)
			}
			const line = "sent btw duplicate" + withTheLine
			c.attemptReads(reply, s.target(), 2, line)
			if read := c.messageAttempt(reply, 3); read.String() != line {
				c.t.Errorf("the message's attempt 3 reads %q, want %q", read, line)
			}
			s.expect("a Retry that the stream drops")
			c.requireReports(s, 1)
			c.requireCounted(c.w.shared, atShared, nil)
		}},
		{name: "EW8", before: func(c *withheldCase) { movesAMessage(c.w.held) }, run: func(c *withheldCase) {
			owner := c.w.held
			s := owner.atTheEdge()
			before := withheldFrames(c.t, c.w.edge)
			reply := owner.commentWith(map[string]any{"body": owner.newText(), "reply_to": owner.post}, "steer", s.target())
			owner.attemptReads(reply, s.target(), 1, "sent steer")
			s.expect("a reply in a moved thread", "steer@S#1")
			owner.requireErrorOf(s, reply, 1)
			owner.retry(reply, s.target(), "steer")
			owner.attemptReads(reply, s.target(), 2, "sent steer")
			s.expect("its Retry after an error", "steer@S#2 retry n2")
			c.requireCounted(c.w.edge, before, nil)
			c.requireReports(s, 0)
		}},
	})
}

func (c *withheldCase) unchanged(post string, s *copiesSession, row string) {
	c.t.Helper()
	if after := c.attemptRow(post, s.target(), 1); after != row {
		c.t.Errorf("the report changed the answered attempt from %s to %s", row, after)
	}
}
