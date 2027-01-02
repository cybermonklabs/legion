//go:build unix

package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

// nativeHub is a server of the new set, on the file that the hub component renders for it. It is a process of
// its own, so that it can be the nats-server that NATS publishes: releasedNATSServer names that one, and
// without it the server is this module's own.
type nativeHub struct {
	binary, dir      string
	address, monitor string
	name, cluster    string
	file             string
	process          *cmdtest.Process
}

const (
	releasedNATSServer = "CIPHERD_RELEASED_NATS_SERVER"
	renderedNativeFile = "../../infra/core/testdata/authorization-native.golden"
)

type nativeStore struct{ stream, account, subjects string }

// nativeStores are the stores that the layout's table places on the new servers.
var nativeStores = sync.OnceValue(func() []nativeStore {
	layout, err := natslayout.Declared(natslayout.StepNative, natslayout.Inputs{})
	if err != nil {
		panic(err)
	}
	subjects := map[string]string{native.MailboxStream: native.SessionMailboxPrefix + ">"}
	for n := range topology.RoleMailStreams {
		subjects[n.Name()] = n.Prefix() + "*.*.*"
	}
	var stores []nativeStore
	for _, account := range layout.Accounts {
		if account.JetStream == nil {
			continue
		}
		for _, stream := range account.JetStream.Streams {
			kept := subjects[stream]
			if bucket, isBucket := strings.CutPrefix(stream, "KV_"); isBucket {
				kept = "$KV." + bucket + ".>"
			}
			stores = append(stores, nativeStore{stream, account.Name, kept})
		}
	}
	return stores
})

func storesOf(account string) []string {
	var streams []string
	for _, store := range nativeStores() {
		if store.account == account {
			streams = append(streams, store.stream)
		}
	}
	return streams
}

func newNativeHub(t *testing.T, keys testnats.CalloutKeys) *nativeHub {
	t.Helper()
	h := &nativeHub{dir: t.TempDir(), address: reservedAddress(t), monitor: reservedAddress(t), file: nativeFile(t, keys)}
	if h.binary = os.Getenv(releasedNATSServer); h.binary == "" {
		h.binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "nats-server", Target: "github.com/nats-io/nats-server/v2"})
	} else if !filepath.IsAbs(h.binary) {
		h.binary = filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(h.binary))
	}
	return h
}

// newNativeCluster is a new set of three servers that are routed to each other.
func newNativeCluster(t *testing.T, keys testnats.CalloutKeys) []*nativeHub {
	t.Helper()
	var hubs []*nativeHub
	var listens, routes []string
	for _, name := range []string{"m1", "m2", "m3"} {
		h := newNativeHub(t, keys)
		h.name = name
		listen := reservedAddress(t)
		hubs, listens, routes = append(hubs, h), append(listens, listen), append(routes, strconv.Quote("nats-route://"+listen))
	}
	for i, h := range hubs {
		h.cluster = fmt.Sprintf("server_name: %q\ncluster { name: \"envoy-test-native\", listen: %q, no_advertise: true, routes: [ %s ] }\n", h.name, listens[i], strings.Join(routes, ", "))
	}
	return hubs
}

func reservedAddress(t *testing.T) string {
	t.Helper()
	ip := testport.LoopbackIP()
	reservation, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte(ip)})
	if err != nil {
		t.Fatalf("reserve an address for a server of the new set: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(reservation) })
	return net.JoinHostPort(ip.String(), strconv.Itoa(port))
}

func nativeFile(t *testing.T, keys testnats.CalloutKeys) string {
	t.Helper()
	rendered, err := os.ReadFile(renderedNativeFile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(rendered)
	for pattern, key := range map[string]string{
		`"nkey": "(U[A-Z2-7]{55})"`: keys.ServicePublic,
		`issuer: "(A[A-Z2-7]{55})"`: keys.IssuerPublic,
		`xkey: "(X[A-Z2-7]{55})"`:   keys.XKeyPublic,
	} {
		found := regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1)
		if len(found) != 1 {
			t.Fatalf("%s holds %d keys of the form %s, want 1", renderedNativeFile, len(found), pattern)
		}
		text = strings.ReplaceAll(text, found[0][1], key)
	}
	return text
}

func (h *nativeHub) url() string { return "nats://" + h.address }

func (h *nativeHub) start(t *testing.T) {
	t.Helper()
	h.startOn(t, h.file)
}

func (h *nativeHub) startOn(t *testing.T, file string) {
	t.Helper()
	path := filepath.Join(h.dir, "nats.conf")
	text := fmt.Sprintf("listen: %q\nhttp: %q\njetstream { store_dir: %q }\n%s%s", h.address, h.monitor, filepath.Join(h.dir, "store"), h.cluster, file)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	h.process = cmdtest.Start(t, "a server of the new set", exec.Command(h.binary, "-c", path))
	h.process.WaitForOutput(t, "Server is ready")
}

func (h *nativeHub) stop(t *testing.T) {
	t.Helper()
	h.process.Terminate(t)
	h.process.WaitExit(t, "its stop")
}

// freeze stops the server where it is, with its connections open, until the caller calls goOn.
func (h *nativeHub) freeze(t *testing.T) (goOn func()) {
	t.Helper()
	process := h.process.Cmd.Process
	if err := process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatalf("stop %s where it is: %v", h.name, err)
	}
	t.Cleanup(func() { _ = process.Signal(syscall.SIGCONT) })
	var state syscall.WaitStatus
	_, err := syscall.Wait4(process.Pid, &state, syscall.WUNTRACED, nil)
	for errors.Is(err, syscall.EINTR) {
		_, err = syscall.Wait4(process.Pid, &state, syscall.WUNTRACED, nil)
	}
	if err != nil || !state.Stopped() {
		t.Fatalf("%s does not stand still: status %#x, %v", h.name, uint32(state), err)
	}
	return func() {
		t.Helper()
		if err := process.Signal(syscall.SIGCONT); err != nil {
			t.Fatalf("have %s go on: %v", h.name, err)
		}
	}
}

func (h *nativeHub) makeStores(t *testing.T) {
	t.Helper()
	h.asOwners(t, func(store nativeStore, conn *nats.Conn) { store.makeOver(t, conn) })
}

// asOwners runs the server on a file of its own for as long as it takes do for each store, over a user that may do
// anything in the store's account.
func (h *nativeHub) asOwners(t *testing.T, do func(store nativeStore, conn *nats.Conn)) {
	t.Helper()
	accounts := map[string]string{}
	for _, store := range nativeStores() {
		accounts[store.account] = fmt.Sprintf("  %s { jetstream: enabled, users: [ { user: %q, password: %q } ] }\n", store.account, store.account, store.account)
	}
	file := "accounts {\n"
	for _, text := range accounts {
		file += text
	}
	h.startOn(t, file+"}\n")
	for _, store := range nativeStores() {
		conn, err := nats.Connect(h.url(), nats.UserInfo(store.account, store.account), nats.NoReconnect())
		if err != nil {
			t.Fatal(err)
		}
		do(store, conn)
		conn.Close()
	}
	h.stop(t)
}

// makeOver makes the store with the readers of fan-out and of old mail on it. Each has one copy, since each set of this
// stand is one server, and that copy on disk, since the new server starts again once its stores are made.
func (store nativeStore) makeOver(t *testing.T, conn *nats.Conn) {
	t.Helper()
	js, err := conn.JetStream()
	if err == nil {
		_, err = js.AddStream(&nats.StreamConfig{Name: store.stream, Subjects: []string{store.subjects}, AllowDirect: strings.HasPrefix(store.stream, "KV_")})
	}
	readers := append(topology.FanoutReaders(), topology.FixedReader{Stream: native.MailboxStream, Consumer: topology.CatchupOldMail()})
	for _, reader := range readers {
		if err == nil && reader.Stream == store.stream {
			reader.Consumer.Config.Replicas, reader.Consumer.Config.MemoryStorage = 1, false
			_, err = js.AddConsumer(store.stream, &reader.Consumer.Config)
		}
	}
	if err != nil {
		t.Fatalf("make the store %s: %v", store.stream, err)
	}
}

// makeStores gives each set the same stores: the new servers each in its own account, today's in their one.
func (s *setsStand) makeStores(t *testing.T) {
	t.Helper()
	s.native.makeStores(t)
	conn, err := testnats.ConnectSeed(t, s.hub, s.makerSeed)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, store := range nativeStores() {
		store.makeOver(t, conn)
	}
}

func (h *nativeHub) connections(t *testing.T) []*natsserver.ConnInfo {
	t.Helper()
	response, err := http.Get("http://" + h.monitor + "/connz?auth=1")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var list natsserver.Connz
	if err := json.NewDecoder(response.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	return inNamedAccounts(list.Conns)
}

// inNamedAccounts gives each connection its account's name, which nats-server leaves out of its list for $G.
func inNamedAccounts(connections []*natsserver.ConnInfo) []*natsserver.ConnInfo {
	for _, conn := range connections {
		conn.Account = cmp.Or(conn.Account, "$G")
	}
	return connections
}

func (s *setsStand) connectionsOfToday(t *testing.T) []*natsserver.ConnInfo {
	t.Helper()
	list, err := s.server.Connz()
	if err != nil {
		t.Fatal(err)
	}
	return inNamedAccounts(list.Conns)
}

type setsStand struct {
	*pathStand
	native    *nativeHub
	makerSeed string
}

// programAccount is the platform account of one kind. Fan-out signs in as both of its kinds with one.
func programAccount(kind config.NATSServiceKind) string {
	switch kind {
	case config.NATSOperator:
		return pathOperator
	case config.NATSFanoutAnswer:
		kind = config.NATSFanout
	}
	return "system:serviceaccount:example-ns:example-" + string(kind)
}

func everyProgram() string {
	var entries []string
	for _, kind := range config.NATSServiceKinds() {
		head := "-/*"
		switch kind {
		case config.NATSConnectionCut:
			continue
		case config.NATSDispatch, config.NATSDispatchListener, config.NATSListener, config.NATSWebhookListener:
			head = "example-hub/*"
		case config.NATSEdgeListener:
			head = "fixture-listener/EXAMPLE"
		case config.NATSProofFrontier:
			head = "-/EXAMPLE"
		}
		entries = append(entries, string(kind)+"/"+head+"="+programAccount(kind))
	}
	return strings.Join(entries, " ")
}

func newSetsStand(t *testing.T) *setsStand {
	t.Helper()
	makerSeed, makerKey := testnats.User(t)
	maker := testnats.StaticUser{NKey: makerKey, Publish: []string{">"}, Subscribe: []string{">"}}
	s := &setsStand{pathStand: newPathStandOn(t, storetest.URL(t), deployedTimesBuild(), maker), makerSeed: makerSeed}
	s.native = newNativeHub(t, s.keys)
	// everyProgram lists a wake-advisories entry, which the broker refuses without the wake readers its grant enrolls.
	s.env = append(s.env, "BROKER_NATS_SERVICES="+everyProgram(), config.NATSWakeReadersVariable+"="+natsgrant.SessionWatchDurable)
	return s
}

func (s *setsStand) onBothSets() []string {
	return []string{"BROKER_NATIVE_NATS_URLS=" + s.native.url()}
}

// program is a login of one kind. Describes are the stores of the new set whose state it may read there, and reads
// those whose messages it may read. Unsaid are those of which this test says neither.
type program struct {
	kind                     config.NATSServiceKind
	user, account, inbox     string
	right                    natsgrant.Permissions
	describes, reads, unsaid []string
}

func (p program) String() string { return string(p.kind) + " as " + p.user }

func (s *setsStand) signIn(t *testing.T, url string, p program) (*nats.Conn, error) {
	t.Helper()
	return nats.Connect(url, nats.UserInfo(p.user, s.platformToken(t, programAccount(p.kind))), nats.CustomInboxPrefix(p.inbox),
		nats.Name(p.String()), nats.NoReconnect(), nats.Timeout(10*time.Second), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
}

func (s *setsStand) requireIn(t *testing.T, url string, p program) *nats.Conn {
	t.Helper()
	conn, err := s.signIn(t, url, p)
	if err != nil {
		t.Fatalf("%s is refused at %s: %v", p, url, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (s *setsStand) awaitIn(t *testing.T, url string, p program) *nats.Conn {
	t.Helper()
	var conn *nats.Conn
	var err error
	if !testwait.Holds(soon, 100*time.Millisecond, func() bool {
		conn, err = s.signIn(t, url, p)
		return err == nil
	}) {
		t.Fatalf("%s is refused at %s: %v", p, url, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

var errNoStore = errors.New("the client's account has no store of that name")

// ask sends one request and waits until the server refuses it, until nobody is there to answer it, or until its
// answer is here. An answer that the client's account has no such store, or none at all, is an error, and every other
// answer came from the store.
func ask(t *testing.T, conn *nats.Conn, subject, body string) error {
	t.Helper()
	answers, err := conn.SubscribeSync(conn.NewInbox())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answers.Unsubscribe() }()
	if err := conn.PublishRequest(subject, answers.Subject, []byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushTimeout(10 * time.Second); err != nil {
		t.Fatalf("the connection ended after a request on %s: %v", subject, err)
	}
	if refused := conn.LastError(); errors.Is(refused, nats.ErrPermissionViolation) && strings.Contains(refused.Error(), strconv.Quote(subject)) {
		return refused
	}
	answer, err := answers.NextMsg(10 * time.Second)
	if err == nil && len(answer.Data) == 0 && answer.Header.Get("Status") == "503" {
		err = nats.ErrNoResponders
	}
	var told struct {
		Error *nats.APIError `json:"error"`
	}
	if err == nil && json.Unmarshal(answer.Data, &told) == nil && told.Error != nil &&
		slices.Contains([]nats.ErrorCode{nats.JSErrCodeStreamNotFound, nats.JSErrCodeJetStreamNotEnabledForAccount}, told.Error.ErrorCode) {
		err = errNoStore
	}
	return err
}

func callsOn(right natsgrant.Permissions, store nativeStore) []string {
	literal := strings.NewReplacer("*", "x", ">", "x")
	var calls []string
	for _, entry := range right.Publish {
		if strings.HasPrefix(entry, "$JS.API.") {
			if slices.Contains(strings.Split(entry, "."), store.stream) {
				calls = append(calls, literal.Replace(entry))
			}
		} else if subject, kept := natsgrant.SubjectsMeet(entry, store.subjects); kept {
			calls = append(calls, literal.Replace(subject))
		}
	}
	return calls
}

// everyProgramAs are the sign-ins of the kinds that everyProgram lists, each as the user that its kind has on
// today's servers.
func everyProgramAs() []program {
	var programs []program
	for _, kind := range config.NATSServiceKinds() {
		if kind != config.NATSConnectionCut {
			programs = append(programs, program{kind: kind, user: config.NATSService{Kind: kind}.User(), inbox: "_INBOX_test"})
		}
	}
	return programs
}

func (s *setsStand) begin(t *testing.T, settings ...string) *brokerProcess {
	t.Helper()
	broker := startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, settings)})
	s.brokers = []*brokerProcess{broker}
	return broker
}

func (s *setsStand) scrape(t *testing.T, metric, labels string) float64 {
	t.Helper()
	value, shown := scrapeMetric(t, s.brokers[0].MetricsAddr(t), metric)[labels]
	if !shown {
		t.Fatalf("the auth service shows no %s{%s}", metric, labels)
	}
	return value
}

const onNewServersLabel = `hub="native"`

func (s *setsStand) requireRefusedOnNewServers(t *testing.T, p program, reason string) {
	t.Helper()
	s.requireRefused(t, s.native.url(), onNewServersLabel, p, reason, "on the new servers")
}

func (s *setsStand) requireRefused(t *testing.T, url, hub string, p program, reason, when string) {
	t.Helper()
	s.requireOneMoreRefusal(t, hub, "service", p.String(), reason, when, func() (*nats.Conn, error) { return s.signIn(t, url, p) })
}

// requireOneMoreRefusal has the servers refuse signIn, which is of one kind of login, and asks for one more
// refusal for reason in the series of that kind. Hub is the label that the series of those servers have.
func (s *setsStand) requireOneMoreRefusal(t *testing.T, hub, kind, who, reason, when string, signIn func() (*nats.Conn, error)) {
	t.Helper()
	series := fmt.Sprintf(`kind=%q,outcome="refused",reason=%q`, kind, reason)
	if hub != "" {
		series = hub + "," + series
	}
	count := func() float64 {
		return scrapeMetric(t, s.brokers[0].MetricsAddr(t), "broker_nats_callout_decisions_total")[series]
	}
	before := count()
	conn, err := signIn()
	if err == nil {
		conn.Close()
		t.Errorf("%s is let in %s", who, when)
		return
	}
	if !errors.Is(err, nats.ErrAuthorization) {
		t.Errorf("%s is refused %s with %v, want %v", who, when, err, nats.ErrAuthorization)
		return
	}
	if !testwait.Holds(soon, 100*time.Millisecond, func() bool { return count() == before+1 }) {
		t.Fatalf("%s was refused %s, and the auth service then counts %v under {%s}, want %v", who, when, count(), series, before+1)
	}
}

func (s *setsStand) requireOnlyTheAuthServiceInG(t *testing.T) {
	t.Helper()
	services := 0
	for _, conn := range s.native.connections(t) {
		switch {
		case conn.Account != "$G":
		case strings.HasPrefix(conn.Name, "envoy-broker-callout"):
			services++
		default:
			t.Errorf("%q stands beside the auth service in $G on the new servers", conn.Name)
		}
	}
	if services != 1 {
		t.Errorf("%d auth services stand in $G on the new servers, want 1", services)
	}
}

func (s *setsStand) levelOnNewServers(t *testing.T) (level, refused float64) {
	t.Helper()
	return s.scrape(t, "broker_nats_callout_login_level", onNewServersLabel), s.scrape(t, "broker_nats_callout_login_refused", onNewServersLabel)
}

func (h *nativeHub) withQueue(t *testing.T, queue string) string {
	t.Helper()
	return replaceOnce(t, h.file, `"$SYS.REQ.USER.AUTH"`, `"$SYS.REQ.USER.AUTH `+queue+`"`)
}

func replaceOnce(t *testing.T, text, old, replacement string) string {
	t.Helper()
	if found := strings.Count(text, old); found != 1 {
		t.Fatalf("the file of the new servers holds %s %d times, want once", old, found)
	}
	return strings.Replace(text, old, replacement, 1)
}
