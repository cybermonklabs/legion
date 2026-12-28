// cmd/cipherd/membership_evidence_test.go
// The check of group membership against the REAL compiled broker: one Google group's members decide
// the same on both sides of the conversion, a group that only a policy row names is read too, and a
// read gone stale refuses a new grant and pauses a live one, which the next read resumes.
//
// By default every service is a fixture on loopback, and the broker is a fixture too: a build of
// this checkout whose group reader is shortened, so that a read can go stale within a test. That
// proves the steps and their order and nothing of a release's intervals. A run against a real group
// is asked for with the BROKER_TEST_MEMBERSHIP_ inputs below. It judges a released binary at its
// own intervals: the broker calls Google itself over its own TLS connection, nothing is written to
// a group, no token is printed, and a person is printed as a hash alone. Its stale and resume steps
// cut one isolated broker off from the real Directory for over two hours, and run only with their
// own switch, which needs the operator's approval. An answer this driver cannot vouch for is
// UNKNOWN and fails, never a pass.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/constant"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/net/http/httpproxy"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

const (
	membershipSettingPrefix    = "BROKER_TEST_MEMBERSHIP_"
	membershipReaderSetting    = membershipSettingPrefix + "READER"
	membershipGroupSetting     = membershipSettingPrefix + "GROUP"
	membershipMemberSetting    = membershipSettingPrefix + "MEMBER"
	membershipNonmemberSetting = membershipSettingPrefix + "NONMEMBER"
	membershipBrokerSetting    = membershipSettingPrefix + "BROKER"
	membershipCommitSetting    = membershipSettingPrefix + "COMMIT"
	// membershipStaleSetting, set to membershipStaleTunnel, adds the stale and resume steps to a live
	// run. They cut one isolated broker off from the real Directory for over two hours, so the switch
	// needs the operator's approval, and the driver says so whether it is set or not.
	membershipStaleSetting = membershipSettingPrefix + "LIVE_STALE"
	membershipStaleTunnel  = "tunnel"

	googleDirectoryHost = "admin.googleapis.com"
	// directoryAddress is what a broker asks its proxy to connect it to when it reads the Directory.
	directoryAddress = googleDirectoryHost + ":443"
	// liveDirectHosts is what a live run's broker reaches over HTTPS without its tunnel: IAM, which
	// mints the reader account's token. Cutting the Directory off leaves the token alone, and the
	// tunnel is asked for nothing but the Directory. This pod's own token comes from its metadata
	// server over plain HTTP, for which the broker is given no proxy.
	liveDirectHosts = googleIAMHost

	membershipCredential = "MEMBERSHIP_APP"
	membershipProfile    = "MEMBERSHIP_READ"
	membershipAccount    = "acme"
	// membershipUnasked is the persons group of the second broker, which converts nothing and so
	// never reads it: with it, no setting of that broker names the group its policy row names.
	membershipUnasked = "nobody-asks@example.com"

	membershipPackage = "github.com/sjawhar/envoy/cmd/cipherd"
	// membershipFixtureStamp is what a shortened build records in place of its commit. go build
	// records no overlay, so nothing else in the binary would tell it from a release.
	membershipFixtureStamp = "shortened-group-reads"

	// A release reads a group each groups.ReadEvery and trusts a read for groups.StaleAfter, and no
	// setting changes either. The fixture divides both by membershipShrink and changes nothing else.
	membershipShrink     = 720
	membershipReadEvery  = groups.ReadEvery / membershipShrink
	membershipStaleAfter = groups.StaleAfter / membershipShrink
	// membershipSlack covers the time between the broker dating a read and logging it.
	membershipSlack = 500 * time.Millisecond
	// membershipRunAllowance is what a run with the stale steps takes beside its waits on the reader:
	// two boots, the conversion, the gate, the requests and one read's own timeout.
	membershipRunAllowance = 10 * time.Minute
	// membershipReadGrace is how late past its interval a read's line may come: one read's own
	// timeout, a minute.
	membershipReadGrace = time.Minute
)

// membershipSettings is what a live run needs, all of it: the reader account, the group, one of its
// members, one person it does not list, the released broker binary, and the full commit that
// binary must be of.
var membershipSettings = []string{membershipReaderSetting, membershipGroupSetting, membershipMemberSetting,
	membershipNonmemberSetting, membershipBrokerSetting, membershipCommitSetting}

var (
	fullCommit    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	stampedCommit = regexp.MustCompile(`-X[ =]main\.buildCommit=(\S*)`)
)

// membershipInputs is who and what one run asks about, and for a live run the binary it judges and
// whether it takes the stale steps.
type membershipInputs struct {
	reader, group, member, nonmember string
	broker, commit                   string
	live, stale                      bool
}

// isolatedMembership is the package's Directory stand (startPodPersonDirectory): a group whose one
// person is a member through a nested group.
func isolatedMembership() membershipInputs {
	return membershipInputs{reader: podPersonGroupReader, group: podPersonEngineering, member: personPodPerson, nonmember: wiredOutsider}
}

// readMembershipInputs reads a run's inputs from environ. It refuses a live run that is not whole,
// and one whose environment names a deployment's setting, another Google credential than this pod's
// own, or anything that could stand between this process and Google.
func readMembershipInputs(environ []string) (membershipInputs, error) {
	set := map[string]string{}
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		if value = strings.TrimSpace(value); value != "" {
			set[name] = value
		}
	}
	var missing, unknown, refused []string
	for _, name := range membershipSettings {
		if set[name] == "" {
			missing = append(missing, name)
		}
	}
	for name := range set {
		switch {
		case strings.HasPrefix(name, membershipSettingPrefix):
			if !slices.Contains(membershipSettings, name) && name != membershipStaleSetting {
				unknown = append(unknown, name)
			}
		case name == "BROKER_DIRECTORY_URL" || strings.HasPrefix(name, "BROKER_TEST_"):
		case strings.HasPrefix(name, "BROKER_"),
			slices.Contains([]string{"HTTPS_PROXY", "HTTP_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR",
				"GOOGLE_APPLICATION_CREDENTIALS", "GCE_METADATA_HOST"}, strings.ToUpper(name)):
			refused = append(refused, name)
		}
	}
	slices.Sort(unknown)
	slices.Sort(refused)
	if len(unknown) != 0 {
		return membershipInputs{}, fmt.Errorf("a membership run has no input %s", strings.Join(unknown, ", "))
	}
	stale := set[membershipStaleSetting]
	if len(missing) == len(membershipSettings) && stale == "" {
		return isolatedMembership(), nil
	}
	if len(missing) != 0 {
		return membershipInputs{}, fmt.Errorf("a live membership run also needs %s", strings.Join(missing, ", "))
	}
	if stale != "" && stale != membershipStaleTunnel {
		return membershipInputs{}, fmt.Errorf("%s takes %q alone", membershipStaleSetting, membershipStaleTunnel)
	}
	if !fullCommit.MatchString(set[membershipCommitSetting]) {
		return membershipInputs{}, fmt.Errorf("%s must be a full 40-character commit", membershipCommitSetting)
	}
	if named := strings.TrimRight(set["BROKER_DIRECTORY_URL"], "/"); named != "" && named != "https://"+googleDirectoryHost {
		return membershipInputs{}, fmt.Errorf("a live membership run reads https://%s and no other Directory; BROKER_DIRECTORY_URL names another", googleDirectoryHost)
	}
	if len(refused) != 0 {
		return membershipInputs{}, fmt.Errorf("a live membership run uses no deployment's settings, this pod's own Google credential and a direct connection to Google; unset %s", strings.Join(refused, ", "))
	}
	in := membershipInputs{reader: set[membershipReaderSetting], group: set[membershipGroupSetting],
		member: record.CanonicalLogin(set[membershipMemberSetting]), nonmember: record.CanonicalLogin(set[membershipNonmemberSetting]),
		broker: set[membershipBrokerSetting], commit: set[membershipCommitSetting], live: true, stale: stale != ""}
	if in.member == in.nonmember {
		return membershipInputs{}, fmt.Errorf("%s and %s name one person", membershipMemberSetting, membershipNonmemberSetting)
	}
	return in, nil
}

var membershipAddress = regexp.MustCompile(`[A-Za-z0-9._%+'-]+(?:@|%40)[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)

// redact is text with every address but the group's and the reader account's as a hash. Everything
// this driver prints passes through it: the brokers' logs name people.
func (in membershipInputs) redact(text string) string {
	return membershipAddress.ReplaceAllStringFunc(text, func(address string) string {
		if address == in.group || address == in.reader {
			return address
		}
		sum := sha256.Sum256([]byte(record.CanonicalLogin(address)))
		return "<person " + hex.EncodeToString(sum[:6]) + ">"
	})
}

// foreignDatabases is each of names that is neither PostgreSQL's own nor one storetest makes.
func foreignDatabases(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		return slices.Contains([]string{"postgres", "template0", "template1"}, name) ||
			strings.HasPrefix(name, "broker_test") || strings.HasPrefix(name, "broker_template_")
	})
}

// onThisMachine refuses a server any of whose addresses is not on this machine, wherever the
// connection string names it: a host can stand in its query as well as in its authority.
func onThisMachine(server *pgx.ConnConfig) error {
	hosts := []string{server.Host}
	for _, other := range server.Fallbacks {
		hosts = append(hosts, other.Host)
	}
	for _, host := range hosts {
		if !strings.HasPrefix(host, "/") && host != "localhost" && !net.ParseIP(host).IsLoopback() {
			return fmt.Errorf("%s must name a server on this machine", storetest.DatabaseURLEnv)
		}
	}
	return nil
}

// ownDatabaseServer refuses a server that is not this driver's alone. An address on this machine
// does not say so by itself, since a deployment's database proxy listens there too, so the server
// must also hold no database but the ones these tests make.
func ownDatabaseServer(ctx context.Context, raw string) error {
	if raw == "" {
		return fmt.Errorf("a live membership run needs %s to name its own PostgreSQL server", storetest.DatabaseURLEnv)
	}
	server, err := pgx.ParseConfig(raw)
	if err != nil {
		return fmt.Errorf("%s does not parse", storetest.DatabaseURLEnv)
	}
	if err := onThisMachine(server); err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, server)
	if err != nil {
		return fmt.Errorf("connect to the server %s names: %w", storetest.DatabaseURLEnv, err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `select datname from pg_database order by datname`)
	if err != nil {
		return fmt.Errorf("list the server's databases: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the server's databases: %w", err)
	}
	if foreign := foreignDatabases(names); len(foreign) != 0 {
		return fmt.Errorf("the server %s names also holds %s, so it is not this driver's own", storetest.DatabaseURLEnv, strings.Join(foreign, ", "))
	}
	return nil
}

// membershipReading is one read of the group: its people as the broker's own reader lists them, and
// the ETag the Directory gave each page, where it gave one.
type membershipReading struct {
	at      time.Time
	members []string
	etags   []string
}

// digest names the set of people, whatever order the Directory listed them in.
func (m membershipReading) digest() string {
	sum := sha256.Sum256([]byte(strings.Join(m.members, "\n")))
	return hex.EncodeToString(sum[:])
}

func (m membershipReading) String() string {
	etags := "no ETag"
	if len(m.etags) != 0 {
		etags = "ETag " + strings.Join(m.etags, " ")
	}
	return fmt.Sprintf("%d members at %s, sha256 of the sorted members %s, %s", len(m.members), m.at.UTC().Format(time.RFC3339), m.digest(), etags)
}

// tellsApart refuses a reading that cannot show a member and a nonmember decided differently.
func (m membershipReading) tellsApart(in membershipInputs) error {
	switch {
	case len(m.members) == 0:
		return fmt.Errorf("UNKNOWN: group %s reads as empty", in.group)
	case !slices.Contains(m.members, in.member):
		return fmt.Errorf("UNKNOWN: group %s does not list %s, the member this run names", in.group, in.member)
	case slices.Contains(m.members, in.nonmember):
		return fmt.Errorf("UNKNOWN: group %s lists %s, the nonmember this run names", in.group, in.nonmember)
	}
	return nil
}

// etagRecorder keeps the ETag of each page of members the client under it was answered.
type etagRecorder struct {
	mu    sync.Mutex
	etags []string
}

func (e *etagRecorder) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	var page struct {
		ETag string `json:"etag"`
	}
	if json.Unmarshal(body, &page) == nil && page.ETag != "" {
		e.mu.Lock()
		e.etags = append(e.etags, page.ETag)
		e.mu.Unlock()
	}
	return response, nil
}

// readMembership reads group in this process with the broker's own reader, as open makes it. The
// reader is a new one each time, since one that has read the group keeps answering its last read.
func readMembership(ctx context.Context, open func() *groups.Reader, group string) (membershipReading, error) {
	pages := &etagRecorder{}
	reader := open()
	reader.HTTP = &http.Client{Transport: pages}
	reader.Want([]string{group})
	reader.WaitReads(ctx)
	members, fresh := reader.Members(group)
	if !fresh {
		return membershipReading{}, fmt.Errorf("UNKNOWN: the Directory answered no whole list of group %s", group)
	}
	return membershipReading{at: time.Now(), members: members, etags: pages.etags}, nil
}

// brokerSetting is one environment entry a broker is started with. form is what a digest of the
// settings covers. It is the value, except where two runs on the same inputs give different ones -
// a path, a port, a database of their own - and there it says what the entry names.
type brokerSetting struct{ name, value, form string }

func setting(name, value string) brokerSetting { return brokerSetting{name, value, value} }

// environOf is the whole environment of a process given settings: this process's own is no part of
// it.
func environOf(settings []brokerSetting) []string {
	environ := make([]string, len(settings))
	for i, s := range settings {
		environ[i] = s.name + "=" + s.value
	}
	return environ
}

// describeSettings names every setting and gives one digest over them all, so two runs can be shown
// to have used the same. It holds no value.
func describeSettings(settings []brokerSetting) string {
	sorted := slices.SortedFunc(slices.Values(settings), func(a, b brokerSetting) int { return strings.Compare(a.name, b.name) })
	names, forms := make([]string, len(sorted)), make([][2]string, len(sorted))
	for i, s := range sorted {
		names[i], forms[i] = s.name, [2]string{s.name, s.form}
	}
	encoded, _ := json.Marshal(forms)
	sum := sha256.Sum256(encoded)
	return fmt.Sprintf("%d settings, sha256 %s: %s", len(sorted), hex.EncodeToString(sum[:]), strings.Join(names, " "))
}

// merged is settings with one entry for each name, the last one given, where the name first
// appears: a source's settings take the place of the run's.
func merged(settings []brokerSetting) []brokerSetting {
	var out []brokerSetting
	for _, s := range settings {
		if i := slices.IndexFunc(out, func(o brokerSetting) bool { return o.name == s.name }); i >= 0 {
			out[i] = s
		} else {
			out = append(out, s)
		}
	}
	return out
}

// membershipSource is a Directory one run reads: the settings the broker reads it on, and the
// reader this process reads it with, which is never behind the cut-off. fail cuts the broker's
// reads off and restore ends that; both are nil for a source with no cut-off. refusals counts what
// the cut-off has refused, and strays what the broker asked of it that no read of the group needs.
type membershipSource struct {
	env           []brokerSetting
	open          func() *groups.Reader
	fail, restore func()
	refusals      func() int
	strays        func() []string
}

// standReader reads the Directory stand at base with the token startFakeGoogle's IAM mints.
func standReader(base string) func() *groups.Reader {
	return func() *groups.Reader {
		return &groups.Reader{BaseURL: base, Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: requesterMintedToken})}
	}
}

// directoryForwarder passes a read of one group's members to a Directory stand, and refuses every
// other request, so a broker that asked for a second group or sent a write would be seen here. It
// holds fixture credentials only: no live run is given one.
type directoryForwarder struct {
	upstream, group string
	failing         atomic.Bool

	mu      sync.Mutex
	stray   []string
	passed  int
	refused int
}

func (f *directoryForwarder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != "/admin/directory/v1/groups/"+f.group+"/members" {
		f.mu.Lock()
		f.stray = append(f.stray, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		http.Error(w, `{"error":{"code":403}}`, http.StatusForbidden)
		return
	}
	if f.failing.Load() {
		f.mu.Lock()
		f.refused++
		f.mu.Unlock()
		http.Error(w, `{"error":{"code":503}}`, http.StatusServiceUnavailable)
		return
	}
	request, err := http.NewRequestWithContext(r.Context(), http.MethodGet, f.upstream+r.URL.EscapedPath()+"?"+r.URL.RawQuery, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	request.Header.Set("Authorization", r.Header.Get("Authorization"))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	f.mu.Lock()
	f.passed++
	f.mu.Unlock()
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}

func (f *directoryForwarder) carried() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.passed
}

func (f *directoryForwarder) strays() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.stray)
}

func (f *directoryForwarder) refusals() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refused
}

// forwardedDirectory is the isolated source: the package's stand behind a directoryForwarder, and
// the Google stand-in whose IAM mints the reader's token.
func forwardedDirectory(t *testing.T, in membershipInputs) membershipSource {
	t.Helper()
	stand := startPodPersonDirectory(t)
	f := &directoryForwarder{upstream: stand, group: in.group}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	source := membershipSource{
		env: []brokerSetting{{"BROKER_DIRECTORY_URL", server.URL, "the Directory stand"}}, open: standReader(stand),
		fail: func() { f.failing.Store(true) }, restore: func() { f.failing.Store(false) }, refusals: f.refusals, strays: f.strays,
	}
	for _, entry := range startFakeGoogle(t).env() {
		name, value, _ := strings.Cut(entry, "=")
		source.env = append(source.env, brokerSetting{name, value, "the Google stand-in's"})
	}
	return source
}

// directoryTunnel is a CONNECT proxy for one broker, which it is given as HTTPS_PROXY. It carries
// that broker's TLS connections as bytes and holds no key to them, so it can stop a read of the
// Directory and cannot see one. It opens a connection only to an address its routes name and
// records every other ask as a stray, and the Directory's route is the only one it ever cuts. A
// broker keeps its connection to the Directory open between reads, so refusing new tunnels alone
// stops nothing: refuse also closes the open ones.
type directoryTunnel struct {
	url    string
	routes map[string]func(ctx context.Context) (net.Conn, error)
	// copied, where a test sets it, is given what the client sends through a tunnel.
	copied io.Writer

	mu       sync.Mutex
	refusing bool
	refused  int
	open     map[net.Conn]struct{}
	stray    []string
}

func startDirectoryTunnel(t *testing.T, routes map[string]func(context.Context) (net.Conn, error)) *directoryTunnel {
	t.Helper()
	d := &directoryTunnel{routes: routes, open: map[net.Conn]struct{}{}}
	server := httptest.NewServer(d)
	d.url = server.URL
	t.Cleanup(func() {
		d.refuse(true)
		server.Close()
	})
	return d
}

// dialer connects to address.
func dialer(address string) func(context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", address) }
}

func (d *directoryTunnel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	route, routed := d.routes[r.Host]
	if r.Method != http.MethodConnect || !routed {
		d.mu.Lock()
		d.stray = append(d.stray, r.Method+" "+r.Host)
		d.mu.Unlock()
		http.Error(w, "this tunnel opens no connection there", http.StatusForbidden)
		return
	}
	directory := r.Host == directoryAddress
	if directory && !d.admits() {
		http.Error(w, "this tunnel is refusing the Directory", http.StatusServiceUnavailable)
		return
	}
	upstream, err := route(r.Context())
	if err != nil {
		http.Error(w, "the tunnel's far end did not answer", http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer client.Close()
	if directory {
		if !d.hold(client) {
			return
		}
		defer d.release(client)
	}
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	var sent io.Reader = buffered
	if d.copied != nil {
		sent = io.TeeReader(buffered, d.copied)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(upstream, sent)
		_ = upstream.Close()
	}()
	_, _ = io.Copy(client, upstream)
	_ = client.Close()
	<-done
}

// admits answers whether the Directory may be reached now, and counts a refusal.
func (d *directoryTunnel) admits() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refusing {
		d.refused++
	}
	return !d.refusing
}

func (d *directoryTunnel) hold(client net.Conn) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refusing {
		d.refused++
		return false
	}
	d.open[client] = struct{}{}
	return true
}

func (d *directoryTunnel) release(client net.Conn) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.open, client)
}

func (d *directoryTunnel) refuse(closeOpen bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refusing = true
	if closeOpen {
		for client := range d.open {
			_ = client.Close()
		}
	}
}

func (d *directoryTunnel) allow() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refusing = false
}

func (d *directoryTunnel) refusals() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.refused
}

func (d *directoryTunnel) strays() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.stray)
}

// tunnelSettings is what a broker is given to reach Google through the proxy at proxyURL: each of
// its HTTPS calls goes there but one to a host that direct names, and no HTTP call does. Go's
// net/http reads each of these names in either case.
func tunnelSettings(proxyURL, direct string) []brokerSetting {
	via := func(name string) brokerSetting { return brokerSetting{name, proxyURL, "the run's tunnel"} }
	return []brokerSetting{via("HTTPS_PROXY"), via("https_proxy"), setting("NO_PROXY", direct), setting("no_proxy", direct)}
}

// source is s with the broker's HTTPS through d but for the hosts direct names.
func (d *directoryTunnel) source(s membershipSource, direct string) membershipSource {
	s.env = append(s.env, tunnelSettings(d.url, direct)...)
	s.fail, s.restore, s.refusals, s.strays = func() { d.refuse(true) }, d.allow, d.refusals, d.strays
	return s
}

// tlsDirectoryStand serves the Directory stand at base over TLS and HTTP/2 as Google's own host,
// and answers its address and the authority to trust it by.
func tlsDirectoryStand(t *testing.T, base string) (address string, authority []byte) {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	authority, leaf := fakeGoogleCertificate(t, googleDirectoryHost)
	server := httptest.NewUnstartedServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }})
	server.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	return server.Listener.Addr().String(), authority
}

// tunnelThrough is a connection to address through the CONNECT proxy at proxyURL.
func tunnelThrough(ctx context.Context, proxyURL, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(proxyURL, "http://"))
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", address, address); err != nil {
		_ = conn.Close()
		return nil, err
	}
	answer, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil || answer.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, errors.New("the far proxy opened no tunnel")
	}
	return conn, nil
}

// tunneledDirectory is the fixture of a live run with the stale steps: the broker keeps Google's own
// address for the Directory and reaches it through a directoryTunnel, which serves it the stand.
// The fixture's IAM has no address but through the Google stand-in's proxy, so this tunnel has a
// route to it too, which it never cuts; a live run reaches IAM directly and gives its tunnel no such
// route (liveDirectHosts).
func tunneledDirectory(t *testing.T) membershipSource {
	t.Helper()
	google := startFakeGoogle(t)
	stand := startPodPersonDirectory(t)
	address, authority := tlsDirectoryStand(t, stand)
	iam, err := os.ReadFile(google.caFile)
	if err != nil {
		t.Fatal(err)
	}
	tunnel := startDirectoryTunnel(t, map[string]func(context.Context) (net.Conn, error){
		directoryAddress: dialer(address),
		googleIAMHost + ":443": func(ctx context.Context) (net.Conn, error) {
			return tunnelThrough(ctx, google.proxyURL, googleIAMHost+":443")
		},
	})
	source := membershipSource{open: standReader(stand)}
	for _, entry := range google.env() {
		name, value, _ := strings.Cut(entry, "=")
		source.env = append(source.env, brokerSetting{name, value, "the Google stand-in's"})
	}
	source.env = append(source.env, brokerSetting{"SSL_CERT_FILE", writeTempFile(t, "google-roots.pem", append(iam, authority...)), "the stand-ins' authorities"})
	return tunnel.source(source, "")
}

// googleDirectory is Google's own Directory, which the broker calls itself: it is given no setting
// for it, and finds this pod's credential at the metadata server. This process reads the Directory
// with the reader main builds, on the same credential and a direct connection, which is never
// behind the cut-off. With the stale steps the broker reaches the Directory through a tunnel of its
// own, which has a route to the Directory and to nothing else.
func googleDirectory(t *testing.T, in membershipInputs) membershipSource {
	t.Helper()
	source := membershipSource{open: func() *groups.Reader {
		return newGroupReader(config.Config{DirectoryAccount: in.reader}, "", &secrets.OwnGoogleCredential{})
	}}
	if !in.stale {
		return source
	}
	return startDirectoryTunnel(t, map[string]func(context.Context) (net.Conn, error){
		directoryAddress: dialer(directoryAddress),
	}).source(source, liveDirectHosts)
}

// membershipBinary is the broker one run drives, and the intervals it reads a group at. commit is
// empty for the fixture.
type membershipBinary struct {
	path, sum, commit     string
	readEvery, staleAfter time.Duration
}

// String says which binary a line of evidence came from and at which intervals it reads a group.
func (b membershipBinary) String() string {
	if b.commit == "" {
		return fmt.Sprintf("fixture: broker %.12s, shortened to read a group each %s and trust a read for %s. It proves the steps and their order, and nothing of a release, which reads each %s and trusts a read for %s",
			b.sum, b.readEvery, b.staleAfter, groups.ReadEvery, groups.StaleAfter)
	}
	return fmt.Sprintf("as released: broker %.12s of commit %.12s, which reads a group each %s and trusts a read for %s",
		b.sum, b.commit, b.readEvery, b.staleAfter)
}

// staleRunNeeds is how long a run with the stale steps takes at most: a read grows stale
// b.staleAfter after the last good one, the first read after the reader is restored comes up to
// b.readEvery later, and the rest of the run takes up to membershipRunAllowance.
func (b membershipBinary) staleRunNeeds() time.Duration {
	return b.staleAfter + b.readEvery + membershipRunAllowance
}

// allows refuses a test that gives up at end, when bounded, before a run of needed from now would
// end, and names the -timeout that would let it.
func allows(end time.Time, bounded bool, now time.Time, needed time.Duration) error {
	if !bounded || !end.Before(now.Add(needed)) {
		return nil
	}
	return fmt.Errorf("this run needs up to %s and the test gives up in %s; run it with -timeout %s or more (-test.timeout for a compiled test)",
		needed, end.Sub(now).Round(time.Second), (needed + 5*time.Minute).Round(time.Minute))
}

// command is the binary with settings for its whole environment.
func (b membershipBinary) command(settings []brokerSetting, args ...string) *exec.Cmd {
	cmd := exec.Command(b.path, args...)
	cmd.Env = environOf(settings)
	return cmd
}

// recordedCommit is the commit the broker binary at path records: the one the image build stamps
// (packages/envoy/docker/Dockerfile), else the one go build read from a checkout. The image is built
// with no checkout beside it, so its binary holds the stamp alone. A stamp is the word of whoever
// ran the build, which is why the binary's own digest is evidence beside it.
func recordedCommit(path string) (string, error) {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return "", errors.New("holds no Go build information")
	}
	if info.Path != membershipPackage {
		return "", fmt.Errorf("is a build of %s", info.Path)
	}
	built := map[string]string{}
	for _, s := range info.Settings {
		built[s.Key] = s.Value
	}
	stamps := stampedCommit.FindAllStringSubmatch(built["-ldflags"], -1)
	stamped, revision := "", built["vcs.revision"]
	if len(stamps) != 0 {
		stamped = stamps[0][1]
	}
	recorded := cmp.Or(stamped, revision)
	switch {
	case built["vcs.modified"] == "true":
		return "", errors.New("was built from a checkout with changes")
	case built["-tags"] != "":
		return "", fmt.Errorf("was built with the tags %s, which no release is", built["-tags"])
	case len(stamps) > 1 || stamped != "" && revision != "" && stamped != revision:
		return "", errors.New("records two commits")
	case !fullCommit.MatchString(recorded):
		return "", fmt.Errorf("records %q for its commit, which is no full commit", recorded)
	}
	return recorded, nil
}

// madeFrom refuses the broker binary at path unless it records commit, and unless this driver does
// too: the intervals a line of evidence gives a release are the ones compiled into the driver.
func madeFrom(path, commit, driver string) error {
	if driver != commit {
		return fmt.Errorf(`this driver records commit %q, not %s, so it cannot say when that broker reads a group; build it with -ldflags "-X %s.buildCommit=%s"`, driver, commit, membershipPackage, commit)
	}
	recorded, err := recordedCommit(path)
	if err != nil {
		return fmt.Errorf("the broker %w", err)
	}
	if recorded != commit {
		return fmt.Errorf("the broker records commit %s, not %s", recorded, commit)
	}
	return nil
}

// releasedBroker is the binary a live run names, bound to the commit it names. The run checks and
// starts a copy of its own, so the file that was checked is the file that runs.
func releasedBroker(t *testing.T, in membershipInputs) membershipBinary {
	t.Helper()
	content, err := os.ReadFile(in.broker)
	if err != nil {
		t.Fatalf("read the broker %s names: %v", membershipBrokerSetting, err)
	}
	path := filepath.Join(t.TempDir(), "envoy-broker")
	if err := testexec.WriteFile(path, content, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := madeFrom(path, in.commit, buildRelease()); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	return membershipBinary{path: path, sum: hex.EncodeToString(sum[:]), commit: in.commit, readEvery: groups.ReadEvery, staleAfter: groups.StaleAfter}
}

// groupReaderSource is the file that declares the reader's two durations.
func groupReaderSource(t *testing.T) (path string, source []byte) {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "internal", "cipher", "groups", "reader.go"))
	if err != nil {
		t.Fatal(err)
	}
	if source, err = os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	return path, source
}

// shortenedReader is the group reader's source with each of its two durations divided by
// membershipShrink, and an error unless each is declared exactly once. It divides what the file
// declares and states no duration of its own, so a release that changes one changes the fixture.
func shortenedReader(source []byte) ([]byte, error) {
	for _, name := range []string{"ReadEvery", "StaleAfter"} {
		declared := regexp.MustCompile(`(?m)^(\t` + name + `\s+= )(.*)$`)
		if n := len(declared.FindAll(source, -1)); n != 1 {
			return nil, fmt.Errorf("the group reader declares %s %d times; want once", name, n)
		}
		source = declared.ReplaceAll(source, fmt.Appendf(nil, "${1}($2) / %d", membershipShrink))
	}
	return source, nil
}

// shortenedBroker is the fixture: a build of this checkout with the shortened reader in place of its
// own, stamped so that no live run takes it for a release.
func shortenedBroker(t *testing.T) membershipBinary {
	t.Helper()
	if _, declared := os.LookupEnv("ENVOY_TEST_BINARIES"); declared {
		t.Skip("NOT PROVEN by this run, whose Bazel target holds no source of a broker to build: that a group's members are decided the same on both sides of a conversion by the compiled broker, " +
			"that it reads a group only a policy row names, and that a stale read refuses a new grant and pauses a live one until the next read. Run this test with go test")
	}
	if os.Getenv("ENVOY_TEST_GO_OVERLAY") != "" {
		t.Fatal("this driver builds the broker with an overlay of its own, which would drop the one ENVOY_TEST_GO_OVERLAY names")
	}
	reader, source := groupReaderSource(t)
	shortened, err := shortenedReader(source)
	if err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {reader: writeTempFile(t, "reader.go", shortened)}})
	if err != nil {
		t.Fatal(err)
	}
	path := cmdtest.BuildCommand(t, cmdtest.Command{Name: "broker-short-group-reads", Flags: []string{
		"-overlay", writeTempFile(t, "overlay.json", overlay), "-ldflags", "-X main.buildCommit=" + membershipFixtureStamp,
	}})
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	return membershipBinary{path: path, sum: hex.EncodeToString(sum[:]), readEvery: membershipReadEvery, staleAfter: membershipStaleAfter}
}

// membershipRun is one run of the driver.
type membershipRun struct {
	t           *testing.T
	in          membershipInputs
	source      membershipSource
	binary      membershipBinary
	databaseURL string
	db          *pgx.Conn
	issuer      *oidctest.Issuer
	key         *oidctest.Key
	settings    []brokerSetting
	// held is the sessions the run keeps past their lease (keep), renewed each renewEvery: the
	// broker ends an enrollment whose lease lapsed, and with it every grant it holds.
	held       []pod
	renewEvery time.Duration
	renewed    time.Time
}

func (r *membershipRun) fatalf(format string, args ...any) {
	r.t.Helper()
	r.t.Fatal(r.in.redact(fmt.Sprintf(format, args...)))
}

func (r *membershipRun) errorf(format string, args ...any) {
	r.t.Helper()
	r.t.Error(r.in.redact(fmt.Sprintf(format, args...)))
}

// note prints one line of evidence, with the binary and the intervals it came from.
func (r *membershipRun) note(format string, args ...any) {
	r.t.Helper()
	r.t.Log("membership evidence [" + r.binary.String() + "] " + r.in.redact(fmt.Sprintf(format, args...)))
}

// fileSetting names a file this run writes for a broker. form is what the file holds that two runs
// on the same inputs share.
func (r *membershipRun) fileSetting(name, file string, content, form []byte) brokerSetting {
	r.t.Helper()
	return brokerSetting{name, writeTempFile(r.t, file, content), string(form)}
}

func newMembershipRun(t *testing.T, in membershipInputs, source membershipSource, binary func(*testing.T) membershipBinary) *membershipRun {
	t.Helper()
	r := &membershipRun{t: t, in: in, source: source, databaseURL: storetest.URL(t), binary: binary(t), issuer: oidctest.New(t)}
	r.db = connectToBroker(t, r.databaseURL)
	r.key = r.issuer.PublishKey(t, "cluster-key")
	ciphertest.SignIn(r.issuer, r.issuer.PublishKey(t, "signin-key"))
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{membershipAccount: 7}, Repositories: map[string][]string{membershipAccount: {"widgets"}},
	}).Answer)
	encode := func(value any) []byte {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	// The credential is shared, so nothing but the profile's requesters names the group.
	stored := func(value string) []byte {
		return encode(map[string]any{"secrets": []any{map[string]any{
			"name": requesterStoreName(membershipCredential), "value": value,
			"tags": map[string]string{policy.TagOwner: policy.OwnerShared, policy.TagTier: policy.TierAgent,
				policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: membershipAccount},
		}}})
	}
	// The nonmember administers the credential, which puts that person among the people the gate
	// compares and gives them no use of the profile.
	owners := encode(map[string]string{membershipCredential: in.nonmember})
	issuer := func(name string) brokerSetting { return brokerSetting{name, r.issuer.URL(), "this run's issuer"} }
	r.settings = []brokerSetting{
		// The broker looks for a Google credential under HOME before it asks this pod's metadata
		// server, so an empty one leaves it the pod's own and never a person's login.
		{"HOME", t.TempDir(), "an empty directory"},
		// Where it serves and what it keeps: loopback, this run's database, secrets in memory.
		setting("BROKER_LISTEN_ADDR", "127.0.0.1:0"),
		setting("BROKER_METRICS_LISTEN_ADDR", "127.0.0.1:0"),
		setting("BROKER_PUBLIC_URL", "http://127.0.0.1:0"),
		setting("BROKER_DRAIN_SECONDS", "0"),
		{"BROKER_DATABASE_URL", r.databaseURL, "this run's own database"},
		setting("BROKER_SECRETS_STORE", "memory"),
		setting("BROKER_SECRETS_PREFIX", testSecretsPrefix),
		r.fileSetting("BROKER_MEMORY_SECRETS_FILE", "memory-secrets.json", stored(policytest.TypeValue(policy.TypeGitHubApp)), stored("a generated App key")),
		// The account whose token it reads a group with, which is what this run is about.
		setting("BROKER_DIRECTORY_ACCOUNT", in.reader),
		// The owner table a conversion reads, and the GitHub the gate and a release call.
		r.fileSetting("BROKER_POLICY_GATE_OWNERS", "cipher-owner-table.json", owners, owners),
		{"BROKER_AIRLOCK_TEST_GITHUB_API_BASE", github.URL(), "the GitHub stand-in"},
		// The sign-in a start requires, on this run's issuer.
		issuer("BROKER_SIGNIN_ISSUER"),
		setting("BROKER_SIGNIN_CLIENT_ID", ciphertest.SignInClientID),
		{"BROKER_SIGNIN_CLIENT_SECRET_FILE", signInClientSecretFile(t), ciphertest.SignInClientSecret},
		setting("BROKER_SIGNIN_DOMAIN", ciphertest.SignInDomain),
		// The device grant the two people sign in by, and the account that relays its approval.
		setting("BROKER_MACHINE_LOGIN_URL", testMachineLoginURL),
		issuer("BROKER_K8S_OIDC_ISSUER"),
		setting("BROKER_K8S_OIDC_AUDIENCE", enrolmentAudience),
		setting("BROKER_API_ACCOUNTS", dispatchCaller+"="+apiAccount),
	}
	return r
}

// given is the settings of a broker or of the gate command: the run's, one profiles file, the group
// the gate takes its people from, and what the Directory needs.
func (r *membershipRun) given(profiles, persons string) []brokerSetting {
	r.t.Helper()
	return merged(slices.Concat(r.settings, []brokerSetting{
		r.fileSetting("BROKER_PROFILES_FILE", "profiles.json", []byte(profiles), []byte(profiles)),
		setting("BROKER_POLICY_GATE_PERSONS", record.GroupPrefix+persons),
	}, r.source.env))
}

// converting is the settings before the conversion: the profiles file lets the group's members, and
// nobody else, ask for the profile.
func (r *membershipRun) converting() []brokerSetting {
	r.t.Helper()
	file, err := json.Marshal(map[string]any{"profiles": []any{map[string]any{
		"name": membershipProfile, "source": membershipCredential, "requesters": []string{record.GroupPrefix + r.in.group},
		"github": map[string]any{"accounts": []string{membershipAccount}, "permissions": map[string]string{"metadata": "read"}, "value": "token"},
	}}})
	if err != nil {
		r.t.Fatal(err)
	}
	// The file opts into the conversion of the one App this run stores: a raise converts nothing
	// by itself.
	return r.given(policytest.PolicyStore(atGeneration(r.t, string(file), 1), membershipCredential), r.in.group)
}

// read reads the group in this process, and refuses a reading that differs from an earlier one: a
// group that changed under the run leaves every comparison across the change UNKNOWN.
func (r *membershipRun) read(when string, earlier *membershipReading) membershipReading {
	r.t.Helper()
	got, err := readMembership(testwait.Context(r.t), r.source.open, r.in.group)
	if err == nil {
		err = got.tellsApart(r.in)
	}
	if err != nil {
		r.fatalf("%s: %v", when, err)
	}
	if earlier != nil && got.digest() != earlier.digest() {
		r.fatalf("%s: UNKNOWN: the group changed during the run, from %s to %s", when, earlier, got)
	}
	r.note("%s, this driver's own read of %s: %s", when, r.in.group, got)
	return got
}

// compareBothSides runs the compiled gate command, which decides every case by the rules from
// before the conversion and by the converted policies over one read of the group. It reads the
// report rather than the exit status alone: on a database that holds no decision the gate allows a
// source it could not read, and that allowance is no evidence.
func (r *membershipRun) compareBothSides(read membershipReading) {
	r.t.Helper()
	settings := r.converting()
	r.note("the gate command is given %s", describeSettings(settings))
	file := filepath.Join(r.t.TempDir(), "gate-report.json")
	ran := runAtStart(r.t, "the policy gate", r.binary.path, environOf(settings), "policy", "gate", "github-apps", "--report", file)
	data, err := os.ReadFile(file)
	if err != nil {
		r.fatalf("the gate exited %d and wrote no report: %s", ran.exit, ran.stderr)
	}
	var report struct {
		Sources     map[string]int `json:"sources"`
		Differences []struct {
			Before string `json:"before"`
			After  string `json:"after"`
		} `json:"differences"`
		Unknown []string `json:"unknown"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		r.fatalf("the gate's report is not JSON: %v", err)
	}
	if n := len(report.Differences); n != 0 {
		r.fatalf("the two sides differ over one read of the group: %d differences, the first %q before the conversion and %q after it", n, report.Differences[0].Before, report.Differences[0].After)
	}
	if len(report.Unknown) != 0 || report.Sources["groups"] == 0 || report.Sources["persons"] != len(read.members) || report.Sources["named_people"] <= len(read.members) {
		r.fatalf("UNKNOWN: the gate compared %d people of %d groups and %d named people, where the group holds %d and the nonmember is one more; it could not read %v",
			report.Sources["persons"], report.Sources["groups"], report.Sources["named_people"], len(read.members), report.Unknown)
	}
	if ran.exit != 0 {
		r.fatalf("the gate exited %d: %s", ran.exit, ran.stderr)
	}
	r.note("the gate compared %d decisions for %d people, the nonmember among them, and found no difference", report.Sources["decisions"], report.Sources["named_people"])
}

// membershipBroker is one broker of a run.
type membershipBroker struct {
	*brokerProcess
	run  *membershipRun
	base string
}

// startedWith refuses a broker whose process was given anything but settings, read from the process
// itself.
func (r *membershipRun) startedWith(pid int, settings []brokerSetting) {
	r.t.Helper()
	if runtime.GOOS != "linux" {
		return
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		r.fatalf("UNKNOWN: read the environment the broker was started with: %v", err)
	}
	want := environOf(settings)
	got := strings.FieldsFunc(string(raw), func(c rune) bool { return c == 0 })
	for _, entry := range got {
		if !slices.Contains(want, entry) {
			name, _, _ := strings.Cut(entry, "=")
			r.fatalf("the broker was started with %s, which is none of the settings this run gives it", name)
		}
	}
	if len(got) != len(want) {
		r.fatalf("the broker was started with %d settings; want the %d this run gives it", len(got), len(want))
	}
}

// start starts a broker on settings and nothing else, and waits until it serves a policy. It uses
// none of the package's starts, waits or clients: they pass on this process's environment, and
// print logs and bodies, which name people.
func (r *membershipRun) start(name string, settings []brokerSetting) *membershipBroker {
	r.t.Helper()
	cmd := r.binary.command(settings)
	b := &membershipBroker{run: r, brokerProcess: &brokerProcess{Process: cmdtest.Start(r.t, "broker", cmd)}}
	r.t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-b.Exited:
		case <-time.After(stopWait(r.t)):
		}
		if r.t.Failed() {
			r.t.Log("the " + name + " broker's log:\n" + r.in.redact(b.Log()))
		}
	})
	r.startedWith(cmd.Process.Pid, settings)
	r.note("the %s broker is given %s", name, describeSettings(settings))
	b.await("the broker to serve a policy", func() bool {
		addr, _, listening := listeningIn(b.Log())
		b.base = "http://" + addr
		return listening && len(recordsWith(b.Log(), policy.PolicyRevisionMessage, nil)) != 0
	})
	return b
}

// raise takes the run's database from the generation of from to that of to, as a deployment does: one
// broker of the run serves from, holds to as its candidate, commits the published activation request
// and stops.
func (r *membershipRun) raise(from, to []brokerSetting) {
	r.t.Helper()
	// newRollout reads its settings over this process's own environment, so each policy setting that to
	// leaves out is given as unset.
	var env []string
	for _, name := range config.PolicySettings() {
		env = append(env, name+"=")
	}
	next := newRollout(r.t, append(env, environOf(to)...))
	settings := slices.Clone(from)
	for _, entry := range next.Env {
		name, value, _ := strings.Cut(entry, "=")
		settings = append(settings, brokerSetting{name, value, "the rollout to the next generation"})
	}
	b := r.start("activating", settings)
	// Its first load can commit a revision, so the request is made over the head it serves.
	next.publish(r.t)
	b.await("the activation to commit", func() bool {
		return len(recordsWith(b.Log(), policyActivationCommittedMessage, map[string]any{"request_id": next.request.ID})) != 0
	})
	b.Terminate(r.t)
	testwait.Receive(r.t, "the activating broker to exit", b.Exited)
}

func (b *membershipBroker) await(what string, holds func() bool) {
	b.run.t.Helper()
	ended := false
	testwait.Until(b.run.t, what, func() (string, bool) {
		if holds() {
			return "", true
		}
		select {
		case <-b.Exited:
			ended = !holds()
			return "", true
		default:
			return "not yet; the broker's log follows the test", false
		}
	})
	if ended {
		b.run.fatalf("the broker ended while the driver waited for %s: %v", what, recordsWith(b.Log(), "broker: fatal", nil))
	}
}

// groupRead is one read of the group as the broker logged it.
type groupRead struct {
	at      time.Time
	members int
	ok      bool
}

// groupReads is every read of the run's group b has logged, in order. A read of any other group
// fails the run: no setting, tag or policy of it names one that b would read.
func (b *membershipBroker) groupReads() []groupRead {
	b.run.t.Helper()
	var reads []groupRead
	for _, line := range recordsWith(b.Log(), groups.ReadMessage, nil) {
		if line["group"] != b.run.in.group {
			b.run.fatalf("the broker read group %v; want %s alone", line["group"], b.run.in.group)
		}
		stamp, _ := line["time"].(string)
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			b.run.fatalf("the broker's %q line names no time: %v", groups.ReadMessage, line)
		}
		members, _ := line["members"].(float64)
		reads = append(reads, groupRead{at: at, members: int(members), ok: line["result"] == "ok"})
	}
	return reads
}

func (b *membershipBroker) send(path, contentType, body string, header map[string]string) (int, map[string]any) {
	b.run.t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(b.run.t), http.MethodPost, b.base+path, strings.NewReader(body))
	if err != nil {
		b.run.fatalf("POST %s: %v", path, err)
	}
	request.Header.Set("Content-Type", contentType)
	for name, value := range header {
		request.Header.Set(name, value)
	}
	response, err := brokerHTTP.Do(request)
	if err != nil {
		b.run.fatalf("POST %s: %v", path, err)
	}
	defer response.Body.Close()
	var answer map[string]any
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		b.run.fatalf("POST %s = %d with a body that is not JSON: %v", path, response.StatusCode, err)
	}
	return response.StatusCode, answer
}

func (b *membershipBroker) sendJSON(path string, fields map[string]any, header map[string]string) (int, map[string]any) {
	b.run.t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		b.run.t.Fatal(err)
	}
	return b.send(path, "application/json", string(body), header)
}

// signIn signs person in for a launcher credential through the device grant. The fixture API
// account relays the approval, so no person takes part and no real sign-in is made.
func (b *membershipBroker) signIn(person, box string) launcher {
	t := b.run.t
	t.Helper()
	key := proofKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	request, err := record.Sign(key, b.base, []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: box}}, "", person, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, answer := b.send("/v1/oauth/device_authorization", formContentType, url.Values{
		"client_id": {oauthwire.ClientID}, "scope": {oauthwire.Scope}, "dpop_jkt": {thumbprint}, "request": {request},
	}.Encode(), nil)
	code, _ := answer["user_code"].(string)
	if status != http.StatusOK || code == "" {
		b.run.fatalf("the device authorization of %s = %d %v %v; want 200 with a user code", person, status, answer["error"], answer["error_description"])
	}
	relay := map[string]string{"Authorization": "Bearer " + accountToken(t, b.run.issuer, b.run.key, apiAccount)}
	status, answer = b.sendJSON("/v1/machine-logins/lookup", map[string]any{"code": code}, relay)
	recordID, _ := answer["record_id"].(string)
	if status != http.StatusOK || recordID == "" {
		b.run.fatalf("the lookup of %s's sign-in = %d %v %v; want 200 with a record id", person, status, answer["code"], answer["error"])
	}
	status, answer = b.sendJSON("/v1/credential-requests/"+recordID+"/approve", map[string]any{"approver": person, "code": code}, relay)
	credentialID, _ := answer["credential_id"].(string)
	if status != http.StatusOK || credentialID == "" {
		b.run.fatalf("the approval of %s's sign-in = %d %v %v; want 200 with a credential id", person, status, answer["code"], answer["error"])
	}
	return launcher{key: key, credentialID: credentialID}
}

// enrol is a session of person under by.
func (b *membershipBroker) enrol(by launcher, person, name string) pod {
	t := b.run.t
	t.Helper()
	key := proofKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := proof.SignLauncher(by.key, by.credentialID, http.MethodPost, b.base+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, answer := b.sendJSON("/v1/enrollments", map[string]any{
		"kind": "session", "runtime_id": name, "operator": person, "thumbprint": thumbprint, "session_id": name,
	}, map[string]string{"Proof": signed})
	enrollmentID, _ := answer["enrollment_id"].(string)
	if status != http.StatusCreated || enrollmentID == "" {
		b.run.fatalf("the enrolment of a session of %s = %d %v %v; want 201 with an enrollment id", person, status, answer["code"], answer["error"])
	}
	expires, _ := answer["lease_expires_at"].(string)
	until, err := time.Parse(time.RFC3339Nano, expires)
	if err != nil {
		b.run.fatalf("the enrolment of a session of %s names no lease: %v", person, answer["lease_expires_at"])
	}
	if every := time.Until(until) / 3; b.run.renewEvery == 0 || every < b.run.renewEvery {
		b.run.renewEvery = every
	}
	return pod{runtimeID: name, key: key, enrollmentID: enrollmentID}
}

func (b *membershipBroker) signed(p pod, path string, fields map[string]any) (int, map[string]any) {
	b.run.t.Helper()
	proofHeader, err := proof.Sign(p.key, p.enrollmentID, http.MethodPost, b.base+path, time.Now())
	if err != nil {
		b.run.t.Fatal(err)
	}
	header := map[string]string{"Proof": proofHeader}
	if fields == nil {
		return b.send(path, "application/json", "", header)
	}
	return b.sendJSON(path, fields, header)
}

// membershipAnswer is what one request for the profile was answered: why is the broker's own words
// for a denial.
type membershipAnswer struct{ state, grantID, why string }

func (b *membershipBroker) ask(p pod) membershipAnswer {
	b.run.t.Helper()
	request, err := record.Sign(p.key, b.base, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: membershipProfile, Actions: []string{"inject"}},
	}, p.runtimeID+" reads a repository", "", nil, time.Now())
	if err != nil {
		b.run.t.Fatal(err)
	}
	status, answer := b.signed(p, "/v1/requests", map[string]any{"request": request, "session_id": nil})
	if status != http.StatusOK {
		b.run.fatalf("%s's request = %d %v %v; want 200 with a decision", p.runtimeID, status, answer["code"], answer["error"])
	}
	var got membershipAnswer
	got.state, _ = answer["state"].(string)
	got.grantID, _ = answer["grant_id"].(string)
	got.why, _ = answer["detail"].(string)
	return got
}

// release releases a grant, and answers its status and the refusal's code. The value is not kept.
func (b *membershipBroker) release(p pod, grantID string) (int, string) {
	b.run.t.Helper()
	status, answer := b.signed(p, "/v1/grants/"+grantID+"/values", nil)
	code, _ := answer["code"].(string)
	return status, code
}

// decidesApart drives a session of the member and one of the nonmember at b: the member's request is
// granted and releases, and the nonmember's is denied for want of a permit. It answers the member's
// sign-in, session and grant.
func (b *membershipBroker) decidesApart(broker string) (launcher, pod, string) {
	r := b.run
	r.t.Helper()
	member := b.signIn(r.in.member, broker+"-member-box")
	session := b.enrol(member, r.in.member, broker+"-member")
	granted := b.ask(session)
	if granted.state != "granted" || granted.grantID == "" {
		r.fatalf("at the %s broker the member's request = %+v; want a grant at once", broker, granted)
	}
	if status, code := b.release(session, granted.grantID); status != http.StatusOK {
		r.fatalf("at the %s broker the member's grant releases %d %s; want 200", broker, status, code)
	}
	outsider := b.enrol(b.signIn(r.in.nonmember, broker+"-nonmember-box"), r.in.nonmember, broker+"-nonmember")
	refused := b.ask(outsider)
	if refused.state != "denied" || refused.grantID != "" || !strings.Contains(refused.why, policy.ReasonNoPolicyPermits) {
		r.fatalf("at the %s broker the nonmember's request = %+v; want it denied, %s", broker, refused, policy.ReasonNoPolicyPermits)
	}
	r.note("at the %s broker %s is granted and %s is denied (%s)", broker, r.in.member, r.in.nonmember, refused.why)
	return member, session, granted.grantID
}

func (r *membershipRun) count(query string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.db.QueryRow(testwait.Context(r.t), query, args...).Scan(&n); err != nil {
		r.fatalf("%s: %v", query, err)
	}
	return n
}

func (r *membershipRun) grants() int {
	r.t.Helper()
	return r.count(`select count(*) from grants`)
}

// unended is whether the grant's own row says it is still live.
func (r *membershipRun) unended(grantID string) bool {
	r.t.Helper()
	return r.count(`select count(*) from grants where id=$1 and revoked_at is null and (expires_at is null or expires_at > now())`, grantID) == 1
}

// drive runs the steps in the check's order.
func (r *membershipRun) drive() {
	r.t.Helper()
	if r.in.live != (r.binary.commit != "") {
		r.fatalf("a run against the real Directory drives a released broker and a fixture run a shortened one; this run is live: %t, and its broker records commit %q", r.in.live, r.binary.commit)
	}
	directory, commit := "https://"+googleDirectoryHost, r.binary.commit
	if !r.in.live {
		directory, commit = "this package's stand, a fixture", "none, being a fixture"
	}
	r.note("the Directory is %s, read as %s; the broker's sha256 is %s and its commit %s", directory, r.in.reader, r.binary.sum, commit)
	switch {
	case r.in.stale:
		needs := r.binary.staleRunNeeds()
		r.note("%s=%s is set, which needs the operator's approval: it cuts this one isolated broker off from the real Directory. The stale and resume steps take up to %s: a read is trusted for %s, the next read comes up to %s after the reader is restored, and the rest of the run takes up to %s",
			membershipStaleSetting, membershipStaleTunnel, needs, r.binary.staleAfter, r.binary.readEvery, membershipRunAllowance)
		end, bounded := testwait.GiveUpAt(r.t)
		if err := allows(end, bounded, time.Now(), needs); err != nil {
			r.fatalf("%v", err)
		}
	case r.in.live:
		r.note("%s is not set, so this run takes no stale or resume step. Setting it to %s cuts an isolated broker off from the real Directory for over %s, which needs the operator's approval",
			membershipStaleSetting, membershipStaleTunnel, r.binary.staleAfter)
	}
	first := r.read("before the conversion", nil)
	r.compareBothSides(first)

	converting := r.start("converting", r.converting())
	var committed []map[string]any
	converting.await("the conversion to commit", func() bool {
		committed = recordsWith(converting.Log(), policy.PolicyConversionMessage, nil)
		return len(committed) != 0
	})
	if n := r.count(`select count(*) from cedar_policies where removed_revision is null and effect='permit' and strpos(text, $1) > 0`, `Group::"`+r.in.group+`"`); n == 0 {
		r.fatalf("the conversion at revision %v wrote no permit that names %s", committed[0]["revision"], r.in.group)
	}
	r.note("revision %v holds a converted permit that names %s", committed[0]["revision"], r.in.group)
	converting.decidesApart("converting")
	converting.Terminate(r.t)
	testwait.Receive(r.t, "the converting broker to exit", converting.Exited)

	next := r.given(atGeneration(r.t, `{"profiles": []}`, 2), membershipUnasked)
	r.raise(r.converting(), next)
	served := r.start("restarted", next)
	var row groupRead
	listening := time.Now()
	served.await("a read of the group that only a policy row names", func() bool {
		// A broker waits this long for its first group reads before it serves (loadFirstPolicy).
		if time.Since(listening) > firstGroupReadsWait {
			r.fatalf("the restarted broker serves and has not read %s, which only a policy row names", r.in.group)
		}
		reads := served.groupReads()
		at := slices.IndexFunc(reads, func(read groupRead) bool { return read.ok })
		if at >= 0 {
			row = reads[at]
		}
		return at >= 0
	})
	if row.members != len(first.members) {
		r.fatalf("the broker read %d members of the group only a policy row names; want the %d this process read", row.members, len(first.members))
	}
	r.note("the restarted broker, whose settings, profiles file and tags name no such group, read %s at %s: %d members", r.in.group, row.at.UTC().Format(time.RFC3339), row.members)
	member, session, grantID := served.decidesApart("restarted")
	second := r.read("after the conversion", &first)

	if r.source.fail == nil {
		// The fixture's reader would have read the group twice more by now.
		watched := 2*membershipReadEvery + membershipSlack
		testwait.Span(r.t, time.Until(row.at.Add(watched)), "the broker's group reader runs on its own clock, which no request of the driver's reaches, so only time tells whether it read the group again")
		if n := len(served.groupReads()); n != 1 {
			r.fatalf("the restarted broker read the group %d times in %s; one that reads each %s reads it once", n, watched, groups.ReadEvery)
		}
		r.note("NOT RUN: the stale and resume steps, which a live run takes only with %s=%s. The fixture runs take them at shortened intervals, which are no evidence of what this binary does when its own read is %s old",
			membershipStaleSetting, membershipStaleTunnel, groups.StaleAfter)
		return
	}
	r.pauseAndResume(served, member, session, grantID, second)
	if strays := r.source.strays(); len(strays) != 0 {
		r.errorf("the broker also asked for %v; want reads of the group alone", strays)
	}
}

// keep keeps p past its lease for the rest of the run.
func (r *membershipRun) keep(p pod) { r.held = append(r.held, p) }

// renew renews the lease of each session the run keeps.
func (r *membershipRun) renew(b *membershipBroker) {
	r.t.Helper()
	for _, p := range r.held {
		status, answer := b.signed(p, "/v1/enrollments/"+p.enrollmentID+"/renew", nil)
		if status != http.StatusOK {
			r.fatalf("the renewal of %s's lease = %d %v %v; want 200", p.runtimeID, status, answer["code"], answer["error"])
		}
	}
	r.renewed = time.Now()
}

// awaitReads waits until holds, reading b's log at a sixtieth of b's read interval, and renews the
// sessions the run keeps at the start and then each renewEvery or read interval, whichever is
// shorter: a run on a released reader waits on it for hours.
func (r *membershipRun) awaitReads(b *membershipBroker, what string, holds func() bool) {
	r.t.Helper()
	every := r.binary.readEvery
	if r.renewEvery != 0 {
		every = min(every, r.renewEvery)
	}
	r.renew(b)
	for !holds() {
		select {
		case <-b.Exited:
			r.fatalf("the broker ended while the driver waited for %s: %v", what, recordsWith(b.Log(), "broker: fatal", nil))
		default:
		}
		if time.Since(r.renewed) >= every {
			r.renew(b)
		}
		testwait.Span(r.t, r.binary.readEvery/60, "the broker's group reader runs on its own clock, which no request reaches, so the driver reads its log each sixtieth of its read interval for "+what)
	}
}

// pauseAndResume cuts the broker's reads of the group off until the last good one is too old to
// trust. While they are cut off, this process's own reader, which is not behind the cut-off, still
// reads the group. A session with no grant is then refused one, and the live grant is refused and
// its row left live. Once a read succeeds again that very grant releases, and no grant was made
// meanwhile.
func (r *membershipRun) pauseAndResume(b *membershipBroker, member launcher, session pod, grantID string, before membershipReading) {
	r.t.Helper()
	fresh := b.enrol(member, r.in.member, "restarted-member-again")
	r.keep(session)
	r.keep(fresh)
	grants, seen, refusals, cutAt := r.grants(), len(b.groupReads()), r.source.refusals(), time.Now()
	r.source.fail()
	r.note("the broker's reads of %s are cut off at %s", r.in.group, cutAt.UTC().Format(time.RFC3339))
	r.awaitReads(b, "a read of the group to fail", func() bool {
		if due := r.binary.readEvery + membershipReadGrace; time.Since(cutAt) > due {
			r.fatalf("the broker made no failed read of the group within %s of the cut-off; it reads each %s", due, r.binary.readEvery)
		}
		return slices.ContainsFunc(b.groupReads()[seen:], func(read groupRead) bool { return !read.ok })
	})
	if r.source.refusals() == refusals {
		r.fatalf("UNKNOWN: the broker's read failed and the cut-off refused nothing, so it failed for some other reason")
	}
	r.read("while the broker's reads are cut off, by a reader not behind the cut-off", &before)
	var last time.Time
	for _, read := range b.groupReads() {
		if read.ok {
			last = read.at
		}
	}
	r.awaitReads(b, "the broker's last good read to grow stale", func() bool {
		return time.Now().After(last.Add(r.binary.staleAfter + membershipSlack))
	})

	refused := b.ask(fresh)
	if refused.state != "denied" || refused.grantID != "" || !strings.Contains(refused.why, policy.ReasonRequesterGroupUnread) {
		r.errorf("a new request of the member while the read is stale = %+v; want it denied, %s", refused, policy.ReasonRequesterGroupUnread)
	}
	status, code := b.release(session, grantID)
	if status != http.StatusForbidden || code != "GRANT_NOT_LIVE" {
		r.errorf("the live grant while the read is stale releases %d %s; want 403 GRANT_NOT_LIVE", status, code)
	}
	if !r.unended(grantID) {
		r.errorf("the stale read ended grant %s; want it paused, its row still live", grantID)
	}
	if r.t.Failed() {
		r.t.FailNow()
	}
	r.note("with the last good read at %s stale, a new request is denied (%s) and grant %s is refused with revoked_at null", last.UTC().Format(time.RFC3339), refused.why, grantID)

	restoredAt := time.Now()
	r.source.restore()
	r.awaitReads(b, "a read of the group after it was restored", func() bool {
		return slices.ContainsFunc(b.groupReads(), func(read groupRead) bool { return read.ok && read.at.After(restoredAt) })
	})
	r.read("after the read was restored", &before)
	if status, code := b.release(session, grantID); status != http.StatusOK {
		r.errorf("grant %s after the read was restored releases %d %s; want 200", grantID, status, code)
	}
	if now := r.grants(); now != grants || !r.unended(grantID) {
		r.errorf("the database holds %d grants, and grant %s live: %t; want the %d of before the stale read, with it live", now, grantID, r.unended(grantID), grants)
	}
	if again := b.ask(fresh); again.state != "granted" {
		r.errorf("the refused session's request after the read was restored = %+v; want a grant", again)
	}
	r.note("grant %s released again after the restored read, with no new grant row", grantID)
}

// TestMembershipEvidence is the driver: on the fixture and the package's Directory stand, unless a
// live run is asked for. Its mutants are testdata/mutants/cipherd-*.patch.
func TestMembershipEvidence(t *testing.T) {
	// Not parallel: it holds the broker to the age of a group read on a build that trusts one for ten seconds, which the load of the package's parallel tests could push past.
	in, err := readMembershipInputs(os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if !in.live {
		newMembershipRun(t, in, forwardedDirectory(t, in), shortenedBroker).drive()
		return
	}
	if err := ownDatabaseServer(testwait.Context(t), os.Getenv(storetest.DatabaseURLEnv)); err != nil {
		t.Fatal(err)
	}
	// This process reads the Directory too, and looks for its credential where the broker does.
	t.Setenv("HOME", t.TempDir())
	newMembershipRun(t, in, googleDirectory(t, in), func(t *testing.T) membershipBinary { return releasedBroker(t, in) }).drive()
}

// TestMembershipEvidenceThroughATunnel is the fixture of a live run with the stale steps: the broker
// keeps Google's own address for the Directory and reaches it through a directoryTunnel, which cuts
// it off.
func TestMembershipEvidenceThroughATunnel(t *testing.T) {
	// Not parallel: it holds the broker to the age of a group read on a build that trusts one for ten seconds, which the load of the package's parallel tests could push past.
	newMembershipRun(t, isolatedMembership(), tunneledDirectory(t), shortenedBroker).drive()
}

// TestMembershipInputs: a run is live only with every input named, against Google's own Directory,
// and with nothing in its environment that names a deployment or stands before Google.
func TestMembershipInputs(t *testing.T) {
	t.Parallel()
	whole := []string{membershipReaderSetting + "=" + wiredReader, membershipGroupSetting + "=" + wiredGroup,
		membershipMemberSetting + "=" + wiredMember, membershipNonmemberSetting + "=" + wiredOutsider,
		membershipBrokerSetting + "=/usr/local/bin/envoy-broker", membershipCommitSetting + "=" + strings.Repeat("a", 40)}
	with := func(extra ...string) []string { return slices.Concat(whole, extra) }
	without := func(name string) []string {
		return slices.DeleteFunc(slices.Clone(whole), func(entry string) bool { return strings.HasPrefix(entry, name+"=") })
	}
	type inputsRow struct {
		name        string
		environ     []string
		refused     string
		live, stale bool
	}
	rows := []inputsRow{
		{name: "none of them", environ: []string{"PATH=/bin", "BROKER_TEST_DATABASE_URL=postgres://127.0.0.1/x", "HTTPS_PROXY=http://127.0.0.1:1"}},
		{name: "all of them", environ: with("BROKER_TEST_DATABASE_URL=postgres://127.0.0.1/x"), live: true},
		{name: "the production Directory by name", environ: with("BROKER_DIRECTORY_URL=https://admin.googleapis.com/"), live: true},
		{name: "the stale steps", environ: with(membershipStaleSetting + "=" + membershipStaleTunnel), live: true, stale: true},
		{name: "the stale steps alone", environ: []string{membershipStaleSetting + "=" + membershipStaleTunnel}, refused: membershipReaderSetting},
		{name: "another way to go stale", environ: with(membershipStaleSetting + "=forwarder"), refused: membershipStaleSetting},
		{name: "an input it does not have", environ: with(membershipSettingPrefix + "STALE=1"), refused: membershipSettingPrefix + "STALE"},
		{name: "a short commit", environ: append(without(membershipCommitSetting), membershipCommitSetting+"=abc1234"), refused: membershipCommitSetting},
		{name: "another Directory", environ: with("BROKER_DIRECTORY_URL=http://127.0.0.1:8080"), refused: "BROKER_DIRECTORY_URL"},
		{name: "a deployment's database", environ: with("BROKER_DATABASE_URL=postgres://production/broker"), refused: "BROKER_DATABASE_URL"},
		{name: "a proxy", environ: with("https_proxy=http://127.0.0.1:1"), refused: "https_proxy"},
		{name: "another authority", environ: with("SSL_CERT_FILE=/tmp/ca.pem"), refused: "SSL_CERT_FILE"},
		{name: "another credential", environ: with("GOOGLE_APPLICATION_CREDENTIALS=/tmp/key.json"), refused: "GOOGLE_APPLICATION_CREDENTIALS"},
		{name: "another metadata server", environ: with("GCE_METADATA_HOST=127.0.0.1:1"), refused: "GCE_METADATA_HOST"},
		{name: "one person twice", environ: append(without(membershipNonmemberSetting), membershipNonmemberSetting+"="+strings.ToUpper(wiredMember)), refused: membershipNonmemberSetting},
	}
	for _, name := range membershipSettings {
		rows = append(rows, inputsRow{name: "without " + name, environ: without(name), refused: name})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			in, err := readMembershipInputs(row.environ)
			if row.refused != "" {
				if err == nil || !strings.Contains(err.Error(), row.refused) {
					t.Fatalf("inputs = %+v, %v; want a refusal naming %s", in, err, row.refused)
				}
				return
			}
			if err != nil || in.live != row.live || in.stale != row.stale {
				t.Fatalf("inputs = %+v, %v; want live %t and the stale steps %t", in, err, row.live, row.stale)
			}
		})
	}
}

// TestALiveRunRefusesABinaryItCannotTie: a live run takes the broker binary that records its commit,
// stamped as the image build stamps one or read by go build from a clean checkout, and refuses every
// other. Each row is a real go build of a small module with the broker's own import path. No
// go_binary of Bazel's can stand in for one: rules_go writes neither -ldflags nor a checkout's
// commit into the build information that recordedCommit reads.
func TestALiveRunRefusesABinaryItCannotTie(t *testing.T) {
	t.Parallel()
	// The image build's CGO_ENABLED, and nothing of the caller's that would change what is recorded.
	environ := append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GOFLAGS=", "GOWORK=off", "CGO_ENABLED=0")
	run := func(tool string, args ...string) string {
		t.Helper()
		ran := runAtStart(t, tool, tool, environ, args...)
		if ran.exit != 0 {
			t.Fatalf("%s %v exited %d: %s", tool, args, ran.exit, ran.stderr)
		}
		return strings.TrimSpace(ran.stdout)
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		return run("git", slices.Concat([]string{"-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.com"}, args)...)
	}
	const program = "package main\n\nvar buildCommit string\n\nfunc main() { println(buildCommit) }\n"
	checkout := func() (dir, commit string) {
		t.Helper()
		dir = t.TempDir()
		for file, content := range map[string]string{
			"go.mod": "module github.com/sjawhar/envoy\n\ngo 1.27\n", "cmd/cipherd/main.go": program, "cmd/other/main.go": program,
		} {
			path := filepath.Join(dir, file)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		git(dir, "init", "--quiet")
		git(dir, "add", ".")
		git(dir, "commit", "--quiet", "--message", "a commit")
		return dir, git(dir, "rev-parse", "HEAD")
	}
	clean, commit := checkout()
	changed, changedCommit := checkout()
	if err := os.WriteFile(filepath.Join(changed, "cmd", "cipherd", "main.go"), []byte(program+"\n// changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	build := func(dir, target string, flags ...string) string {
		t.Helper()
		binary := filepath.Join(t.TempDir(), "envoy-broker")
		run("go", slices.Concat([]string{"build", "-C", dir, "-buildvcs=false", "-o", binary}, flags, []string{target})...)
		return binary
	}
	stamp := func(as string) []string {
		return []string{"-ldflags", "-X main.buildCommit=" + as + " -X github.com/sjawhar/envoy/internal/buildversion.commit=" + as}
	}
	released := strings.Repeat("a", 40)
	stamped := build(clean, "./cmd/cipherd", stamp(released)...)
	for _, row := range []struct{ name, path, commit, driver, refused string }{
		{"the commit its build stamped", stamped, released, released, ""},
		{"the commit of a clean checkout", build(clean, "./cmd/cipherd", "-buildvcs=true"), commit, commit, ""},
		{"another commit", stamped, commit, commit, "records commit " + released},
		{"a checkout with changes", build(changed, "./cmd/cipherd", "-buildvcs=true"), changedCommit, changedCommit, "with changes"},
		{"no commit", build(clean, "./cmd/cipherd"), released, released, "no full commit"},
		{"the shortened fixture", build(clean, "./cmd/cipherd", stamp(membershipFixtureStamp)...), released, released, membershipFixtureStamp},
		{"two commits", build(clean, "./cmd/cipherd", append(stamp(released), "-buildvcs=true")...), released, released, "two commits"},
		{"a tests' build", build(clean, "./cmd/cipherd", append(stamp(released), "-tags", "cipher_test_time_unit")...), released, released, "cipher_test_time_unit"},
		{"another command", build(clean, "./cmd/other", stamp(released)...), released, released, "cmd/other"},
		{"no Go binary", writeTempFile(t, "envoy-broker", []byte("#!/bin/sh\n")), released, released, "no Go build information"},
		{"a driver of another commit", stamped, released, commit, "this driver"},
		{"a driver of no commit", stamped, released, "", "this driver"},
	} {
		err := madeFrom(row.path, row.commit, row.driver)
		if row.refused == "" && err != nil || row.refused != "" && (err == nil || !strings.Contains(err.Error(), row.refused)) {
			t.Errorf("%s: madeFrom = %v; want a refusal saying %q, or none for an empty one", row.name, err, row.refused)
		}
	}
}

// TestTheBrokerInheritsNothingOfTheDriver: a process started as a run starts its broker holds the
// settings it was given and no variable of this process's own. The control passes this process's
// environment on, as the package's other starts do, and the variable is there.
func TestTheBrokerInheritsNothingOfTheDriver(t *testing.T) {
	// Not parallel: t.Setenv changes the environment of the whole process.
	const secret = "driver-" + "only-token"
	t.Setenv("MEMBERSHIP_DRIVER_TOKEN", secret)
	path, err := exec.LookPath("env")
	if err != nil {
		t.Fatal(err)
	}
	given := []brokerSetting{setting("BROKER_LISTEN_ADDR", "127.0.0.1:0"), {"HOME", t.TempDir(), "an empty directory"}}
	printed, err := membershipBinary{path: path}.command(given).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Split(strings.TrimSpace(string(printed)), "\n"); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(environOf(given)))) {
		t.Errorf("the process holds %d entries; want the %d it was given and no other", len(got), len(given))
	}
	inheriting := membershipBinary{path: path}.command(given)
	inheriting.Env = append(os.Environ(), inheriting.Env...)
	if printed, err = inheriting.Output(); err != nil || !strings.Contains(string(printed), secret) {
		t.Errorf("the control, a process given this one's environment, does not hold the variable (%v); this test could not have failed", err)
	}
}

// TestSettingsAreDescribedWithoutTheirValues: two runs on the same inputs describe their settings
// alike although their paths differ, a run on another group or with a setting fewer does not, and
// the description names each setting and holds no value of one.
func TestSettingsAreDescribedWithoutTheirValues(t *testing.T) {
	t.Parallel()
	settings := func(group, path string) []brokerSetting {
		return []brokerSetting{
			setting("BROKER_POLICY_GATE_PERSONS", record.GroupPrefix+group),
			{"BROKER_DATABASE_URL", "postgres://owner:" + "fixture-password" + "@" + path, "this run's own database"},
			{"BROKER_POLICY_GATE_OWNERS", path, `{"` + membershipCredential + `":"` + wiredMember + `"}`},
		}
	}
	first := describeSettings(settings(wiredGroup, "/run/one"))
	if again := describeSettings(settings(wiredGroup, "/run/two")); again != first {
		t.Errorf("two runs on the same inputs are described as %q and %q; want the same", first, again)
	}
	if other := describeSettings(settings(podPersonResearch, "/run/one")); other == first {
		t.Error("a run on another group is described as the same")
	}
	if fewer := describeSettings(settings(wiredGroup, "/run/one")[1:]); fewer == first {
		t.Error("a run with a setting fewer is described as the same")
	}
	for _, s := range settings(wiredGroup, "/run/one") {
		if !strings.Contains(first, s.name) {
			t.Errorf("%q does not name %s", first, s.name)
		}
	}
	for _, value := range []string{wiredGroup, wiredMember, "fixture-password", "/run/one"} {
		if strings.Contains(first, value) {
			t.Errorf("%q holds the value %s", first, value)
		}
	}
}

// TestTheFixtureShortensTheReleasedDurations: the two durations the fixture replaces are the ones a
// release is compiled with, and what replaces them is what the stale steps wait on.
func TestTheFixtureShortensTheReleasedDurations(t *testing.T) {
	t.Parallel()
	declared := func(source []byte, name string) time.Duration {
		t.Helper()
		// ConstValue evaluates an expression of literals, so each unit stands as its own.
		text := string(source)
		for unit, length := range map[string]time.Duration{"time.Hour": time.Hour, "time.Minute": time.Minute, "time.Second": time.Second} {
			text = strings.ReplaceAll(text, unit, fmt.Sprint(int64(length)))
		}
		value, err := cmdtest.ConstValue(writeTempFile(t, "reader.go", []byte(text)), name)
		if err != nil {
			t.Fatal(err)
		}
		length, exact := constant.Int64Val(value)
		if !exact {
			t.Fatalf("the group reader declares %s = %s, which is no whole duration", name, value)
		}
		return time.Duration(length)
	}
	_, source := groupReaderSource(t)
	shortened, err := shortenedReader(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name            string
		released, short time.Duration
	}{{"ReadEvery", groups.ReadEvery, membershipReadEvery}, {"StaleAfter", groups.StaleAfter, membershipStaleAfter}} {
		if got := declared(source, row.name); got != row.released {
			t.Errorf("the declaration the fixture replaces gives %s %s; a release is compiled with %s", row.name, got, row.released)
		}
		if got := declared(shortened, row.name); got != row.short {
			t.Errorf("the fixture declares %s %s; the stale steps wait on %s", row.name, got, row.short)
		}
	}
	if _, err := shortenedReader(bytes.ReplaceAll(source, []byte("\tStaleAfter "), []byte("\tTrustedFor "))); err == nil {
		t.Error("a reader that no longer declares StaleAfter was shortened; the fixture would keep the release's own")
	}
}

// TestMembershipReadingIsUnknownUnlessItTellsApart: a group that reads as empty, one the Directory
// does not answer for, and one that does not hold the run's two people as it says are each UNKNOWN.
// The control is the stand's own group, which reads and tells its two people apart.
func TestMembershipReadingIsUnknownUnlessItTellsApart(t *testing.T) {
	t.Parallel()
	open := standReader(startPodPersonDirectory(t))
	held := isolatedMembership()
	empty, missing, swapped, stranger := held, held, held, held
	empty.group, missing.group = podPersonResearch, wiredGroup
	swapped.member, swapped.nonmember = held.nonmember, held.member
	stranger.nonmember = held.member
	for _, row := range []struct {
		name    string
		in      membershipInputs
		unknown bool
	}{
		{"the stand's group", held, false},
		{"an empty group", empty, true},
		{"a group the Directory does not answer for", missing, true},
		{"a member it does not list", swapped, true},
		{"a nonmember it lists", stranger, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := readMembership(testwait.Context(t), open, row.in.group)
			if err == nil {
				err = got.tellsApart(row.in)
			}
			if (err != nil) != row.unknown || err != nil && !strings.HasPrefix(err.Error(), "UNKNOWN: ") {
				t.Fatalf("the reading %+v gives %v; want UNKNOWN: %t", got, err, row.unknown)
			}
		})
	}
}

// TestMembershipOutputNamesNoPerson: what the driver prints keeps the group and the reader account
// and holds no person's address, however it is written.
func TestMembershipOutputNamesNoPerson(t *testing.T) {
	t.Parallel()
	in := isolatedMembership()
	text := in.redact(fmt.Sprintf("person:%s (%s) and session <%s> of %s, read as %s", in.member, strings.ToUpper(in.member), in.nonmember, in.group, in.reader))
	for _, person := range []string{in.member, in.nonmember} {
		if strings.Contains(strings.ToLower(text), person) {
			t.Errorf("%q names %s", text, person)
		}
	}
	if !strings.Contains(text, in.group) || !strings.Contains(text, in.reader) {
		t.Errorf("%q lost the group or the reader account", text)
	}
}

// TestForeignDatabases: a server that holds a database these tests do not make is not the driver's.
func TestForeignDatabases(t *testing.T) {
	t.Parallel()
	own := []string{"broker_template_0123456789abcdef_ab", "broker_test_1", "postgres", "template0", "template1"}
	if got := foreignDatabases(own); len(got) != 0 {
		t.Errorf("foreignDatabases(%v) = %v; want none", own, got)
	}
	if got := foreignDatabases(append(own, "broker")); !slices.Equal(got, []string{"broker"}) {
		t.Errorf("foreignDatabases with a deployment's = %v; want it alone", got)
	}
}

// TestADatabaseElsewhereIsRefused: a server is on this machine only where every address the
// connection string gives is, in its authority or in its query.
func TestADatabaseElsewhereIsRefused(t *testing.T) {
	t.Parallel()
	for raw, here := range map[string]bool{
		"postgres://u@127.0.0.1:5433/x":            true,
		"postgres://u@/x?host=/tmp/pg&port=5433":   true,
		"postgres://u@db.example.com/x":            false,
		"postgres://u@/x?host=db.example.com":      false,
		"postgres://u@127.0.0.1,db.example.com/x":  false,
		"host=db.example.com user=u dbname=broker": false,
	} {
		server, err := pgx.ParseConfig(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := onThisMachine(server); (err == nil) != here {
			t.Errorf("onThisMachine(%s) = %v; want it taken: %t", raw, err, here)
		}
	}
}

// TestMembershipForwarderPassesOnlyReadsOfItsGroup: the forwarder passes a read of its group, passes
// nothing while it fails, and passes no write and no read of another group.
func TestMembershipForwarderPassesOnlyReadsOfItsGroup(t *testing.T) {
	t.Parallel()
	in := isolatedMembership()
	f := &directoryForwarder{upstream: startPodPersonDirectory(t), group: in.group}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	members := func(group string) string { return "/admin/directory/v1/groups/" + group + "/members" }
	for _, row := range []struct {
		method, path   string
		failing        bool
		status, passed int
	}{
		{http.MethodGet, members(in.group), false, http.StatusOK, 1},
		{http.MethodGet, members(in.group), true, http.StatusServiceUnavailable, 0},
		{http.MethodGet, members(in.group), false, http.StatusOK, 1},
		{http.MethodPost, members(in.group), false, http.StatusForbidden, 0},
		{http.MethodDelete, members(in.group) + "/" + in.member, false, http.StatusForbidden, 0},
		{http.MethodGet, members(podPersonResearch), false, http.StatusForbidden, 0},
	} {
		f.failing.Store(row.failing)
		before := f.carried()
		request, err := http.NewRequestWithContext(testwait.Context(t), row.method, server.URL+row.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+requesterMintedToken)
		answer, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = answer.Body.Close()
		if passed := f.carried() - before; answer.StatusCode != row.status || passed != row.passed {
			t.Errorf("%s %s with failing %t = %d and passed %d on; want %d and %d", row.method, row.path, row.failing, answer.StatusCode, passed, row.status, row.passed)
		}
	}
	if got := len(f.strays()); got != 3 {
		t.Errorf("the forwarder noted %v; want the write, the delete and the other group", f.strays())
	}
	if got := f.refusals(); got != 1 {
		t.Errorf("the forwarder counted %d refusals; want the one read it refused while failing", got)
	}
}

// TestDirectoryTunnelCutsOffOneReaderAlone: a reader keeps its connection to the Directory open, so
// the tunnel must close it for a read to fail; refusing new connections alone is the control, through
// which the next read still succeeds. A second reader that is not behind the tunnel reads the same
// Directory all the while, so the cut-off stops one reader and not the Directory. The tunnel opens
// no connection but to an address it has a route to, and what it carries is ciphertext: the token
// the Directory is sent is not in it.
func TestDirectoryTunnelCutsOffOneReaderAlone(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	target, err := url.Parse(startPodPersonDirectory(t))
	if err != nil {
		t.Fatal(err)
	}
	counted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		(&httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) { p.SetURL(target) }}).ServeHTTP(w, r)
	}))
	t.Cleanup(counted.Close)
	address, authority := tlsDirectoryStand(t, counted.URL)
	tunnel := startDirectoryTunnel(t, map[string]func(context.Context) (net.Conn, error){directoryAddress: dialer(address)})
	var sent cmdtest.LockedBuffer
	tunnel.copied = &sent
	proxyURL, err := url.Parse(tunnel.url)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(authority) {
		t.Fatal("the Directory stand's authority does not parse")
	}
	ctx := testwait.Context(t)
	reader := func(transport *http.Transport) *groups.Reader {
		t.Cleanup(transport.CloseIdleConnections)
		transport.ForceAttemptHTTP2, transport.TLSClientConfig = true, &tls.Config{RootCAs: roots}
		read := standReader("https://" + googleDirectoryHost)()
		read.HTTP = &http.Client{Transport: transport}
		read.Want([]string{podPersonEngineering})
		read.WaitReads(ctx)
		return read
	}
	behind := reader(&http.Transport{Proxy: http.ProxyURL(proxyURL)})
	direct := reader(&http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dialer(address)(ctx) }})
	if got := reads.Load(); got != 2 {
		t.Fatalf("the Directory answered %d first reads; want one from each reader", got)
	}
	readsOf := func(r *groups.Reader) int32 {
		was := reads.Load()
		r.ReadAll(ctx)
		return reads.Load() - was
	}
	for _, step := range []struct {
		name   string
		do     func()
		behind int32
	}{
		{"new tunnels alone are refused", func() { tunnel.refuse(false) }, 1},
		{"the open tunnel is closed too", func() { tunnel.refuse(true) }, 0},
		{"tunnels are allowed again", tunnel.allow, 1},
	} {
		step.do()
		if got := readsOf(behind); got != step.behind {
			t.Fatalf("once %s, the reader behind the tunnel made %d reads; want %d", step.name, got, step.behind)
		}
		if got := readsOf(direct); got != 1 {
			t.Fatalf("once %s, the reader not behind the tunnel made %d reads; want one, since the Directory still answers", step.name, got)
		}
	}
	if tunnel.refusals() == 0 {
		t.Error("the tunnel counted no refusal while it cut its reader off")
	}
	for _, asked := range []string{googleIAMHost + ":443", "example.com:443"} {
		if conn, err := tunnelThrough(ctx, tunnel.url, asked); err == nil {
			_ = conn.Close()
			t.Errorf("the tunnel opened a connection to %s, which it has no route to", asked)
		}
	}
	if want := []string{"CONNECT " + googleIAMHost + ":443", "CONNECT example.com:443"}; !slices.Equal(tunnel.strays(), want) {
		t.Errorf("the tunnel noted %v; want %v", tunnel.strays(), want)
	}
	if token := strings.Contains(sent.String(), requesterMintedToken); sent.Len() == 0 || token {
		t.Fatalf("the tunnel carried %d bytes, the reader's token among them: %t; want ciphertext", sent.Len(), token)
	}
}

// TestOnlyTheDirectoryGoesThroughTheTunnel: with the settings a live run gives its broker, the
// proxy rule of Go's net/http, which vendors golang.org/x/net/http/httpproxy, sends the broker's
// calls to the Directory through its tunnel and its calls for a token - to IAM, and to this pod's
// metadata server - straight to Google, so cutting the Directory off leaves the token alone. The
// control is the fixture's settings, whose IAM has no address but through the tunnel, and there IAM
// goes through it too.
func TestOnlyTheDirectoryGoesThroughTheTunnel(t *testing.T) {
	t.Parallel()
	const tunnel = "http://127.0.0.1:1"
	ruleOf := func(settings []brokerSetting) func(*url.URL) (*url.URL, error) {
		named := map[string]string{}
		for _, s := range settings {
			named[s.name] = s.value
		}
		return (&httpproxy.Config{HTTPProxy: named["HTTP_PROXY"], HTTPSProxy: named["HTTPS_PROXY"], NoProxy: named["NO_PROXY"]}).ProxyFunc()
	}
	const (
		members  = "https://" + googleDirectoryHost + "/admin/directory/v1/groups/a@example.com/members"
		mint     = "https://" + googleIAMHost + "/v1/projects/-/serviceAccounts/a@example.com:generateAccessToken"
		metadata = "/computeMetadata/v1/instance/service-accounts/default/token"
	)
	for _, row := range []struct {
		name, direct, call string
		tunneled           bool
	}{
		{"the Directory", liveDirectHosts, members, true},
		{"IAM", liveDirectHosts, mint, false},
		{"the metadata server by name", liveDirectHosts, "http://metadata.google.internal" + metadata, false},
		{"the metadata server by address", liveDirectHosts, "http://169.254.169.254" + metadata, false},
		{"the Directory, in the fixture's settings", "", members, true},
		{"IAM, in the fixture's settings", "", mint, true},
	} {
		call, err := url.Parse(row.call)
		if err != nil {
			t.Fatal(err)
		}
		via, err := ruleOf(tunnelSettings(tunnel, row.direct))(call)
		if err != nil {
			t.Fatal(err)
		}
		if got := via != nil && via.String() == tunnel; got != row.tunneled {
			t.Errorf("%s: a call to %s goes through the tunnel: %t; want %t", row.name, call.Host, got, row.tunneled)
		}
	}
}

// TestARunWithTheStaleStepsNeedsItsTime: a run with the stale steps on a released broker is refused
// at its start unless its test gives up after the run would end, and the refusal names a -timeout
// that would do. A test with no deadline never gives up. The run's time covers a read growing stale
// and the reader's next read after the restore, at the intervals the release is compiled with.
func TestARunWithTheStaleStepsNeedsItsTime(t *testing.T) {
	t.Parallel()
	needs := membershipBinary{readEvery: groups.ReadEvery, staleAfter: groups.StaleAfter}.staleRunNeeds()
	if needs < groups.StaleAfter+groups.ReadEvery {
		t.Fatalf("a run with the stale steps is given %s; a release's read is trusted for %s and its reader reads each %s", needs, groups.StaleAfter, groups.ReadEvery)
	}
	now := time.Now()
	for _, row := range []struct {
		name    string
		end     time.Time
		bounded bool
		refused bool
	}{
		{"no deadline", time.Time{}, false, false},
		{"a deadline after the run", now.Add(needs + time.Minute), true, false},
		{"a deadline before the run ends", now.Add(needs - time.Minute), true, true},
	} {
		err := allows(row.end, row.bounded, now, needs)
		if (err != nil) != row.refused {
			t.Errorf("%s: allows = %v; want refused %t", row.name, err, row.refused)
		}
		if err == nil {
			continue
		}
		named := regexp.MustCompile(`-timeout (\S+)`).FindStringSubmatch(err.Error())
		if named == nil {
			t.Fatalf("%s: the refusal %q names no -timeout", row.name, err)
		}
		timeout, parseErr := time.ParseDuration(named[1])
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		// A test gives up testwait.Margin before its binary's timeout.
		if err := allows(now.Add(timeout-testwait.Margin()), true, now, needs); err != nil {
			t.Errorf("%s: the -timeout the refusal names is refused too: %v", row.name, err)
		}
	}
}
