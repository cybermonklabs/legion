//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	movesClientToken = "the-token-of-the-clients"
	movesRecords     = "$KV." + native.TransfersBucket + "."
	onlyOnTheOldPath = "notifications.github.example.app.ci.>"

	movesWrites, movesRequests = 5, 7
)

type oldSide struct {
	admin    *nats.Conn
	js       nats.JetStreamContext
	listener *listenertest.Listener
}

type moveStand struct {
	*pathStand
	oldSide
	signIn string
	token  string

	mu     sync.Mutex
	movers map[string]*realMover
	asked  int
}

func newMoveStand(t *testing.T) *moveStand {
	t.Helper()
	seed, key := testnats.User(t)
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"), testnats.StaticUser{NKey: key, Publish: []string{">"}, Subscribe: []string{">"}})
	s.start(t, []string{offersNative}, []string{offersNative})
	return s.movesSessions(t, s.startOldSide(t, seed, listenertest.Options{}))
}

func (p *pathStand) movesSessions(t *testing.T, old oldSide) *moveStand {
	t.Helper()
	at(t, `movesSessions: s := &moveStand{pathStand: p, oldSide: old, movers: map[stri`)
	s := &moveStand{pathStand: p, oldSide: old, movers: map[string]*realMover{}}
	at(t, `movesSessions: service := httptest.NewServer(http.HandlerFunc(s.carry))`)
	service := httptest.NewServer(http.HandlerFunc(s.carry))
	at(t, `movesSessions: t.Cleanup(service.Close)`)
	t.Cleanup(service.Close)
	at(t, `movesSessions: s.signIn, s.token = service.URL, filepath.Join(t.TempDir(), `)
	s.signIn, s.token = service.URL, filepath.Join(t.TempDir(), "token")
	at(t, `movesSessions: if err := os.WriteFile(s.token, []byte(s.platformToken(t, pa`)
	if err := os.WriteFile(s.token, []byte(s.platformToken(t, pathMover)), 0o600); err != nil {
		t.Fatal(err)
	}
	at(t, `movesSessions: return s`)
	return s
}

func (s *pathStand) startOldSide(t *testing.T, seed string, options listenertest.Options) (side oldSide) {
	t.Helper()
	at(t, `startOldSide: options.NATSURL, options.MachineID, options.Token, options.U`)
	options.NATSURL, options.MachineID, options.Token, options.Unprovisioned = s.hub, livetest.Machine, movesClientToken, true
	at(t, `startOldSide: options.Env = append(options.Env, bus.NkeySeedEnvVar+"="+see`)
	options.Env = append(options.Env, bus.NkeySeedEnvVar+"="+seed)
	at(t, `startOldSide: listenertest.Provision(t, s.hub, options.Env)`)
	listenertest.Provision(t, s.hub, options.Env)
	at(t, `startOldSide: admin, err := testnats.ConnectSeed(t, s.hub, seed)`)
	admin, err := testnats.ConnectSeed(t, s.hub, seed)
	at(t, `startOldSide: if err != nil {`)
	if err != nil {
		t.Fatal(err)
	}
	at(t, `startOldSide: t.Cleanup(admin.Close)`)
	t.Cleanup(admin.Close)
	at(t, `startOldSide: side.admin = admin`)
	side.admin = admin
	at(t, `startOldSide: if side.js, err = admin.JetStream(testnats.MaxWait(t)); err `)
	if side.js, err = admin.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	at(t, `startOldSide: transfers := topology.Store{Bucket: &nats.KeyValueConfig{Buc`)
	transfers := topology.Store{Bucket: &nats.KeyValueConfig{Bucket: native.TransfersBucket, Storage: nats.MemoryStorage}}.Config()
	at(t, `startOldSide: transfers.Metadata = map[string]string{bus.StreamIDMetadataK`)
	transfers.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	at(t, `startOldSide: testnats.CreateStreamOn(t, admin, transfers)`)
	testnats.CreateStreamOn(t, admin, transfers)
	at(t, `startOldSide: side.listener = listenertest.Start(t, options)`)
	side.listener = listenertest.Start(t, options)
	at(t, `startOldSide: testwait.Until(t, "the listener to serve, with its own consu`)
	testwait.Until(t, "the listener to serve, with its own consumer", func() (string, bool) {
		answer, err := http.Get(side.listener.URL + "/healthz")
		if err != nil {
			return err.Error(), false
		}
		defer answer.Body.Close()
		var health listenerwire.Health
		if err := json.NewDecoder(answer.Body).Decode(&health); err != nil {
			return err.Error(), false
		}
		return answer.Status + ", " + health.Role, answer.StatusCode == http.StatusOK && health.Role == listenerwire.RoleActive
	})
	at(t, `startOldSide: return side`)
	return side
}

func (s *moveStand) carry(w http.ResponseWriter, r *http.Request) {
	session := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/nats/sessions/"), "/path")
	body, err := io.ReadAll(r.Body)
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	s.mu.Lock()
	m := s.movers[session]
	s.asked++
	broker := s.brokers[s.asked%len(s.brokers)]
	var kill, after bool
	if m != nil {
		m.requests = append(m.requests, movesRequest{r.Method, string(body)})
		if kill = len(m.requests) == m.killAt; kill {
			after = m.killAfter
		}
	}
	s.mu.Unlock()
	if kill && !after {
		m.kill()
		panic(http.ErrAbortHandler)
	}
	request, err := http.NewRequestWithContext(r.Context(), r.Method, "http://"+broker.Addr+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	request.Header = r.Header.Clone()
	answer, err := http.DefaultTransport.RoundTrip(request)
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	defer answer.Body.Close()
	said, err := io.ReadAll(answer.Body)
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	if kill {
		m.kill()
		panic(http.ErrAbortHandler)
	}
	for name, values := range answer.Header {
		w.Header()[name] = values
	}
	w.WriteHeader(answer.StatusCode)
	_, _ = w.Write(said)
}

type movesRequest struct{ method, body string }

type realMover struct {
	*moveStand
	login       pathSession
	id, follows string
	oldToken    string
	oldLogin    *nats.Conn
	client      *listenertest.StandIn
	servers     string
	confirmed   uint64
	unread      uint64

	requests  []movesRequest
	killAt    int
	killAfter bool
	running   chan *exec.Cmd
}

// newMover is a session whose first token comes from broker and names path. Its program on the old path is connected
// and has not registered.
func (s *moveStand) newMover(t *testing.T, name string, broker *brokerProcess, path string) *realMover {
	t.Helper()
	at(t, `newMover: id := "ses_" + strings.Map(func(r rune) rune {`)
	id := "ses_" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, name)
	at(t, `newMover: m := &realMover{moveStand: s, id: id, follows: "notification`)
	m := &realMover{moveStand: s, id: id, follows: "notifications.team." + id, servers: s.hub, running: make(chan *exec.Cmd, 1)}
	at(t, `newMover: m.login = s.session(t, id)`)
	m.login = s.session(t, id)
	at(t, `newMover: token, told, problem := m.login.token(t, broker)`)
	token, told, problem := m.login.token(t, broker)
	at(t, `newMover: if told != path || problem != "" {`)
	if told != path || problem != "" {
		t.Fatalf("the token of %s names %q and %q, want %s", id, told, problem, path)
	}
	at(t, `newMover: m.oldToken = token`)
	m.oldToken = token
	at(t, `newMover: s.mu.Lock()`)
	s.mu.Lock()
	at(t, `newMover: s.movers[id] = m`)
	s.movers[id] = m
	at(t, `newMover: s.mu.Unlock()`)
	s.mu.Unlock()

	at(t, `newMover: m.client = listenertest.StartStandIn(t, s.admin, id, func(fr`)
	m.client = listenertest.StartStandIn(t, s.admin, id, func(frame listenertest.Frame) []string {
		if strings.Contains(string(frame.Msg.Data), "unread") {
			return []string{bus.RelayReplyReceived}
		}
		return []string{bus.RelayReplyReceived, bus.RelayReplyDone}
	})
	at(t, `newMover: return m`)
	return m
}

func (s *moveStand) mover(t *testing.T, name string) *realMover {
	t.Helper()
	at(t, `mover: m := s.newMover(t, name, s.brokers[0], "legacy")`)
	m := s.newMover(t, name, s.brokers[0], "legacy")
	at(t, `mover: m.oldLogin = m.login.admitted(t, m.oldToken, "legacy")`)
	m.oldLogin = m.login.admitted(t, m.oldToken, "legacy")
	at(t, `mover: if answer := m.registers(t); answer.status != http.StatusOK `)
	if answer := m.registers(t); answer.status != http.StatusOK {
		t.Fatalf("the registration of %s answered %d %s", m.id, answer.status, answer.body)
	}
	at(t, `mover: m.confirmed = m.mail(t, "first")`)
	m.confirmed = m.mail(t, "first")
	at(t, `mover: testwait.Until(t, m.id+" to have confirmed its first message`)
	testwait.Until(t, m.id+" to have confirmed its first message", func() (string, bool) {
		info := m.consumer(t)
		if info == nil {
			return "it has no consumer", false
		}
		return fmt.Sprintf("confirmed %d", info.AckFloor.Stream), info.AckFloor.Stream >= m.confirmed
	})
	at(t, `mover: m.unread = m.mail(t, "unread")`)
	m.unread = m.mail(t, "unread")
	at(t, `mover: m.hears(t, "unread")`)
	m.hears(t, "unread")
	at(t, `mover: return m`)
	return m
}

func (m *realMover) kill() { _ = (<-m.running).Process.Kill() }

type movesRegistered struct {
	status int
	body   string
	listenerwire.SubscribeResponse
}

func (r movesRegistered) elsewhere() bool {
	return r.status == http.StatusServiceUnavailable && strings.Contains(r.body, `"path_elsewhere"`)
}

func (m *realMover) registers(t *testing.T, also ...string) movesRegistered {
	t.Helper()
	return m.registration(t, sharedCredential(), m.id, append([]string{m.follows}, also...)...)
}

func sharedCredential() http.Header {
	return http.Header{"Authorization": {"Bearer " + movesClientToken}}
}

func (s oldSide) registerURL() string { return s.listener.URL + "/v1/interests/subscribe" }

func (s oldSide) registration(t *testing.T, credential http.Header, session string, topics ...string) (answered movesRegistered) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"session_id": session, "self_subscribed": true, "topics": topics, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, s.registerURL(), bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	request.Header = credential.Clone()
	request.Header.Set("Content-Type", "application/json")
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	text, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatal(err)
	}
	answered.status, answered.body = answer.StatusCode, string(text)
	if answered.status == http.StatusOK {
		if err := json.Unmarshal(text, &answered.SubscribeResponse); err != nil {
			t.Fatal(err)
		}
	}
	return answered
}

func (m *realMover) mail(t *testing.T, text string) uint64 {
	t.Helper()
	event := "evt-" + id.New()
	raw, err := json.Marshal(contracts.Envelope{
		EventID: event, Source: "agent", SourceEventID: event, Topic: m.follows, DedupeKey: event, IssuedAt: contracts.NowMillis(),
		PayloadSummary: text, Payload: text, TraceID: event,
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := m.js.Publish(m.follows, raw)
	if err != nil {
		t.Fatal(err)
	}
	return stored.Sequence
}

func (m *realMover) hears(t *testing.T, text string) {
	t.Helper()
	for !strings.Contains(string(m.client.Next(t).Msg.Data), text) {
	}
}

func (m *realMover) consumer(t *testing.T) (found *nats.ConsumerInfo) {
	t.Helper()
	for info := range m.js.Consumers(bus.Stream, nats.Context(testwait.Context(t))) {
		if info.Config.Durable != "" && slices.Contains(info.Config.FilterSubjects, m.follows) {
			if found != nil {
				t.Errorf("%s has two consumers, %s and %s", m.id, found.Name, info.Name)
			}
			found = info
		}
	}
	return found
}

func (m *realMover) record(t *testing.T) (native.Transfer, uint64) {
	t.Helper()
	stored, err := m.js.GetLastMsg("KV_"+native.TransfersBucket, movesRecords+m.id)
	if err != nil {
		t.Fatal(err)
	}
	record, err := native.DecodeTransfer(stored.Data)
	if err != nil {
		t.Fatal(err)
	}
	return record, stored.Sequence
}

func (m *realMover) hasARecord(t *testing.T) bool {
	t.Helper()
	_, err := m.js.GetLastMsg("KV_"+native.TransfersBucket, movesRecords+m.id)
	return err == nil
}

type realRun struct {
	mover       *realMover
	command     *exec.Cmd
	out, errout bytes.Buffer
}

func (m *realMover) run(t *testing.T, args ...string) *realRun {
	t.Helper()
	r := &realRun{mover: m, command: exec.CommandContext(t.Context(), cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-admin", Dir: "../envoy-admin"}),
		append([]string{"session", "move", m.id, "--to", "native", "--servers", m.servers, "--sign-in-url", m.signIn, "--token-file", m.token}, args...)...)}
	r.command.Stdout, r.command.Stderr = &r.out, &r.errout
	if err := r.command.Start(); err != nil {
		t.Fatal(err)
	}
	m.running <- r.command
	return r
}

func (r *realRun) end(t *testing.T) (string, int) {
	t.Helper()
	_ = r.command.Wait()
	select {
	case <-r.mover.running:
	default:
	}
	t.Logf("exit %d\n%s%s", r.command.ProcessState.ExitCode(), r.errout.String(), r.out.String())
	return r.out.String(), r.command.ProcessState.ExitCode()
}

func (m *realMover) isKilled(t *testing.T) {
	t.Helper()
	if result, code := m.run(t).end(t); result != "" || code != -1 {
		t.Fatalf("the command was to be killed, and it ended with %d and %q", code, result)
	}
}

func (m *realMover) isKilledAtRequest(t *testing.T, number int, after bool) {
	t.Helper()
	m.mu.Lock()
	m.killAt, m.killAfter = len(m.requests)+number, after
	m.mu.Unlock()
	m.isKilled(t)
}

func (m *realMover) isKilledAtWrite(t *testing.T, number int, after bool) {
	t.Helper()
	writes := 0
	relay := testnats.StartPublishRewriteRelayOn(t, m.hub, movesRecords+m.id, func(data []byte) ([]byte, error) {
		if writes++; writes != number {
			return data, nil
		}
		var err error
		if after {
			_, err = m.js.Publish(movesRecords+m.id, data)
		}
		m.kill()
		<-t.Context().Done()
		return data, err
	})
	m.servers = relay.URL()
	m.isKilled(t)
	m.servers = m.hub
}

func (m *realMover) state(t *testing.T) (path, link string, changes int) {
	t.Helper()
	read := m.readPath(t, m.brokers[0], m.id)
	path, _ = read["path"].(string)
	link, _ = read["link"].(string)
	all, _ := read["changes"].([]any)
	return path, link, len(all)
}

func (m *realMover) atMostOneSide(t *testing.T) {
	t.Helper()
	path, _, _ := m.state(t)
	if !m.hasARecord(t) {
		registered := m.registers(t)
		if path != "legacy" || registered.status != http.StatusOK {
			t.Errorf("without a record the service says %s and the listener answers %d %s", path, registered.status, registered.body)
		}
		return
	}
	if record, _ := m.record(t); record.State != native.TransferOpen && (record.Change == nil || record.Change.Side != native.SideNative) {
		t.Errorf("the killed move left the record %+v", record)
	}
	if registered := m.registers(t, m.follows+".too"); !registered.elsewhere() {
		t.Errorf("while its move is not over, the listener answers the registration of %s with %d %s", m.id, registered.status, registered.body)
	}
}

func (m *realMover) requireNative(t *testing.T) {
	t.Helper()
	result, code := m.run(t).end(t)
	want := fmt.Sprintf("handed over: native serves %s after %d, change 1\n", m.id, m.confirmed)
	if code != sessionmove.ExitDone || result != want {
		t.Fatalf("the move ended with %d and\n%s\nwant %s", code, result, want)
	}
	record, revision := m.record(t)
	path, link, changes := m.state(t)
	change := record.Change
	if record.State != native.TransferClosed || change == nil || change.Side != native.SideNative || change.Place != 1 || change.Link != link || path != "native" || changes != 1 {
		t.Errorf("the record is %+v with the change %+v, and the service says %s by the link %s after %d changes", record, change, path, link, changes)
	}
	if change.Start == nil || change.Start.Seq != m.confirmed || change.Start.Source != native.StartSourceServer || m.unread <= change.Start.Seq {
		t.Errorf("the place is %+v, and message %d was confirmed and %d not", change.Start, m.confirmed, m.unread)
	}
	if left := m.consumer(t); left != nil {
		t.Errorf("the old consumer %s is still there", left.Name)
	}
	if answer := m.registers(t); !answer.elsewhere() {
		t.Errorf("after the move the listener answers the registration with %d %s", answer.status, answer.body)
	}
	if !m.oldLogin.IsClosed() {
		t.Errorf("a login of the old path is still at the hub after the move")
	}
	m.login.refused(t, m.oldToken, "with a token of the old path after its move")
	m.login.requireAdmittedOn(t, "native")
	heard := m.client.Frames()
	m.mail(t, "after the move")

	result, code = m.run(t).end(t)
	if code != sessionmove.ExitDone || result != want {
		t.Errorf("the second start ended with %d and\n%s", code, result)
	}
	if _, now := m.record(t); now != revision {
		t.Errorf("the second start wrote the record: %d became %d", revision, now)
	}
	if _, now, changes := m.state(t); now != link || changes != 1 {
		t.Errorf("the second start changed the path: the link %s became %s, with %d changes", link, now, changes)
	}
	if now := m.client.Frames(); now != heard {
		t.Errorf("the old side delivered %d messages after the move", now-heard)
	}
}

func (m *realMover) requireLegacy(t *testing.T, changes int) {
	t.Helper()
	record, _ := m.record(t)
	path, link, now := m.state(t)
	if record.State != native.TransferClosed || record.Change != nil && record.Change.Side != native.SideLegacy || !record.Kept || path != "legacy" || now != changes {
		t.Errorf("the record is %+v with the change %+v, and the service says %s after %d changes, want %d", record, record.Change, path, now, changes)
	}
	m.mu.Lock()
	first := slices.IndexFunc(m.requests, func(r movesRequest) bool { return r.method == http.MethodPut })
	late := m.requests[first].body
	m.mu.Unlock()
	for _, broker := range m.brokers {
		status, answer := newPlainBroker(broker.Addr).callAs(t, http.MethodPut, "/v1/nats/sessions/"+m.id+"/path", m.platformToken(t, pathMover), "application/json", late)
		if answer["path"] != "legacy" {
			t.Errorf("the late first request = %d %v, want an answer that names legacy", status, answer)
		}
	}
	if late, same, count := m.state(t); late != "legacy" || same != link || count != changes {
		t.Errorf("the late first request made the path %s by %s after %d changes, want legacy by %s after %d", late, same, count, link, changes)
	}
	m.login.requireAdmittedOn(t, "legacy")
	answer := m.registers(t)
	if answer.status != http.StatusOK || answer.Delivery == nil || answer.Delivery.Gap != nil && *answer.Delivery.Gap {
		t.Fatalf("the registration after the way back answered %d %s, want no gap", answer.status, answer.body)
	}
	if info := m.consumer(t); info == nil || info.AckFloor.Stream >= m.unread {
		t.Errorf("the consumer after the way back is %+v, and message %d was not confirmed", info, m.unread)
	}
	m.hears(t, "while nobody served")
	m.mail(t, "after the way back")
	m.hears(t, "after the way back")
}

func (m *realMover) followsAnOldTopic(t *testing.T) {
	t.Helper()
	hub := livetest.Hub{JS: m.js, ID: m.id, Follows: m.follows}
	hub.FollowsToo(t, m.consumer(t), onlyOnTheOldPath)
}

func (m *realMover) ends(t *testing.T, code int, begins string, holds ...string) {
	t.Helper()
	result, got := m.run(t).end(t)
	if got != code || !strings.HasPrefix(result, begins) || slices.ContainsFunc(holds, func(text string) bool { return !strings.Contains(result, text) }) {
		t.Fatalf("the move ended with %d and\n%s\nwant %d, %q and %q", got, result, code, begins, holds)
	}
}

func (m *realMover) operatorSets(t *testing.T, move int, from, to string) {
	t.Helper()
	m.pathStand.move(t, m.id, pathAsked{Transfer: moveID(move), From: from, To: to})
}

func (m *realMover) awaitOldEnded(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the service to say that the old path has ended", func() (any, bool) {
		status, answer := newPlainBroker(m.brokers[0].Addr).callAs(t, http.MethodGet, "/v1/nats/sessions/"+m.id+"/path", m.operatorToken(t), "", "")
		if status != http.StatusOK && status != http.StatusTooManyRequests {
			t.Fatalf("the stored path of %s = %d %v", m.id, status, answer)
		}
		changes, _ := answer["changes"].([]any)
		if len(changes) > 0 {
			if newest, _ := changes[len(changes)-1].(map[string]any); newest["from_path_ended"] == true {
				return changes, true
			}
		}
		testwait.Pause(2 * time.Second)
		return changes, false
	})
}

func TestACommandMovesASessionWithTheRealSignIn(t *testing.T) {
	t.Parallel()
	s := newMoveStand(t)
	t.Run("not killed", func(t *testing.T) {
		t.Parallel()
		m := s.mover(t, "is not killed")
		m.requireNative(t)
		m.mu.Lock()
		defer m.mu.Unlock()
		if sent := len(m.requests); sent != movesRequests+1 {
			t.Errorf("a move and its second start send %d requests, and the cases kill it at %d of a move", sent, movesRequests)
		}
	})
	s.killedAtEach(t, "write", movesWrites, (*realMover).isKilledAtWrite)
}

func TestACommandKilledAtARequestMovesASessionWithTheRealSignIn(t *testing.T) {
	t.Parallel()
	newMoveStand(t).killedAtEach(t, "request", movesRequests, (*realMover).isKilledAtRequest)
}

func (s *moveStand) killedAtEach(t *testing.T, act string, count int, kill func(m *realMover, t *testing.T, number int, after bool)) {
	for _, after := range []bool{false, true} {
		when := map[bool]string{false: "before", true: "after"}[after]
		for number := 1; number <= count; number++ {
			name := fmt.Sprintf("killed %s %s %d", when, act, number)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				m := s.mover(t, "is "+name)
				kill(m, t, number, after)
				m.atMostOneSide(t)
				m.requireNative(t)
			})
		}
	}
}

func TestACommandEndsOnTheOldPathWithTheRealSignIn(t *testing.T) {
	t.Parallel()
	s := newMoveStand(t)
	t.Run("back", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			changes int
			set     func(t *testing.T, m *realMover)
		}{
			{"after the change", 2, func(t *testing.T, m *realMover) {
				m.isKilledAtRequest(t, 2, true)
				m.atMostOneSide(t)
				m.mail(t, "while nobody served")
				m.followsAnOldTopic(t)
				m.ends(t, sessionmove.ExitRefused, "went back: legacy serves "+m.id+", change 2\n", "only_old_path")
			}},
			{"after a first request that was late", 2, func(t *testing.T, m *realMover) {
				m.isKilledAtRequest(t, 2, false)
				m.atMostOneSide(t)
				m.mail(t, "while nobody served")
				m.followsAnOldTopic(t)
				m.ends(t, sessionmove.ExitRefused, "went back: legacy serves "+m.id+", change 2\n", "only_old_path")
			}},
			{"killed before the request for the way back", 2, func(t *testing.T, m *realMover) {
				m.isKilledAtRequest(t, 2, true)
				m.mail(t, "while nobody served")
				m.followsAnOldTopic(t)
				m.isKilledAtRequest(t, 4, false)
				m.atMostOneSide(t)
				m.ends(t, sessionmove.ExitRefused, "went back: legacy serves "+m.id+", change 2\n")
			}},
			{"killed after the request for the way back", 2, func(t *testing.T, m *realMover) {
				m.isKilledAtRequest(t, 2, true)
				m.mail(t, "while nobody served")
				m.followsAnOldTopic(t)
				m.isKilledAtRequest(t, 4, true)
				m.atMostOneSide(t)
				m.ends(t, sessionmove.ExitRefused, "went back: legacy serves "+m.id+", change 2\n")
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := s.mover(t, "goes back "+tc.name)
				tc.set(t, m)
				m.requireLegacy(t, tc.changes)
			})
		}
	})
	t.Run("set by hand", func(t *testing.T) {
		t.Parallel()
		for i, tc := range []struct {
			name    string
			changes int
			set     func(t *testing.T, m *realMover, move int)
		}{
			{"a new link before the first request", 0, func(t *testing.T, m *realMover, _ int) {
				m.isKilledAtRequest(t, 2, false)
				m.mail(t, "while nobody served")
				m.giveNewLink(t, m.brokers[0], m.id)
				m.atMostOneSide(t)
				m.ends(t, sessionmove.ExitRefused, "given up: legacy serves "+m.id+". ", "other_path")
			}},
			{"to legacy after the change", 2, func(t *testing.T, m *realMover, move int) {
				m.isKilledAtRequest(t, 2, true)
				m.mail(t, "while nobody served")
				m.awaitOldEnded(t)
				m.operatorSets(t, move, "native", "legacy")
				m.atMostOneSide(t)
				m.ends(t, sessionmove.ExitRefused, "went back: legacy serves "+m.id+", change 2\n", "other_path")
			}},
			{"to native before the first request and then to legacy", 2, func(t *testing.T, m *realMover, move int) {
				m.isKilledAtRequest(t, 2, false)
				m.mail(t, "while nobody served")
				m.operatorSets(t, move, "legacy", "native")
				m.ends(t, sessionmove.ExitOpen, "still open: move ", "waits for a person", "other_path", "The sign-in service says native. Nobody serves "+m.id+" now.")
				m.atMostOneSide(t)
				m.operatorSets(t, move+100, "native", "legacy")
				m.ends(t, sessionmove.ExitRefused, "given up: legacy serves "+m.id+". ")
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := s.mover(t, "is set by hand "+tc.name)
				tc.set(t, m, 1000+i)
				m.requireLegacy(t, tc.changes)
			})
		}
		t.Run("to legacy after the permission and then to native", func(t *testing.T) {
			t.Parallel()
			m := s.mover(t, "is set by hand after the permission")
			m.isKilledAtWrite(t, 4, true)
			m.atMostOneSide(t)
			m.operatorSets(t, 2001, "native", "legacy")
			m.ends(t, sessionmove.ExitOpen, "still open: move ", "waits for a person", "other_path", "The sign-in service says legacy. Nobody serves "+m.id+" now.")
			m.atMostOneSide(t)
			m.operatorSets(t, 2002, "legacy", "native")
			m.ends(t, sessionmove.ExitDone, fmt.Sprintf("handed over: native serves %s after %d, change 3\n", m.id, m.confirmed))
			record, _ := m.record(t)
			path, link, _ := m.state(t)
			if record.State != native.TransferClosed || record.Change == nil || record.Change.Side != native.SideNative || record.Change.Link != link || record.Change.Start == nil || record.Change.Start.Seq != m.confirmed || path != "native" {
				t.Errorf("the record is %+v with %+v, and the service says %s by %s", record, record.Change, path, link)
			}
			if answer := m.registers(t); !answer.elsewhere() || m.consumer(t) != nil {
				t.Errorf("after the move the listener answers %d %s, with the consumer %v", answer.status, answer.body, m.consumer(t))
			}
			m.login.requireAdmittedOn(t, "native")
		})
	})
}
