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
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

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

func r4PreparedRequireSame(t *testing.T, what, baseline, other string) {
	t.Helper()
	if baseline != other {
		t.Errorf("%s: the value differs from the baseline although no named source condition applies (baseline %s; other %s)", what, r4PreparedShape(baseline), r4PreparedShape(other))
	}
}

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

func r4PreparedObserveLog(obs *r4Observation, name string, lines []string) int {
	entries := parseR4LogEntries(lines, identifierTimeWindow{})
	obs.Logs[name] = append(obs.Logs[name], entries...)
	return len(entries)
}

// r4PreparedOnly is obs with only the entries whose names begin with prefix, so the W run of a
// case, which takes only the forms a W observation is asked for, meets the same part of B's. A
// request's window answer (r4ObserveWindow) goes with its request's name.
func r4PreparedOnly(obs *r4Observation, prefix string) *r4Observation {
	out := &r4Observation{Role: obs.Role, Answers: map[string]identifierObservedAnswer{}, Tables: map[string][]r4TableRow{},
		Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{}, Window: obs.Window}
	for name, answer := range obs.Answers {
		if strings.HasPrefix(strings.TrimPrefix(name, "window:"), prefix) {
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

// r4PreparedWithoutProbes is obs without the named probes.
func r4PreparedWithoutProbes(obs *r4Observation, names ...string) *r4Observation {
	out := *obs
	out.Probes = maps.Clone(obs.Probes)
	for _, name := range names {
		delete(out.Probes, name)
	}
	return &out
}

// r4PreparedLastEventID is the newest event s's database holds, 0 for none.
func r4PreparedLastEventID(t *testing.T, s *r4PreparedStack) int64 {
	t.Helper()
	var last int64
	if err := s.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&last); err != nil {
		t.Fatalf("%s newest event: %v", s.Role, err)
	}
	return last
}

// r4PreparedEventIDsBetween is every event id s's database holds in (after, through], in order:
// the events one write appended where after and through bracket it.
func r4PreparedEventIDsBetween(t *testing.T, s *r4PreparedStack, after, through int64) []int64 {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(), `select id from events where id > $1 and id <= $2 order by id`, after, through)
	if err != nil {
		t.Fatalf("%s events between %d and %d: %v", s.Role, after, through, err)
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// r4PreparedStreamHead is the newest sequence of the notification stream s's process publishes to.
func r4PreparedStreamHead(t *testing.T, s *r4PreparedStack) uint64 {
	t.Helper()
	js, err := s.Probes.NATSConn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("%s read the notification stream: %v", s.Role, err)
	}
	return info.State.LastSeq
}

// r4PreparedObservePublished adds to obs, as table, every envelope Dispatch's outbox published to
// the stream past head whose topic holds topicPart and whose payload holds payloadPart, keyed by
// the event id it carries, with the event it carries decoded member by member.
func r4PreparedObservePublished(t *testing.T, obs *r4Observation, table string, s *r4PreparedStack, head uint64, topicPart, payloadPart string) int {
	t.Helper()
	js, err := s.Probes.NATSConn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	published := 0
	for _, message := range readStreamMessagesFrom(t, js, head) {
		if message.item.Source != "dispatch" || !strings.Contains(message.item.Topic, topicPart) || !strings.Contains(message.item.Payload, payloadPart) {
			continue
		}
		event, err := decodeStrictJSON([]byte(message.item.Payload))
		if err != nil {
			t.Fatalf("%s decode the published event %s: %v", s.Role, message.item.EventID, err)
		}
		wantKey := "dispatch-" + message.item.SourceEventID
		if message.item.EventID != wantKey || message.item.DedupeKey != wantKey || message.item.TraceID != wantKey {
			t.Errorf("%s published event %s carries other ids (event=%q dedupe=%q trace=%q)",
				s.Role, message.item.SourceEventID, message.item.EventID, message.item.DedupeKey, message.item.TraceID)
		}
		if object, ok := event.(map[string]any); ok {
			created, _ := object["created_at"].(string)
			if at, err := time.Parse(time.RFC3339Nano, created); err != nil || message.item.IssuedAt != at.UnixMilli() {
				t.Errorf("%s published event %s issued_at=%d is not its created_at %q", s.Role, message.item.SourceEventID, message.item.IssuedAt, created)
			}
		}
		r4PreparedObserveRow(obs, table, "event_id="+message.item.SourceEventID, map[string]any{
			"subject": message.subject, "topic": message.item.Topic,
			"summary": message.item.PayloadSummary, "source_session": message.item.SourceSession, "event": event,
		})
		published++
	}
	return published
}

// r4PreparedListenerCalls is how many requests s's listener proxy passed on whose path begins
// with prefix.
func r4PreparedListenerCalls(s *r4PreparedStack, prefix string) int64 {
	proxy := s.Probes.ListenerProxy
	proxy.mu.Lock()
	defer proxy.mu.Unlock()
	var count int64
	for _, call := range proxy.calls {
		if strings.HasPrefix(call.Path, prefix) {
			count++
		}
	}
	return count
}

func r4PreparedBindGenerated(binder *identifierIDBinder, path string, left, right any, ids map[string]string, times map[string]identifierTimestampBinding) error {
	if source, ok := ids[path]; ok {
		lv, lok := jsonScalarString(left)
		rv, rok := jsonScalarString(right)
		if !lok || !rok {
			return fmt.Errorf("%s declared identity is not scalar", path)
		}
		if actual, paired := binder.match(lv, rv); !paired || actual != source {
			return fmt.Errorf("%s has no verified source pair", path)
		}
	}
	return nil
}

func r4PreparedBindObservations(cfg *r4ComparisonConfig, left, right *r4Observation) error {
	return r4PreparedBindSources(cfg, left, right)
}

// r4PreparedObserveRows adds each row query answers, one row_to_json text each, to obs as table,
// keyed by keyColumns' values, and answers the decoded rows.
func r4PreparedObserveRows(t *testing.T, obs *r4Observation, table string, keyColumns []string, s *r4PreparedStack, query string, args ...any) []map[string]any {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("%s read %s: %v", s.Role, table, err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("%s scan %s: %v", s.Role, table, err)
		}
		decoded, err := decodeStrictJSON([]byte(raw))
		if err != nil {
			t.Fatalf("%s decode %s row: %v", s.Role, table, err)
		}
		columns := decoded.(map[string]any)
		parts := make([]string, len(keyColumns))
		for index, column := range keyColumns {
			parts[index] = fmt.Sprintf("%s=%v", column, columns[column])
		}
		r4PreparedObserveRow(obs, table, strings.Join(parts, ","), columns)
		out = append(out, columns)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s rows %s: %v", s.Role, table, err)
	}
	r4PreparedObserveSources(t, obs, s)
	return out
}

// r4PreparedPermitCopies permits, at every answer and table location of obs that holds exactly
// value, H to hold value with its lone CRs written as LF: the copies of one newly prepared value.
// A copy in a row an answer's window changed (r4ObserveWindow) is permitted at that row of that
// answer's window alone (r4PreparedWindowLocation), so it covers no other window's row.
func r4PreparedPermitCopies(rule string, obs *r4Observation, value string) []r4PermittedTransform {
	if !r4PreparedHoldsLoneCR(value) {
		return nil
	}
	var out []r4PermittedTransform
	var walk func(path string, node any, found func(path string))
	walk = func(path string, node any, found func(path string)) {
		switch v := node.(type) {
		case string:
			if v == value {
				found(path)
			}
		case map[string]any:
			for key, member := range v {
				walk(path+"."+key, member, found)
			}
		case []any:
			for index, element := range v {
				walk(fmt.Sprintf("%s[%d]", path, index), element, found)
			}
		}
	}
	walkRows := func(tables map[string][]r4TableRow, location func(table, key, path string) r4Location) {
		for table, rows := range tables {
			for _, row := range rows {
				for column, member := range row.Columns {
					walk(column, member, func(path string) {
						out = append(out, r4PreparedLineFeedsAt(rule, location(table, row.Key, path)))
					})
				}
			}
		}
	}
	for name, answer := range obs.Answers {
		if decoded, err := decodeStrictJSON(answer.Body); err == nil {
			walk("$", decoded, func(path string) {
				out = append(out, r4PreparedLineFeedsAt(rule, r4JSONLocation(name, path)))
			})
		}
		if answer.RequestEffects != nil {
			walkRows(answer.RequestEffects.Tables, func(table, key, path string) r4Location {
				return r4PreparedWindowLocation(name, table, key, path)
			})
		}
	}
	walkRows(obs.Tables, r4TableLocation)
	return out
}

// r4PreparedWindowLocation is the column (a path below a row image, before.<column> or
// after.<column>) of the row keyed key of table that answer's window changed: a table location
// scoped to that one answer's window rows.
func r4PreparedWindowLocation(answer, table, key, path string) r4Location {
	location := r4TableLocation(table, key, path)
	location.Answer = answer
	return location
}

// r4PreparedObserveRequestKey adds idempotency key key's request_keys row to obs as table under
// rowKey, with its stored answer decoded from its bytes so the comparator reads it member by
// member, and answers whether the row exists.
func r4PreparedObserveRequestKey(t *testing.T, obs *r4Observation, table, rowKey string, s *r4PreparedStack, key string) bool {
	t.Helper()
	var raw string
	err := s.Pool.QueryRow(context.Background(), `
		select row_to_json(r)::text from (
			select login, request_digest, method, path, attempt, status, headers, recovery,
				convert_from(response, 'UTF8')::jsonb as response, committed_at, leased_at
			from request_keys where idempotency_key = $1
		) r`, key).Scan(&raw)
	if err != nil {
		return false
	}
	decoded, err := decodeStrictJSON([]byte(raw))
	if err != nil {
		t.Fatalf("%s decode request key row: %v", s.Role, err)
	}
	r4PreparedObserveRow(obs, table, rowKey, decoded.(map[string]any))
	return true
}

// r4PreparedDecodeMember is the top-level member name of a JSON object body, nil when the body is
// no object or lacks it.
func r4PreparedDecodeMember(body []byte, name string) any {
	decoded, err := decodeStrictJSON(body)
	if err != nil {
		return nil
	}
	object, _ := decoded.(map[string]any)
	return object[name]
}

// r4PreparedJSONHoldsLoneCR reports whether any string a JSON body decodes to holds a lone CR.
func r4PreparedJSONHoldsLoneCR(body []byte) bool {
	decoded, err := decodeStrictJSON(body)
	if err != nil {
		return r4PreparedHoldsLoneCR(string(body))
	}
	var holds func(value any) bool
	holds = func(value any) bool {
		switch v := value.(type) {
		case string:
			return r4PreparedHoldsLoneCR(v)
		case map[string]any:
			for key, member := range v {
				if r4PreparedHoldsLoneCR(key) || holds(member) {
					return true
				}
			}
		case []any:
			for _, element := range v {
				if holds(element) {
					return true
				}
			}
		}
		return false
	}
	return holds(decoded)
}

// r4PreparedCompare runs the core's complete comparison of one case: W to wBase under
// compatibility list v1 alone, where W ran, and b to h under the case's permitted R4
// transformations alone. wBase is b when W ran the same operations as B, or the part of b that
// matches W's. Each log stream's line time is bound to its observation's window. Production mode
// runs no B (b nil): there W is compared with h under the list and the case's R4 permissions at
// once (r4WToHeadConfig), and wBase is unused.
func r4PreparedCompare(t *testing.T, caseID string, w, wBase, b, h *r4Observation, wToB, bToH r4ComparisonConfig) {
	t.Helper()
	end := time.Now()
	for _, obs := range []*r4Observation{w, wBase, b, h} {
		if obs != nil && obs.Window.End.IsZero() {
			obs.Window.End = end
		}
	}
	if b == nil {
		cfg := r4WToHeadConfig(wToB, bToH)
		if w != nil {
			if err := r4PreparedBindObservations(&cfg, w, h); err != nil {
				t.Errorf("%s: W-to-%s generated identities do not pair one to one: %v", caseID, h.Role, err)
			}
		}
		c := r4CompareWithHead(w, nil, *h, r4ComparisonConfig{}, cfg)
		if c.WToHead != nil {
			for _, binding := range c.WToHead.Bindings {
				t.Logf("r4-binding case=%s comparison=W-to-%s path=%s kind=%s source=%s", caseID, h.Role, binding.Path, binding.Kind, binding.Source)
			}
		}
		c.log(t, caseID)
		for _, failure := range c.failures(caseID) {
			t.Error(failure)
		}
		return
	}
	if err := r4PreparedBindObservations(&bToH, b, h); err != nil {
		t.Errorf("%s: B-to-H generated identities do not pair one to one: %v", caseID, err)
	}
	result := r4TripleComparisonResult{BToH: compareR4BToH(*b, *h, bToH)}
	for _, binding := range result.BToH.Bindings {
		t.Logf("r4-binding case=%s path=%s kind=%s source=%s", caseID, binding.Path, binding.Kind, binding.Source)
	}
	if w != nil {
		if wBase == nil {
			wBase = b
		}
		if err := r4PreparedBindObservations(&wToB, w, wBase); err != nil {
			t.Errorf("%s: W-to-B generated identities do not pair one to one: %v", caseID, err)
		}
		wb := compareR4WToB(*w, *wBase, wToB)
		result.WToB = &wb
		result.WObserved = true
		result.CompatList = wb.CompatList
		for _, binding := range wb.Bindings {
			t.Logf("r4-binding case=%s comparison=W-to-B path=%s kind=%s source=%s", caseID, binding.Path, binding.Kind, binding.Source)
		}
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

// r4PreparedRoles are the programs a producer case runs on: W, B and H in complete mode, and in
// production mode W and P, with no B.
type r4PreparedRoles struct {
	Warning *r4PreparedRole
	Base    *r4PreparedRole
	Head    r4PreparedRole
}

func r4PreparedRolesOf(h *identifierRefusalsHarness) r4PreparedRoles {
	roles := r4PreparedRoles{
		Head:    r4PreparedRole{Name: h.Inputs.Head.Role, Input: h.Inputs.Head},
		Warning: &r4PreparedRole{Name: "W", Input: h.Inputs.Warning},
	}
	if h.Inputs.Mode == idRefModeComplete {
		roles.Base = &r4PreparedRole{Name: "B", Input: h.Inputs.Base}
	}
	return roles
}

// r4PreparedStackOptions is what one case's processes need beyond Dispatch itself.
type r4PreparedStackOptions struct {
	DatabaseURL string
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
	// Background names the idle duties (identifierIdleDuties) whose passes the case drives itself,
	// whose leases the stack leaves free; Env sets their schedule. A peer shares its peer's leases,
	// so it drives its peer's unless it names its own.
	Background []string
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
	// releaseNoNATS ends the publication hold (r4HoldEffects) of a stack started without NATS.
	releaseNoNATS func()
	// gitHubStandIn is the case's GitHub stand-in, which the stack's GitHub front forwards to
	// (r4StartGitHubFront); a peer fronts its peer's.
	gitHubStandIn string
	// background is the idle duties whose leases the stack leaves free (r4PreparedStackOptions).
	background []string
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
	stack := &r4PreparedStack{harness: h, noNATS: opts.NoNATS, gitHubStandIn: opts.GitHubURL}
	var (
		databaseURL string
		natsServer  *testnats.Server
		natsURL     string
		listener    *nativeListenerProcess
		proxy       *identifierListenerProxy
		brokerFront *identifierBrokerFront
	)
	if peer := opts.Peer; peer != nil {
		stack.Store = peer.Store
		databaseURL = peer.DatabaseURL
		natsServer, natsURL = peer.NATSServer, peer.NATSURL
		listener, proxy = peer.Listener, peer.Probes.ListenerProxy
		stack.ListenerURL = peer.ListenerURL
		stack.Hook = peer.Hook
		brokerFront = peer.Probes.BrokerFront
		if stack.gitHubStandIn == "" {
			stack.gitHubStandIn = peer.gitHubStandIn
		}
	} else {
		if opts.DatabaseURL != "" {
			databaseURL = opts.DatabaseURL
		} else if role.Name == "W" {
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
		brokerFront = startIdentifierBrokerFront(t, h.Rig.broker)
	}
	probes := &identifierExternalProbes{ListenerProxy: proxy, Broker: h.Rig.broker, BrokerFront: brokerFront}

	var peerEnv map[string]string
	stack.background = opts.Background
	if opts.Peer != nil {
		peerEnv = opts.Peer.env
		if stack.background == nil {
			stack.background = opts.Peer.background
		}
	}
	env := r4StackEnv(map[string]string{
		"DISPATCH_IDENTITY":                         "cookie",
		"DISPATCH_SERVER_URL":                       idRefCanonicalOrigin,
		"DISPATCH_SIGNIN_ISSUER":                    h.Rig.issuerURL,
		"DISPATCH_SIGNIN_CLIENT_ID":                 h.Rig.clientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET":             h.Rig.clientSecret,
		"DISPATCH_SIGNIN_GROUP":                     idRefPersonGroup,
		"DISPATCH_AGENT_SECRETS_URL":                brokerFront.URL(),
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": h.Rig.brokerAccountFile,
		"DISPATCH_TEST_EMBEDDER_OFF":                "1",
	}, peerEnv)
	if stack.ListenerURL != "" {
		env["ENVOY_URL"] = stack.ListenerURL
		env["ENVOY_ACCOUNT_TOKEN_FILE"] = h.Rig.listenerTokenFile
	}
	if stack.gitHubStandIn != "" {
		// Each stack's App signs with the rig's App key under one client ID, so a comparison
		// verifies each side's App JWTs by one key (r4WindowTokenKeys).
		app := githubAppEnv(t, r4StartGitHubFront(t, probes, stack.gitHubStandIn))
		app["DISPATCH_APP_CLIENT_ID"], app["DISPATCH_APP_PEM_B64"] = idRefGitHubAppClientID, h.Rig.githubPEM
		maps.Copy(env, app)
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
		Probes:      probes,
	}
	stack.launch(t)
	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("%s open pgxpool: %v", label, err)
	}
	t.Cleanup(pool.Close)
	stack.Pool = pool
	registerR4WindowStack(t, stack.identifierRoleStack)
	stack.holdIdleDuties(t, stack.background...)
	// A stack without a listener of its own leaves its delivery attempts as they start, and one
	// without NATS publishes nothing, until the case restarts it with NATS.
	if listener == nil {
		t.Cleanup(r4HoldEffects(pool, r4HeldDeliveries))
	}
	if stack.noNATS {
		stack.releaseNoNATS = r4HoldEffects(pool, r4HeldPublication)
		t.Cleanup(stack.releaseNoNATS)
	}
	nc, err := natsgo.Connect(natsURL)
	if err != nil {
		t.Fatalf("%s connect NATS: %v", label, err)
	}
	t.Cleanup(nc.Close)
	stack.Probes.NATSConn = nc
	js, err := nc.JetStream()
	if err != nil {
		t.Fatalf("%s jetstream: %v", label, err)
	}
	stack.Probes.NATSJetStream = js
	stack.Creds = stack.signInAndMintTokens(t)
	stack.startupDur = time.Since(t0)
	t.Logf("r4 stack %s ready in %s: commit=%s dispatch_exe_sha256=%s listener=%t",
		label, stack.startupDur.Round(time.Millisecond), stack.Health.Commit, stack.BinarySHA[:12], listener != nil)
	t.Cleanup(func() {
		if t.Failed() && stack.Process != nil {
			t.Logf("[%s] dispatch log tail:\n%s", label, tailLines(stack.Process.Output.String(), 30))
		}
	})
	// A stack the case leaves running still has its whole stderr scanned (identifierRoleStack.stop).
	t.Cleanup(func() { stack.stop(t) })
	return stack
}

// launch starts the stack's Dispatch process with its settings and binds it to its build, once a
// process with a GitHub App has read its rate counters as it starts (r4AwaitRateReading).
func (s *r4PreparedStack) launch(t *testing.T) {
	t.Helper()
	natsURL := s.NATSURL
	if s.noNATS {
		natsURL = ""
	}
	app := s.env["DISPATCH_APP_PEM_B64"] != ""
	if app {
		s.githubWindowStart = time.Now()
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
	identifierServesDatabase(proc.url(""), s.DatabaseURL)
	identifierRecordLaunch(s.DatabaseURL, proc.Output.String)
	s.BinarySHA = verifyRunningProcessExecutable(t, "envoy-dispatch-"+s.Role, proc.Cmd.Process.Pid, s.Input.DispatchBin)
	s.Health = verifyDispatchProcessHealth(t, s.Role, proc, s.Input.DispatchCommit)
	s.ClockAlignment = identifierRecordProcessAlignment(t, s.Role, s.Input.DispatchCommit, proc)
	if app {
		r4AwaitRateReading(t, s.Role, proc)
	}
	backendURL, err := url.Parse(proc.url(""))
	if err != nil {
		t.Fatal(err)
	}
	if s.Process != nil {
		s.relaunched = append(s.relaunched, s.Process)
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
	return doHTTPRequest(t, s.DirectHTTP, method, s.Process.url(path), idRefCanonicalHost, s.callHeader(t, kind, method, path, extra), body)
}

// windowedCall is call inside an R4 request window on the stack's database (identifierR4Window): the
// answer, and every row the request changed and call it made the stack send, for the case to
// observe beside it (r4ObserveWindow).
func (s *r4PreparedStack) windowedCall(t *testing.T, kind identifierCredentialKind, method, path, body string, extra http.Header) (httpAnswer, *identifierRequestEffectDelta) {
	t.Helper()
	window := beginR4Window(t, s.Pool, s.Role+" "+method)
	answer := s.call(t, kind, method, path, body, extra)
	return answer, r4WindowRoute(window.end(t), method, path)
}

// windowedCallExchanged is callExchanged inside an R4 request window, as windowedCall is call.
func (s *r4PreparedStack) windowedCallExchanged(t *testing.T, kind identifierCredentialKind, method, path, body string, extra http.Header) (httpAnswer, *identifierWitnessedExchange, map[string]identifierClockValue, *identifierRequestEffectDelta) {
	t.Helper()
	window := beginR4Window(t, s.Pool, s.Role+" "+method)
	answer, exchange, clocks := s.callExchanged(t, kind, method, path, body, extra)
	return answer, exchange, clocks, r4WindowRoute(window.end(t), method, path)
}

// callExchanged is call with the witness of each mapped clock value its answer can carry and the
// exchange its framing is read from (identifierWitnessedExchange), for an observed answer to carry
// whether or not it holds a mapped clock value (identifierObservedAnswer.Exchange).
func (s *r4PreparedStack) callExchanged(t *testing.T, kind identifierCredentialKind, method, path, body string, extra http.Header) (httpAnswer, *identifierWitnessedExchange, map[string]identifierClockValue) {
	t.Helper()
	header := s.callHeader(t, kind, method, path, extra)
	bracket := s.beginClockBracket(t, method, path)
	answer, transferEncoding := doHTTPRequestWithTE(t, s.DirectHTTP, method, s.Process.url(path), idRefCanonicalHost, header, body)
	exchange := bracket.exchanged(header, transferEncoding)
	return answer, exchange, bracket.end(t)
}

func (s *r4PreparedStack) callHeader(t *testing.T, kind identifierCredentialKind, method, path string, extra http.Header) http.Header {
	t.Helper()
	header := s.credentialHeaders(t, kind, method, path)
	for key, values := range extra {
		header[key] = values
	}
	if header.Get("User-Agent") == "" {
		header.Set("User-Agent", s.harness.nextUserAgent("r4p-"+s.Role))
	}
	return header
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

var r4PreparedDeliveryTo = time.Now().UTC().Truncate(time.Second).Add(time.Hour)

func r4PreparedDeliveryReadPath(t *testing.T, path string) string {
	t.Helper()
	target, err := url.ParseRequestURI(path)
	if err != nil {
		t.Fatalf("parse prepared delivery read path: %v", err)
	}
	query := target.Query()
	switch target.Path {
	case "/api/v1/delivery/timeline", "/api/v2/delivery/timeline", "/api/v1/delivery/measures", "/api/v2/delivery/measures":
		if !query.Has("from") && !query.Has("to") {
			query.Set("from", r4PreparedDeliveryTo.Add(-7*24*time.Hour).Format(time.RFC3339Nano))
			query.Set("to", r4PreparedDeliveryTo.Format(time.RFC3339Nano))
		}
	case "/api/v1/delivery/pipeline", "/api/v2/delivery/pipeline":
		if !query.Has("at") {
			query.Set("at", r4PreparedDeliveryTo.Format(time.RFC3339Nano))
		}
	default:
		return path
	}
	target.RawQuery = query.Encode()
	return target.String()
}
