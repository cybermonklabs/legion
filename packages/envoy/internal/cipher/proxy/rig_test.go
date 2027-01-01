package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/logmask"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The grant every row but the two-name one is served by: one secret, bound to one host by its
// kind, whose value may travel in Authorization alone and only on /v1/.
const (
	boundHost    = "example.com"
	tunnelHost   = "tunnel.example.net"
	echoHost     = "echo.example.net"
	workerName   = "WORKER_TOKEN"
	workerValue  = "ghp-the-real-worker-token"
	testGrantID  = "grant-00000000"
	testEnrollID = "enrollment-00000000"
	testRequest  = "request-00000000"
	testSession  = "session-00000000"
	testRuntime  = "runtime-00000000"
	testIssue    = "INFRA-1352"
)

// workerPlaceholder is a placeholder in the shape the broker mints them, so a row that asserts a
// body never names the placeholder is asserting about the real thing.
var workerPlaceholder = placeholder.Prefix + "AaBbCcDdEeFfGgHhIiJjKkLlMmNnOoPp"

// The two protocols a command's client may speak to a bound host, by their ALPN names:
// HTTP/1.1, which every client that offers it is answered in, and HTTP/2, which a client that
// offers nothing else - every gRPC client - is answered in (connectBound).
const (
	protocolHTTP1 = "http/1.1"
	protocolH2    = "h2"
)

// suiteProtocol is the protocol every rig's client speaks unless its row names one: TestMain sets
// it before each of its runs of the suite.
var suiteProtocol = protocolHTTP1

// TestMain runs every row of this package under each protocol a client may speak to a bound host,
// so each row whose call goes through r.client is a row of HTTP/1.1 and a row of HTTP/2: the swap,
// the refusals, the AWS signature, the Azure exchange and the lines and counts are the same
// request handling whichever framing carried the request. A row that speaks to the proxy on a
// socket of its own - a CONNECT written by hand, an upgrade, a frame written by hand - runs the
// same bytes in both runs. The banner before each run names the protocol of the run below it.
//
// AIRLOCK_PROXY_TEST_PROTOCOL, set to http/1.1 or h2, runs that one protocol alone, and any other
// value that is not empty runs nothing and exits 2. scripts/airlock-mutants.sh sets it so that each
// named test of a mutant has a run of its own, with a deadline of its own, under each protocol.
// Under one go test of the whole suite, a row whose wait gives up in the HTTP/1.1 run takes that
// run to its deadline, every later row of the run fails at once on the spent deadline, and go test
// kills the binary a minute past its -timeout, in the h2 run, before that run gives a verdict.
func TestMain(m *testing.M) {
	protocols := []string{protocolHTTP1, protocolH2}
	switch protocol := os.Getenv("AIRLOCK_PROXY_TEST_PROTOCOL"); protocol {
	case "":
	case protocolHTTP1, protocolH2:
		protocols = []string{protocol}
	default:
		fmt.Fprintf(os.Stderr, "AIRLOCK_PROXY_TEST_PROTOCOL is %q, want %q or %q\n", protocol, protocolHTTP1, protocolH2)
		os.Exit(2)
	}
	flag.Parse()
	if flag.Lookup("test.list").Value.String() != "" {
		os.Exit(testwait.Run(m))
	}

	code := 0
	for _, protocol := range protocols {
		suiteProtocol = protocol
		fmt.Printf("proxy: every rig's client speaks %s to a bound host in the run below\n", protocol)
		if run := testwait.Run(m); run != 0 {
			code = run
		}
	}
	os.Exit(code)
}

// workerKind is the kind of the profiles file the rig's one name is served behind: its proxy tag
// names it.
const workerKind = "worker"

// testRules is the airlock's rules every row but the two-name one runs under: one kind on the
// bound host, whose credential travels in Authorization on GET and POST under /v1/, and the rig's
// one name bound to it, a stored value swapped in with no allow of a profile's own.
func testRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{{
			Name:    workerKind,
			Hosts:   []string{boundHost},
			Headers: []string{"authorization"},
			Ways:    []string{proxyrules.WaySwap},
			Allow:   []proxyrules.Allow{{Method: http.MethodGet, PathPrefix: "/v1/"}, {Method: http.MethodPost, PathPrefix: "/v1/"}},
		}},
		Names: []proxyrules.Binding{{Name: workerName, Kind: workerKind, Way: proxyrules.WaySwap}},
	}
}

// swapKind is a kind of its own for a row's name: the hosts and headers it names, every method and
// path, and a stored value swapped in. A row with two names on one host gives each a kind of its
// own, since the headers a credential travels in are its kind's.
func swapKind(name string, hosts []string, headers ...string) proxyrules.Kind {
	return proxyrules.Kind{Name: name, Hosts: hosts, Headers: headers, Ways: []string{proxyrules.WaySwap}}
}

// swapBinding binds name to kind as a stored value swapped in, with no allow of a profile's own.
func swapBinding(name, kind string) proxyrules.Binding {
	return proxyrules.Binding{Name: name, Kind: kind, Way: proxyrules.WaySwap}
}

// twoNameRules is the airlock's rules of a grant of two stored values on the one bound host: alpha
// travels in Authorization under the kind alpha, and beta in X-Beta under the kind beta, each kind
// allowing every method and path, so a row reads which name a request was handled for by the
// header its value went into.
func twoNameRules(alpha, beta string) proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind("alpha", []string{boundHost}, "authorization"), swapKind("beta", []string{boundHost}, "x-beta")},
		Names: []proxyrules.Binding{swapBinding(alpha, "alpha"), swapBinding(beta, "beta")},
	}
}

// testConnection is what the fake answers for the proxy's password: one live grant holding the
// one name above.
func testConnection() requests.AirlockConnection {
	return requests.AirlockConnection{
		GrantID: testGrantID, EnrollmentID: testEnrollID, RequestID: testRequest, Issue: testIssue,
		SessionID: testSession, RuntimeID: testRuntime,
		Names: map[string]requests.AirlockGrantName{
			workerName: {Slots: map[string]string{requests.SlotValue: workerPlaceholder}},
		},
	}
}

// storedValues is one grant's values as the fake answers them: one name, one value slot, no
// expiry, which is what a stored secret's release looks like.
func storedValues(name, value string) map[string]requests.AirlockSecret {
	return map[string]requests.AirlockSecret{name: {Slots: map[string]string{requests.SlotValue: value}}}
}

// The github-app shape of the rig's one name, for the rows about a slot the broker stops
// releasing: one token per installation, acme's and zed's, and the worker placeholder is acme's.
const (
	githubAcmeSlot  = requests.SlotGitHubPrefix + "acme"
	githubZedSlot   = requests.SlotGitHubPrefix + "zed"
	githubZedHolder = placeholder.Prefix + "zedzedzedzedzedzedzedzedzedzed02"
	githubAcmeToken = "ghs_the-real-acme-installation-token"
	githubZedToken  = "ghs_the-real-zed-installation-token"
)

// useGitHubAppGrant makes the rig's one name a github-app name holding acme's and zed's tokens,
// with the worker placeholder as acme's, so a call that carries it is handled for (workerName,
// acme).
func (r *rig) useGitHubAppGrant() {
	conn := testConnection()
	conn.Names = map[string]requests.AirlockGrantName{
		workerName: {Type: "github-app", Slots: map[string]string{githubAcmeSlot: workerPlaceholder, githubZedSlot: githubZedHolder}},
	}
	r.grants.setConnection(workerPlaceholder, conn)
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
		workerName: {Type: "github-app", Slots: map[string]string{githubAcmeSlot: githubAcmeToken, githubZedSlot: githubZedToken}},
	})
}

// removeAcmeInstallation is the broker's read of that name once acme's installation has gone:
// zed's token alone, and the name's reread, which drops what this pod holds of it (DropName). The
// grant still holds acme's placeholder, as a release made before the installation went does.
func (r *rig) removeAcmeInstallation() {
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
		workerName: {Type: "github-app", Slots: map[string]string{githubZedSlot: githubZedToken}},
	})
	r.proxy.DropName(workerName)
}

// noAcmeValue is the words a call for acme's slot is refused or ended with once the broker no
// longer releases it.
const noAcmeValue = "the broker released no " + githubAcmeSlot + " value for " + workerName

// databaseDown is a grant read that failed in the shape the store fails in: pgx puts the
// database's user, its name and its address in the text of a connect error, which is why a row
// about such a failure asserts that no answer of this port carries a word of it.
var databaseDown = errors.New("failed to connect to `user=broker database=broker`: 10.20.0.7:5432 (db.internal): dial error: timeout")

// fakeGrants is the proxy's GrantSource: the reads of requests.Machine, answered from maps a
// row writes, and a count of how often the values were read and the grants checked.
type fakeGrants struct {
	mu          sync.Mutex
	connections map[string]requests.AirlockConnection
	refusals    map[string]error
	values      map[string]map[string]requests.AirlockSecret
	valuesErr   error
	releaseErr  error
	valueCalls  map[string]int
	checkCalls  map[string]int
	connCalls   int
	// version is the version of the values this process hands out now (requests.Machine's
	// PolicyVersion), which every read of them answers as the one it ran under. A row moves it to play
	// a policy change the broker took by its periodic reload, which reaches a pod's held values no
	// other way, and each activation moves it once this process has switched (learnLocked).
	version string
	// access is the placeholder each (grant, name, slot) of an exchange was minted, as the
	// broker's own table holds it: minted once and answered again after.
	access      map[string]string
	accessCalls int
	// enrollmentCalls counts the reads of every live grant of an enrollment, and enrollmentErr
	// is what each of them answers when a row sets it: a read that did not happen. grantErrs is
	// the answer of a read that reaches one grant, by its id: that grant's own check failing, as
	// its project check does while Dispatch cannot answer, fails the whole read.
	enrollmentCalls int
	enrollmentErr   error
	grantErrs       map[string]error
	// rules is the airlock's rules of the committed policy, which every connection read answers
	// (AirlockConnection.Policy): testRules unless the row's rig was built with others
	// (newRuledRig), or the row changes them, by a retag the broker read (setRules) or by the next
	// policy generation (commit, activate).
	rules proxyrules.Rules
	// generation is the committed policy generation, and passed what its policies answer as Passed.
	// before is the Passed of the generation before it until this process learns of the switch.
	generation     int64
	passed, before chan struct{}
	// overtake runs once, at the next question of whether the head still admits a policy and
	// before that question's answer: an activation that commits after a request was decided.
	overtake func()
	// headErr is what each read of the head answers while a row sets it, and headStalls has each of
	// them wait for its context's end. readsStall has each connection read wait for that, or for the
	// channel's close, after which it answers.
	headErr          error
	headStalls       bool
	stalledHeadReads int
	readsStall       chan struct{}
	// checksNoProjects is whether the policy checks no project (AirlockPolicy.ChecksProjects).
	checksNoProjects bool
}

func newFakeGrants() *fakeGrants {
	return &fakeGrants{
		connections: map[string]requests.AirlockConnection{workerPlaceholder: testConnection()},
		refusals:    map[string]error{},
		values:      map[string]map[string]requests.AirlockSecret{testGrantID: storedValues(workerName, workerValue)},
		valueCalls:  map[string]int{},
		checkCalls:  map[string]int{},
		version:     "policy-v1",
		access:      map[string]string{},
		rules:       testRules(),
		generation:  1,
		passed:      make(chan struct{}),
	}
}

// AirlockRules is the rules the fake holds now, read under the lock as every other read is, since
// a row can change them while a connection's request reads them.
func (f *fakeGrants) AirlockRules() proxyrules.Rules {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rules
}

// setRules replaces the rules every later request and CONNECT reads, in the generation that is.
func (f *fakeGrants) setRules(rules proxyrules.Rules) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules = rules
}

// commit is the activation of the next policy generation, whose rules are rules, by another process,
// with its notification lost: the head admits the generation before it no more, and this process
// learns of that at its next read that decides by the head, which switches it as the broker's does.
func (f *fakeGrants) commit(rules proxyrules.Rules) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.learnLocked()
	f.generation++
	f.rules, f.before, f.passed = rules, f.passed, make(chan struct{})
}

// activate is commit with its notification received: this process has switched when it returns.
func (f *fakeGrants) activate(rules proxyrules.Rules) {
	f.commit(rules)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.learnLocked()
}

// learnLocked is this process switching to the generation at the head. The version of what it hands
// out moves whatever the activation changed, as the broker's covers the generation, the profile file
// and the configuration of its head (policy.Set.ValuesVersion).
func (f *fakeGrants) learnLocked() {
	if f.before != nil {
		close(f.before)
		f.before = nil
		f.version = fmt.Sprintf("policy-generation-%d", f.generation)
	}
}

// overtakeNext is the overtake of the next question of the head.
func (f *fakeGrants) overtakeNext(overtake func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.overtake = overtake
}

// failHead is what each read of the head answers from here on, and nil has it answer again.
func (f *fakeGrants) failHead(why error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headErr = why
}

// stallHead has each read of the head from here on wait for its context's end, and false ends that.
func (f *fakeGrants) stallHead(stalls bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headStalls = stalls
}

// stallReads has each connection read from here on wait until its context ends or answer is called.
func (f *fakeGrants) stallReads() (answer func()) {
	stall := make(chan struct{})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readsStall = stall
	return sync.OnceFunc(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.readsStall = nil
		close(stall)
	})
}

// policyLocked is the policy at the head, as a read that decides by it answers it.
func (f *fakeGrants) policyLocked() requests.AirlockPolicy {
	f.learnLocked()
	return requests.AirlockPolicy{
		Rules: f.rules, Head: policyrev.Head{ProfileGeneration: f.generation}, Passed: f.passed,
		ChecksProjects: !f.checksNoProjects, ValuesVersion: f.version,
	}
}

func (f *fakeGrants) HoldsPolicy(ctx context.Context, decided requests.AirlockPolicy) (bool, error) {
	f.mu.Lock()
	overtake := f.overtake
	f.overtake = nil
	f.mu.Unlock()
	if overtake != nil {
		overtake()
	}
	f.mu.Lock()
	if f.headStalls {
		f.stalledHeadReads++
		f.mu.Unlock()
		<-ctx.Done()
		return false, ctx.Err()
	}
	err, holds := f.headErr, decided.Head.ProfileGeneration == f.generation
	f.mu.Unlock()
	return holds && err == nil, err
}

func (f *fakeGrants) HeadPolicy(context.Context) (requests.AirlockPolicy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.headErr != nil {
		return requests.AirlockPolicy{}, f.headErr
	}
	return f.policyLocked(), nil
}

func (f *fakeGrants) AirlockConnection(ctx context.Context, placeholder string) (requests.AirlockConnection, error) {
	f.mu.Lock()
	stall := f.readsStall
	f.mu.Unlock()
	if stall != nil {
		select {
		case <-stall:
		case <-ctx.Done():
			return requests.AirlockConnection{}, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connCalls++
	if err, ok := f.refusals[placeholder]; ok {
		return requests.AirlockConnection{}, err
	}
	conn, ok := f.connections[placeholder]
	if !ok {
		return requests.AirlockConnection{}, requests.ErrGrantNotLive
	}
	conn.Policy = f.policyLocked()
	if conn.Paused != nil {
		// A paused grant (pauseGrant) opens no connection of its own: the broker's read refuses it
		// with the pause, and answers the grant beside it, as requests' AirlockConnection does.
		return conn, *conn.Paused
	}
	return conn, nil
}

// AirlockValues runs under the policy at the head, as the broker's release checks do, so it switches
// this process first.
func (f *fakeGrants) AirlockValues(_ context.Context, grantID string) (map[string]requests.AirlockSecret, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.learnLocked()
	f.valueCalls[grantID]++
	if f.releaseErr != nil {
		return nil, "", f.releaseErr
	}
	if f.valuesErr != nil {
		return nil, "", f.valuesErr
	}
	held := map[string]requests.AirlockSecret{}
	maps.Copy(held, f.values[grantID])
	return held, f.version, nil
}

// AirlockCheck runs the fake's release checks under the policy at the head and records the check
// separately from value reads (checkReads).
func (f *fakeGrants) AirlockCheck(_ context.Context, grantID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.learnLocked()
	f.checkCalls[grantID]++
	if f.releaseErr != nil {
		return "", f.releaseErr
	}
	return f.version, nil
}

func (f *fakeGrants) PolicyVersion() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.version
}

// setPolicyVersion is a policy change the broker took: the version every later read answers,
// and the one the proxy compares what it holds against.
func (f *fakeGrants) setPolicyVersion(version string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.version = version
}

// setValues replaces what the next read of grantID answers.
func (f *fakeGrants) setValues(grantID string, values map[string]requests.AirlockSecret) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.values[grantID] = values
}

// refuseRelease is what the release checks answer for every grant from here on, and so what a read
// of its values answers too, which runs them first: the refusal of a grant the current policy no
// longer allows, among the others.
func (f *fakeGrants) refuseRelease(why error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releaseErr = why
}

// refuseValues is what the read of every grant's values answers from here on, though its release
// checks alone allow it. It is taken under the lock because a row that writes it while a joined
// connection's watcher is reading would otherwise be a race of its own.
func (f *fakeGrants) refuseValues(why error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.valuesErr = why
}

func (f *fakeGrants) valueReads(grantID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.valueCalls[grantID]
}

// checkReads is how often grantID was checked with no value read (AirlockCheck).
func (f *fakeGrants) checkReads(grantID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checkCalls[grantID]
}

// refuseConnection is what the broker answers for a placeholder from here on: the refusal a
// grant that has ended, been revoked or had its enrollment's lease lapse gets.
func (f *fakeGrants) refuseConnection(placeholder string, why error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusals[placeholder] = why
}

// setConnection replaces the grant a placeholder opens from here on, which is how a row withholds
// one name of a grant and leaves the rest.
func (f *fakeGrants) setConnection(placeholder string, conn requests.AirlockConnection) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connections[placeholder] = conn
}

// connectionReads is how often a password has been read as a grant: once per CONNECT and once
// per request on a connection the proxy decrypted.
func (f *fakeGrants) connectionReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connCalls
}

// AirlockAccessPlaceholder is the broker's mint of one access token's placeholder: the same
// string for one (grant, name, slot) however often it is asked for, and written into the
// grant's names, as the broker's own row is, so a connection opened after it carries it and one
// opened before does not.
func (f *fakeGrants) AirlockAccessPlaceholder(_ context.Context, grantID, name, slot string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accessCalls++
	key := grantID + "\x00" + name + "\x00" + slot
	mint, minted := f.access[key]
	if !minted {
		mint = fmt.Sprintf("%saccessToken%021d", placeholder.Prefix, len(f.access))
		f.access[key] = mint
	}
	for password, conn := range f.connections {
		held, carries := conn.Names[name]
		if conn.GrantID != grantID || !carries {
			continue
		}
		slots := maps.Clone(held.Slots)
		slots[slot] = mint
		names := maps.Clone(conn.Names)
		names[name] = requests.AirlockGrantName{Slots: slots, Type: held.Type}
		conn.Names = names
		f.connections[password] = conn
	}
	return mint, nil
}

// accessMints is how many exchanges asked the broker for a placeholder.
func (f *fakeGrants) accessMints() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.accessCalls
}

// seenRequest is one request the stand-in service received, as the rows read it: the record the
// stand-in package keeps, since the service behind the bound host is that package's.
type seenRequest = proxyrulestest.Request

// logLine is one line the proxy logged, as the rows read it.
type logLine struct {
	message string
	level   slog.Level
	fields  map[string]any
}

// logCapture is the slog handler the rows install: logtest.Recorder keeps every record with the
// attributes the proxy wrote it with, and the methods here are this package's own reading of
// those records. Each record is also written as the broker writes it - the broker's JSON handler
// through its placeholder mask (logging.NewCloudHandlerThrough, logmask.Writer) - into written, the
// bytes a row that asks what reaches the broker's log reads (writtenLines).
type logCapture struct {
	logtest.Recorder
	written *logtest.Buffer
	broker  slog.Handler
	// hold, where a row sets it before its first request, runs as each line is about to be written: how
	// a row has the broker's log take a line late.
	hold func(record slog.Record)
}

// newLogCapture is a logCapture with nothing written yet.
func newLogCapture() *logCapture {
	written := &logtest.Buffer{}
	return &logCapture{written: written, broker: logging.NewCloudHandlerThrough(written, logmask.Writer)}
}

// Handle writes the line the broker writes before it keeps the record: a row waits on the records
// (linesAtLeast) and then reads written, and a record kept first could be seen by that wait while
// the proxy's goroutine, held off the CPU on a loaded runner, had not yet written its line.
func (c *logCapture) Handle(ctx context.Context, record slog.Record) error {
	if c.hold != nil {
		c.hold(record)
	}
	if err := c.broker.Handle(ctx, record); err != nil {
		return err
	}
	return c.Recorder.Handle(ctx, record)
}

// The proxy logs with no attribute or group of a logger's own, and Recorder keeps none.
func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(string) slog.Handler      { return c }

// writtenLines is every line written so far as the broker writes it, each decoded as the JSON
// object it is.
func (c *logCapture) writtenLines(t *testing.T) []map[string]any {
	t.Helper()
	return logtest.JSONLines(t, c.written.String())
}

// calls is every line one call to a bound host logged that the airlock carried or failed, the
// command's own calls: an owner lookup the proxy made for one of them writes a line of the same
// message marked owner_lookup, which ownerLookups reads. Records answers a slice of its own, so a
// row reads the lines written so far while the proxy goes on writing.
func (c *logCapture) calls() []logLine { return c.callLines(false) }

// ownerLookups is every call line of an owner lookup the proxy sent GitHub (owner_lookup).
func (c *logCapture) ownerLookups() []logLine { return c.callLines(true) }

// callLines is the call lines of owner lookups, or of every other call.
func (c *logCapture) callLines(lookups bool) []logLine {
	var lines []logLine
	for _, line := range c.lines(callMessage) {
		if (line.fields["owner_lookup"] == true) == lookups {
			lines = append(lines, line)
		}
	}
	return lines
}

// ownerLookupsAtLeast is ownerLookups once there are n of them.
func (c *logCapture) ownerLookupsAtLeast(t *testing.T, n int) []logLine {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the proxy to write at least %d owner lookup lines", n), func() ([]logLine, bool) {
		lines := c.ownerLookups()
		return lines, len(lines) >= n
	})
}

// refusals is every refusal record the proxy wrote (refuse), read the same way: a refused call to
// a bound host writes one in place of its call line, and a refusal of the outer server writes
// one too. refuse writes it before the answer, so a row that has its answer reads it at once.
func (c *logCapture) refusals() []logLine { return c.lines(answer.RefusalMessage) }

// joins is every line the close of a joined connection logged, read the same way.
func (c *logCapture) joins() []logLine { return c.lines(joinMessage) }

// cuts is every line the end of a carried call its grant stopped carrying logged, read the same
// way.
func (c *logCapture) cuts() []logLine { return c.lines(cutMessage) }

// tunnels is every line one socket the proxy opened for a tunnel or a forwarded plain-HTTP
// request logged, and dialFailures every line one dial it could not make logged, read the same
// way.
func (c *logCapture) tunnels() []logLine { return c.lines(tunnelMessage) }

func (c *logCapture) dialFailures() []logLine { return c.lines(dialFailedMessage) }

// tunnelsAtLeast and dialFailuresAtLeast are those lines once there are n of them, as
// callsAtLeast is for a call's. The proxy writes either line before the command is answered, so
// a row that has its answer could read them at once; a row whose command went away has no answer
// to read, and a row that drives several requests reads all their lines at the end, so these
// wait.
func (c *logCapture) tunnelsAtLeast(t *testing.T, n int) []logLine {
	t.Helper()
	return c.linesAtLeast(t, tunnelMessage, n)
}

func (c *logCapture) dialFailuresAtLeast(t *testing.T, n int) []logLine {
	t.Helper()
	return c.linesAtLeast(t, dialFailedMessage, n)
}

// linesAtLeast waits for n lines of one message.
func (c *logCapture) linesAtLeast(t *testing.T, message string, n int) []logLine {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the proxy to write at least %d %q lines", n, message), func() ([]logLine, bool) {
		lines := c.lines(message)
		return lines, len(lines) >= n
	})
}

// lines is every line the proxy wrote under one message, with the attributes it wrote them with.
func (c *logCapture) lines(message string) []logLine {
	var lines []logLine
	for _, record := range c.Records() {
		if record.Message != message {
			continue
		}
		fields := map[string]any{}
		record.Attrs(func(a slog.Attr) bool {
			fields[a.Key] = a.Value.Any()
			return true
		})
		lines = append(lines, logLine{message: record.Message, level: record.Level, fields: fields})
	}
	return lines
}

// callsAtLeast is the same, once there are n of them. The proxy writes a call's line after its
// answer has been copied to the client, so a client whose own read of the body has returned can
// still be ahead of that write by a few instructions: a row that reads calls()[0] straight after
// its request passes on an idle machine and panics on a loaded one, which is how this wait came
// to be written.
func (c *logCapture) callsAtLeast(t *testing.T, n int) []logLine {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the proxy to write at least %d %q lines", n, callMessage), func() ([]logLine, bool) {
		lines := c.calls()
		return lines, len(lines) >= n
	})
}

// rig is one row's whole world: the proxy, what it dials, what it may resolve, the stand-in
// service behind the bound host, two tunnel services, and the log.
type rig struct {
	t      *testing.T
	proxy  *Server
	addr   string
	grants *fakeGrants
	logs   *logCapture
	// authority signs for the proxy in every row whose Options name no CA, whichever policy
	// generation the row's broker serves (everyGeneration).
	authority *Authority

	// trust is what the command's own client trusts: the root the proxy releases, so a bound host
	// verifies, and the service certificates of the two tunnel hosts.
	trust *x509.CertPool
	// addresses is what resolve answers, which is how a row says a name is public or private.
	addresses map[string][]netip.Addr
	// dialTo is where the dial seam sends each authority, by the name a row wrote it under.
	// The proxy dials the address it checked rather than the name (address.go), so the seam
	// reads the name back out of addresses: a row names its services and the rig does the rest.
	dialTo map[string]string
	dials  atomic.Int64
	// answers is what resolve answers for a name, one list per call and the last one again
	// for every call after: how a row drives a name that answers one address to the check and
	// another to a lookup after it, which is DNS rebinding.
	answersMu sync.Mutex
	answers   map[string][][]netip.Addr
	// dialed is every address the proxy opened a socket to, in order, which is how a row reads
	// where a dial went.
	dialedMu sync.Mutex
	dialed   []string
	// holdResolve and holdDial, where a row sets one, run at the start of each lookup and each
	// dial with its own context: how a row holds a lookup or a dial until the command behind it
	// has gone. A lookup a hold ended fails with its context's error, and a dial is made under
	// the context holdDial answers, so a row has it fail as a dial its command abandoned does or
	// open as one that won that race does.
	holdResolve func(ctx context.Context)
	holdDial    func(ctx context.Context) context.Context
	// dialled, where a row sets one, is each connection a dial opened as the proxy is handed it.
	dialled func(net.Conn) net.Conn
	// dialTimeout is the dialer's own Timeout for each address a row names it for, as the
	// production dialer has one (New): how a row has a dial time out on its own, with the error
	// net.Dialer itself answers, rather than end because its command went away.
	dialTimeout map[string]time.Duration
	// dialledFor is the grant each socket the proxy opened was dialled for, as the lines of that
	// dial name it (callerOfContext), by the socket's own local address, which is the remote
	// address the service it reached reads each request on it as: how a row reads which caller a
	// socket was opened for beside the request it carried.
	dialledForMu sync.Mutex
	dialledFor   map[string]string

	service *proxyrulestest.Service

	// protocol is what the command's own client speaks to a bound host (clientAt): protocolHTTP1,
	// or protocolH2 alone, as a gRPC client offers it. newRig sets the suite's, and a row about
	// one of the two sets its own after newRig.
	protocol string
}

// wrapListener is the seam a row puts a connection of its own under the proxy with: every
// connection this listener accepts is handed to each wrap in turn, and what the last one
// answers is what the proxy hijacks, decrypts, cuts and joins. A row that has to hold one of
// those sockets - or watch what is read of it - reaches it here, under everything the proxy
// builds on top of it, rather than sniffing a wrapper out of what the proxy holds.
type wrapListener struct {
	net.Listener
	wrap []func(net.Conn) net.Conn
}

func (l *wrapListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	for _, wrap := range l.wrap {
		conn = wrap(conn)
	}
	return conn, nil
}

// newRig builds the whole world under testRules. Everything of o the caller leaves zero is filled
// in, and each wrap, where a row gives one, is applied in order to every connection the proxy
// port's listener accepts.
func newRig(t *testing.T, o Options, wrap ...func(net.Conn) net.Conn) *rig {
	t.Helper()
	return newRuledRig(t, testRules(), o, wrap...)
}

// newRuledRig is newRig with rules as the rules of the fake grants' policy, which the proxy decides
// each request by. A row that gives a grant source of its own (o.Grants) has that source's rules
// read instead, and rules go to a fake nothing reads.
func newRuledRig(t *testing.T, rules proxyrules.Rules, o Options, wrap ...func(net.Conn) net.Conn) *rig {
	t.Helper()
	return newServedRig(t, nil, rules, o, wrap...)
}

// newServedRig is newRuledRig with the stand-in service answering as each host of also, beside
// the bound host: each resolves to a public address of its own, wired to that one service, so a
// row whose rules bind a real service's name (api.anthropic.com) reaches the same stand-in. A row
// whose Options.Watch is longer than lostContact keeps the watch from reading, so its calls may stand
// for two such intervals with no reading.
func newServedRig(t *testing.T, also []string, rules proxyrules.Rules, o Options, wrap ...func(net.Conn) net.Conn) *rig {
	t.Helper()
	r := &rig{t: t, grants: newFakeGrants(), logs: newLogCapture(), trust: x509.NewCertPool(), protocol: suiteProtocol}
	r.grants.rules = rules

	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: append([]string{boundHost}, also...)})
	if err != nil {
		t.Fatalf("the stand-in service: %v", err)
	}
	r.service = service
	t.Cleanup(r.service.Close)

	tunnelCA := newTestAuthority(t)
	tunnelCertificate, err := tunnelCA.leaf(tunnelHost)
	if err != nil {
		t.Fatalf("the tunnel service's certificate: %v", err)
	}
	tunnelAddr := startTLSEcho(t, tunnelCertificate)
	echoAddr := startEcho(t)
	r.trust.AddCert(tunnelCA.Certificate())

	r.authority = newTestAuthority(t)
	r.authority.hosts = append(r.authority.hosts, hostsOf(rules)...)
	if o.CA == nil {
		o.CA = everyGeneration(r.authority)
	}
	r.trust.AppendCertsFromPEM([]byte(o.CA.ReleaseRoots()))

	r.addresses = map[string][]netip.Addr{
		boundHost:  {netip.MustParseAddr("93.184.216.34")},
		tunnelHost: {netip.MustParseAddr("93.184.216.35")},
		echoHost:   {netip.MustParseAddr("93.184.216.36")},
	}
	r.answers = map[string][][]netip.Addr{}
	r.dialTo = map[string]string{
		net.JoinHostPort(boundHost, "443"):  r.service.Addr(),
		net.JoinHostPort(tunnelHost, "443"): tunnelAddr,
		net.JoinHostPort(echoHost, "443"):   echoAddr,
	}
	for i, host := range also {
		r.addresses[host] = []netip.Addr{netip.AddrFrom4([4]byte{93, 184, 216, byte(50 + i)})}
		r.dialTo[net.JoinHostPort(host, "443")] = r.service.Addr()
	}

	if o.Grants == nil {
		o.Grants = r.grants
	}
	o.Log = slog.New(r.logs)
	o.Dial = r.dial
	o.Resolve = r.resolve
	o.UpstreamRoots = r.service.Authority().Pool()
	if fake, ok := o.Clock.(*clocktest.Fake); ok {
		o.Clock = newGrantWatchClock(fake)
	}
	r.proxy = New(o)
	if o.Watch > lostContact {
		r.proxy.lostContact = 2 * o.Watch
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("bind the proxy port: %v", err)
	}
	r.addr = listener.Addr().String()
	served := &wrapListener{Listener: listener, wrap: wrap}
	go func() {
		if err := r.proxy.Serve(served); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("the proxy stopped serving: %v", err)
		}
	}()
	t.Cleanup(func() {
		r.proxy.Shutdown(testwait.Context(t))
	})
	return r
}

// dial is Options.Dial: every upstream connection of the proxy, counted, recorded and routed to
// whichever stand-in service the row means. What it is handed is an address and a port, the
// address the proxy resolved and checked, so the name it was resolved from is read back out of
// the rig's own answers.
func (r *rig) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	r.dials.Add(1)
	r.dialedMu.Lock()
	r.dialed = append(r.dialed, addr)
	r.dialedMu.Unlock()
	if r.holdDial != nil {
		ctx = r.holdDial(ctx)
	}
	to, ok := r.dialTo[addr]
	if !ok {
		to, ok = r.dialTo[r.nameOf(addr)]
	}
	if !ok {
		return nil, fmt.Errorf("this test dials no %s", addr)
	}
	dialer := net.Dialer{Timeout: r.dialTimeout[addr]}
	conn, err := dialer.DialContext(ctx, network, to)
	if err != nil {
		return nil, err
	}
	r.dialledForMu.Lock()
	defer r.dialledForMu.Unlock()
	if r.dialledFor == nil {
		r.dialledFor = map[string]string{}
	}
	r.dialledFor[conn.LocalAddr().String()] = callerOfContext(ctx).GrantID
	if r.dialled != nil {
		return r.dialled(conn), nil
	}
	return conn, nil
}

// socketCaller is the grant the socket whose local address is local was dialled for, and "" for
// an address no socket of the proxy's had.
func (r *rig) socketCaller(local string) string {
	r.dialledForMu.Lock()
	defer r.dialledForMu.Unlock()
	return r.dialledFor[local]
}

// nameOf is the authority a row wrote dialTo under for an address and port: the name whose
// addresses hold that address, with that port. Names are walked in order, so two names sharing
// one address answer the same way in every run.
func (r *rig) nameOf(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	for _, name := range slices.Sorted(maps.Keys(r.addresses)) {
		for _, held := range r.addresses[name] {
			if held.String() == host {
				return net.JoinHostPort(name, port)
			}
		}
	}
	return addr
}

// dialedAddresses is every address the proxy dialled so far.
func (r *rig) dialedAddresses() []string {
	r.dialedMu.Lock()
	defer r.dialedMu.Unlock()
	return slices.Clone(r.dialed)
}

// resolve is Server.resolve: an address literal is itself, a name a row queued answers for has
// them one per call, a name the row named has the addresses it was given, and any other name
// resolves to nothing.
func (r *rig) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if r.holdResolve != nil {
		r.holdResolve(ctx)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{addr.Unmap()}, nil
	}
	r.answersMu.Lock()
	queued, ok := r.answers[host]
	if ok && len(queued) > 0 {
		next := queued[0]
		if len(queued) > 1 {
			r.answers[host] = queued[1:]
		}
		r.answersMu.Unlock()
		return next, nil
	}
	r.answersMu.Unlock()
	if addrs, ok := r.addresses[host]; ok {
		return addrs, nil
	}
	return nil, fmt.Errorf("no such host")
}

// requests is what the stand-in service has been sent.
func (r *rig) requests() []seenRequest { return r.service.Requests() }

// awaitSent waits until the stand-in service has been sent at least one request; what names that
// request in the wait's failure.
func (r *rig) awaitSent(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		sent := len(r.requests())
		return sent, sent > 0
	})
}

// called is the outcome of one call made on a goroutine of its own (callInBackground): the answer
// with its body read whole, or the error that ended the call before that.
type called struct {
	answer *http.Response
	body   string
	err    error
}

// callInBackground makes one request through the proxy, as do does, on a goroutine of its own,
// and answers the channel its outcome arrives on: for a call the service holds open while the
// row ends the grant behind it. The request is bounded as do's is (testwait.Context). The
// goroutine fails nothing itself, since only the test's own goroutine may end it; the row reads
// err once it has received the outcome.
func (r *rig) callInBackground(client *http.Client, method, target, body string, headers ...string) <-chan called {
	request, err := newRequest(testwait.Context(r.t), method, target, body, headers...)
	if err != nil {
		done := make(chan called, 1)
		done <- called{err: err}
		return done
	}
	return sendInBackground(client, request)
}

// sendInBackground is callInBackground for a request the row made itself.
func sendInBackground(client *http.Client, request *http.Request) <-chan called {
	done := make(chan called, 1)
	go func() {
		answer, err := client.Do(request)
		if err != nil {
			done <- called{err: err}
			return
		}
		defer answer.Body.Close()
		read, err := io.ReadAll(answer.Body)
		done <- called{answer: answer, body: string(read), err: err}
	}()
	return done
}

// fakeClock is the clock a row hands the proxy (Options.Clock) when it moves the proxy's time
// itself: a clocktest.Fake standing at one fixed moment, so a row's times read the same in every
// run, and no timer of the proxy fires until the row moves it.
func fakeClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC))
}

type grantWatchClock struct {
	*clocktest.Fake
	mu      sync.Mutex
	changed chan struct{}
	reads   map[chan struct{}]time.Time
}

func newGrantWatchClock(fake *clocktest.Fake) *grantWatchClock {
	return &grantWatchClock{Fake: fake, reads: map[chan struct{}]time.Time{}}
}

func (c *grantWatchClock) NewTimer(d time.Duration) clock.Timer {
	due := c.Now().Add(d)
	timer := c.Fake.NewTimer(d)
	c.timerChanged()
	return &grantWatchTimer{Timer: timer, due: due, changed: c.timerChanged}
}

func (c *grantWatchClock) timerChanged() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.changed != nil {
		close(c.changed)
		c.changed = nil
	}
}

func (c *grantWatchClock) timerChanges() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.changed == nil {
		c.changed = make(chan struct{})
	}
	return c.changed
}

type grantWatchTimer struct {
	clock.Timer
	due     time.Time
	changed func()
}

func (t *grantWatchTimer) ResetAt(at time.Time) bool {
	reset := t.Timer.ResetAt(at)
	t.due = at
	t.changed()
	return reset
}

func (t *grantWatchTimer) Stop() bool {
	stopped := t.Timer.Stop()
	t.due = time.Time{}
	t.changed()
	return stopped
}

func (c *grantWatchClock) WithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	start := c.Now()
	ctx, cancel := c.Fake.WithTimeout(parent, d)
	if d != watchReadBound {
		return ctx, cancel
	}
	done := make(chan struct{})
	c.mu.Lock()
	c.reads[done] = start
	c.mu.Unlock()
	return ctx, sync.OnceFunc(func() {
		cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.reads, done)
		close(done)
	})
}

func (c *grantWatchClock) readsAt(start time.Time) []<-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	var pending []<-chan struct{}
	for done, began := range c.reads {
		if began.Equal(start) {
			pending = append(pending, done)
		}
	}
	return pending
}

func (r *rig) watchClock(t *testing.T) *grantWatchClock {
	t.Helper()
	c, ok := r.proxy.clock.(*grantWatchClock)
	if !ok {
		t.Fatalf("the rig's proxy runs on %T, want a rig built with Options{Clock: fakeClock()}", r.proxy.clock)
	}
	return c
}

func (r *rig) fake(t *testing.T) *clocktest.Fake {
	t.Helper()
	return r.watchClock(t).Fake
}

func (r *rig) watchTick(t *testing.T) {
	t.Helper()
	fake := r.fake(t)
	awaitGrantWatchTimers(t, r, fake.Now().Add(watchInterval), false)
	fake.Advance(watchInterval)
}

// readDeadline is the deadline of every socket read or write a row makes itself rather than
// through an HTTP client: the read of an answer or an echo on a tunnel, a joined connection or a
// decrypted one, the read that waits for one of them to close (waitClosed, and the idle, drain
// and tunnel rows), a frame an HTTP/2 row reads, and a raw request to the proxy port. It is the
// moment every wait of these tests gives up (testwait.GiveUpAt), so a read whose fact never
// comes fails its row there, in the row's own words; under -timeout 0 it is the zero time, no
// deadline at all.
func readDeadline(t *testing.T) time.Time {
	deadline, _ := testwait.GiveUpAt(t)
	return deadline
}

// answerWith is what the stand-in service answers from here on, in place of its one line: a row
// whose point is what the service received - the signature it verifies, the token it is given,
// the upgrade it answers - writes that answer here.
func (r *rig) answerWith(answer proxyrulestest.Answer) {
	r.service.AnswerWith(answer)
}

// client is a command's own HTTP client, pointed at the rig's proxy with password as its proxy
// password and trusting the proxy's authority. Each call makes a client of its own, so two of
// them are two connections, which is what a command's second call after a pod minted something
// for it is.
func (r *rig) client(password string) *http.Client {
	r.t.Helper()
	return r.clientAt(r.addr, password)
}

// clientAt is that client pointed at one proxy address, which a row with a second pod of its
// own needs. It speaks r.protocol to a bound host: HTTP/1.1 as net/http's client does with a TLS
// configuration of its own, or HTTP/2 alone, whose handshake offers h2 and nothing else, as a
// gRPC client's does, so a proxy that does not answer h2 fails the handshake rather than falling
// back to HTTP/1.1. It sets no Timeout: every request a row sends through it carries the shared
// wait's context (testwait.Context), so a request that is never answered fails its row where
// every other wait gives up, and a streamed answer runs for as long as the row reads it.
func (r *rig) clientAt(addr, password string) *http.Client {
	r.t.Helper()
	return r.clientAs(addr, "agent", password)
}

// clientAs lets a test send an explicit proxy user to exercise caller attribution.
func (r *rig) clientAs(addr, user, password string) *http.Client {
	r.t.Helper()
	proxyURL, err := url.Parse("http://" + user + ":" + password + "@" + addr)
	if err != nil {
		r.t.Fatal("the proxy URL, which holds the grant's password, does not parse")
	}
	transport := &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{RootCAs: r.trust},
	}
	switch r.protocol {
	case protocolHTTP1:
	case protocolH2:
		var protocols http.Protocols
		protocols.SetHTTP2(true)
		transport.Protocols = &protocols
	default:
		r.t.Fatalf("the rig's protocol is %q, want %q or %q", r.protocol, protocolHTTP1, protocolH2)
	}
	return &http.Client{Transport: transport}
}

// get is one GET on a bound host through the proxy, with the headers given as name/value pairs.
func (r *rig) get(client *http.Client, target string, headers ...string) (*http.Response, string) {
	r.t.Helper()
	return r.do(client, http.MethodGet, target, "", headers...)
}

// getWatchEnded waits until the proxy finishes watching a completed request, so moving
// the fake clock does not wake a watcher and add a read that the test did not request.
func (r *rig) getWatchEnded(t *testing.T, client *http.Client, target string, headers ...string) {
	t.Helper()
	if answer, body := r.get(client, target, headers...); answer.StatusCode != http.StatusOK {
		t.Fatalf("the call to %s answered %d %q; want 200, a call the proxy forwarded and watched", target, answer.StatusCode, body)
	}
	testwait.Until(t, "the watches of the call to "+target+" to stop", func() (int, bool) {
		watches := len(watchedGrantIDs(r.proxy))
		return watches, watches == 0
	})
}

// do is one request through the proxy. target is a whole URL; a body is sent when one is given.
// The request carries the shared wait's context (testwait.Context), so an answer that never comes
// fails the row at the shared give-up, naming the request.
func (r *rig) do(client *http.Client, method, target, body string, headers ...string) (*http.Response, string) {
	r.t.Helper()
	request, err := newRequest(testwait.Context(r.t), method, target, body, headers...)
	if err != nil {
		r.t.Fatalf("build the request: %v", err)
	}
	answer, err := client.Do(request)
	if err != nil {
		r.t.Fatalf("%s %s through the proxy: %v", method, target, err)
	}
	defer answer.Body.Close()
	read, err := io.ReadAll(answer.Body)
	if err != nil {
		r.t.Fatalf("read the answer: %v", err)
	}
	return answer, string(read)
}

// newRequest is the request do and callInBackground send: method to target under ctx, with body
// when one is given and the headers as name/value pairs, of which a "Host" pair sets the
// request's Host.
func newRequest(ctx context.Context, method, target, body string, headers ...string) (*http.Request, error) {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i] == "Host" {
			request.Host = headers[i+1]
			continue
		}
		request.Header.Set(headers[i], headers[i+1])
	}
	return request, nil
}

// healthzRequest is a GET of the proxy port's /healthz, sent straight to the port rather than
// through the proxy, so it is no proxy request at all: the request the port refuses before it
// reads any credential. It carries the shared wait's context (testwait.Context), so a port that
// never answers fails the row at the shared give-up.
func (r *rig) healthzRequest(t *testing.T) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://"+r.addr+"/healthz", nil)
	if err != nil {
		t.Fatalf("build the request to the proxy port: %v", err)
	}
	return request
}

// connectRaw writes one CONNECT on a connection of its own and answers what came back, with the
// connection still open: the rows about the credential, the tunnel and the idle limit each need
// the bytes rather than an HTTP client's reading of them. Each header must end in CRLF.
func (r *rig) connectRaw(target string, headers ...string) (*http.Response, net.Conn, *bufio.Reader) {
	r.t.Helper()
	conn, err := net.Dial("tcp", r.addr)
	if err != nil {
		r.t.Fatalf("dial the proxy: %v", err)
	}
	request := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n" + strings.Join(headers, "") + "\r\n"
	if _, err := conn.Write([]byte(request)); err != nil {
		r.t.Fatalf("write the CONNECT: %v", err)
	}
	reader := bufio.NewReader(conn)
	answer, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		conn.Close()
		r.t.Fatalf("read the answer to the CONNECT: %v", err)
	}
	r.t.Cleanup(func() { conn.Close() })
	return answer, conn, reader
}

// plainRaw writes one absolute-URL GET of http://<authority><path> on a connection of its own,
// with authority as its Host header too, and answers what came back with its body read. A row
// about a zoned literal needs it: net/http's client drops the zone from the URL it writes to a
// proxy, so through that client the zone never reaches the proxy, while any client that writes
// its own bytes can send it. Each header must end in CRLF.
func (r *rig) plainRaw(authority, path string, headers ...string) (*http.Response, string) {
	r.t.Helper()
	return r.requestRaw(http.MethodGet, "http://"+authority+path, authority, headers...)
}

// requestRaw writes one request of the row's own bytes on a connection of its own - its method,
// its request target and a Host header that need not agree with it, as no HTTP client writes
// them but any command that writes its own bytes can - and answers what came back with its body
// read. A row sends a CONNECT through it only when the CONNECT is refused, since the body of a
// tunnel that opened never ends. Each header must end in CRLF.
func (r *rig) requestRaw(method, target, host string, headers ...string) (*http.Response, string) {
	r.t.Helper()
	conn, err := net.Dial("tcp", r.addr)
	if err != nil {
		r.t.Fatalf("dial the proxy: %v", err)
	}
	defer conn.Close()
	conn.SetDeadline(readDeadline(r.t))
	request := method + " " + target + " HTTP/1.1\r\nHost: " + host + "\r\n" + strings.Join(headers, "") + "Connection: close\r\n\r\n"
	if _, err := conn.Write([]byte(request)); err != nil {
		r.t.Fatalf("write the %s: %v", method, err)
	}
	answer, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: method})
	if err != nil {
		r.t.Fatalf("read the answer to %s %s: %v", method, target, err)
	}
	return answer, bodyOf(r.t, answer)
}

// basic is one Proxy-Authorization header line, as a command's client writes it.
func basic(password string) string {
	return "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("agent:"+password)) + "\r\n"
}

// bodyOf reads and closes an answer's body.
func bodyOf(t *testing.T, answer *http.Response) string {
	t.Helper()
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	return string(body)
}

// newTestAuthority is a certificate authority of its own: a key and certificate written to PEM
// files and read back through the production reader, so every row signs with the same code a pod
// does.
func newTestAuthority(t *testing.T) *Authority {
	t.Helper()
	return newTestAuthorityOn(t, nil)
}

// testHosts is the hosts a test authority signs for: every name under the domains the rows use.
var testHosts = []string{"*.com", "*.net", "*.test"}

// newTestAuthorityOn is newTestAuthority signing by clock, and nil is the system's.
func newTestAuthorityOn(t *testing.T, clock Clock) *Authority {
	t.Helper()
	certFile, keyFile := writeCAFiles(t)
	authority, err := NewAuthority(certFile, keyFile, AuthorityOptions{Clock: clock, Hosts: slices.Clone(testHosts)})
	if err != nil {
		t.Fatalf("the test certificate authority: %v", err)
	}
	return authority
}

// everyGeneration is authority as the authority of every policy generation a row's broker serves,
// for the rows that are not about which generation signs (authorities_test.go's are).
func everyGeneration(authority *Authority) *Authorities {
	a := &Authorities{roots: authority.roots, of: map[int64]*Authority{}}
	for generation := range int64(10) {
		a.of[generation] = authority
	}
	return a
}

// hostsOf is every host rules bind a name to.
func hostsOf(rules proxyrules.Rules) []string {
	var hosts []string
	for _, name := range rules.Names {
		hosts = append(hosts, rules.HostsOf(name.Name)...)
	}
	return hosts
}

// writeCAFiles makes one certificate authority through the stand-in package and writes its PEM
// certificate and key into a directory of its own, which is the pair a pod mounts.
func writeCAFiles(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	authority, err := proxyrulestest.NewAuthority("airlock test authority")
	if err != nil {
		t.Fatalf("the authority: %v", err)
	}
	certFile, keyFile, err = authority.WriteFiles(t.TempDir())
	if err != nil {
		t.Fatalf("write the authority's files: %v", err)
	}
	return certFile, keyFile
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// startEcho is a plain TCP service that writes back whatever it is sent.
func startEcho(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("bind the echo service: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				io.Copy(conn, conn)
			}()
		}
	}()
	return listener.Addr().String()
}

// startTLSEcho is the same service behind a TLS certificate of its own, which is how the tunnel
// row proves the proxy opened nothing.
func startTLSEcho(t *testing.T, certificate *tls.Certificate) string {
	t.Helper()
	certificates := &tls.Config{Certificates: []tls.Certificate{*certificate}}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", certificates)
	if err != nil {
		t.Fatalf("bind the TLS echo service: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				io.Copy(conn, conn)
			}()
		}
	}()
	return listener.Addr().String()
}
