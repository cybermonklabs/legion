//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

// r4PreparedWait bounds every wait of these cases for a loop or a process to reach an observable
// state. A case asserting a prepared value on a build that lacks the preparation must fail on its
// assertion, never by waiting out the test binary for a value that build never writes.
const r4PreparedWait = 2 * time.Minute

func r4PreparedLoneCRAt(value string, index int) bool {
	return value[index] == '\r' && (index+1 == len(value) || value[index+1] != '\n')
}

func r4PreparedHoldsLoneCR(value string) bool {
	for index := range len(value) {
		if r4PreparedLoneCRAt(value, index) {
			return true
		}
	}
	return false
}

// r4PreparedLineFeeds is the prepared-value rule of spec v9's named owners, written here from the
// spec rather than taken from the runtime package, so a head that changed the rule is measured
// against the approved one.
func r4PreparedLineFeeds(value string) string {
	if !r4PreparedHoldsLoneCR(value) {
		return value
	}
	out := []byte(value)
	for index := range len(out) {
		if r4PreparedLoneCRAt(value, index) {
			out[index] = '\n'
		}
	}
	return string(out)
}

func r4PreparedDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])[:16]
}

// r4PreparedShape describes a diagnostic value for evidence without printing it: its length, its
// digest, where its lone carriage returns sit and whether it is storable text.
func r4PreparedShape(value string) string {
	var lone []string
	for index := range len(value) {
		if r4PreparedLoneCRAt(value, index) {
			lone = append(lone, fmt.Sprint(index))
		}
	}
	return fmt.Sprintf("len=%d sha=%s lone_cr_at=[%s] crlf=%d utf8=%t nul=%t",
		len(value), r4PreparedDigest(value), strings.Join(lone, ","), strings.Count(value, "\r\n"),
		utf8.ValidString(value), strings.IndexByte(value, 0) >= 0)
}

func r4PreparedEvidence(t *testing.T, dRows []string, what string, fields ...string) {
	t.Helper()
	t.Logf("r4 evidence %s [%s]: %s", t.Name(), strings.Join(dRows, ","), what+" "+strings.Join(fields, " "))
}

// r4PreparedRequirePrepared holds a newly prepared value against its unprotected baseline: the
// baseline must carry the lone carriage return the fixture put there, and the prepared value must
// be that baseline with each lone CR written as LF and every other byte kept.
func r4PreparedRequirePrepared(t *testing.T, what, baseline, prepared string) {
	t.Helper()
	if !r4PreparedHoldsLoneCR(baseline) {
		t.Fatalf("%s: the baseline holds no lone carriage return, so the fixture did not reach the prepared-value owner (%s)", what, r4PreparedShape(baseline))
	}
	if r4PreparedHoldsLoneCR(prepared) {
		t.Errorf("%s: the prepared value still holds a raw lone carriage return (%s)", what, r4PreparedShape(prepared))
	}
	if want := r4PreparedLineFeeds(baseline); prepared != want {
		t.Errorf("%s: the prepared value is not the baseline with only its lone CRs written as LF (prepared %s; want %s)", what, r4PreparedShape(prepared), r4PreparedShape(want))
	}
}

// r4PreparedRequireSame holds a control whose source condition does not apply: both programs keep
// the baseline's bytes.
func r4PreparedRequireSame(t *testing.T, what, baseline, other string) {
	t.Helper()
	if baseline != other {
		t.Errorf("%s: the value differs from the baseline although no named source condition applies (baseline %s; other %s)", what, r4PreparedShape(baseline), r4PreparedShape(other))
	}
}

var r4PreparedClockText = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)

// r4PreparedUnclock writes each clock reading inside a diagnostic's text as one placeholder. A
// reconcile pass words its window's bounds, and a redelivery sweep the hour it reads back from,
// out of the clock at the pass, which two programs' runs read at different instants; the core
// comparator binds a whole timestamp value to its window but has no binding for one inside text.
func r4PreparedUnclock(value string) string {
	return r4PreparedClockText.ReplaceAllString(value, "<clock>")
}

// r4PreparedNewObservation starts one program's complete observation of a case for the core
// comparator: the answers, table rows, log lines and counters the case reads on that program,
// inside the window that starts here and ends at the comparison.
func r4PreparedNewObservation(role string) *r4Observation {
	return &r4Observation{
		Role:    role,
		Answers: map[string]identifierObservedAnswer{},
		Tables:  map[string][]r4TableRow{},
		Logs:    map[string][]r4LogEntry{},
		Probes:  map[string]int64{},
		Window:  identifierTimeWindow{Start: time.Now()},
	}
}

func r4PreparedObserveAnswer(obs *r4Observation, name, method string, answer httpAnswer, win identifierTimeWindow) {
	obs.Answers[name] = identifierObservedAnswer{Method: method, Status: answer.status, Header: answer.header, Body: answer.body, Window: win}
}

func r4PreparedObserveRow(obs *r4Observation, table, key string, columns map[string]any) {
	obs.Tables[table] = append(obs.Tables[table], r4TableRow{Key: key, Columns: columns})
}

// r4PreparedObserveLog adds lines as log stream name, each attribute but the line's own time
// unclocked, and answers how many lines it added.
func r4PreparedObserveLog(obs *r4Observation, name string, lines []string) int {
	entries := parseR4LogEntries(lines, identifierTimeWindow{})
	for _, entry := range entries {
		for attr, value := range entry.Attrs {
			if text, ok := value.(string); ok && attr != "time" {
				entry.Attrs[attr] = r4PreparedUnclock(text)
			}
		}
	}
	obs.Logs[name] = append(obs.Logs[name], entries...)
	return len(entries)
}

// r4PreparedOnly is obs with only the entries whose names begin with prefix, so the W run of a
// case, which takes only the forms a W observation is asked for, meets the same part of B's.
func r4PreparedOnly(obs *r4Observation, prefix string) *r4Observation {
	out := &r4Observation{Role: obs.Role, Answers: map[string]identifierObservedAnswer{}, Tables: map[string][]r4TableRow{},
		Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{}, Window: obs.Window}
	for name, answer := range obs.Answers {
		if strings.HasPrefix(name, prefix) {
			out.Answers[name] = answer
		}
	}
	for name, rows := range obs.Tables {
		if strings.HasPrefix(name, prefix) {
			out.Tables[name] = rows
		}
	}
	for name, entries := range obs.Logs {
		if strings.HasPrefix(name, prefix) {
			out.Logs[name] = entries
		}
	}
	for name, count := range obs.Probes {
		if strings.HasPrefix(name, prefix) {
			out.Probes[name] = count
		}
	}
	return out
}

// r4PreparedLineFeedsAt permits one location of H to hold B's value with each lone CR written as
// LF, and nothing else of it changed.
func r4PreparedLineFeedsAt(rule string, location r4Location) r4PermittedTransform {
	return r4PermittedTransform{RuleID: rule, Location: location, Kind: r4TransformLoneCRToLF}
}

// r4PreparedCompare runs the core's complete comparison of one case: W to wBase under
// compatibility list v1 alone, where W ran, and b to h under the case's permitted R4
// transformations alone. wBase is b when W ran the same operations as B, or the part of b that
// matches W's. Each log stream's line time is bound to its observation's window. Production mode
// runs no B, and there the case holds P to the approved rule itself.
func r4PreparedCompare(t *testing.T, caseID string, w, wBase, b, h *r4Observation, wToB, bToH r4ComparisonConfig) {
	t.Helper()
	if b == nil {
		return
	}
	end := time.Now()
	for _, obs := range []*r4Observation{w, wBase, b, h} {
		if obs != nil && obs.Window.End.IsZero() {
			obs.Window.End = end
		}
	}
	bindTimes := func(cfg *r4ComparisonConfig, obs *r4Observation) {
		if cfg.LogTimestampAttrs == nil {
			cfg.LogTimestampAttrs = map[string]identifierTimestampBinding{}
		}
		for stream := range obs.Logs {
			cfg.LogTimestampAttrs[stream+".time"] = identifierTimestampBinding{SourceColumn: "log line time"}
		}
	}
	bindTimes(&bToH, b)
	result := r4TripleComparisonResult{BToH: compareR4BToH(*b, *h, bToH)}
	if w != nil {
		if wBase == nil {
			wBase = b
		}
		bindTimes(&wToB, w)
		wb := compareR4WToB(*w, *wBase, wToB)
		result.WToB = &wb
		result.WObserved = true
		result.CompatList = wb.CompatList
	}
	logR4ComparisonSummary(t, caseID, result)
	if !result.BToH.Equal {
		t.Errorf("%s: B-to-H comparison failed:\n  %s", caseID, strings.Join(result.BToH.Differences, "\n  "))
	}
	if result.WToB != nil && !result.WToB.Equal {
		t.Errorf("%s: W-to-B comparison failed, and compatibility list %s names no such difference:\n  %s",
			caseID, result.CompatList, strings.Join(result.WToB.Differences, "\n  "))
	}
}

// r4PreparedRole names one program of the comparison: W, B, H or production's P.
type r4PreparedRole struct {
	Name  string
	Input identifierRoleInput
}

// r4PreparedRoles are the programs a producer case runs on. In complete mode it is W, B and H, in
// production mode P alone, which a case holds to the approved rule directly since no B runs there.
type r4PreparedRoles struct {
	Warning *r4PreparedRole
	Base    *r4PreparedRole
	Head    r4PreparedRole
}

func r4PreparedRolesOf(h *identifierRefusalsHarness) r4PreparedRoles {
	roles := r4PreparedRoles{Head: r4PreparedRole{Name: h.Inputs.Head.Role, Input: h.Inputs.Head}}
	if h.Inputs.Mode == idRefModeComplete {
		roles.Base = &r4PreparedRole{Name: "B", Input: h.Inputs.Base}
		roles.Warning = &r4PreparedRole{Name: "W", Input: h.Inputs.Warning}
	}
	return roles
}

// r4PreparedStackOptions is what one case's processes need beyond Dispatch itself.
type r4PreparedStackOptions struct {
	// GitHubURL is the loopback GitHub the process's App calls go to; empty configures no App.
	GitHubURL string
	// Listener starts a native listener of the role's own build in front of the process.
	Listener bool
	// Env adds or overrides the process's settings.
	Env map[string]string
	// Peer, when set, makes the process a second one beside Peer's: the same database, NATS and
	// listener, with Peer's settings unless Env overrides them.
	Peer *r4PreparedStack
	// Label tells the processes of one role apart in names and logs.
	Label string
	// NoNATS boots this Dispatch process with NATS disabled, so its outbox leaves every event it
	// appends unpublished; the listener and any peer keep the stack's NATS.
	NoNATS bool
}

// r4PreparedStack is one Dispatch process of a case with its database, NATS and, where asked, its
// native listener. It embeds the core harness's role stack, so a case drives it with the same
// credentials, request sender and seeds.
type r4PreparedStack struct {
	*identifierRoleStack
	Store       *store.Store
	ListenerURL string
	// Hook sits between Dispatch and the listener so a case can hold or answer one of
	// Dispatch's listener reads itself; it forwards everything else.
	Hook    *r4PreparedHookProxy
	env     map[string]string
	noNATS  bool
	harness *identifierRefusalsHarness
}

// r4PreparedHookProxy forwards each request to the listener unless its hook answers it. A hook
// that blocks holds that one read, which is how a case pins an ordering without sleeping.
type r4PreparedHookProxy struct {
	server *httptest.Server
	mu     sync.Mutex
	hook   func(w http.ResponseWriter, r *http.Request) bool
}

func r4PreparedStartHookProxy(t *testing.T, target string) *r4PreparedHookProxy {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(parsed)
	proxy := &r4PreparedHookProxy{}
	proxy.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.mu.Lock()
		hook := proxy.hook
		proxy.mu.Unlock()
		if hook != nil && hook(w, r) {
			return
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.server.Close)
	return proxy
}

func (p *r4PreparedHookProxy) Set(hook func(w http.ResponseWriter, r *http.Request) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hook = hook
}

func r4PreparedStart(t *testing.T, h *identifierRefusalsHarness, role r4PreparedRole, opts r4PreparedStackOptions) *r4PreparedStack {
	t.Helper()
	t0 := time.Now()
	label := role.Name
	if opts.Label != "" {
		label = role.Name + "-" + opts.Label
	}
	stack := &r4PreparedStack{harness: h, noNATS: opts.NoNATS}
	var (
		databaseURL string
		natsServer  *testnats.Server
		natsURL     string
		listener    *nativeListenerProcess
		proxy       *identifierListenerProxy
	)
	if peer := opts.Peer; peer != nil {
		stack.Store = peer.Store
		databaseURL = peer.DatabaseURL
		natsServer, natsURL = peer.NATSServer, peer.NATSURL
		listener, proxy = peer.Listener, peer.Probes.ListenerProxy
		stack.ListenerURL = peer.ListenerURL
		stack.Hook = peer.Hook
	} else {
		if role.Name == "W" {
			databaseURL = storetest.Empty(t)
		} else {
			stack.Store = storetest.Open(t)
			databaseURL = stack.Store.Pool.Config().ConnString()
		}
		natsServer, natsURL = testnats.Start(t)
		bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
		if opts.Listener {
			listener = startNativeListenerProcess(t, label, role.Input.ListenerBin, natsURL, h.Rig.issuerURL)
			proxy = startIdentifierListenerProxy(t, listener.url(""))
			stack.Hook = r4PreparedStartHookProxy(t, proxy.URL())
			stack.ListenerURL = stack.Hook.server.URL
		}
	}

	env := map[string]string{
		"DISPATCH_IDENTITY":                         "cookie",
		"DISPATCH_SERVER_URL":                       idRefCanonicalOrigin,
		"DISPATCH_SIGNIN_ISSUER":                    h.Rig.issuerURL,
		"DISPATCH_SIGNIN_CLIENT_ID":                 h.Rig.clientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET":             h.Rig.clientSecret,
		"DISPATCH_SIGNIN_GROUP":                     idRefPersonGroup,
		"DISPATCH_AGENT_SECRETS_URL":                h.Rig.broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": h.Rig.brokerAccountFile,
		"DISPATCH_TEST_EMBEDDER_OFF":                "1",
	}
	if opts.Peer != nil {
		maps.Copy(env, opts.Peer.env)
	}
	if stack.ListenerURL != "" {
		env["ENVOY_URL"] = stack.ListenerURL
		env["ENVOY_ACCOUNT_TOKEN_FILE"] = h.Rig.listenerTokenFile
	}
	if opts.GitHubURL != "" {
		maps.Copy(env, githubAppEnv(t, opts.GitHubURL))
	}
	maps.Copy(env, opts.Env)
	stack.env = env

	stack.identifierRoleStack = &identifierRoleStack{
		Role:        label,
		Input:       role.Input,
		Rig:         h.Rig,
		DatabaseURL: databaseURL,
		NATSServer:  natsServer,
		NATSURL:     natsURL,
		Listener:    listener,
		Probes:      &identifierExternalProbes{ListenerProxy: proxy, Broker: h.Rig.broker},
	}
	stack.launch(t)
	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("%s open pgxpool: %v", label, err)
	}
	t.Cleanup(pool.Close)
	stack.Pool = pool
	nc, err := natsgo.Connect(natsURL)
	if err != nil {
		t.Fatalf("%s connect NATS: %v", label, err)
	}
	t.Cleanup(nc.Close)
	stack.Probes.NATSConn = nc
	stack.Creds = stack.signInAndMintTokens(t)
	stack.startupDur = time.Since(t0)
	t.Logf("r4 stack %s ready in %s: commit=%s dispatch_exe_sha256=%s listener=%t",
		label, stack.startupDur.Round(time.Millisecond), stack.Health.Commit, stack.BinarySHA[:12], listener != nil)
	t.Cleanup(func() {
		if t.Failed() && stack.Process != nil {
			t.Logf("[%s] dispatch log tail:\n%s", label, tailLines(stack.Process.Output.String(), 30))
		}
	})
	return stack
}

// launch starts the stack's Dispatch process with its settings and binds it to its build.
func (s *r4PreparedStack) launch(t *testing.T) {
	t.Helper()
	natsURL := s.NATSURL
	if s.noNATS {
		natsURL = ""
	}
	proc := startDispatchProcessWith(t, s.DatabaseURL, dispatchOptions{
		Binary:        s.Input.DispatchBin,
		NATSURL:       natsURL,
		SkipProvision: true,
		SigningKey:    s.Rig.signingKey,
		Env:           s.env,
		Without:       []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"},
	})
	proc.waitHealthy(t)
	s.BinarySHA = verifyRunningProcessExecutable(t, "envoy-dispatch-"+s.Role, proc.Cmd.Process.Pid, s.Input.DispatchBin)
	s.Health = verifyDispatchProcessHealth(t, s.Role, proc, s.Input.DispatchCommit)
	backendURL, err := url.Parse(proc.url(""))
	if err != nil {
		t.Fatal(err)
	}
	s.Process = proc
	s.FrontDoor = startTLSFrontDoor(t, s.Rig.serving, backendURL)
	s.HTTPClient = newFrontDoorClient(t, s.Rig.pool, s.FrontDoor, nil)
	if s.DirectHTTP == nil {
		direct := &http.Client{
			Transport:     &http.Transport{DisableCompression: true},
			Timeout:       30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		t.Cleanup(func() { direct.Transport.(*http.Transport).CloseIdleConnections() })
		s.DirectHTTP = direct
	}
}

// restart stops the stack's process and starts the same build on the same database, NATS and
// listener with env merged over its settings: a loop that runs one pass at start runs it again,
// and a setting changes for the rest of the case.
func (s *r4PreparedStack) restart(t *testing.T, env map[string]string) {
	t.Helper()
	s.Process.Terminate(t)
	s.Process.WaitExit(t, "restart "+s.Role)
	merged := maps.Clone(s.env)
	maps.Copy(merged, env)
	s.env = merged
	s.launch(t)
}

// call sends one request to the stack's process under a credential of the core harness, with the
// canonical host, and answers what came back.
func (s *r4PreparedStack) call(t *testing.T, kind identifierCredentialKind, method, path, body string, extra http.Header) httpAnswer {
	t.Helper()
	header := s.credentialHeaders(t, kind, method, path)
	for key, values := range extra {
		header[key] = values
	}
	if header.Get("User-Agent") == "" {
		header.Set("User-Agent", s.harness.nextUserAgent("r4p-"+s.Role))
	}
	return doHTTPRequest(t, s.DirectHTTP, method, s.Process.url(path), idRefCanonicalHost, header, body)
}

// r4PreparedPoll reads until ready answers true or the bound ends, and fails the test naming what
// it waited for and the last reading. The reading must never hold a seeded identifier.
func r4PreparedPoll(t *testing.T, what string, bound time.Duration, read func() (string, bool)) {
	t.Helper()
	deadline := time.Now().Add(bound)
	var last string
	for {
		reading, ready := read()
		if ready {
			return
		}
		last = reading
		if time.Now().After(deadline) {
			t.Fatalf("waited %s for %s; last reading: %s", bound, what, last)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// r4PreparedLogCount counts the process's log lines that hold every part.
func r4PreparedLogCount(s *r4PreparedStack, parts ...string) int {
	return len(s.Process.logLines(parts...))
}

// storeOf is the stack's database as the store package opens it. W's database is made empty and
// migrated by W itself, so a store is opened on it here rather than cloned from the head template.
func (s *r4PreparedStack) storeOf(t *testing.T) *store.Store {
	t.Helper()
	if s.Store != nil {
		return s.Store
	}
	opened, err := store.Open(context.Background(), s.DatabaseURL)
	if err != nil {
		t.Fatalf("%s open store: %v", s.Role, err)
	}
	t.Cleanup(opened.Pool.Close)
	s.Store = opened
	return opened
}
