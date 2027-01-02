//go:build unix

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/relaywire"
	"github.com/sjawhar/envoy/testpool"
)

const (
	cutBroker        = "system:serviceaccount:example-ns:example-broker"
	cutReader        = "system:serviceaccount:example-ns:example-reader"
	cutGoogle        = "envoy-nats-google"
	cutBound         = 10 * time.Second
	soon             = 30 * time.Second
	hubClockAhead    = 6 * time.Second
	listsLate        = 5 * time.Second
	serverThatIsLate = "n3"
)

func cutMachine(name string) string {
	return "example-" + name + "@example-project.iam.gserviceaccount.com"
}

type heldSignIn struct{ judged, goOn chan struct{} }

type doorServer struct{ name, url string }

// hubDoor is the one address of a set's servers, as a Kubernetes Service is. It gives each connection a
// server by chance, shows the auth processes the clock of one server ahead of the others, and can hold the
// auth service's next answer to a sign-in and have each list of one server come late.
type hubDoor struct {
	url     string
	servers []doorServer
	ended   chan struct{}

	mu        sync.Mutex
	next      *heldSignIn
	listOf    string
	firstList chan time.Time
	late      string
	conns     map[net.Conn]struct{}
}

func startHubDoor(t *testing.T, servers ...doorServer) *hubDoor {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	d := &hubDoor{url: "nats://" + listener.Addr().String(), servers: servers, ended: make(chan struct{}), conns: map[net.Conn]struct{}{}}
	var passing sync.WaitGroup
	passing.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			passing.Go(func() { d.pass(client) })
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		d.mu.Lock()
		close(d.ended)
		for conn := range d.conns {
			_ = conn.Close()
		}
		d.mu.Unlock()
		passing.Wait()
	})
	return d
}

func (d *hubDoor) opened(conns ...net.Conn) (closeAll func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, conn := range conns {
		d.conns[conn] = struct{}{}
		select {
		case <-d.ended:
			_ = conn.Close()
		default:
		}
	}
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
			delete(d.conns, conn)
		}
	}
}

func (d *hubDoor) pass(client net.Conn) {
	to := d.servers[rand.IntN(len(d.servers))]
	server, err := net.Dial("tcp", strings.TrimPrefix(to.url, "nats://"))
	if err != nil {
		_ = client.Close()
		return
	}
	closeAll := d.opened(client, server)
	defer closeAll()
	var answers sync.WaitGroup
	defer answers.Wait()
	answers.Go(func() {
		defer closeAll()
		d.passAnswers(to.name, server, client)
	})
	defer closeAll()
	var writing sync.Mutex
	write := func(message []byte) error {
		writing.Lock()
		defer writing.Unlock()
		_, err := server.Write(message)
		return err
	}
	lines := bufio.NewReader(client)
	for {
		line, payload, fields, err := testnats.ReadMessage(lines, "PUB", "HPUB")
		if err != nil {
			return
		}
		message := append(line, payload...)
		if held := d.holds(fields); held != nil {
			close(held.judged)
			answers.Go(func() {
				select {
				case <-held.goOn:
					_ = write(message)
				case <-d.ended:
				}
			})
			continue
		}
		if write(message) != nil {
			return
		}
	}
}

func (d *hubDoor) holds(fields []string) *heldSignIn {
	const signInAnswers = "$SYS._INBOX."
	if len(fields) < 3 || !strings.HasPrefix(fields[1], signInAnswers) {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	held := d.next
	d.next = nil
	return held
}

func (d *hubDoor) holdNextAnswer() *heldSignIn {
	held := &heldSignIn{judged: make(chan struct{}), goOn: make(chan struct{})}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.next = held
	return held
}

func (d *hubDoor) delayListsOf(server string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.late = server
}

func (d *hubDoor) isLate(list []byte) bool {
	var from struct {
		Server struct {
			Name string `json:"name"`
		} `json:"server"`
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.late != "" && json.Unmarshal(list, &from) == nil && from.Server.Name == d.late
}

func (d *hubDoor) passAnswers(name string, server, client net.Conn) {
	var writing sync.Mutex
	write := func(message []byte) error {
		writing.Lock()
		defer writing.Unlock()
		_, err := client.Write(message)
		return err
	}
	var held sync.WaitGroup
	defer held.Wait()
	lines := bufio.NewReader(server)
	for {
		line, payload, fields, err := testnats.ReadMessage(lines, "MSG", "HMSG")
		if err != nil {
			return
		}
		comesLate := false
		if fields[0] == "MSG" {
			late, isList := withClockAhead(payload)
			if isList {
				d.noteList(name)
				comesLate = d.isLate(payload)
			}
			if isList && name == serverThatIsLate {
				fields[len(fields)-1] = strconv.Itoa(len(late))
				line, payload = []byte(strings.Join(fields, " ")+"\r\n"), append(late, "\r\n"...)
			}
		}
		message := append(line, payload...)
		if comesLate {
			held.Go(func() {
				testwait.Within(d.ended, listsLate)
				_ = write(message)
			})
			continue
		}
		if write(message) != nil {
			return
		}
	}
}

func (d *hubDoor) nextListOf(server string) <-chan time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listOf, d.firstList = server, make(chan time.Time, 1)
	return d.firstList
}

func (d *hubDoor) noteList(server string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.firstList != nil && d.listOf == server {
		d.firstList <- time.Now()
		d.firstList = nil
	}
}

func withClockAhead(payload []byte) ([]byte, bool) {
	var list map[string]any
	if json.Unmarshal(payload, &list) != nil {
		return nil, false
	}
	data, _ := list["data"].(map[string]any)
	connections, _ := data["connections"].([]any)
	if connections == nil {
		return nil, false
	}
	ahead := func(fields map[string]any, name string) {
		text, _ := fields[name].(string)
		if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
			fields[name] = at.Add(hubClockAhead).Format(time.RFC3339Nano)
		}
	}
	ahead(data, "now")
	for _, each := range connections {
		ahead(each.(map[string]any), "start")
	}
	changed, err := json.Marshal(list)
	return changed, err == nil
}

type cutStand struct {
	*pathStand
	hubs      []*testnats.HubProcess
	door      *hubDoor
	routes    *forwarder
	google    *oidctest.Issuer
	googleKey *oidctest.Key
	outsider  *nats.Conn
	mailSeed  string
	db        *pgxpool.Pool
	moves     atomic.Int64
	login     time.Duration
	uncut     bool
}

// newCutStand has the hub keep a session for its ten minutes, so nothing but a cut ends a connection.
const (
	frozenLogin         = 20 * time.Second
	frozenLoginAndSpare = 25 * time.Second
)

func frozenBuild() cmdtest.Command {
	return timedBuild(frozenLogin.String(), (frozenLoginAndSpare - frozenLogin).String(), frozenLoginAndSpare.String())
}

func newCutStand(t *testing.T, machines ...string) *cutStand {
	t.Helper()
	return newCutStandOn(t, deployedTimesBuild(), machines...)
}

func newCutStandOn(t *testing.T, build cmdtest.Command, machines ...string) *cutStand {
	t.Helper()
	s := newStoppedCutStand(t, build, machines...)
	s.startCutting(t, []string{offersNative}, []string{offersNative})
	return s
}

func newStoppedCutStand(t *testing.T, build cmdtest.Command, machines ...string) *cutStand {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	mailSeed, mailKey := testnats.User(t)
	routes := startForwarder(t)
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "hubprocess", Target: "../../internal/testnats/cmd/hubprocess"})
	hubs := testnats.StartCalloutHubProcesses(t, binary, keys, func(server, address string) string {
		if server != "n3" {
			return address
		}
		routes.route(address)
		return strings.TrimPrefix(routes.url, "http://")
	}, testnats.StaticUser{NKey: mailKey, Publish: []string{">"}, Subscribe: []string{">"}})
	var behind []doorServer
	for _, hub := range hubs {
		behind = append(behind, doorServer{hub.Name(), hub.URL()})
	}
	databaseURL := storetest.URL(t)
	google, github := oidctest.New(t), oidctest.New(t)
	googleKey := google.PublishKey(t, "google-key")
	github.PublishKey(t, "github-key")
	s := &cutStand{hubs: hubs, door: startHubDoor(t, behind...), routes: routes, google: google, googleKey: googleKey, login: 10 * time.Minute}
	if slices.Equal(build.Flags, frozenBuild().Flags) {
		s.login = frozenLogin
	}
	s.pathStand = newPathStandAt(t, databaseURL, build, keys, s.door.url)
	db, err := testpool.NewPool(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	s.db = db
	s.mailSeed = mailSeed
	s.sendFrom(t, hubs[0])

	services := "BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " session-move/-/*=" + pathMover + " jsread/-/*=" + cutReader + " connection-cut/-/*=" + cutBroker
	for _, name := range machines {
		services += " measure/-/*=google:" + cutMachine(name)
	}
	s.env = append(append(s.env, googleExchangeEnv(t, databaseURL, s.cluster, github, google, longAccessSeconds)...), services,
		"BROKER_NATS_GOOGLE_AUDIENCE="+cutGoogle, "BROKER_NATS_SERVER_NAMES=n1,n2,n3",
		natscred.ServiceTokenFileEnvVar+"="+writeTempFile(t, "nats-token", []byte(s.platformToken(t, cutBroker)+"\n")))
	t.Logf("each client is nats.go %s", nats.Version)
	return s
}

// withoutTheCut has the copies run as a stack without the cut runs them: BROKER_NATS_SERVICES lists no
// connection-cut entry, and neither BROKER_NATS_SERVER_NAMES nor the cut's own login token is set. No copy
// then cuts a connection, and one whose right ended stays until its login at the hub ends.
func (s *cutStand) withoutTheCut() {
	s.env = slices.DeleteFunc(s.env, func(setting string) bool {
		return strings.HasPrefix(setting, "BROKER_NATS_SERVER_NAMES=") || strings.HasPrefix(setting, natscred.ServiceTokenFileEnvVar+"=")
	})
	s.takeOut("connection-cut")
	s.uncut = true
}

// takeOut leaves the entries of kind out of BROKER_NATS_SERVICES, for the copies that start from now on.
func (s *cutStand) takeOut(kind string) {
	for i, setting := range s.env {
		if entries, ok := strings.CutPrefix(setting, "BROKER_NATS_SERVICES="); ok {
			s.env[i] = "BROKER_NATS_SERVICES=" + strings.Join(slices.DeleteFunc(strings.Fields(entries), func(entry string) bool {
				return strings.HasPrefix(entry, kind+"/")
			}), " ")
		}
	}
}

// startCutting starts the copies and waits until each signs in at each server to cut connections, or, at a
// stand withoutTheCut, until each says that it cuts none.
func (s *cutStand) startCutting(t *testing.T, settings ...[]string) {
	t.Helper()
	s.start(t, settings...)
	if s.uncut {
		for _, broker := range s.brokers {
			broker.AwaitRecord(t, "NATS connection cut", map[string]any{"state": "off"})
		}
		return
	}
	for _, hub := range s.hubs {
		s.awaitCutsAt(t, hub.Name())
	}
}

func (s *cutStand) awaitCutsAt(t *testing.T, server string) {
	t.Helper()
	for _, broker := range s.brokers {
		testwait.WithinPolling(t, time.Minute, 50*time.Millisecond, "an auth process to sign in at "+server+" to cut connections", func() bool {
			return len(recordsWith(broker.Log(), cutSignedIn, map[string]any{"server": server})) > 0
		})
	}
}

func (s *cutStand) sendFrom(t *testing.T, hub *testnats.HubProcess) {
	t.Helper()
	outsider, err := testnats.ConnectSeed(t, hub.URL(), s.mailSeed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(outsider.Close)
	s.outsider = outsider
}

func (s *cutStand) serverWithoutSignIns(t *testing.T) (alone, beside *testnats.HubProcess) {
	t.Helper()
	for i, hub := range s.hubs {
		if !hub.HasClient(t, "envoy-broker-callout") {
			return hub, s.hubs[(i+1)%len(s.hubs)]
		}
	}
	t.Fatal("UNKNOWN: an auth process answers sign-ins at each server, so none can stand still without holding some up")
	return nil, nil
}

// sessionMail is mail that runs to and from one connection of a session, on whichever path it is.
type sessionMail struct{ to, from *mail }

func (p pathSession) nativeSubjects(t *testing.T, conn *nats.Conn) (to, from string) {
	t.Helper()
	contextID, err := p.contextAt(conn)
	if err != nil {
		t.Fatal(err)
	}
	heartbeat, err := native.SessionServiceSubject(native.HeartbeatVerb, p.name, contextID)
	if err != nil {
		t.Fatal(err)
	}
	answers, err := native.SessionServiceReplyPrefix(p.name, contextID)
	if err != nil {
		t.Fatal(err)
	}
	return answers + ".mail", heartbeat
}

func (s *cutStand) nativeMail(t *testing.T, p pathSession, conn *nats.Conn) sessionMail {
	t.Helper()
	to, from := p.nativeSubjects(t, conn)
	return sessionMail{
		to:   startMail(t, "the first mail to "+p.name+" on its native path", to, s.outsider, conn),
		from: startMail(t, "the first mail from "+p.name+" on its native path", from, conn, s.outsider),
	}
}

func (m sessionMail) requireFlows(t *testing.T, whose string) {
	t.Helper()
	to, from := m.to.sent.Load(), m.from.sent.Load()
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "mail to and from "+whose, func() bool {
		return m.to.heard.Load() > to && m.from.heard.Load() > from
	})
}

func (s *cutStand) requireStays(t *testing.T, conn *nats.Conn, signedIn time.Time, whose string) {
	t.Helper()
	err := conn.FlushTimeout(5 * time.Second)
	if err == nil {
		return
	}
	if took := time.Since(signedIn); took >= s.login {
		t.Fatalf("UNKNOWN: the connection of %s was looked at %s after it signed in, when its own login is over", whose, took)
	}
	t.Errorf("the connection of %s ended with another one: %v (%v)", whose, err, conn.LastError())
}

func onEachTransport(t *testing.T, hub *testnats.HubProcess, run func(t *testing.T, transport, url string)) {
	t.Helper()
	for transport, url := range map[string]string{"tcp": hub.URL(), "websocket": hub.WebSocketURL()} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			run(t, transport, url)
		})
	}
}

func valueOf[T any](t *testing.T, s *cutStand, sql string, args ...any) T {
	t.Helper()
	var got T
	if err := s.db.QueryRow(t.Context(), sql, args...).Scan(&got); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return got
}

func (s *cutStand) awaitRow(t *testing.T, number int64, what, condition string) {
	t.Helper()
	testwait.WithinPolling(t, soon, 10*time.Millisecond, fmt.Sprintf("row %d %s", number, what), func() bool {
		return valueOf[bool](t, s, `select `+condition+` from nats_cuts where number = $1`, number)
	})
}

func (s *cutStand) awaitCutOf(t *testing.T, number int64) {
	t.Helper()
	s.awaitRow(t, number, "to be finished", `finished_at is not null`)
}

func (s *cutStand) in(t *testing.T, p pathSession, url, token string) *nats.Conn {
	t.Helper()
	return p.letIn(t, func() (*nats.Conn, error) { return p.signInAt(url, token) })
}

func (s *cutStand) legacySession(t *testing.T, name string) (pathSession, string) {
	t.Helper()
	p := s.session(t, name)
	token, told, problem := p.token(t, s.brokers[0])
	if told != "legacy" || problem != "" {
		t.Fatalf("a token of %s names the path %q and the problem %q, want legacy and none", name, told, problem)
	}
	return p, token
}

func (s *cutStand) nextMove() pathAsked {
	return pathAsked{Transfer: moveID(int(s.moves.Add(1))), From: "legacy", To: "native"}
}

func (s *cutStand) changePath(t *testing.T, session string, asked pathAsked) int64 {
	t.Helper()
	status, answer := s.askOf(t, s.brokers[rand.IntN(len(s.brokers))], session, asked)
	if status != http.StatusOK || answer["from_path_ended"] != false {
		t.Fatalf("the change of %s = %d %v, want 200 with the old path not ended yet", session, status, answer)
	}
	return valueOf[int64](t, s, `select coalesce(cut_number, 0) from session_path_changes where session = $1 order by place desc limit 1`, session)
}

// Sent counts also the messages that the sender had no connection for any more.
type mail struct {
	sent, heard atomic.Int64
	last        atomic.Pointer[time.Time]
}

func (s *cutStand) mailTo(t *testing.T, p pathSession, conn *nats.Conn) *mail {
	t.Helper()
	return startMail(t, "the first mail to "+p.name, relaywire.DeliverSubject(p.name), s.outsider, conn)
}

func (s *cutStand) mailFrom(t *testing.T, p pathSession, conn *nats.Conn) *mail {
	t.Helper()
	return startMail(t, "the first mail from "+p.name, contracts.AgentStreamFramesSubject(p.name), conn, s.outsider)
}

func startMail(t *testing.T, what, subject string, from, to *nats.Conn) *mail {
	t.Helper()
	m := &mail{}
	if _, err := to.Subscribe(subject, func(msg *nats.Msg) {
		number, _ := strconv.ParseInt(string(msg.Data), 10, 64)
		now := time.Now()
		m.last.Store(&now)
		m.heard.Store(number)
	}); err != nil {
		t.Fatal(err)
	}
	if err := to.FlushTimeout(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var sending sync.WaitGroup
	sending.Go(func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				_ = from.Publish(subject, strconv.AppendInt(nil, m.sent.Add(1), 10))
			}
		}
	})
	t.Cleanup(func() {
		close(stop)
		sending.Wait()
	})
	testwait.WithinPolling(t, soon, 10*time.Millisecond, what, func() bool { return m.heard.Load() > 0 })
	return m
}

func requireCutInTime(t *testing.T, conn *nats.Conn, since time.Time, whose string) {
	t.Helper()
	testwait.WithinPolling(t, time.Until(since.Add(cutBound)), 10*time.Millisecond, "the connection of "+whose+" to be cut", conn.IsClosed)
	t.Logf("the connection of %s was cut %s after its right ended", whose, time.Since(since).Round(time.Millisecond))
}

func (s *cutStand) requireLogged(t *testing.T, user, cause, server string, ends ...int64) {
	t.Helper()
	testwait.WithinPolling(t, soon, 50*time.Millisecond, fmt.Sprintf("an auth process to log that it cut %s at %s for %s", user, server, cause), func() bool {
		return slices.ContainsFunc(s.brokers, func(broker *brokerProcess) bool {
			return slices.ContainsFunc(recordsWith(broker.Log(), cutOfOne, map[string]any{"user": user, "cause": cause, "server": server, "outcome": "cut"}), func(line map[string]any) bool {
				_, numbered := line["connection"].(float64)
				_, sized := line["pending_bytes"].(float64)
				of, _ := line["ends"].([]any)
				return numbered && sized && !slices.ContainsFunc(ends, func(end int64) bool { return !slices.Contains(of, any(float64(end))) })
			})
		})
	})
}

type endAnswer struct {
	At     time.Time `json:"ended_at"`
	Number int64     `json:"cut"`
	err    error
}

func (s *cutStand) end(t *testing.T, body map[string]any) (at time.Time, number int64) {
	t.Helper()
	answer := testwait.Receive(t, fmt.Sprintf("the end of %v to be stored", body), s.endMeanwhile(t, body))
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	return answer.At, answer.Number
}

func (s *cutStand) endMeanwhile(t *testing.T, body map[string]any) <-chan endAnswer {
	t.Helper()
	body["reason"] = "example"
	text, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+s.brokers[rand.IntN(len(s.brokers))].Addr+"/v1/nats/ends", bytes.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+s.operatorToken(t))
	request.Header.Set("Content-Type", "application/json")
	stored := make(chan endAnswer, 1)
	go func() {
		var answer endAnswer
		defer func() { stored <- answer }()
		response, err := brokerHTTP.Do(request)
		if err != nil {
			answer.err = err
			return
		}
		defer response.Body.Close()
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK || answer.At.IsZero() || answer.Number == 0 {
			answer.err = fmt.Errorf("the end of %s = %d with %+v (%v), want 200 with its time and its row", text, response.StatusCode, answer, err)
		}
	}()
	return stored
}

func (s *pathStand) podToken(t *testing.T, pod string) string {
	t.Helper()
	return s.podTokenFor(t, pod, 10*time.Minute)
}

func (s *pathStand) podTokenFor(t *testing.T, pod string, left time.Duration) string {
	t.Helper()
	claims := s.cluster.Claims(cutReader, pathHubAudience)
	claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(left).Unix()
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
	return s.cluster.Mint(t, s.key, claims)
}

func (s *cutStand) machineToken(t *testing.T, name string, issued time.Time) string {
	t.Helper()
	claims := s.google.Claims("1234567890", cutGoogle)
	claims["email"], claims["email_verified"] = cutMachine(name), true
	claims["iat"], claims["exp"] = issued.Unix(), issued.Add(10*time.Minute).Unix()
	return s.google.Mint(t, s.googleKey, claims)
}

func serviceAt(url, token string) (*nats.Conn, error) {
	return nats.Connect(url, nats.UserInfo(natscred.ServiceUser, token), nats.NoReconnect(), nats.Timeout(10*time.Second))
}

func requireServiceIn(t *testing.T, url, token, whose string) *nats.Conn {
	t.Helper()
	conn, err := serviceAt(url, token)
	if err != nil {
		t.Fatalf("the hub refused %s: %v", whose, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (s *cutStand) requireServiceOut(t *testing.T, token, whose string) {
	t.Helper()
	for _, hub := range s.hubs {
		for _, url := range []string{hub.URL(), hub.WebSocketURL()} {
			if conn, err := serviceAt(url, token); err == nil {
				conn.Close()
				t.Errorf("the hub's server %s let %s in", hub.Name(), whose)
			} else if !s.wasRefused(err) {
				t.Errorf("the sign-in of %s at %s ended with %v, want the hub's refusal", whose, hub.Name(), err)
			}
		}
	}
}

// wasRefused reports whether a sign-in at one of the hub's servers ended with err because that server refused
// it. The server closes the connection right after its refusal. A WebSocket client that is still writing its
// sign-in then ends with the failed write and never reads the refusal. It ends the same way when the server
// closes for another reason, so the server's log decides.
func (s *cutStand) wasRefused(err error) bool {
	if errors.Is(err, nats.ErrAuthorization) {
		return true
	}
	var closed *net.OpError
	brokenOff := errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
	if !brokenOff || !errors.As(err, &closed) {
		return false
	}
	client := fmt.Sprintf(" %v - wid:", closed.Source)
	return slices.ContainsFunc(s.hubs, func(hub *testnats.HubProcess) bool {
		return hub.WebSocketURL() == "ws://"+closed.Addr.String() && testwait.Holds(5*time.Second, 10*time.Millisecond, func() bool {
			return slices.ContainsFunc(strings.Split(hub.Log(), "\n"), func(line string) bool {
				return strings.Contains(line, client) && strings.Contains(line, " - authentication error")
			})
		})
	})
}

func (s *cutStand) overdue(t *testing.T) []map[string]float64 {
	t.Helper()
	var counts []map[string]float64
	for _, broker := range s.brokers {
		counts = append(counts, scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_cut_overdue_total"))
	}
	return counts
}
