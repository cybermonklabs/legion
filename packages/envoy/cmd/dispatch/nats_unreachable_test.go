package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const natsDownCommit = "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"

const readyWithin = 30 * time.Second

//nolint:paralleltest // each row holds the 30 s from the process's start to its first ready answer to the wall clock.
func TestAProcessStartedWhileNATSIsDownServesAndConnectsLater(t *testing.T) {
	for _, row := range []struct {
		name string
		lose func(t *testing.T, srv *testnats.Server) (restore func())
	}{
		{"it refuses each connection", func(t *testing.T, srv *testnats.Server) func() {
			srv.Stop(t)
			return func() { srv.Start(t) }
		}},
		{"it answers nothing", func(t *testing.T, srv *testnats.Server) func() {
			thaw := srv.Freeze(t)
			t.Cleanup(thaw)
			return thaw
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireServesAndConnectsLater(t, row.lose)
		})
	}
}

func requireServesAndConnectsLater(t *testing.T, lose func(t *testing.T, srv *testnats.Server) (restore func())) {
	t.Helper()
	database := storetest.Open(t)
	seedDeliverySettings(t, database)
	srv, natsURL := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	restore := lose(t, srv)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "[]")
	}))
	t.Cleanup(github.Close)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL:       natsURL,
		SkipProvision: true,
		Binary:        cmdtest.BuildStamped(t, "envoy-dispatch-nats-down", natsDownCommit, serverTag),
		Env:           githubAppEnv(t, github.URL),
	})

	started := time.Now()
	waitReadyz(t, process)
	if took := time.Since(started); took > readyWithin {
		t.Errorf("/readyz first answered 200 %s after the start while NATS is down, want it within %s:\n%s", took.Round(time.Millisecond), readyWithin, process.Output.String())
	}
	if status, health := process.health(t); status != http.StatusOK || !health.OK || health.NATS == nil || *health.NATS || health.MissingStreams != nil {
		t.Fatalf("/healthz while NATS is down = %d %+v, want 200, ok true, nats false and missing_streams null", status, health)
	}
	process.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
	if frame := process.openAgentView(t); frame.Type != "ended" || frame.Reason != "dropped" {
		t.Fatalf("an agent view while NATS is down first sent %+v, want it ended as dropped", frame)
	}
	process.waitForLoggedLine(t, 30*time.Second, logLine("webhook redelivery sweep failed").holding("error", "NATS is not connected"))

	restore()
	process.waitForHealth(t, 30*time.Second, "nats true and missing_streams []", func(health healthBody) bool {
		return health.OK && health.NATS != nil && *health.NATS && health.MissingStreams != nil && len(*health.MissingStreams) == 0
	})
	js, err := testnats.Connect(t, natsURL).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	key, _ := process.createIssue(t)
	issueTopic := "notifications.dispatch.issue." + key + "."
	waitUntil(t, 30*time.Second, "the issue's event and the build's announcement on the stream", func() bool {
		var issued, announced bool
		for _, item := range readStreamFrom(t, js, 0) {
			if strings.HasPrefix(item.Topic, issueTopic) {
				issued = true
			}
			var payload startup.Payload
			if item.Topic == startup.Subject && json.Unmarshal([]byte(item.Payload), &payload) == nil && payload.Commit == natsDownCommit {
				announced = true
			}
		}
		return issued && announced
	})
	for _, durable := range deliveryDurables {
		process.waitForLoggedLine(t, 30*time.Second, logLine("dispatch delivery: NATS consumer bound", "name", durable))
	}
	process.requireAgentViewRelays(t, testnats.Connect(t, natsURL))
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it holds a step to a wall-clock bound load could break (the 5 s within which /healthz must report the cut).
func TestAProcessReportsASilentNATSCutWithinSeconds(t *testing.T) {
	database := storetest.Open(t)
	srv, natsURL := testnats.Start(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL})
	process.waitHealthy(t)
	process.waitForHealth(t, 30*time.Second, "nats true", func(health healthBody) bool {
		return health.NATS != nil && *health.NATS
	})

	thaw := srv.Freeze(t)
	t.Cleanup(thaw)
	cut := time.Now()
	for {
		status, health := process.health(t)
		if status != http.StatusOK || !health.OK {
			t.Fatalf("/healthz %s into a silent cut = %d %+v, want 200 with ok true", time.Since(cut), status, health)
		}
		if health.NATS != nil && !*health.NATS {
			break
		}
		if time.Since(cut) > 5*time.Second {
			t.Fatalf("/healthz still reports nats true %s into a silent cut", time.Since(cut))
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("/healthz reported the cut %s after it began", time.Since(cut))

	thaw()
	process.waitForHealth(t, 30*time.Second, "nats true after the cut heals", func(health healthBody) bool {
		return health.OK && health.NATS != nil && *health.NATS
	})
}

type healthBody struct {
	OK             bool      `json:"ok"`
	DB             bool      `json:"db"`
	NATS           *bool     `json:"nats"`
	MissingStreams *[]string `json:"missing_streams"`
	SignIn         *bool     `json:"signin"`
	ServiceTokens  *bool     `json:"service_tokens"`
}

func (p *dispatchProcess) health(t *testing.T) (int, healthBody) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return p.healthUnder(t, ctx)
}

func (p *dispatchProcess) healthUnder(t *testing.T, ctx context.Context) (int, healthBody) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url("/healthz"), nil)
	if err != nil {
		t.Fatalf("build the /healthz request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer response.Body.Close()
	var health healthBody
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	return response.StatusCode, health
}

func (p *dispatchProcess) waitForHealth(t *testing.T, within time.Duration, what string, ready func(healthBody) bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		status, health := p.health(t)
		if status == http.StatusOK && ready(health) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("/healthz never reported %s within %v; last %d %+v:\n%s", what, within, status, health, p.Output.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func waitUntil(t *testing.T, within time.Duration, what string, done func() bool) {
	t.Helper()
	if !testwait.Holds(within, 200*time.Millisecond, done) {
		t.Fatalf("timed out after %v waiting for %s", within, what)
	}
}

type agentViewFrame struct {
	Type   string          `json:"type"`
	Sub    string          `json:"sub"`
	Event  string          `json:"event"`
	Data   json.RawMessage `json:"data"`
	Reason string          `json:"reason"`
	Code   string          `json:"code"`
}

func (p *dispatchProcess) startAgentView(t *testing.T) *gws.Conn {
	t.Helper()
	conn, response, err := gws.DefaultDialer.Dial("ws://127.0.0.1:"+strconv.Itoa(p.port)+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", http.Header{
		"X-Dispatch-User": {dispatchTestLogin},
	})
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("open the live socket: %v (%s)", err, status)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sub": "agent", "view": map[string]string{"kind": "agent", "session_id": streamedSessionID}}); err != nil {
		t.Fatalf("subscribe the live socket to the agent view: %v", err)
	}
	return conn
}

func (p *dispatchProcess) nextAgentViewFrame(t *testing.T, conn *gws.Conn) agentViewFrame {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()
	for {
		var frame agentViewFrame
		if err := conn.ReadJSON(&frame); err != nil {
			t.Fatalf("read the agent view: %v\n%s", err, p.Output.String())
		}
		if frame.Sub == "agent" {
			return frame
		}
	}
}

func (p *dispatchProcess) openAgentView(t *testing.T) agentViewFrame {
	t.Helper()
	conn := p.startAgentView(t)
	frame := p.nextAgentViewFrame(t, conn)
	_ = conn.Close()
	return frame
}

func (p *dispatchProcess) requireAgentViewRelays(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	var view *gws.Conn
	waitUntil(t, 30*time.Second, "an agent view to open with the session's responder verdict", func() bool {
		view = p.startAgentView(t)
		frame := p.nextAgentViewFrame(t, view)
		if frame.Type == "agent" && frame.Event == "responder" {
			return true
		}
		_ = view.Close()
		return false
	})
	const frame = `{"v":1,"kind":"message","seq":1}`
	if err := conn.Publish(contracts.AgentStreamFramesSubject(streamedSessionID), []byte(frame)); err != nil {
		t.Fatalf("publish the session's frame: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the session's frame: %v", err)
	}
	for {
		got := p.nextAgentViewFrame(t, view)
		if got.Type == "agent" && got.Event == "replay" {
			continue
		}
		if got.Type != "agent" || got.Event != "frame" || string(got.Data) != frame {
			t.Fatalf("the agent view relayed %+v (data %s), want the session's frame", got, got.Data)
		}
		return
	}
}

type lineWant struct {
	what  string
	holds func(dispatchlog.Line) bool
}

func (w lineWant) in(output string) bool {
	return slices.ContainsFunc(dispatchlog.ServerLines(output), w.holds)
}

func logLine(message string, attrs ...string) lineWant {
	return lineWant{what: strconv.Quote(message), holds: func(line dispatchlog.Line) bool {
		return line.Message == message
	}}.with(attrs...)
}

func logLineStarting(prefix string, attrs ...string) lineWant {
	return lineWant{what: "a message beginning " + strconv.Quote(prefix), holds: func(line dispatchlog.Line) bool {
		return strings.HasPrefix(line.Message, prefix)
	}}.with(attrs...)
}

func (w lineWant) with(attrs ...string) lineWant {
	if len(attrs)%2 != 0 {
		panic(fmt.Sprintf("the attributes %q are no pairs of a name and a value", attrs))
	}
	for i := 0; i < len(attrs); i += 2 {
		name, value := attrs[i], attrs[i+1]
		w = w.where(name+"="+strconv.Quote(value), func(line dispatchlog.Line) bool {
			got, found := line.Field(name)
			return found && got == value
		})
	}
	return w
}

func (w lineWant) holding(name, part string) lineWant {
	return w.where(name+" holding "+strconv.Quote(part), func(line dispatchlog.Line) bool {
		got, _ := line.Field(name)
		return strings.Contains(got, part)
	})
}

func (w lineWant) at(severity string) lineWant {
	return w.where("severity "+severity, func(line dispatchlog.Line) bool { return line.Level == severity })
}

func (w lineWant) where(what string, holds func(dispatchlog.Line) bool) lineWant {
	return lineWant{what: w.what + ", " + what, holds: func(line dispatchlog.Line) bool {
		return w.holds(line) && holds(line)
	}}
}

func (w lineWant) String() string { return w.what }

type serverLogForm struct {
	name    string
	handler func(io.Writer) slog.Handler
}

var serverLogForms = []serverLogForm{
	{"slog's text", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
	{"slog's JSON", func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) }},
	{"Cloud Logging's JSON", logging.NewCloudHandler},
}

func (form serverLogForm) line(t *testing.T, at time.Time, level slog.Level, message string, attrs ...slog.Attr) string {
	t.Helper()
	var written strings.Builder
	record := slog.NewRecord(at, level, message, 0)
	record.AddAttrs(attrs...)
	if err := form.handler(&written).Handle(t.Context(), record); err != nil {
		t.Fatalf("%s: write %q: %v", form.name, message, err)
	}
	return written.String()
}

func (form serverLogForm) info(t *testing.T, message string, attrs ...slog.Attr) string {
	t.Helper()
	return form.line(t, time.Date(2026, 12, 18, 17, 51, 17, 21_000_000, time.UTC), slog.LevelInfo, message, attrs...)
}

func TestALineOfTheServersLogIsFoundInEachForm(t *testing.T) {
	t.Parallel()
	for _, form := range serverLogForms {
		for _, row := range []struct {
			message string
			attrs   []slog.Attr
			want    lineWant
		}{
			{"dispatch: connect the outbox's reply path", nil, logLine("dispatch: connect the outbox's reply path")},
			{"dispatch: listening", []slog.Attr{slog.String("addr", "127.0.0.1:1234")}, logLine("dispatch: listening", "addr", "127.0.0.1:1234")},
		} {
			process := &dispatchProcess{Process: &cmdtest.Process{Output: &cmdtest.LockedBuffer{}}}
			if process.loggedLine(row.want) {
				t.Errorf("%s: an empty log holds a line of %s", form.name, row.want)
			}
			line := form.info(t, row.message, row.attrs...)
			if _, err := process.Output.Write([]byte(line)); err != nil {
				t.Fatal(err)
			}
			if !process.loggedLine(row.want) {
				t.Errorf("%s: the log %q holds no line of %s", form.name, line, row.want)
			}
		}
	}
}

func (p *dispatchProcess) serverLines() []dispatchlog.Line {
	return p.linesOf(p.Output.String())
}

func (p *dispatchProcess) linesOf(output string) []dispatchlog.Line {
	if p.earlierBuild {
		return dispatchlog.ServerLinesEitherForm(output)
	}
	return dispatchlog.ServerLines(output)
}

func (p *dispatchProcess) logLines(parts ...string) []string {
	var matched []string
	for line := range strings.Lines(p.Output.String()) {
		if holdsAll(line, parts...) {
			matched = append(matched, strings.TrimRight(line, "\n"))
		}
	}
	return matched
}

func holdsAll(line string, parts ...string) bool {
	for _, part := range parts {
		if !strings.Contains(line, part) {
			return false
		}
	}
	return true
}

func (p *dispatchProcess) logged(parts ...string) bool {
	return len(p.logLines(parts...)) > 0
}

func (p *dispatchProcess) loggedAt(t *testing.T, parts ...string) time.Time {
	t.Helper()
	lines := p.logLines(parts...)
	if len(lines) == 0 {
		t.Fatalf("the process logged no line holding %v:\n%s", parts, p.Output.String())
	}
	stamp, _, _ := strings.Cut(strings.TrimPrefix(lines[0], "time="), " ")
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatalf("read the time of %q: %v", lines[0], err)
	}
	return at
}

func (p *dispatchProcess) awaitLog(t *testing.T, parts ...string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("Dispatch to log a line holding %q", parts), func() (*cmdtest.LockedBuffer, bool) {
		if p.logged(parts...) {
			return nil, true
		}
		select {
		case <-p.Exited:
			if p.logged(parts...) {
				return nil, true
			}
			t.Fatalf("Dispatch exited (%s) before logging a line holding %q:\n%s", p.Cmd.ProcessState, parts, p.Output.String())
		default:
		}
		return p.Output, false
	})
}

func (p *dispatchProcess) linesMatching(want lineWant) []dispatchlog.Line {
	var matched []dispatchlog.Line
	for _, line := range p.serverLines() {
		if want.holds(line) {
			matched = append(matched, line)
		}
	}
	return matched
}

func rawLines(lines []dispatchlog.Line) string {
	raw := make([]string, len(lines))
	for i, line := range lines {
		raw[i] = line.Raw
	}
	return strings.Join(raw, "\n")
}

func (p *dispatchProcess) loggedLine(want lineWant) bool {
	return slices.ContainsFunc(p.serverLines(), want.holds)
}

func (p *dispatchProcess) logIndex(want lineWant) int {
	return slices.IndexFunc(p.serverLines(), want.holds)
}

func (p *dispatchProcess) loggedLineAt(t *testing.T, want lineWant) time.Time {
	t.Helper()
	lines := p.linesMatching(want)
	if len(lines) == 0 {
		t.Fatalf("the process logged no line of %s:\n%s", want, p.Output.String())
	}
	return lineTime(t, lines[0])
}

func lineTime(t *testing.T, line dispatchlog.Line) time.Time {
	t.Helper()
	at, err := parseLineTime(line)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func parseLineTime(line dispatchlog.Line) (time.Time, error) {
	stamp, _ := line.Field("time")
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the time of %q: %w", line.Raw, err)
	}
	return at, nil
}

func (p *dispatchProcess) waitForLoggedLine(t *testing.T, within time.Duration, want lineWant) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !p.loggedLine(want) {
		select {
		case <-p.Exited:
			if p.loggedLine(want) {
				return
			}
			t.Fatalf("the process exited without a line of %s:\n%s", want, p.Output.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no line of %s within %v:\n%s", want, within, p.Output.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (p *dispatchProcess) awaitLoggedLine(t *testing.T, want lineWant) {
	t.Helper()
	testwait.Until(t, "Dispatch to log a line of "+want.String(), func() (*cmdtest.LockedBuffer, bool) {
		if p.loggedLine(want) {
			return nil, true
		}
		select {
		case <-p.Exited:
			if p.loggedLine(want) {
				return nil, true
			}
			t.Fatalf("Dispatch exited (%s) before logging a line of %s:\n%s", p.Cmd.ProcessState, want, p.Output.String())
		default:
		}
		return p.Output, false
	})
}

func readStreamFrom(t *testing.T, js natsgo.JetStreamContext, head uint64) []contracts.Envelope {
	t.Helper()
	messages := readStreamMessagesFrom(t, js, head)
	items := make([]contracts.Envelope, len(messages))
	for i, message := range messages {
		items[i] = message.item
	}
	return items
}

type streamMessage struct {
	seq     uint64
	subject string
	item    contracts.Envelope
}

func readStreamMessagesFrom(t *testing.T, js natsgo.JetStreamContext, head uint64) []streamMessage {
	t.Helper()
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	var messages []streamMessage
	for seq := head + 1; seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(testnatsstream.NotificationsStream, seq)
		if err != nil {
			if errors.Is(err, natsgo.ErrMsgNotFound) {
				continue
			}
			t.Fatalf("read message %d of the notification stream: %v", seq, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			continue
		}
		messages = append(messages, streamMessage{seq: seq, subject: msg.Subject, item: item})
	}
	return messages
}

var deliveryDurables = []string{"delivery-events"}

func seedDeliverySettings(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := delivery.PutSettings(context.Background(), database.Pool, delivery.DeliverySettings{
		DeployRepo:           "acme/deploy",
		DeployWorkflowPath:   ".github/workflows/deploy.yaml",
		PRChecksWorkflowPath: ".github/workflows/pr.yaml",
		ProductionJobNames:   []string{"production"},
	}, model.Actor{Kind: "user", ID: dispatchTestLogin}); err != nil {
		t.Fatalf("seed the delivery settings: %v", err)
	}
}

func githubAppEnv(t *testing.T, apiBase string) map[string]string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate the test App key: %v", err)
	}
	encoded := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return map[string]string{
		"DISPATCH_APP_CLIENT_ID":   "Iv1.multiprocess",
		"DISPATCH_APP_ID":          "4242",
		"DISPATCH_APP_SLUG":        "multiprocess",
		"DISPATCH_APP_PEM_B64":     base64.StdEncoding.EncodeToString(encoded),
		"DISPATCH_GITHUB_API_BASE": apiBase,
	}
}
