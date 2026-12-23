//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func init() {
	registerR4Case(r4Case{
		Name:  "refusal/not-removable/all-routes",
		PRow:  "P06",
		DRows: []string{"D26", "D38"},
		Run:   r4NativeCaseNotRemovableAllRoutes,
	})
	registerR4Case(r4Case{
		Name:  "refusal/claim-holder-id/all-routes",
		PRow:  "P06",
		DRows: []string{"D25", "D38"},
		Run:   r4NativeCaseClaimHolderIDAllRoutes,
	})
	registerR4Case(r4Case{
		Name:  "outputs/no-route",
		PRow:  "P06",
		DRows: []string{"D13", "D38"},
		Run:   r4NativeCaseOutputsNoRoute,
	})
	registerR4Case(r4Case{
		Name:  "outputs/successor-link",
		PRow:  "P06",
		DRows: []string{"D08", "D38"},
		Run:   r4NativeCaseOutputsSuccessorLink,
	})
	registerR4Case(r4Case{
		Name:  "outputs/accesslog",
		PRow:  "P06",
		DRows: []string{"D13", "D38"},
		Run:   r4NativeCaseOutputsAccessLog,
	})
	registerR4Case(r4Case{
		Name:  "outputs/key-paths",
		PRow:  "P06",
		DRows: []string{"D11"},
		Run:   r4NativeCaseOutputsKeyPaths,
	})
	registerR4Case(r4Case{
		Name:  "outputs/keyed-lost-answer-and-inflight",
		PRow:  "P06",
		DRows: []string{"D12"},
		Run:   r4NativeCaseOutputsKeyedLostAnswerAndInflight,
	})
	registerR4Case(r4Case{
		Name:  "outputs/destination",
		PRow:  "P06",
		DRows: []string{"D10", "D38"},
		Run:   r4NativeCaseOutputsDestination,
	})
	registerR4Case(r4Case{
		Name:  "outputs/fallback",
		PRow:  "P06",
		DRows: []string{"D30", "D38"},
		Run:   r4NativeCaseOutputsFallback,
	})
	registerR4Case(r4Case{
		Name:  "outputs/held",
		PRow:  "P06",
		DRows: []string{"D30", "D36", "D38"},
		Run:   r4NativeCaseOutputsHeld,
	})
	registerR4Case(r4Case{
		Name:  "outputs/outbox-holder",
		PRow:  "P06",
		DRows: []string{"D32"},
		Run:   r4NativeCaseOutputsOutboxHolder,
	})
	registerR4Case(r4Case{
		Name:  "outputs/expiry-role",
		PRow:  "P06",
		DRows: []string{"D35"},
		Run:   r4NativeCaseOutputsExpiryRole,
	})
	registerR4Case(r4Case{
		Name:  "refusal/structured-exceptions",
		PRow:  "P06",
		DRows: []string{"D38"},
		Run:   r4NativeCaseStructuredExceptions,
	})
	registerR4Case(r4Case{
		Name:  "refusal/id-ambiguous-deleted-by",
		PRow:  "P06",
		DRows: []string{"D38"},
		Run:   r4NativeCaseIDAmbiguousDeletedBy,
	})
}

func r4NativeAnySlotPerm(ruleID, path, slot, words string) identifierR4Permission {
	quoted := strconv.Quote(slot)
	quotedWords := strconv.Quote(words)
	escaped := url.PathEscape(slot)
	return identifierR4Permission{
		RuleID: ruleID,
		Path:   path,
		Check: func(left, right any) error {
			bVal, bOK := left.(string)
			hVal, hOK := right.(string)
			if !bOK || !hOK {
				return fmt.Errorf("expected string values, got left=%T right=%T", left, right)
			}
			want := bVal
			if strings.Contains(want, quoted) {
				want = strings.ReplaceAll(want, quoted, quotedWords)
			}
			if strings.Contains(want, slot) {
				want = strings.ReplaceAll(want, slot, words)
			}
			if strings.Contains(want, escaped) {
				want = strings.ReplaceAll(want, escaped, words)
			}
			if want == bVal {
				return fmt.Errorf("B value missing raw, quoted, or escaped slot (b_sha=%s)", sha256HexString(bVal)[:16])
			}
			if hVal == bVal {
				return fmt.Errorf("H equals B without R4 protection (sha=%s)", sha256HexString(hVal)[:16])
			}
			if hVal != want {
				return fmt.Errorf("H differs from expected R4 replacement (b_sha=%s h_sha=%s want_sha=%s)",
					sha256HexString(bVal)[:16], sha256HexString(hVal)[:16], sha256HexString(want)[:16])
			}
			return nil
		},
	}
}

func r4NativeRequestKeyDigest(t *testing.T, s *identifierRoleStack, idem string) string {
	t.Helper()
	var rowJSON string
	if err := s.Pool.QueryRow(context.Background(), `
		SELECT row_to_json(r)::text FROM (
			SELECT login, idempotency_key, request_digest, method, path, attempt, status, headers, encode(response, 'hex') AS response_hex, recovery, committed_at
			FROM request_keys WHERE idempotency_key = $1
		) r`, idem).Scan(&rowJSON); err != nil {
		t.Fatalf("%s read request_keys row %q: %v", s.Role, idem, err)
	}
	return sha256HexString(rowJSON)
}

func r4NativeFindAccessLine(t *testing.T, lines []string, ua string) parsedAccessLine {
	t.Helper()
	parsed, err := parseDispatchLogOutput([]byte(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatalf("parse access log: %v", err)
	}
	for _, al := range parsed.Access {
		if al.UserAgent == ua {
			return al
		}
	}
	t.Fatalf("no access log line recorded for user_agent=%s", ua)
	return parsedAccessLine{}
}

// The log streams of one compared request: its access line, and the lines that name its route.
const (
	r4OutputsAccessStream = "access|"
	r4OutputsRouteStream  = "route|"
)

// r4OutputsRequestLog is what one compared request made its Dispatch process log: its access line
// (accesslog recorder.write), found by the request's User-Agent, and each other line naming the
// request's mounted route, as an identifier warning (api/line_feeds.go, at W and B) and a handler
// fault (api/handler_errors.go logHandlerError) do. It keeps what the harness sent and read, which
// the access line's request-scoped fields name on its own side, and, where the identity cache keeps
// the request's credential (cached), what its send settled of the identity statements it ran.
type r4OutputsRequestLog struct {
	access    r4LogEntry
	route     []r4LogEntry
	userAgent string
	path      string
	loneCR    bool
	status    int
	bytes     int
	cached    bool
	identity  identifierIdentityRead
}

// r4OutputsRequestLogOf is the request log of req, which ans answered within win, among lines, the
// lines its process wrote while the request ran (sendBuiltWitnessed).
func r4OutputsRequestLogOf(t *testing.T, role string, req identifierBuiltRequest, ans httpAnswer, win identifierTimeWindow, lines []string) r4OutputsRequestLog {
	t.Helper()
	path, _, _ := strings.Cut(req.Path, "?")
	decoded, err := url.PathUnescape(path)
	if err != nil {
		t.Fatalf("%s %s: decode the sent path: %v", role, req.UserAgent, err)
	}
	out := r4OutputsRequestLog{userAgent: req.UserAgent, path: path, loneCR: r4NativeHoldsLoneCR(decoded), status: ans.status, bytes: len(ans.body),
		cached: identifierIdentityCached[req.Credential], identity: identifierIdentityReads.of(req.UserAgent, win.Start)}
	var access []string
	for _, line := range lines {
		if fields := parseSlogTextLine(line); fields["msg"] == identifierAccessLogMessage && fields["user_agent"] == req.UserAgent {
			access = append(access, line)
		}
	}
	if len(access) != 1 {
		t.Fatalf("%s %s: %d access lines name the request's User-Agent, want 1", role, req.UserAgent, len(access))
	}
	out.access = parseR4LogEntries(access, win)[0]
	if route, _ := out.access.Attrs["route"].(string); strings.HasPrefix(route, "/") {
		var named []string
		for _, line := range lines {
			fields := parseSlogTextLine(line)
			if fields["msg"] != identifierAccessLogMessage && (fields["route"] == route || fields["route"] == req.Method+" "+route) {
				named = append(named, line)
			}
		}
		out.route = parseR4LogEntries(named, win)
	}
	return out
}

// r4OutputsSendLogged sends req as r4NativeSendRouted does, its identity reads settled, with the
// request's log.
func r4OutputsSendLogged(t *testing.T, s *identifierRoleStack, req identifierBuiltRequest, pattern string) (httpAnswer, identifierObservedAnswer, []string, r4OutputsRequestLog) {
	t.Helper()
	req.SettleIdentity = true
	ans, observed, lines := r4NativeSendRouted(t, s, req, pattern)
	return ans, observed, lines, r4OutputsRequestLogOf(t, s.Role, req, ans, observed.Window, lines)
}

// r4OutputsStatements binds the statement counts (db_calls) of two access lines, left's and
// right's, from B to the head, where either request presented a credential the identity cache keeps:
// each send must have settled its identity reads, so each request read its credential afresh, and
// the two counts, each less its own token-use write, must be equal. A send that did not settle them
// fails by name, since a cached answer runs no identity statement.
func r4OutputsStatements(left, right r4OutputsRequestLog) func(lv, rv string) error {
	return func(lv, rv string) error {
		counts := [2]int64{}
		for i, side := range []struct {
			name  string
			value string
			log   r4OutputsRequestLog
		}{{"left", lv, left}, {"right", rv, right}} {
			n, err := strconv.ParseInt(side.value, 10, 64)
			switch {
			case err != nil || n < 0:
				return fmt.Errorf("%s db_calls %q is no non-negative count", side.name, side.value)
			case side.log.cached && !side.log.identity.Settled:
				return fmt.Errorf("%s request was sent within the identity cache's bound of its credential's last request, so its identity statements are unknown", side.name)
			case side.log.identity.UseWritten:
				n--
			}
			counts[i] = n
		}
		if counts[0] != counts[1] {
			return fmt.Errorf("db_calls left=%s right=%s differ beyond each side's own token-use write (left %t, right %t)", lv, rv, left.identity.UseWritten, right.identity.UseWritten)
		}
		return nil
	}
}

// TestR4OutputsStatementsBindThroughSettledIdentityReads holds the B-to-H binding of an access
// line's db_calls where the request presented a credential the identity cache keeps
// (r4OutputsStatements), whose gap run 20261223T060900Z-3d1195491db5-69e4 recorded in
// r4/delivery-title/receipt/all-producers/literal (B 50, H 48; then B 47, H 49): each settled
// request's count, less its own token-use write, binds exactly. A request whose send did not wait
// out the cache's bound, and counts that differ beyond the use writes, each fail by name.
func TestR4OutputsStatementsBindThroughSettledIdentityReads(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 23, 7, 26, 6, 0, time.UTC)
	win := identifierTimeWindow{Start: start, End: start.Add(time.Second)}
	settled, used := identifierIdentityRead{Settled: true}, identifierIdentityRead{Settled: true, UseWritten: true}
	log := func(calls string, read identifierIdentityRead) r4OutputsRequestLog {
		return r4OutputsRequestLog{access: r4LogEntry{Attrs: map[string]any{"msg": identifierAccessLogMessage, "db_calls": calls}, Window: win}, cached: true, identity: read}
	}
	compare := func(l, r r4OutputsRequestLog) identifierComparisonResult {
		left, right := map[string]r4OutputsRequestLog{"create": l}, map[string]r4OutputsRequestLog{"create": r}
		cfg := r4ComparisonConfig{Mode: compareBToH}
		r4OutputsRequestLogConfig(&cfg, left, right, true)
		bObs, hObs := r4Observation{Role: "B"}, r4Observation{Role: "H"}
		r4OutputsObserveRequestLogs(&bObs, left)
		r4OutputsObserveRequestLogs(&hObs, right)
		return compareR4BToH(bObs, hObs, cfg)
	}
	const path = "log:access|create[0].db_calls"
	for name, pair := range map[string][2]r4OutputsRequestLog{
		"both-read-afresh":                {log("48", settled), log("48", settled)},
		"a-token-use-written-on-one-side": {log("50", used), log("49", settled)},
	} {
		if res := compare(pair[0], pair[1]); !res.Equal || !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool { return b.Path == path }) {
			t.Errorf("%s: %s must bind: %v", name, path, res.Differences)
		}
	}
	for _, c := range []struct {
		name, want string
		l, r       r4OutputsRequestLog
	}{
		{"the-wait-removed", "identity statements are unknown", log("50", identifierIdentityRead{}), log("48", settled)},
		{"a-gap-beyond-the-use-writes", "differ beyond each side's own token-use write", log("50", used), log("48", settled)},
		{"a-count-that-is-no-count", "is no non-negative count", log("-1", settled), log("48", settled)},
	} {
		res := compare(c.l, c.r)
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, path+" ") && strings.Contains(d, c.want) }) {
			t.Errorf("%s must fail at %s naming %q: %v", c.name, path, c.want, res.Differences)
			continue
		}
		t.Logf("must-fail control %s: %v", c.name, res.Differences)
	}
}

// r4OutputsObserveRequestLogs records each request log in obs, by name, as the stream
// access|<name> and, where the request logged any, route|<name>.
func r4OutputsObserveRequestLogs(obs *r4Observation, logs map[string]r4OutputsRequestLog) {
	if obs.Logs == nil {
		obs.Logs = map[string][]r4LogEntry{}
	}
	for name, log := range logs {
		obs.Logs[r4OutputsAccessStream+name] = []r4LogEntry{log.access}
		if len(log.route) > 0 {
			obs.Logs[r4OutputsRouteStream+name] = log.route
		}
	}
}

// checkOwn is nil where value, the access line's attribute attr, names what log's own request sent
// or read: its User-Agent, its path as sent, its answer's length, the canonical host and loopback
// address it came from, and timings within its window (the outputs/accesslog case's rule).
func (log r4OutputsRequestLog) checkOwn(attr, value string) error {
	want := map[string]string{
		"user_agent": log.userAgent, "path": log.path, "bytes": strconv.Itoa(log.bytes),
		"host": idRefCanonicalHost, "address": "127.0.0.1", "peer": "127.0.0.1",
	}
	if w, ok := want[attr]; ok {
		if value != w {
			return fmt.Errorf("%s does not name its own request's", attr)
		}
		return nil
	}
	n, err := strconv.ParseInt(value, 10, 64)
	win := log.access.Window
	if err != nil || n < 0 || n > win.End.Sub(win.Start).Milliseconds() {
		return fmt.Errorf("%s is outside its request window", attr)
	}
	return nil
}

// r4OutputsOwnAttrs are the access line attributes checkOwn binds to each side's own request.
var r4OutputsOwnAttrs = []string{"user_agent", "path", "bytes", "host", "address", "peer", "elapsed_ms", "db_ms", "db_wait_ms", "roster_wait_ms"}

// r4OutputsSamePath is nil where the paths left and right differ only in segments the binder binds
// as one generated ID's two sides.
func r4OutputsSamePath(left, right string, binder *identifierIDBinder) error {
	ls, rs := strings.Split(left, "/"), strings.Split(right, "/")
	if len(ls) != len(rs) {
		return fmt.Errorf("paths hold %d and %d segments", len(ls), len(rs))
	}
	for i := range ls {
		if ls[i] == rs[i] {
			continue
		}
		if _, ok := binder.match(ls[i], rs[i]); !ok {
			return fmt.Errorf("path segment %d differs outside a bound generated ID", i)
		}
	}
	return nil
}

// r4OutputsRequestLogConfig binds what the request log streams of left and right hold beyond exact
// bytes: each line's time to its request's window; the access line's request-scoped fields to each
// side's own request (checkOwn), its two paths differing only by IDs cfg.IDBinder binds, and the
// message and envelope IDs a send names (accesslog NoteDirectSend, NoteDirectMessage) through that
// binder; db_calls any count from W to B, whose releases run different numbers of statements for
// one request, and from B to H exact, less each side's own token-use write where the identity
// cache keeps the request's credential (r4OutputsStatements); every other attribute exact. From B
// to H, an access path whose decoded form holds a lone CR takes D13's mounted route pattern, or '-'
// for a request no route matched.
func r4OutputsRequestLogConfig(cfg *r4ComparisonConfig, left, right map[string]r4OutputsRequestLog, toHead bool) {
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	if cfg.LogTimestampAttrs == nil {
		cfg.LogTimestampAttrs = map[string]identifierTimestampBinding{}
	}
	if cfg.LogRunScopedAttrs == nil {
		cfg.LogRunScopedAttrs = map[string]func(string, string) error{}
	}
	if cfg.LogIDAttrs == nil {
		cfg.LogIDAttrs = map[string]string{}
	}
	binder := cfg.IDBinder
	for name, l := range left {
		r, ok := right[name]
		if !ok {
			continue
		}
		access := r4OutputsAccessStream + name
		cfg.LogTimestampAttrs[access+".time"] = identifierTimestampBinding{}
		cfg.LogTimestampAttrs[r4OutputsRouteStream+name+".time"] = identifierTimestampBinding{}
		cfg.LogIDAttrs[access+".message_id"] = "messages.id"
		cfg.LogIDAttrs[access+".dispatch_message_id"] = "messages.id"
		cfg.LogIDAttrs[access+".envoy_envelope_id"] = "message_deliveries.envelope_id"
		for _, attr := range r4OutputsOwnAttrs {
			cfg.LogRunScopedAttrs[access+"."+attr] = func(lv, rv string) error {
				if err := l.checkOwn(attr, lv); err != nil {
					return fmt.Errorf("left %w", err)
				}
				if err := r.checkOwn(attr, rv); err != nil {
					return fmt.Errorf("right %w", err)
				}
				if attr == "path" {
					return r4OutputsSamePath(lv, rv, binder)
				}
				return nil
			}
		}
		if !toHead {
			cfg.LogRunScopedAttrs[access+".db_calls"] = r4APIHostNonNegativeIntAttr
		} else if l.cached || r.cached {
			cfg.LogRunScopedAttrs[access+".db_calls"] = r4OutputsStatements(l, r)
		}
		if toHead && r.loneCR {
			want, _ := r.access.Attrs["route"].(string)
			if !strings.HasPrefix(want, "/") {
				want = "-"
			}
			cfg.Permitted = append(cfg.Permitted, r4PermittedTransform{
				RuleID: "D13", Location: r4LogLocation(access, 0, "path"), Kind: r4TransformAccessLogPath, Expected: want,
			})
		}
	}
}

// r4OutputsSideLogs is one side's request logs of a step, by name, and the generated IDs their
// paths and lines name, by source, listed in the same order on each side.
type r4OutputsSideLogs struct {
	logs map[string]r4OutputsRequestLog
	ids  map[string][]string
}

func newR4OutputsSideLogs() r4OutputsSideLogs {
	return r4OutputsSideLogs{logs: map[string]r4OutputsRequestLog{}, ids: map[string][]string{}}
}

// id records value as the next generated ID of source this side names.
func (s r4OutputsSideLogs) id(source, value string) {
	s.ids[source] = append(s.ids[source], value)
}

// r4OutputsSideConfig binds each generated ID of left to the one right lists at its place under
// the same source, through cfg's binder, then adds r4OutputsRequestLogConfig for their logs.
func r4OutputsSideConfig(t *testing.T, cfg *r4ComparisonConfig, left, right r4OutputsSideLogs, toHead bool) {
	t.Helper()
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	for source, ls := range left.ids {
		rs := right.ids[source]
		if len(ls) != len(rs) {
			t.Errorf("%s: left names %d generated IDs and right %d", source, len(ls), len(rs))
			continue
		}
		for i := range ls {
			if err := cfg.IDBinder.BindPair(ls[i], rs[i], source); err != nil {
				t.Errorf("bind %s: %v", source, err)
			}
		}
	}
	r4OutputsRequestLogConfig(cfg, left.logs, right.logs, toHead)
}

// r4OutputsWithLogs is obs with the request logs of side beside what it holds.
func r4OutputsWithLogs(obs r4Observation, side r4OutputsSideLogs) r4Observation {
	logs := make(map[string][]r4LogEntry, len(obs.Logs))
	for stream, entries := range obs.Logs {
		logs[stream] = entries
	}
	obs.Logs = logs
	r4OutputsObserveRequestLogs(&obs, side.logs)
	return obs
}

// r4OutputsRequireRequestLog checks an H request no other build repeats: its access line names its
// own request (checkOwn) and answer status, within its window, with the mounted route or '-' as its
// path where its decoded path holds a lone CR (D13), and no line names its route.
func r4OutputsRequireRequestLog(t *testing.T, label string, log r4OutputsRequestLog) {
	t.Helper()
	attrs := log.access.Attrs
	at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(attrs["time"]))
	if err != nil || !log.access.Window.contains(at) {
		t.Errorf("%s: access time is outside its request window", label)
	}
	if fmt.Sprint(attrs["status"]) != strconv.Itoa(log.status) {
		t.Errorf("%s: access status does not name its answer's", label)
	}
	for _, attr := range r4OutputsOwnAttrs {
		value := fmt.Sprint(attrs[attr])
		if attr == "path" && log.loneCR {
			want, _ := attrs["route"].(string)
			if !strings.HasPrefix(want, "/") {
				want = "-"
			}
			if value != want {
				t.Errorf("%s: access path of a decoded lone-CR path is not its mounted route or '-'", label)
			}
			continue
		}
		if err := log.checkOwn(attr, value); err != nil {
			t.Errorf("%s: access %v", label, err)
		}
	}
	if len(log.route) != 0 {
		t.Errorf("%s: %d lines name the request's route, want none", label, len(log.route))
	}
}

// r4OutputsLogControls requires the B-to-H comparison of the request logs bLogs and hLogs, under
// r4OutputsRequestLogConfig with binder's generated-ID pairs, to reject each corruption of H's:
// one byte appended to an access line's msg, an access line dropped, H's own-request facts taken
// from B's request (or from neither side's where both are the same), and the generated IDs left
// unbound where the two sides' lines name different ones.
func r4OutputsLogControls(t *testing.T, caseID string, bLogs, hLogs map[string]r4OutputsRequestLog, binder *identifierIDBinder) {
	t.Helper()
	rejects := func(what string, mh map[string]r4OutputsRequestLog, bound *identifierIDBinder, edit func(obs *r4Observation)) {
		t.Helper()
		bObs, hObs := r4Observation{Role: "B"}, r4Observation{Role: "H"}
		r4OutputsObserveRequestLogs(&bObs, bLogs)
		r4OutputsObserveRequestLogs(&hObs, mh)
		if edit != nil {
			edit(&hObs)
		}
		cfg := r4ComparisonConfig{IDBinder: bound, Control: true}
		r4OutputsRequestLogConfig(&cfg, bLogs, mh, true)
		if compareR4BToH(bObs, hObs, cfg).Equal {
			t.Errorf("%s log comparator control failed: %s was not rejected", caseID, what)
		}
	}
	other := func(own, theirs string) string {
		if own != theirs {
			return theirs
		}
		return theirs + "0"
	}
	names := make([]string, 0, len(hLogs))
	for name := range hLogs {
		names = append(names, name)
	}
	slices.Sort(names)
	ids := false
	for _, name := range names {
		access := r4OutputsAccessStream + name
		rejects("one byte appended to "+access+"[0].msg", hLogs, binder, func(obs *r4Observation) {
			attrs := map[string]any{}
			for key, value := range obs.Logs[access][0].Attrs {
				attrs[key] = value
			}
			attrs["msg"] = fmt.Sprint(attrs["msg"]) + "x"
			obs.Logs[access] = []r4LogEntry{{Attrs: attrs, Window: obs.Logs[access][0].Window}}
		})
		rejects(access+" dropped", hLogs, binder, func(obs *r4Observation) { delete(obs.Logs, access) })
		mh := map[string]r4OutputsRequestLog{}
		for key, log := range hLogs {
			mh[key] = log
		}
		wrong := mh[name]
		wrong.userAgent = other(wrong.userAgent, bLogs[name].userAgent)
		mh[name] = wrong
		rejects("H's "+access+" bound to another request's User-Agent", mh, binder, nil)
		b, ok := bLogs[name]
		if !ok {
			continue
		}
		_, messages := hLogs[name].access.Attrs["message_id"]
		ids = ids || messages || !hLogs[name].loneCR && b.path != hLogs[name].path
	}
	if ids {
		rejects("the generated IDs left unbound", hLogs, newIdentifierIDBinder(), nil)
	}
}

// r4NativeCreateIssueForced files an issue past the near-copy gate: a form loop files the same
// title on one stack once per form, which the gate refuses as POSSIBLE_DUPLICATE. As
// r4NativeCreateIssue does, it runs in an R4 window of its own, fails t by the step's name where
// Dispatch answers other than 201, and records the answer whole for its case's comparison.
func r4NativeCreateIssueForced(t *testing.T, stack *identifierRoleStack, title string) string {
	t.Helper()
	key, observed := r4NativeCreateIssueForcedAnswer(t, stack, title)
	r4NativeRecordHelper(t, stack, "forced create issue "+title, observed, nil, r4NativeIssueCreatedPrediction())
	return key
}

// r4NativeCreateIssueForcedAnswer is r4NativeCreateIssueForced for a case that compares the answer
// beside its own others, with the ids that case binds: it records nothing for the comparison of
// shared setup answers.
func r4NativeCreateIssueForcedAnswer(t *testing.T, stack *identifierRoleStack, title string) (string, identifierObservedAnswer) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"project": idRefProjectKey,
		"title":   title,
		"force":   true,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans, observed := r4NativeSetupSend(t, stack, "forced create issue "+title, http.StatusCreated, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues", Body: string(body),
		Credential: credPersonalPerson, UserAgent: stack.nextUserAgent("r4-create-issue-forced-" + stack.Role),
	})
	var out struct {
		Key string `json:"key"`
	}
	if json.Unmarshal(ans.body, &out) != nil || out.Key == "" {
		t.Fatalf("%s forced create issue: body_sha256=%s names no key", stack.Role, sha256HexString(string(ans.body))[:12])
	}
	return out.Key, observed
}

// r4NativeStartProbeStack starts an ephemeral stack of input's build for one probe, with the
// fixture sessions a role stack's start registers (startIdentifierRoleStackWith), so each request
// the probe sends meets them as it would on a role stack. The caller stops it as the probe ends.
func r4NativeStartProbeStack(t *testing.T, h *identifierRefusalsHarness, role string, input identifierRoleInput) *r4NativeEphemeralStack {
	t.Helper()
	eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{Role: role, Input: input, Rig: h.Rig})
	eph.Stack.ensureListenerSession(t, idRefSharedAgentSess)
	eph.Stack.ensureListenerSession(t, idRefBrokerSession)
	return eph
}

type r4NativeOutputForm struct {
	name      string
	value     string
	hasLoneCR bool
}

func r4NativeOutputForms(prefix, loneCR string) []r4NativeOutputForm {
	return []r4NativeOutputForm{
		{"lone-cr", loneCR, true},
		{"ordinary", prefix + "ORDAA-clean-" + prefix + "ORDBB", false},
		{"lf", prefix + "LFAA\n" + prefix + "LFBB", false},
		{"crlf", prefix + "CLAA\r\n" + prefix + "CLBB", false},
		{"mixed", prefix + "MXAA\r" + prefix + "MXMID\r\n" + prefix + "MXBB", true},
		{"literal", prefix + `BSAA\r` + prefix + "BSBB", false},
	}
}

func r4NativeLoneCRTokens(fieldID, value string) []identifierSideTokenPair {
	for i := range len(value) {
		if value[i] == '\r' && (i+1 >= len(value) || value[i+1] != '\n') {
			lStart := i
			for lStart > 0 && isR4TokenChar(value[lStart-1]) {
				lStart--
			}
			rEnd := i + 1
			for rEnd < len(value) && isR4TokenChar(value[rEnd]) {
				rEnd++
			}
			left, right := value[lStart:i], value[i+1:rEnd]
			if left != "" && right != "" {
				return []identifierSideTokenPair{{FieldID: fieldID, Left: left, Right: right}}
			}
		}
	}
	return nil
}

func isR4TokenChar(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func r4NativeCaseNotRemovableAllRoutes(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok    = "NOTREMAA"
		rightTok   = "NOTREMBB"
		topicCR    = "notifications.dispatch.>." + leftTok + "\r" + rightTok
		topicOrd   = "notifications.dispatch.>.NRORDAA-clean-NRORDBB"
		topicMixed = "notifications.dispatch.>.NRMXAA\rNRMXMID\r\nNRMXBB"
		topicLF    = "notifications.dispatch.>.NRLFAA\nNRLFBB"
		topicCRLF  = "notifications.dispatch.>.NRCLAA\r\nNRCLBB"
		topicLit   = `notifications.dispatch.>.NRBSAA\rNRBSBB`
		v1KeyL     = "NRV1KEYAA"
		v1KeyR     = "NRV1KEYBB"
		v1KeyRaw   = v1KeyL + "\r" + v1KeyR
		v1KeyTopic = "notifications.dispatch.issue." + v1KeyRaw + ".*"
	)

	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)
	// The head is compared with B and B with W, or in production mode, which runs no B, with W.
	leftRole := "W"
	if base != nil {
		leftRole = "B"
	}
	// compareWithHead compares the head's observation hd with l's, and in complete mode l's, B's,
	// with w's (r4NotRemovableBeside).
	compareWithHead := func(t *testing.T, caseID string, w *r4Observation, l, hd r4Observation, wb, bh r4ComparisonConfig) {
		t.Helper()
		wObs, bObs := r4NotRemovableBeside(base != nil, w, l)
		r4NativeAssertHead(t, raw, caseID, wObs, bObs, hd, wb, bh)
	}
	replayPrefs := []struct{ label, hdr string }{{"nopref", ""}, {"pref", r4NativePreferRecip}}

	t.Run("registration", func(t *testing.T) {
		var w r4NotRemovableRegistration
		if warn != nil {
			w = r4NotRemovableRegister(t, warn, topicCR)
		}
		left := w
		var wObs *r4Observation
		var wb r4ComparisonConfig
		if base != nil {
			left = r4NotRemovableRegister(t, base, topicCR)
			if warn != nil {
				wObs, wb = &w.obs, r4NotRemovableRegistrationConfig(t, w, left)
			}
		}
		hd := r4NotRemovableRegister(t, head, topicCR)
		compareWithHead(t, "r4/refusal/not-removable/registration", wObs, left.obs, hd.obs, wb, r4NotRemovableRegistrationConfig(t, left, hd))
	})

	type savedReplay struct {
		label         string
		path, pattern string
		key           string
		storedBody    []byte
		topic         string
		hasLoneCR     bool
	}
	runStoredReplay := func(t *testing.T, seederRole string, seederInput identifierRoleInput) {
		t.Helper()
		dbURL := storetest.Empty(t)
		sEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:        seederRole + "-d26",
			Input:       seederInput,
			Rig:         h.Rig,
			DatabaseURL: dbURL,
		})
		sIssue := r4NativeCreateIssue(t, sEph.Stack, "D26 "+seederRole+" stored not-removable")
		sDoc := r4NativeCreateProjectDoc(t, sEph.Stack, "d26-"+strings.ToLower(seederRole)+"-doc.md", "# D26\n")

		topics := []struct {
			name      string
			topic     string
			hasLoneCR bool
		}{
			{"lone-cr", topicCR, true},
			{"ordinary", topicOrd, false},
			{"mixed", topicMixed, true},
			{"lf", topicLF, false},
			{"crlf", topicCRLF, false},
			{"literal", topicLit, false},
		}
		var saved []savedReplay
		for _, tc := range topics {
			sid := "r4-d26-" + strings.ToLower(seederRole) + "-" + tc.name
			r4NativePutKVJSON(t, sEph.Stack.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
				"session_id": sid,
				"machine_id": "r4-legacy-machine",
				"dir":        "/work/legacy",
				"topics":     []string{tc.topic},
				"updated_at": time.Now().UnixMilli(),
			})
			routes := []struct{ name, path, pattern string }{
				{"v2-issue", "/api/v2/issues/" + sIssue + "/subscribers/" + sid, "/api/v2/issues/{key}/subscribers/{session_id}"},
				{"v2-doc", "/api/v2/artifacts/" + sDoc + "/subscribers/" + sid, "/api/v2/artifacts/{id}/subscribers/{session_id}"},
			}
			if !tc.hasLoneCR {
				routes = routes[:1]
			}
			for _, rt := range routes {
				for _, pref := range replayPrefs {
					if !tc.hasLoneCR && pref.label == "pref" {
						continue
					}
					idem := fmt.Sprintf("r4-d26-%s-%s-%s-%s", strings.ToLower(seederRole), tc.name, rt.name, pref.label)
					hdr := http.Header{}
					if pref.hdr != "" {
						hdr.Set("Prefer", pref.hdr)
					}
					ans, _, _ := sEph.Stack.sendBuilt(t, identifierBuiltRequest{
						Method:         http.MethodDelete,
						Path:           rt.path,
						Headers:        hdr,
						Credential:     credPersonalPerson,
						IdempotencyKey: idem,
						UserAgent:      h.nextUserAgent("d26-seed-" + idem),
					})
					if ans.status != http.StatusConflict {
						t.Fatalf("%s %s status=%d, want 409 NOT_REMOVABLE", seederRole, idem, ans.status)
					}
					saved = append(saved, savedReplay{
						label:      seederRole + "/" + tc.name + "/" + rt.name + "/" + pref.label,
						path:       rt.path,
						pattern:    rt.pattern,
						key:        idem,
						storedBody: bytes.Clone(ans.body),
						topic:      tc.topic,
						hasLoneCR:  tc.hasLoneCR,
					})
				}
			}
		}
		keys := make([]string, 0, len(saved))
		for _, sk := range saved {
			keys = append(keys, sk.key)
		}
		bServes := seederRole == "W" && base != nil
		var seeded r4NotRemovableKeyImage
		if bServes {
			seeded = r4NotRemovableReadKeyImage(t, dbURL, keys)
		}
		// Each build that serves the database repeats every stored key on its own process: the
		// seeder before another build migrates it, B where W seeded it, and then H.
		replays := map[string]map[string]r4NotRemovableReplay{}
		replayAll := func(role string, s *identifierRoleStack) {
			replays[role] = map[string]r4NotRemovableReplay{}
			for _, sk := range saved {
				for _, pref := range replayPrefs {
					replays[role][sk.label+"/replay-"+pref.label] = r4NotRemovableRepeat(t, h, role, s, sk.path, sk.pattern, sk.key, pref.hdr)
				}
			}
		}
		replayAll(seederRole, sEph.Stack)
		sEph.stop(t)
		if bServes {
			bUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:            "B-d26-from-W",
				Input:           h.Inputs.Base,
				Rig:             h.Rig,
				DatabaseURL:     dbURL,
				SkipSeedProject: true,
			})
			migrated := r4NotRemovableReadKeyImage(t, dbURL, keys)
			replayAll("B", bUp.Stack)
			bUp.stop(t)
			// H must read the rows W wrote: B's replays may change no row H's replays read, and B's
			// migrations only what a migration H would apply to W's database itself writes.
			beforeH := r4NotRemovableReadKeyImage(t, dbURL, keys)
			for _, place := range r4NotRemovableImageDiff(migrated, beforeH) {
				t.Errorf("stored-replay/from-W: B's replays changed %s", place)
			}
			effects, failures := r4NotRemovableMigrationEffects(seeded, beforeH, r4NotRemovableEmbeddedMigration)
			for _, effect := range effects {
				t.Logf("r4-migration-effect case=r4/refusal/not-removable/stored-replay/from-W: %s", effect)
			}
			for _, failure := range failures {
				t.Errorf("stored-replay/from-W: %s", failure)
			}
		}

		hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            "H-d26-from-" + seederRole,
			Input:           h.Inputs.Head,
			Rig:             h.Rig,
			DatabaseURL:     dbURL,
			SkipSeedProject: true,
		})
		defer hUp.stop(t)
		beforeDigests := map[string]string{}
		for _, sk := range saved {
			beforeDigests[sk.key] = r4NativeRequestKeyDigest(t, hUp.Stack, sk.key)
		}
		replayAll("H", hUp.Stack)

		for _, sk := range saved {
			for _, pref := range replayPrefs {
				name := sk.label + "/replay-" + pref.label
				caseID := "r4/refusal/not-removable/stored-replay/" + name
				hRep := replays["H"][name]
				// A replay of a stored refusal stores nothing.
				r4RequireOwnWrites(t, "H replay "+name, hUp.Stack, hRep.req, hRep.ans, hRep.obs.Answers["ans"].RequestEffects, false)
				code, errMsg := r4NativeJSONErrorField(t, hRep.ans.body)
				if code != "NOT_REMOVABLE" {
					t.Errorf("H replay %s code=%q, want NOT_REMOVABLE", name, code)
				}
				left := replays[seederRole][name]
				if bServes {
					left = replays["B"][name]
				}
				switch {
				case sk.hasLoneCR && raw:
					_, storedErr := r4NativeJSONErrorField(t, sk.storedBody)
					r4RequireRaw(t, "H replay "+name+" error", "D26", storedErr, errMsg)
					r4NativeAssertShown(t, raw, "r4/refusal/not-removable/replay/"+name, "D26",
						r4NativeShown{body: left.ans.body, header: left.ans.header, lines: left.lines},
						r4NativeShown{body: hRep.ans.body, header: hRep.ans.header, lines: hRep.lines},
						r4NativeLoneCRTokens("topic", sk.topic), nil)
				case sk.hasLoneCR:
					if !strings.Contains(errMsg, r4NativeLoneCRWords) {
						t.Errorf("H replay %s did not replace lone-CR topic with LoneCRWords", name)
					}
					_, storedErr := r4NativeJSONErrorField(t, sk.storedBody)
					if errMsg != strings.ReplaceAll(storedErr, sk.topic, r4NativeLoneCRWords) {
						t.Errorf("H replay %s error differs from stored answer with only topic replaced", name)
					}
					r4NativeAssertNoLeakOnH(t, "r4/refusal/not-removable/replay/"+name, hRep.ans.body, hRep.ans.header, hRep.lines,
						r4NativeLoneCRTokens("topic", sk.topic), nil)
				case !bytes.Equal(hRep.ans.body, sk.storedBody):
					t.Errorf("H replay control %s altered stored non-lone-CR body bytes", name)
				}

				var wObs *r4Observation
				var wb r4ComparisonConfig
				switch {
				case bServes:
					w := replays["W"][name]
					wObs = &w.obs
					wb = r4WToBReplay(r4ComparisonConfig{}, "ans", wtobReplayWCreated, wtobReplayWCreated)
					r4OutputsRequestLogConfig(&wb, w.logs, left.logs, false)
				case seederRole == "W":
					wb = r4WToBReplay(r4ComparisonConfig{}, "ans", wtobReplayWCreated, wtobReplayWCreated)
					r4OutputsRequireRequestLog(t, "H replay "+name, hRep.logs["ans"])
				}
				bh := r4NotRemovableHeadConfig(newIdentifierIDBinder(), left.obs, hRep.obs, sk.topic)
				r4OutputsRequestLogConfig(&bh, left.logs, hRep.logs, true)
				compareWithHead(t, caseID, wObs, left.obs, hRep.obs, wb, bh)
				r4OutputsLogControls(t, caseID, left.logs, hRep.logs, bh.IDBinder)
			}
			if afterDigest := r4NativeRequestKeyDigest(t, hUp.Stack, sk.key); afterDigest != beforeDigests[sk.key] {
				t.Errorf("H replay %s mutated stored request_keys row", sk.label)
			}
		}
		if seederRole == "B" {
			identifierInventoryNoWToB(t, "no W repeats a key B stored: W cannot boot on the database B migrated (famMiscRunMixedBuild)")
		}
	}
	if identifierRunsWarning(h) {
		t.Run("stored-replay/from-W", func(t *testing.T) { runStoredReplay(t, "W", h.Inputs.Warning) })
	}
	if base != nil {
		t.Run("stored-replay/from-B", func(t *testing.T) { runStoredReplay(t, "B", h.Inputs.Base) })
	}

	// Each side's fresh removals run on a probe stack of its own, which starts from an empty
	// database, so every side's issue takes the same key: a keyed removal stores its path, and a key
	// inside a path binds to nothing (identifierEmbeddedBoundIDs).
	newSide := func(role string, input identifierRoleInput) (r4NotRemovableSide, *r4NativeEphemeralStack) {
		eph := r4NativeStartProbeStack(t, h, input.Role+"-d26-fresh", input)
		return r4NotRemovableSide{
			role: role, stack: eph.Stack,
			issue: r4NativeCreateIssue(t, eph.Stack, "D26 fresh"),
			doc:   r4NativeCreateProjectDoc(t, eph.Stack, "d26-fresh-doc.md", "# D26 fresh\n"),
		}, eph
	}
	hSide, hEph := newSide("H", h.Inputs.Head)
	defer hEph.stop(t)
	lInput := h.Inputs.Warning
	if base != nil {
		lInput = h.Inputs.Base
	}
	lSide, lEph := newSide(leftRole, lInput)
	defer lEph.stop(t)
	sides := []r4NotRemovableSide{hSide, lSide}
	// Complete mode compares B's removals with W's too; in production mode W is the left side.
	var wSide *r4NotRemovableSide
	if base != nil && identifierRunsWarning(h) {
		s, wEph := newSide("W", h.Inputs.Warning)
		defer wEph.stop(t)
		wSide = &s
		sides = append(sides, s)
	}

	for _, tc := range []struct {
		name      string
		topic     string
		hasLoneCR bool
	}{
		{"lone-cr", topicCR, true},
		{"ordinary", topicOrd, false},
		{"mixed", topicMixed, true},
		{"lf", topicLF, false},
		{"crlf", topicCRLF, false},
		{"literal", topicLit, false},
	} {
		t.Run("fresh/"+tc.name, func(t *testing.T) {
			sid := "r4-d26-fr-" + tc.name
			interests := map[string][]byte{}
			reqLogs := map[string]map[string]r4OutputsRequestLog{}
			for _, s := range sides {
				r4NativePutKVJSON(t, s.stack.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
					"session_id": sid,
					"machine_id": "r4-legacy-machine",
					"dir":        "/work/legacy",
					"topics":     []string{tc.topic},
					"updated_at": time.Now().UnixMilli(),
				})
				interests[s.role] = r4NativeGetKVBytes(t, s.stack.Probes.NATSJetStream, "envoy_interests", sid)
				reqLogs[s.role] = map[string]r4OutputsRequestLog{}
			}

			for _, rt := range []struct {
				name    string
				keyed   bool
				pattern string
				// path is the path of a side's removal on the route.
				path func(s r4NotRemovableSide) string
			}{
				{"v1-issue", false, "/api/v1/issues/{key}/subscribers/{session_id}", func(s r4NotRemovableSide) string { return "/api/v1/issues/" + s.issue + "/subscribers/" + sid }},
				{"v1-doc", false, "/api/v1/artifacts/{id}/subscribers/{session_id}", func(s r4NotRemovableSide) string { return "/api/v1/artifacts/" + s.doc + "/subscribers/" + sid }},
				{"v2-issue", true, "/api/v2/issues/{key}/subscribers/{session_id}", func(s r4NotRemovableSide) string { return "/api/v2/issues/" + s.issue + "/subscribers/" + sid }},
				{"v2-doc", true, "/api/v2/artifacts/{id}/subscribers/{session_id}", func(s r4NotRemovableSide) string { return "/api/v2/artifacts/" + s.doc + "/subscribers/" + sid }},
			} {
				idem := ""
				if rt.keyed {
					idem = "r4-d26-fr-" + tc.name + "-" + rt.name
				}
				remove := func(s r4NotRemovableSide) (httpAnswer, r4Observation, []string) {
					req := identifierBuiltRequest{
						Method: http.MethodDelete, Path: rt.path(s), Credential: credPersonalPerson,
						IdempotencyKey: idem, UserAgent: h.nextUserAgent("d26-fr-" + strings.ToLower(s.role) + "-" + tc.name + "-" + rt.name),
					}
					ans, observed, lines, log := r4OutputsSendLogged(t, s.stack, req, rt.pattern)
					reqLogs[s.role][rt.name] = log
					return ans, r4Observation{Role: s.role, Answers: map[string]identifierObservedAnswer{"ans": observed}}, lines
				}
				hAns, hd, hLogs := remove(hSide)
				if hAns.status != http.StatusConflict {
					t.Errorf("H %s/%s status=%d, want 409", tc.name, rt.name, hAns.status)
					continue
				}
				lAns, l, lLines := remove(lSide)
				if lAns.status != http.StatusConflict {
					t.Fatalf("%s %s/%s status=%d, want 409", lSide.role, tc.name, rt.name, lAns.status)
				}
				var wObs *r4Observation
				var wb r4ComparisonConfig
				if wSide != nil {
					wAns, w, _ := remove(*wSide)
					if wAns.status != http.StatusConflict {
						t.Fatalf("W %s/%s status=%d, want 409", tc.name, rt.name, wAns.status)
					}
					wObs, wb = &w, r4ComparisonConfig{IDBinder: r4NotRemovableBinder(t, *wSide, lSide)}
				}
				compareWithHead(t, "r4/refusal/not-removable/fresh/"+tc.name+"/"+rt.name, wObs, l, hd, wb,
					r4NotRemovableHeadConfig(r4NotRemovableBinder(t, lSide, hSide), l, hd, tc.topic))
				_, hErr := r4NativeJSONErrorField(t, hAns.body)
				if tc.hasLoneCR {
					if raw {
						r4NativeRequireRawError(t, "H "+tc.name+"/"+rt.name+" error", "D26", lAns.body, hAns.body)
					} else if !strings.Contains(hErr, r4NativeLoneCRWords) {
						t.Errorf("H %s/%s did not replace topic with LoneCRWords", tc.name, rt.name)
					}
					r4NativeAssertShown(t, raw, "r4/refusal/not-removable/fresh/"+tc.name+"/"+rt.name, "D26",
						r4NativeShown{body: lAns.body, header: lAns.header, lines: lLines},
						r4NativeShown{body: hAns.body, header: hAns.header, lines: hLogs},
						r4NativeLoneCRTokens("topic", tc.topic), nil)
				}
				if rt.keyed {
					beforeKey := r4NativeRequestKeyDigest(t, hSide.stack, idem)
					for _, pref := range replayPrefs {
						caseID := "r4/refusal/not-removable/fresh/" + tc.name + "/" + rt.name + "/replay-" + pref.label
						repeat := func(s r4NotRemovableSide) r4NotRemovableReplay {
							return r4NotRemovableRepeat(t, h, s.role, s.stack, rt.path(s), rt.pattern, idem, pref.hdr)
						}
						hRep := repeat(hSide)
						r4RequireOwnWrites(t, "H fresh replay "+tc.name+"/"+rt.name+"/"+pref.label, hSide.stack, hRep.req, hRep.ans, hRep.obs.Answers["ans"].RequestEffects, false)
						if !bytes.Equal(hRep.ans.body, hAns.body) {
							t.Errorf("H fresh replay %s/%s/%s body differed from first stored H answer", tc.name, rt.name, pref.label)
						}
						lRep := repeat(lSide)
						if tc.hasLoneCR {
							r4NativeAssertShown(t, raw, "r4/refusal/not-removable/fresh-replay/"+tc.name+"/"+rt.name+"/"+pref.label, "D26",
								r4NativeShown{body: lRep.ans.body, header: lRep.ans.header, lines: lRep.lines},
								r4NativeShown{body: hRep.ans.body, header: hRep.ans.header, lines: hRep.lines},
								r4NativeLoneCRTokens("topic", tc.topic), nil)
						}
						var wRepObs *r4Observation
						wRepCfg := r4WToBReplay(r4ComparisonConfig{}, "ans", wtobReplayBCreated, wtobReplayBCreated)
						if wSide != nil {
							wRep := repeat(*wSide)
							wRepObs, wRepCfg.IDBinder = &wRep.obs, r4NotRemovableBinder(t, *wSide, lSide)
							r4OutputsRequestLogConfig(&wRepCfg, wRep.logs, lRep.logs, false)
						} else {
							r4OutputsRequireRequestLog(t, "H fresh replay "+tc.name+"/"+rt.name+"/"+pref.label, hRep.logs["ans"])
						}
						hRepCfg := r4NotRemovableHeadConfig(r4NotRemovableBinder(t, lSide, hSide), lRep.obs, hRep.obs, tc.topic)
						r4OutputsRequestLogConfig(&hRepCfg, lRep.logs, hRep.logs, true)
						compareWithHead(t, caseID, wRepObs, lRep.obs, hRep.obs, wRepCfg, hRepCfg)
						r4OutputsLogControls(t, caseID, lRep.logs, hRep.logs, hRepCfg.IDBinder)
					}
					if afterKey := r4NativeRequestKeyDigest(t, hSide.stack, idem); afterKey != beforeKey {
						t.Errorf("H fresh replay %s/%s mutated stored request_keys row", tc.name, rt.name)
					}
				}
			}
			lLogs, hReqLogs := reqLogs[lSide.role], reqLogs[hSide.role]
			lLogObs, hLogObs := r4Observation{Role: lSide.role}, r4Observation{Role: hSide.role}
			r4OutputsObserveRequestLogs(&lLogObs, lLogs)
			r4OutputsObserveRequestLogs(&hLogObs, hReqLogs)
			bh := r4ComparisonConfig{IDBinder: r4NotRemovableBinder(t, lSide, hSide)}
			r4OutputsRequestLogConfig(&bh, lLogs, hReqLogs, true)
			var wLogObs *r4Observation
			var wb r4ComparisonConfig
			if wSide != nil {
				o := r4Observation{Role: wSide.role}
				r4OutputsObserveRequestLogs(&o, reqLogs[wSide.role])
				wLogObs, wb = &o, r4ComparisonConfig{IDBinder: r4NotRemovableBinder(t, *wSide, lSide)}
				r4OutputsRequestLogConfig(&wb, reqLogs[wSide.role], lLogs, false)
			}
			compareWithHead(t, "r4/refusal/not-removable/fresh/"+tc.name+"/logs", wLogObs, lLogObs, hLogObs, wb, bh)
			r4OutputsLogControls(t, "r4/refusal/not-removable/fresh/"+tc.name, lLogs, hReqLogs, bh.IDBinder)
			if base == nil {
				for name, log := range hReqLogs {
					r4OutputsRequireRequestLog(t, "H fresh "+tc.name+"/"+name, log)
				}
			}
			for _, s := range sides {
				if !bytes.Equal(interests[s.role], r4NativeGetKVBytes(t, s.stack.Probes.NATSJetStream, "envoy_interests", sid)) {
					t.Errorf("%s fresh %s mutated stored envoy_interests record", s.role, tc.name)
				}
			}
		})
	}

	t.Run("v1-encoded-cr-key", func(t *testing.T) {
		const (
			caseID = "r4/refusal/not-removable/v1-encoded-cr-key"
			v1Sid  = "r4-d26-v1key-sid"
		)
		type removal struct {
			req   identifierBuiltRequest
			ans   httpAnswer
			obs   r4Observation
			lines []string
			logs  map[string]r4OutputsRequestLog
		}
		remove := func(role string, s *identifierRoleStack) removal {
			r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", v1Sid, map[string]any{
				"session_id": v1Sid,
				"machine_id": "r4-legacy-machine",
				"dir":        "/work/v1key",
				"topics":     []string{v1KeyTopic},
				"updated_at": time.Now().UnixMilli(),
			})
			req := identifierBuiltRequest{
				Method:     http.MethodDelete,
				Path:       "/api/v1/issues/" + url.PathEscape(v1KeyRaw) + "/subscribers/" + v1Sid,
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("d26-v1key-" + strings.ToLower(role)),
			}
			ans, observed, lines, log := r4OutputsSendLogged(t, s, req, "/api/v1/issues/{key}/subscribers/{session_id}")
			if ans.status != http.StatusConflict {
				t.Errorf("%s v1-encoded-cr-key status=%d, want 409 NOT_REMOVABLE", role, ans.status)
			}
			out := removal{
				req: req, ans: ans, lines: lines, logs: map[string]r4OutputsRequestLog{"ans": log},
				obs: r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{"ans": observed}},
			}
			r4OutputsObserveRequestLogs(&out.obs, out.logs)
			return out
		}
		var w removal
		if warn != nil {
			w = remove("W", warn)
		}
		left := w
		var wObs *r4Observation
		if base != nil {
			left = remove("B", base)
			if warn != nil {
				wObs = &w.obs
			}
		}
		var beforeKeys int
		_ = head.Pool.QueryRow(context.Background(), `SELECT count(*) FROM request_keys`).Scan(&beforeKeys)
		hd := remove("H", head)
		r4RequireOwnWrites(t, "H v1-encoded-cr-key", head, hd.req, hd.ans, hd.obs.Answers["ans"].RequestEffects, false)
		var afterKeys int
		_ = head.Pool.QueryRow(context.Background(), `SELECT count(*) FROM request_keys`).Scan(&afterKeys)
		if afterKeys != beforeKeys {
			t.Errorf("H v1-encoded-cr-key stored %d unexpected request_keys rows", afterKeys-beforeKeys)
		}
		if raw {
			r4RequireRaw(t, "H v1-encoded-cr-key Link", "D08", left.ans.header.Get("Link"), hd.ans.header.Get("Link"))
		} else if gotLink := hd.ans.header.Get("Link"); gotLink != r4NotRemovableUnfilledLink {
			t.Errorf("H v1-encoded-cr-key Link=%q, want exact unfilled %q", gotLink, r4NotRemovableUnfilledLink)
		}
		r4NativeAssertShown(t, raw, caseID, "D08, D26",
			r4NativeShown{body: left.ans.body, header: left.ans.header, lines: left.lines},
			r4NativeShown{body: hd.ans.body, header: hd.ans.header, lines: hd.lines},
			[]identifierSideTokenPair{{FieldID: "key", Left: v1KeyL, Right: v1KeyR}}, nil)
		bh := r4NotRemovableHeadConfig(newIdentifierIDBinder(), left.obs, hd.obs, v1KeyTopic, r4PermittedTransform{
			RuleID: "D08", Location: r4HeaderLocation("ans", "Link"), Kind: r4TransformUnfilledSuccessorLink, Expected: r4NotRemovableUnfilledLink,
		})
		r4OutputsRequestLogConfig(&bh, left.logs, hd.logs, true)
		var wb r4ComparisonConfig
		if wObs != nil {
			r4OutputsRequestLogConfig(&wb, w.logs, left.logs, false)
		} else {
			r4OutputsRequireRequestLog(t, "H v1-encoded-cr-key", hd.logs["ans"])
			wb = r4WToBLoneCR(wb, hd.req)
		}
		compareWithHead(t, caseID, wObs, left.obs, hd.obs, wb, bh)
		r4OutputsLogControls(t, caseID, left.logs, hd.logs, bh.IDBinder)
	})
}

// r4NotRemovableUnfilledLink is the successor Link the head answers on the v1 issue removal route
// to a key that holds a lone CR.
const r4NotRemovableUnfilledLink = `</api/v2>; rel="successor-version"; title="DELETE /api/v2/issues/{key}/subscribers/{session_id}"`

// r4NotRemovableSide is one build's side of the fresh removals: its stack, and the issue and
// document on that stack it removes the subscriber from.
type r4NotRemovableSide struct {
	role       string
	stack      *identifierRoleStack
	issue, doc string
}

// r4NotRemovableBinder binds left's issue and document to right's, as each side removes the
// subscriber from its own.
func r4NotRemovableBinder(t *testing.T, left, right r4NotRemovableSide) *identifierIDBinder {
	t.Helper()
	binder := newIdentifierIDBinder()
	for _, pair := range [][3]string{{left.issue, right.issue, "issues.key"}, {left.doc, right.doc, "artifacts.id"}} {
		if err := binder.BindPair(pair[0], pair[1], pair[2]); err != nil {
			t.Fatalf("bind the D26 %s of %s to %s's: %v", pair[2], left.role, right.role, err)
		}
	}
	return binder
}

// r4NotRemovableHeadConfig is how the head's answer ans to a removal compares with left's, B's or
// in production mode W's, under binder: a topic that holds a lone CR takes D26's whole-identifier
// words at the answer's error and at each copy of that error the removal's key stored
// (r4PermitStoredErrors), beside views, the step's other permitted transforms.
func r4NotRemovableHeadConfig(binder *identifierIDBinder, left, head r4Observation, topic string, views ...r4PermittedTransform) r4ComparisonConfig {
	cfg := r4ComparisonConfig{IDBinder: binder, Permitted: slices.Clone(views)}
	if !r4NativeHoldsLoneCR(topic) {
		return cfg
	}
	words := r4PermittedTransform{RuleID: "D26", Location: r4JSONLocation("ans", "$.error"), Kind: r4TransformWholeIdentifier, Slot: topic}
	cfg.Permitted = append(cfg.Permitted, words)
	r4PermitStoredErrors(&cfg, left, head, "ans", "D26", r4FixedTransform(words))
	return cfg
}

// r4NotRemovableBeside is the W and B observations a not-removable step compares the head's with
// (r4CompareWithHead): in complete mode w beside left, B's; in production mode, which runs no B,
// left, W's, alone.
func r4NotRemovableBeside(complete bool, w *r4Observation, left r4Observation) (*r4Observation, *r4Observation) {
	if complete {
		return w, &left
	}
	return &left, nil
}

// r4NotRemovableReplay is one side's repeat of a removal's key: the observation a step compares,
// its answer "ans" beside its request log, and the lines its process wrote while it ran.
type r4NotRemovableReplay struct {
	req   identifierBuiltRequest
	ans   httpAnswer
	obs   r4Observation
	lines []string
	logs  map[string]r4OutputsRequestLog
}

// r4NotRemovableRepeat repeats key's removal at path on s, with prefer as its Prefer header where
// it is not "". Every side's repeat must answer the refusal its key kept, 409 naming the key as
// replayed: a repeat that finds no key fails here as the fixture's, never as a comparison's
// difference.
func r4NotRemovableRepeat(t *testing.T, h *identifierRefusalsHarness, role string, s *identifierRoleStack, path, pattern, key, prefer string) r4NotRemovableReplay {
	t.Helper()
	hdr := http.Header{}
	if prefer != "" {
		hdr.Set("Prefer", prefer)
	}
	req := identifierBuiltRequest{
		Method: http.MethodDelete, Path: path, Headers: hdr, Credential: credPersonalPerson,
		IdempotencyKey: key, UserAgent: h.nextUserAgent("d26-rep-" + strings.ToLower(role) + "-" + key),
	}
	ans, observed, lines, log := r4OutputsSendLogged(t, s, req, pattern)
	if ans.status != http.StatusConflict || ans.header.Get("Idempotency-Key") != key || ans.header.Get("Idempotency-Replayed") != "?1" {
		t.Errorf("%s repeat of key %s: status=%d key=%q replayed=%q, want 409 with the key replayed",
			role, key, ans.status, ans.header.Get("Idempotency-Key"), ans.header.Get("Idempotency-Replayed"))
	}
	out := r4NotRemovableReplay{
		req: req, ans: ans, lines: lines, logs: map[string]r4OutputsRequestLog{"ans": log},
		obs: r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{"ans": observed}, Window: observed.Window},
	}
	r4OutputsObserveRequestLogs(&out.obs, out.logs)
	return out
}

// r4NotRemovableRegSession is the session each side's native registration registers.
const r4NotRemovableRegSession = "r4-d26-reg"

// r4NotRemovableRegistration is one side's native registration of r4NotRemovableRegSession: the
// observation a step compares, its answer "register" beside the request effects its window holds,
// and what binds the answer's run-scoped values on that side: its listener's machine id, its
// stream's identity, and the lowest and highest start its stream let the session's new consumer
// take while the registration ran.
type r4NotRemovableRegistration struct {
	obs     r4Observation
	machine string
	stream  string
	starts  [2]int64
}

// r4NotRemovableRegister registers r4NotRemovableRegSession to topic through s's listener, inside a
// window on s's database.
func r4NotRemovableRegister(t *testing.T, s *identifierRoleStack, topic string) r4NotRemovableRegistration {
	t.Helper()
	_, before := r4NotRemovableStreamOf(t, s)
	window := beginR4Window(t, s.Pool, s.Role+" native registration")
	start := time.Now().UTC()
	overrides := map[string]any{"topics": []string{topic}}
	ans := r4NativeRegisterSession(t, s, r4NotRemovableRegSession, overrides)
	answered := r4NativeObservedFromAnswer(http.MethodPost, ans, nil, identifierTimeWindow{Start: start, End: time.Now().UTC()}, "")
	answered.Sent = r4ListenerSubscribeSent(r4NativeRegistrationBody(r4NotRemovableRegSession, overrides))
	answered.RequestEffects = window.end(t)
	if ans.status == 0 {
		t.Fatalf("%s native registration returned status 0", s.Role)
	}
	stream, after := r4NotRemovableStreamOf(t, s)
	return r4NotRemovableRegistration{
		obs: r4Observation{Role: s.Role, Answers: map[string]identifierObservedAnswer{"register": answered}, Window: answered.Window},
		// The stack's listener runs as idref-<role> (startNativeListenerProcess).
		machine: "idref-" + strings.ToLower(s.Role), stream: stream,
		// A new consumer with no resume point starts after the stream's last sequence
		// (bus.SessionConsumers.Ensure).
		starts: [2]int64{int64(before) + 1, int64(after) + 1},
	}
}

// r4NotRemovableStreamOf is s's notification stream's identity, its StreamIDMetadataKey metadata,
// which a registration answers as its delivery's stream_id, and the stream's last sequence.
func r4NotRemovableStreamOf(t *testing.T, s *identifierRoleStack) (string, uint64) {
	t.Helper()
	info, err := s.Probes.NATSJetStream.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("%s read stream %s: %v", s.Role, bus.Stream, err)
	}
	return info.Config.Metadata[bus.StreamIDMetadataKey], info.State.LastSeq
}

// r4NotRemovableRegistrationConfig binds what right's registration answer holds beyond left's
// bytes, each value to its own side: machine_id to its listener's machine id, the delivery's
// stream_id to its stream's identity where both streams carry one, updated_at to its window, and
// the delivery's consumer_start to the starts its stream allowed. Every other byte compares as it
// stands.
func r4NotRemovableRegistrationConfig(t *testing.T, left, right r4NotRemovableRegistration) r4ComparisonConfig {
	t.Helper()
	const machine, stream = "listener ENVOY_MACHINE_ID", "ENVOY_NOTIFICATIONS stream identity"
	millis := func(win identifierTimeWindow) [2]int64 { return [2]int64{win.Start.UnixMilli(), win.End.UnixMilli()} }
	binder := newIdentifierIDBinder()
	answer := identifierComparisonConfig{
		IDBinder: binder,
		IDPaths:  map[string]string{"$.machine_id": machine},
		TimestampPaths: map[string]identifierTimestampBinding{
			"$.updated_at":              {Derived: r4NotRemovableWithin("epoch milliseconds inside its own registration window", millis(left.obs.Window), millis(right.obs.Window))},
			"$.delivery.consumer_start": {Derived: r4NotRemovableWithin("a start its own stream allowed while it registered", left.starts, right.starts)},
		},
	}
	if err := binder.BindPair(left.machine, right.machine, machine); err != nil {
		t.Fatalf("bind the listeners' machine ids: %v", err)
	}
	if left.stream != "" && right.stream != "" {
		if err := binder.BindPair(left.stream, right.stream, stream); err != nil {
			t.Fatalf("bind the streams' identities: %v", err)
		}
		answer.IDPaths["$.delivery.stream_id"] = stream
	}
	return r4ComparisonConfig{IDBinder: binder, AnswerConfigs: map[string]identifierComparisonConfig{"register": answer}}
}

// r4NotRemovableWithin binds two integers, each inside its own side's closed range, as what source
// names.
func r4NotRemovableWithin(source string, left, right [2]int64) func(string, any, any, func(any, any) error, *identifierComparisonResult) {
	inside := func(v any, bounds [2]int64) bool {
		n, ok := v.(json.Number)
		value, err := n.Int64()
		return ok && err == nil && value >= bounds[0] && value <= bounds[1]
	}
	return func(path string, l, r any, _ func(any, any) error, res *identifierComparisonResult) {
		if inside(l, left) && inside(r, right) {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "own-range", Source: source})
			return
		}
		res.differ(fmt.Sprintf("%s is not %s on each side: left=%v right=%v", path, source, l, r),
			identifierGeneratedFact("own-range", path, "not "+source, l, r))
	}
}

// r4NotRemovableFailedAt reports whether failures name a failed comparison of the kind comparison
// names ("W-to-B" or "B-to-H").
func r4NotRemovableFailedAt(failures []string, comparison string) bool {
	return slices.ContainsFunc(failures, func(f string) bool { return strings.Contains(f, comparison+" complete comparison failed") })
}

// r4NotRemovableKeyImage is what a repeat of the stored keys reads: by idempotency key, each column
// of the key's request_keys row (its stored answer, headers and recovery point among them) at
// request_keys.<column> and each of its request_key_steps rows at request_key_steps[<i>], as the
// database writes them in JSON, and the schema_migrations versions the database had applied.
type r4NotRemovableKeyImage struct {
	rows     map[string]map[string]string
	versions []int64
}

// r4NotRemovableReadKeyImage reads the image of keys on the database at dbURL on a connection of
// its own, so it reads alike while a stack serves the database and between two stacks. A database
// whose schema has no request_key_steps holds no step of any key.
func r4NotRemovableReadKeyImage(t *testing.T, dbURL string, keys []string) r4NotRemovableKeyImage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect to read the stored keys: %v", err)
	}
	defer conn.Close(context.Background())
	out := r4NotRemovableKeyImage{rows: map[string]map[string]string{}}
	read := func(query string, each func(key, row string) error) {
		rows, err := conn.Query(ctx, query, keys)
		if err != nil {
			t.Fatalf("read the stored keys: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var key, row string
			if err := rows.Scan(&key, &row); err != nil {
				t.Fatalf("scan a stored key: %v", err)
			}
			if out.rows[key] == nil {
				out.rows[key] = map[string]string{}
			}
			if err := each(key, row); err != nil {
				t.Fatalf("read the row of stored key %s: %v", sha256HexString(key)[:12], err)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the stored keys: %v", err)
		}
	}
	read(`SELECT idempotency_key, to_jsonb(k)::text FROM request_keys k WHERE idempotency_key = ANY($1)`, func(key, row string) error {
		var columns map[string]json.RawMessage
		if err := json.Unmarshal([]byte(row), &columns); err != nil {
			return err
		}
		for column, value := range columns {
			out.rows[key]["request_keys."+column] = string(value)
		}
		return nil
	})
	var steps bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass('public.request_key_steps') IS NOT NULL`).Scan(&steps); err != nil {
		t.Fatalf("look for request_key_steps: %v", err)
	}
	if steps {
		held := map[string]int{}
		read(`SELECT idempotency_key, to_jsonb(s)::text FROM request_key_steps s WHERE idempotency_key = ANY($1) ORDER BY idempotency_key, id`, func(key, row string) error {
			out.rows[key][fmt.Sprintf("request_key_steps[%d]", held[key])] = row
			held[key]++
			return nil
		})
	}
	versions, err := conn.Query(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("read the applied migrations: %v", err)
	}
	defer versions.Close()
	for versions.Next() {
		var version int64
		if err := versions.Scan(&version); err != nil {
			t.Fatalf("scan an applied migration: %v", err)
		}
		out.versions = append(out.versions, version)
	}
	if err := versions.Err(); err != nil {
		t.Fatalf("read the applied migrations: %v", err)
	}
	return out
}

// r4NotRemovablePlace is a place two key images differ at: a stored key and, at, the image's name
// for the column or step row (r4NotRemovableKeyImage), or "" where only one image holds the key's
// request_keys row.
type r4NotRemovablePlace struct{ key, at string }

// String names the place by the key's digest and the column alone, never a value.
func (p r4NotRemovablePlace) String() string {
	digest := sha256HexString(p.key)[:12]
	if p.at == "" {
		return fmt.Sprintf("key %s: its request_keys row is held on one side only", digest)
	}
	return fmt.Sprintf("key %s: %s", digest, p.at)
}

// writtenBy reports whether a migration's text names the place's table and, for a column, the
// column, each as a whole word.
func (p r4NotRemovablePlace) writtenBy(text string) bool {
	table, column := "request_keys", ""
	if p.at != "" {
		table, column, _ = strings.Cut(p.at, ".")
		table, _, _ = strings.Cut(table, "[")
	}
	for _, name := range []string{table, column} {
		if name != "" && !regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(name)+`\b`).MatchString(text) {
			return false
		}
	}
	return true
}

// r4NotRemovableImageDiff is each place after's rows are not before's byte for byte, over every
// key, column and step row either image holds.
func r4NotRemovableImageDiff(before, after r4NotRemovableKeyImage) []r4NotRemovablePlace {
	var out []r4NotRemovablePlace
	for _, key := range sortedMapKeys(before.rows, after.rows) {
		was, had := before.rows[key]
		is, has := after.rows[key]
		if !had || !has {
			out = append(out, r4NotRemovablePlace{key: key})
			continue
		}
		for _, at := range sortedMapKeys(was, is) {
			w, wok := was[at]
			i, iok := is[at]
			if wok != iok || w != i {
				out = append(out, r4NotRemovablePlace{key: key, at: at})
			}
		}
	}
	return out
}

// r4NotRemovableMigration is a migration's file name and text.
type r4NotRemovableMigration struct{ name, text string }

// r4NotRemovableEmbeddedMigration is the forward migration numbered version in this tree's set,
// whose migrations hold every one of B's.
func r4NotRemovableEmbeddedMigration(version int64) (r4NotRemovableMigration, error) {
	text, err := store.MigrationText(int(version))
	if err != nil {
		return r4NotRemovableMigration{}, err
	}
	names, err := fs.Glob(store.Migrations(), fmt.Sprintf("migrations/%d_*.up.sql", version))
	if err != nil || len(names) != 1 {
		return r4NotRemovableMigration{}, fmt.Errorf("name migration %d: %d files, %v", version, len(names), err)
	}
	return r4NotRemovableMigration{name: path.Base(names[0]), text: text}, nil
}

// r4NotRemovableMigrationEffects judges each place migrated, the image H starts on, differs from
// seeded, the image right after W seeded the keys: an effect, named with each migration migrated
// applied and seeded had not whose text writes the place (writtenBy), or a failure where no such
// migration does, or a migration cannot be read.
func r4NotRemovableMigrationEffects(seeded, migrated r4NotRemovableKeyImage, migration func(version int64) (r4NotRemovableMigration, error)) (effects, failures []string) {
	var applied []r4NotRemovableMigration
	for _, version := range migrated.versions {
		if slices.Contains(seeded.versions, version) {
			continue
		}
		m, err := migration(version)
		if err != nil {
			failures = append(failures, fmt.Sprintf("migration %d that B applied cannot be read: %v", version, err))
			continue
		}
		applied = append(applied, m)
	}
	for _, place := range r4NotRemovableImageDiff(seeded, migrated) {
		var by []string
		for _, m := range applied {
			if place.writtenBy(m.text) {
				by = append(by, m.name)
			}
		}
		if len(by) == 0 {
			failures = append(failures, fmt.Sprintf("%s differs from the row W wrote, and no migration B applied writes it", place))
			continue
		}
		effects = append(effects, fmt.Sprintf("%s written by migration %s", place, strings.Join(by, ", ")))
	}
	return effects, failures
}

// TestIdentifierNotRemovableGuardHoldsTheRowsWWrote holds the two guards between B's repeats of
// the keys W stored and H's. B's replays: an image identical to B's migrated one passes, a column a
// migration added with a default included, and a changed stored answer, header, recovery point or
// step row fails, named by the key's digest and the column. B's migrations: that added column is
// an effect named with the migration that writes it, not a failure; the same column with no
// applied migration writing it, and a changed stored answer no applied migration writes, fail; an
// applied migration this tree cannot read fails. No message names a stored value.
func TestIdentifierNotRemovableGuardHoldsTheRowsWWrote(t *testing.T) {
	t.Parallel()
	const (
		key        = "r4-d26-w-lone-cr-v2-issue-nopref"
		added      = int64(20270101000000)
		addedName  = "20270101000000_request_key_states.up.sql"
		elsewhere  = int64(20270101000001)
		answerText = `"\\x7b22636f6465223a224e4f545f52454d4f5641424c45227d0a"`
	)
	digest := sha256HexString(key)[:12]
	seeded := func() r4NotRemovableKeyImage {
		return r4NotRemovableKeyImage{versions: []int64{1, 2}, rows: map[string]map[string]string{key: {
			"request_keys.idempotency_key": `"` + key + `"`,
			"request_keys.status":          "409",
			"request_keys.headers":         `{"Content-Type": ["application/json"], "Idempotency-Key": ["` + key + `"]}`,
			"request_keys.response":        answerText,
			"request_keys.recovery":        "null",
			"request_key_steps[0]":         `{"id": 1, "entry": {"kind": "refused"}, "moved": null}`,
		}}}
	}
	with := func(image r4NotRemovableKeyImage, at, value string) r4NotRemovableKeyImage {
		image.rows[key][at] = value
		return image
	}
	migratedBy := func(versions ...int64) r4NotRemovableKeyImage {
		image := with(seeded(), "request_keys.state", `"kept"`)
		image.versions = append(image.versions, versions...)
		return image
	}
	migrations := map[int64]r4NotRemovableMigration{
		added:     {name: addedName, text: "alter table request_keys add column state text not null default 'kept';"},
		elsewhere: {name: "20270101000001_issue_states.up.sql", text: "alter table issues add column state text;"},
	}
	migration := func(version int64) (r4NotRemovableMigration, error) {
		m, ok := migrations[version]
		if !ok {
			return r4NotRemovableMigration{}, fmt.Errorf("no migration %d", version)
		}
		return m, nil
	}
	noValue := func(name string, messages []string) {
		t.Helper()
		for _, message := range messages {
			if strings.Contains(message, key) || strings.Contains(message, `\x7b`) || strings.Contains(message, "kept") {
				t.Errorf("%s: a message names a stored value: %q", name, message)
			}
		}
	}

	if places := r4NotRemovableImageDiff(migratedBy(added), migratedBy(added)); len(places) != 0 {
		t.Fatalf("B's replays: an image identical to B's migrated one, an added defaulted column included, must pass: %v", places)
	}
	for name, c := range map[string]struct{ at, value string }{
		"a changed stored answer":         {"request_keys.response", `"\\x7b22636f6465223a224e4f545f52454d4f5641424c46227d0a"`},
		"a changed header":                {"request_keys.headers", `{"Content-Type": ["application/json"], "Vary": ["Accept-Encoding"]}`},
		"a changed recovery point":        {"request_keys.recovery", `{"message": "m-1"}`},
		"a changed request_key_steps row": {"request_key_steps[0]", `{"id": 1, "entry": {"kind": "refused"}, "moved": {"to": "m-1"}}`},
	} {
		places := r4NotRemovableImageDiff(migratedBy(added), with(migratedBy(added), c.at, c.value))
		if want := (r4NotRemovablePlace{key: key, at: c.at}); !slices.Equal(places, []r4NotRemovablePlace{want}) {
			t.Errorf("B's replays: %s: places %v, want only %v", name, places, want)
		}
		for _, place := range places {
			if got, want := place.String(), "key "+digest+": "+c.at; got != want {
				t.Errorf("B's replays: %s: named %q, want %q", name, got, want)
			}
		}
	}

	effects, failures := r4NotRemovableMigrationEffects(seeded(), migratedBy(added, elsewhere), migration)
	if want := []string{"key " + digest + ": request_keys.state written by migration " + addedName}; len(failures) != 0 || !slices.Equal(effects, want) {
		t.Errorf("B's migrations: a column a named migration adds with a default must be an effect: effects %q failures %q, want effects %q", effects, failures, want)
	}
	noValue("an added defaulted column", effects)
	for name, c := range map[string]struct {
		migrated r4NotRemovableKeyImage
		want     string
	}{
		"an added column no applied migration writes": {migratedBy(elsewhere), "key " + digest + ": request_keys.state differs from the row W wrote, and no migration B applied writes it"},
		"a changed stored answer no applied migration writes": {
			with(migratedBy(added), "request_keys.response", `"\\x7b7d0a"`),
			"key " + digest + ": request_keys.response differs from the row W wrote, and no migration B applied writes it",
		},
		"an applied migration this tree cannot read": {migratedBy(added, 30000000000000), "migration 30000000000000 that B applied cannot be read: no migration 30000000000000"},
	} {
		_, failures := r4NotRemovableMigrationEffects(seeded(), c.migrated, migration)
		if !slices.Contains(failures, c.want) {
			t.Errorf("B's migrations: %s: failures %q, want %q among them", name, failures, c.want)
		}
		noValue(name, failures)
	}
}

// TestIdentifierNotRemovableComparesWWithB holds what a not-removable step compares the head's
// answer with. In complete mode W's answer is compared with B's and B's with the head's, each side's
// issue and document bound: W, B and a head that each remove from their own document compare equal,
// a W answer one byte off or naming a document no binding pairs fails W-to-B, and a head that shows
// a lone-CR topic as B does fails B-to-H. In production mode, which runs no B, W's answer is the
// head's left side under the same views. The head's unfilled successor Link on the v1 issue route
// passes only beside D08's view of it.
func TestIdentifierNotRemovableComparesWWithB(t *testing.T) {
	t.Parallel()
	const (
		caseID = "r4/refusal/not-removable/fresh/lone-cr/v1-doc"
		sid    = "r4-d26-fr-lone-cr"
		topic  = "notifications.dispatch.>.NOTREMAA\rNOTREMBB"
	)
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	answer := func(role string, at time.Duration, link, shown string) r4Observation {
		win := identifierTimeWindow{Start: start.Add(at), End: start.Add(at + 2*time.Second)}
		body, err := json.Marshal(map[string]string{
			"code":  "NOT_REMOVABLE",
			"error": "session is subscribed only via a broader topic (" + shown + "); removing it would affect every other issue and document",
		})
		if err != nil {
			t.Fatal(err)
		}
		return r4Observation{Role: role, Window: win, Answers: map[string]identifierObservedAnswer{"ans": {
			Method: http.MethodDelete, Status: http.StatusConflict, Window: win, Body: append(body, '\n'),
			Header: http.Header{"Content-Type": {"application/json"}, "Link": {link}},
		}}}
	}
	w := r4NotRemovableSide{role: "W", issue: "IDRF-3", doc: "0195d1a0-3242-7000-8000-0000000000a1"}
	b := r4NotRemovableSide{role: "B", issue: "IDRF-5", doc: "0195d1a0-3242-7000-8000-0000000000b1"}
	hd := r4NotRemovableSide{role: "H", issue: "IDRF-5", doc: "0195d1a0-3242-7000-8000-0000000000c1"}
	removal := func(s r4NotRemovableSide, at time.Duration, shown string) r4Observation {
		return answer(s.role, at, "</api/v2/artifacts/"+s.doc+"/subscribers/"+sid+`>; rel="successor-version"`, shown)
	}
	offByOne := strings.Replace(topic, "NOTREMAA", "NOTREMAB", 1)
	wObs, bObs, hObs := removal(w, 0, topic), removal(b, time.Minute, topic), removal(hd, 2*time.Minute, r4NativeLoneCRWords)
	compare := func(complete bool, wSide *r4Observation, left, head r4Observation, wb, bh r4ComparisonConfig) []string {
		beside, base := r4NotRemovableBeside(complete, wSide, left)
		return r4CompareWithHead(beside, base, head, r4WToBForCase(caseID, wb), bh).failures(caseID)
	}
	toB := func() r4ComparisonConfig { return r4ComparisonConfig{IDBinder: r4NotRemovableBinder(t, w, b)} }
	toHead := func(left r4NotRemovableSide, l r4Observation) r4ComparisonConfig {
		return r4NotRemovableHeadConfig(r4NotRemovableBinder(t, left, hd), l, hObs, topic)
	}

	if failures := compare(true, &wObs, bObs, hObs, toB(), toHead(b, bObs)); len(failures) != 0 {
		t.Fatalf("complete mode: W, B and a head that each remove from their own document must compare equal: %v", failures)
	}
	for name, wrong := range map[string]r4Observation{
		"one-byte-off":     removal(w, 0, offByOne),
		"another-document": answer("W", 0, "</api/v2/artifacts/0195d1a0-3242-7000-8000-0000000000a2/subscribers/"+sid+`>; rel="successor-version"`, topic),
	} {
		if failures := compare(true, &wrong, bObs, hObs, toB(), toHead(b, bObs)); !r4NotRemovableFailedAt(failures, "W-to-B") {
			t.Errorf("complete mode: a W answer %s must fail W-to-B: %v", name, failures)
		}
	}
	if failures := compare(true, &wObs, bObs, removal(hd, 2*time.Minute, topic), toB(), toHead(b, bObs)); !r4NotRemovableFailedAt(failures, "B-to-H") {
		t.Errorf("complete mode: a head that shows the lone-CR topic as B does must fail B-to-H: %v", failures)
	}

	if failures := compare(false, nil, wObs, hObs, r4ComparisonConfig{}, toHead(w, wObs)); len(failures) != 0 {
		t.Fatalf("production mode: W and a head that each remove from their own document must compare equal: %v", failures)
	}
	if failures := compare(false, nil, removal(w, 0, offByOne), hObs, r4ComparisonConfig{}, toHead(w, wObs)); len(failures) == 0 {
		t.Error("production mode: a W answer one byte off must fail its comparison with the head")
	}

	const key = "NRV1KEYAA\rNRV1KEYBB"
	keyTopic := "notifications.dispatch.issue." + key + ".*"
	filled := "</api/v2/issues/" + url.PathEscape(key) + `/subscribers/r4-d26-v1key-sid>; rel="successor-version"`
	bKey, hKey := answer("B", time.Minute, filled, keyTopic), answer("H", 2*time.Minute, r4NotRemovableUnfilledLink, r4NativeLoneCRWords)
	unfilled := r4PermittedTransform{RuleID: "D08", Location: r4HeaderLocation("ans", "Link"), Kind: r4TransformUnfilledSuccessorLink, Expected: r4NotRemovableUnfilledLink}
	if res := compareR4BToH(bKey, hKey, r4NotRemovableHeadConfig(newIdentifierIDBinder(), bKey, hKey, keyTopic, unfilled)); !res.Equal {
		t.Errorf("the head's unfilled Link and topic words must compare equal beside D08 and D26: %v", res.Differences)
	}
	if res := compareR4BToH(bKey, hKey, r4NotRemovableHeadConfig(newIdentifierIDBinder(), bKey, hKey, keyTopic)); res.Equal {
		t.Error("the head's unfilled Link must fail without D08's view of it")
	}
}

// TestIdentifierNotRemovableRegistrationBindsEachSidesOwnListener holds the comparison of two
// native registrations: answers that differ only by each side's own listener's machine id, its own
// stream's identity, an update time inside its own window and a consumer start its own stream
// allowed compare equal, and differ without those bindings; a machine id naming the other side's
// listener, the other side's stream identity, a time outside its own window, a start its stream did
// not allow and a topic one byte off each fail. In complete mode W's registration is compared with
// B's, so a W registration one byte off fails W-to-B.
func TestIdentifierNotRemovableRegistrationBindsEachSidesOwnListener(t *testing.T) {
	t.Parallel()
	const (
		caseID = "r4/refusal/not-removable/registration"
		topic  = "notifications.dispatch.>.NOTREMAA\rNOTREMBB"
	)
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	side := func(role string, at time.Duration, starts [2]int64) r4NotRemovableRegistration {
		win := identifierTimeWindow{Start: start.Add(at), End: start.Add(at + 2*time.Second)}
		return r4NotRemovableRegistration{obs: r4Observation{Role: role, Window: win}, machine: "idref-" + strings.ToLower(role), stream: "stream-" + role, starts: starts}
	}
	answered := func(r r4NotRemovableRegistration, machine, stream, topic string, updated time.Time, consumer int64) r4NotRemovableRegistration {
		body, err := json.Marshal(map[string]any{
			"session_id": r4NotRemovableRegSession, "machine_id": machine, "dir": "/work/r4-" + r4NotRemovableRegSession,
			"topics": []string{topic}, "updated_at": updated.UnixMilli(),
			"delivery": map[string]any{"mode": "consumer", "subject": "notifications.deliver." + r4NotRemovableRegSession, "stream_id": stream, "gap": false, "consumer_start": consumer},
		})
		if err != nil {
			t.Fatal(err)
		}
		r.obs.Answers = map[string]identifierObservedAnswer{"register": {
			Method: http.MethodPost, Status: http.StatusOK, Window: r.obs.Window, Body: append(body, '\n'),
			Header: http.Header{"Content-Type": {"application/json"}},
		}}
		return r
	}
	inside := func(r r4NotRemovableRegistration) time.Time { return r.obs.Window.Start.Add(time.Second) }
	w, b, hd := side("W-r4", 0, [2]int64{4, 6}), side("B", time.Minute, [2]int64{11, 11}), side("H", 2*time.Minute, [2]int64{7, 8})
	own := func(r r4NotRemovableRegistration, consumer int64) r4NotRemovableRegistration {
		return answered(r, r.machine, r.stream, topic, inside(r), consumer)
	}
	wOK, bOK, hOK := own(w, 5), own(b, 11), own(hd, 8)
	toHead := r4NotRemovableRegistrationConfig(t, b, hd)

	if res := compareR4BToH(bOK.obs, hOK.obs, toHead); !res.Equal {
		t.Fatalf("registrations that differ only by each side's own values must compare equal: %v", res.Differences)
	}
	if res := compareR4BToH(bOK.obs, hOK.obs, r4ComparisonConfig{}); res.Equal {
		t.Fatal("without the bindings, two sides' registrations must differ, so the bindings control nothing")
	}
	for name, wrong := range map[string]r4NotRemovableRegistration{
		"a machine id naming the other side's listener": answered(hd, b.machine, hd.stream, topic, inside(hd), 8),
		"the other side's stream identity":              answered(hd, hd.machine, b.stream, topic, inside(hd), 8),
		"an update time outside its own window":         answered(hd, hd.machine, hd.stream, topic, hd.obs.Window.End.Add(time.Second), 8),
		"a start its own stream did not allow":          answered(hd, hd.machine, hd.stream, topic, inside(hd), 9),
		"a topic one byte off":                          answered(hd, hd.machine, hd.stream, strings.Replace(topic, "NOTREMAA", "NOTREMAB", 1), inside(hd), 8),
	} {
		if res := compareR4BToH(bOK.obs, wrong.obs, toHead); res.Equal {
			t.Errorf("a head registration with %s compared equal", name)
		}
	}

	toB := r4NotRemovableRegistrationConfig(t, w, b)
	if failures := r4CompareWithHead(&wOK.obs, &bOK.obs, hOK.obs, r4WToBForCase(caseID, toB), toHead).failures(caseID); len(failures) != 0 {
		t.Fatalf("complete mode: W, B and the head registering each through its own listener must compare equal: %v", failures)
	}
	wOff := answered(w, w.machine, w.stream, strings.Replace(topic, "NOTREMBB", "NOTREMBC", 1), inside(w), 5)
	if failures := r4CompareWithHead(&wOff.obs, &bOK.obs, hOK.obs, r4WToBForCase(caseID, toB), toHead).failures(caseID); !r4NotRemovableFailedAt(failures, "W-to-B") {
		t.Errorf("complete mode: a W registration one byte off must fail W-to-B: %v", failures)
	}
}

// TestIdentifierNotRemovableReplaysCompareAsRepeatsOfTheirKeys holds the comparison of repeats of a
// kept NOT_REMOVABLE refusal under the list case of each repeat: W's and B's repeats of the key W
// stored, and of the key each side stored, compare equal, and a W repeat one byte off fails W-to-B.
// B's and the head's repeats compare equal where the head shows the lone-CR topic in D26's words,
// and fail B-to-H where the head shows it as B does or answers without Idempotency-Replayed.
func TestIdentifierNotRemovableReplaysCompareAsRepeatsOfTheirKeys(t *testing.T) {
	t.Parallel()
	const (
		caseID = "r4/refusal/not-removable/stored-replay/W/lone-cr/v2-issue/nopref/replay-nopref"
		key    = "r4-d26-w-lone-cr-v2-issue-nopref"
		topic  = "notifications.dispatch.>.NOTREMAA\rNOTREMBB"
	)
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	repeat := func(role string, at time.Duration, shown string, replayed bool) r4Observation {
		win := identifierTimeWindow{Start: start.Add(at), End: start.Add(at + 2*time.Second)}
		body, err := json.Marshal(map[string]string{
			"code":  "NOT_REMOVABLE",
			"error": "session is subscribed only via a broader topic (" + shown + "); removing it would affect every other issue and document",
		})
		if err != nil {
			t.Fatal(err)
		}
		header := http.Header{"Content-Type": {"application/json"}, "Idempotency-Key": {key}}
		if replayed {
			header.Set("Idempotency-Replayed", "?1")
		}
		return r4Observation{Role: role, Window: win, Answers: map[string]identifierObservedAnswer{"ans": {
			Method: http.MethodDelete, Status: http.StatusConflict, Window: win, Body: append(body, '\n'), Header: header,
		}}}
	}
	w, b, hd := repeat("W", 0, topic, true), repeat("B", time.Minute, topic, true), repeat("H", 2*time.Minute, r4NativeLoneCRWords, true)
	compare := func(origin identifierWToBReplay, w r4Observation, h r4Observation) []string {
		wb := r4WToBForCase(caseID, r4WToBReplay(r4ComparisonConfig{}, "ans", origin, origin))
		return r4CompareWithHead(&w, &b, h, wb, r4NotRemovableHeadConfig(newIdentifierIDBinder(), b, h, topic)).failures(caseID)
	}
	for _, origin := range []identifierWToBReplay{wtobReplayWCreated, wtobReplayBCreated} {
		if failures := compare(origin, w, hd); len(failures) != 0 {
			t.Fatalf("%v repeats: W's, B's and the head's repeats of the kept refusal must compare equal: %v", origin, failures)
		}
		if failures := compare(origin, repeat("W", 0, strings.Replace(topic, "NOTREMAA", "NOTREMAB", 1), true), hd); !r4NotRemovableFailedAt(failures, "W-to-B") {
			t.Errorf("%v repeats: a W repeat one byte off must fail W-to-B: %v", origin, failures)
		}
	}
	for name, wrong := range map[string]r4Observation{
		"the lone-CR topic shown as B shows it": repeat("H", 2*time.Minute, topic, true),
		"no Idempotency-Replayed":               repeat("H", 2*time.Minute, r4NativeLoneCRWords, false),
	} {
		if failures := compare(wtobReplayWCreated, w, wrong); !r4NotRemovableFailedAt(failures, "B-to-H") {
			t.Errorf("a head repeat with %s must fail B-to-H: %v", name, failures)
		}
	}
}

func r4NativeCaseClaimHolderIDAllRoutes(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok   = "CLMHOLDAA"
		rightTok  = "CLMHOLDBB"
		holderCR  = leftTok + "\r" + rightTok
		originCR  = "CLMORIGAA\rCLMORIGBB"
		contender = "r4-d25-contender"
		holderOne = "r4-d25-one"
		holderTwo = "r4-d25-two"
	)

	raw := r4ExpectsRaw(h)
	seedHolderSQL := func(t *testing.T, s *identifierRoleStack, issueKey, holderID, originTitle string) {
		t.Helper()
		actor := map[string]any{"kind": "session", "id": holderID}
		if originTitle != "" {
			actor["origin"] = map[string]any{"session_title": originTitle}
		}
		raw, _ := json.Marshal(actor)
		if _, err := s.Pool.Exec(context.Background(),
			`UPDATE issues SET claimed_by = $1::jsonb, claimed_at = now() WHERE key = $2`, string(raw), issueKey); err != nil {
			t.Fatalf("%s seed claim holder SQL: %v", s.Role, err)
		}
	}

	var raceObserved identifierObservedAnswer
	var raceLog r4OutputsRequestLog
	runContendedRace := func(t *testing.T, eph *r4NativeEphemeralStack, issueKey, finalHolder, finalOrigin, idem, pref string) (httpAnswer, []string) {
		t.Helper()
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE issues SET claimed_by = NULL, claimed_at = NULL WHERE key = $1`, issueKey); err != nil {
			t.Fatalf("%s clear claim: %v", eph.Stack.Role, err)
		}
		seedHolderSQL(t, eph.Stack, issueKey, holderOne, "")
		var mu sync.Mutex
		hits := 0
		g1In, g1Out := make(chan struct{}), make(chan struct{})
		g2In, g2Out := make(chan struct{}), make(chan struct{})
		eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") {
				mu.Lock()
				hits++
				n := hits
				mu.Unlock()
				if n == 1 {
					close(g1In)
					<-g1Out
				} else if n == 2 {
					close(g2In)
					<-g2Out
				}
			}
			return false
		})
		defer eph.ListenerProxy.SetIntercept(nil)

		reqBody, _ := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": contender}})
		hdr := http.Header{}
		if pref != "" {
			hdr.Set("Prefer", pref)
		}
		type result struct {
			ans  httpAnswer
			obs  identifierObservedAnswer
			logs []string
		}
		done := make(chan result, 1)
		req := identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v2/issues/" + issueKey + "/claim", Body: string(reqBody),
			Headers: hdr, Credential: credSharedAgent, IdempotencyKey: idem,
			UserAgent: h.nextUserAgent("d25-contend-" + eph.Stack.Role + "-" + idem),
		}
		// The window opens and closes on the test's goroutine: the seeds the race moves the holder
		// with land inside it, as they do on every side.
		window := beginR4Window(t, eph.Stack.Pool, eph.Stack.Role+" contended claim")
		go func() {
			ans, te, win, logs, clocks := eph.Stack.sendBuiltWitnessed(t, req)
			obs := r4NativeObservedFromAnswer(req.Method, ans, te, win, eph.Stack.Health.Commit)
			obs.Clocks, obs.BuiltCommit, obs.Sent = clocks, eph.Stack.Input.DispatchCommit, eph.Stack.sentRequest(req, "/api/v2/issues/{key}/claim")
			done <- result{ans: ans, obs: obs, logs: logs}
		}()

		select {
		case <-g1In:
		case <-time.After(15 * time.Second):
			close(g1Out)
			close(g2Out)
			t.Fatalf("%s contended race: timed out waiting for lookup #1", eph.Stack.Role)
		}
		seedHolderSQL(t, eph.Stack, issueKey, holderTwo, "")
		close(g1Out)

		select {
		case <-g2In:
		case <-time.After(15 * time.Second):
			close(g2Out)
			t.Fatalf("%s contended race: timed out waiting for lookup #2", eph.Stack.Role)
		}
		seedHolderSQL(t, eph.Stack, issueKey, finalHolder, finalOrigin)
		close(g2Out)

		res := <-done
		res.obs.RequestEffects = window.end(t)
		raceObserved = res.obs
		raceLog = r4OutputsRequestLogOf(t, eph.Stack.Role, req, res.ans, res.obs.Window, res.logs)
		if res.ans.status != http.StatusConflict {
			t.Fatalf("%s contended race (%s) status=%d, want 409 CLAIM_CONTENDED", eph.Stack.Role, idem, res.ans.status)
		}
		return res.ans, res.logs
	}

	t.Run("fresh-and-unreachable", func(t *testing.T) {
		type freshLogs struct {
			issue string
			logs  map[string]r4OutputsRequestLog
		}
		runFresh := func(role string, input identifierRoleInput) (httpAnswer, []string, r4Observation, freshLogs) {
			eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:  role + "-d25-fresh",
				Input: input,
				Rig:   h.Rig,
			})
			defer eph.stop(t)
			for _, id := range []string{holderOne, holderTwo, contender} {
				r4NativeRegisterSession(t, eph.Stack, id, map[string]any{"title": id})
			}
			issueKey := r4NativeCreateIssue(t, eph.Stack, "D25 fresh")
			ans, logs := runContendedRace(t, eph, issueKey, holderCR, originCR, "r4-d25-fresh-key", "")
			var storedResponse []byte
			var keyJSON []byte
			if err := eph.Stack.Pool.QueryRow(context.Background(), `
				SELECT response, to_jsonb(k) || jsonb_build_object('response', convert_from(response, 'UTF8')::jsonb)
				FROM request_keys k WHERE idempotency_key = 'r4-d25-fresh-key'
			`).Scan(&storedResponse, &keyJSON); err != nil {
				t.Fatalf("%s read native fresh contention key: %v", role, err)
			}
			if !bytes.Equal(storedResponse, ans.body) {
				t.Errorf("%s fresh contention stored response bytes differ from native answer", role)
			}
			keyRow := map[string]any{}
			if err := json.Unmarshal(keyJSON, &keyRow); err != nil {
				t.Fatalf("%s decode fresh contention key row: %v", role, err)
			}
			var claimJSON []byte
			if err := eph.Stack.Pool.QueryRow(context.Background(), `
				SELECT jsonb_build_object('key', key, 'claimed_by', claimed_by, 'claimed_at', claimed_at)
				FROM issues WHERE key = $1`, issueKey).Scan(&claimJSON); err != nil {
				t.Fatalf("%s read native fresh contention claim: %v", role, err)
			}
			claimRow := map[string]any{}
			if err := json.Unmarshal(claimJSON, &claimRow); err != nil {
				t.Fatalf("%s decode fresh contention claim: %v", role, err)
			}
			out := r4Observation{
				Role:    role,
				Answers: map[string]identifierObservedAnswer{"fresh": raceObserved},
				Tables: map[string][]r4TableRow{
					"request_keys": {{Key: "key=fresh", Columns: keyRow}},
					"issues":       {{Key: "issue=fresh", Columns: claimRow}},
				},
				Window: raceObserved.Window,
			}
			reqLogs := freshLogs{issue: issueKey, logs: map[string]r4OutputsRequestLog{"fresh": raceLog}}
			r4OutputsObserveRequestLogs(&out, reqLogs.logs)
			return ans, logs, out, reqLogs
		}
		// The head is compared with B, or in production mode, which runs no B, with W.
		var wObs, bObs *r4Observation
		var wLogs, bLogs, leftLogs freshLogs
		var leftRole string
		var leftAns httpAnswer
		var leftLines []string
		if identifierRunsWarning(h) {
			wAns, wLines, wo, wl := runFresh("W", h.Inputs.Warning)
			wObs, wLogs = &wo, wl
			leftRole, leftAns, leftLines, leftLogs = "W", wAns, wLines, wl
		}
		if identifierRunsBase(h) {
			bAns, bLines, bo, bl := runFresh("B", h.Inputs.Base)
			bObs, bLogs = &bo, bl
			leftRole, leftAns, leftLines, leftLogs = "B", bAns, bLines, bl
		}
		hAns, hLogs, hObs, hReqLogs := runFresh("H", h.Inputs.Head)
		code, hErr := r4NativeJSONErrorField(t, hAns.body)
		_, leftErr := r4NativeJSONErrorField(t, leftAns.body)
		if raw {
			if code != "CLAIM_CONTENDED" {
				t.Errorf("H fresh code=%q, want CLAIM_CONTENDED", code)
			}
			r4RequireRaw(t, "H fresh CLAIM_CONTENDED error", "D25", leftErr, hErr)
		} else {
			if code != "CLAIM_CONTENDED" || !strings.Contains(hErr, r4NativeLoneCRWords) {
				t.Errorf("H fresh CLAIM_CONTENDED code=%q did not replace holder ID with LoneCRWords", code)
			}
			if hErr != strings.ReplaceAll(strings.ReplaceAll(leftErr, holderCR, r4NativeLoneCRWords), originCR, r4NativeLoneCRLineFeeds(originCR)) {
				t.Errorf("H fresh CLAIM_CONTENDED error differs from %s with only holder replaced", leftRole)
			}
		}
		// project is H's diagnostic of a left one: the holder ID as the whole-identifier words and
		// the origin title with its lone CRs written as LF.
		project := func(l string) (string, error) {
			want := strings.ReplaceAll(strings.ReplaceAll(l, holderCR, r4NativeLoneCRWords), originCR, r4NativeLoneCRLineFeeds(originCR))
			if want == l {
				return "", fmt.Errorf("fresh contention diagnostic holds neither its holder ID nor its title")
			}
			return want, nil
		}
		errorView := func(lv, rv any) error {
			l, lok := lv.(string)
			r, rok := rv.(string)
			want, err := project(l)
			if !lok || !rok || err != nil || r != want {
				return fmt.Errorf("fresh contention diagnostic differs outside its holder-ID and title components")
			}
			return nil
		}
		config := func(protect bool) r4ComparisonConfig {
			fresh := identifierComparisonConfig{
				TimestampPaths: map[string]identifierTimestampBinding{"$.claim.at": {SourceColumn: "issues.claimed_at"}},
			}
			cfg := r4ComparisonConfig{
				TableTimestamps: map[string]identifierTimestampBinding{
					"request_keys.created_at":        {SourceColumn: "request_keys.created_at"},
					"request_keys.response.claim.at": {SourceColumn: "issues.claimed_at"},
					"issues.claimed_at":              {SourceColumn: "issues.claimed_at"},
				},
			}
			if protect {
				fresh.R4Permissions = []identifierR4Permission{{RuleID: "D25", Path: "$.error", Check: errorView}}
				cfg.TablePermissions = []r4TablePermission{{
					RuleID: "D25", Location: r4TableLocation("request_keys", "key=fresh", "response.error"), Check: errorView,
				}}
			}
			cfg.AnswerConfigs = map[string]identifierComparisonConfig{"fresh": fresh}
			return cfg
		}
		var wb r4ComparisonConfig
		if bObs != nil {
			if wObs != nil {
				wb = config(false)
				wb.IDBinder = newIdentifierIDBinder()
				_ = wb.IDBinder.BindPair(wLogs.issue, bLogs.issue, "issues.key")
				r4OutputsRequestLogConfig(&wb, wLogs.logs, bLogs.logs, false)
			}
		} else {
			r4OutputsRequireRequestLog(t, "H refusal/claim-holder-id/fresh", hReqLogs.logs["fresh"])
		}
		var left r4Observation
		if wObs != nil {
			left = *wObs
		}
		if bObs != nil {
			left = *bObs
		}
		bh := config(true)
		r4PermitStoredErrors(&bh, left, hObs, "fresh", "D25", project)
		bh.IDBinder = newIdentifierIDBinder()
		_ = bh.IDBinder.BindPair(leftLogs.issue, hReqLogs.issue, "issues.key")
		r4OutputsRequestLogConfig(&bh, leftLogs.logs, hReqLogs.logs, true)
		r4NativeAssertHead(t, raw, "r4/refusal/claim-holder-id/fresh", wObs, bObs, hObs, wb, bh)
		r4OutputsLogControls(t, "r4/refusal/claim-holder-id/fresh", leftLogs.logs, hReqLogs.logs, bh.IDBinder)
		r4NativeAssertShown(t, raw, "r4/refusal/claim-holder-id/fresh", "D25",
			r4NativeShown{body: leftAns.body, header: leftAns.header, lines: leftLines},
			r4NativeShown{body: hAns.body, header: hAns.header, lines: hLogs},
			[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}},
			[]identifierStructuredException{{JSONPath: "$.claim.actor.id", CallerReadSHA: sha256HexString(holderCR)}})

		// A transport outage must not be mistaken for the nil-Envoy API-host branch.
		type unreachableAnswer struct {
			ans  httpAnswer
			logs []string
		}
		runUnreachable := func(role string, input identifierRoleInput) map[string]unreachableAnswer {
			noEnvoyDB := storetest.Empty(t)
			eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:        role + "-d25-unreach-prod",
				Input:       input,
				Rig:         h.Rig,
				DatabaseURL: noEnvoyDB,
				NoListener:  true,
			})
			defer eph.stop(t)
			uIssue := r4NativeCreateIssue(t, eph.Stack, "D25 unreachable "+role)
			seedHolderSQL(t, eph.Stack, uIssue, holderCR, originCR)
			contenderBody, _ := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": contender}})
			out := map[string]unreachableAnswer{}
			for _, rt := range []struct{ name, method, path, idem string }{
				{"v1-post", http.MethodPost, "/api/v1/issues/" + uIssue + "/claim", ""},
				{"v1-delete", http.MethodDelete, "/api/v1/issues/" + uIssue + "/claim", ""},
				{"v2-put", http.MethodPut, "/api/v2/issues/" + uIssue + "/claim", "r4-d25-unreach-put"},
				{"v2-delete", http.MethodDelete, "/api/v2/issues/" + uIssue + "/claim", "r4-d25-unreach-del"},
			} {
				req := identifierBuiltRequest{
					Method: rt.method, Path: rt.path, Body: string(contenderBody),
					Credential: credSharedAgent, IdempotencyKey: rt.idem,
					UserAgent: h.nextUserAgent("d25-unreach-" + rt.name),
				}
				window := beginR4Window(t, eph.Stack.Pool, role+" unreachable claim")
				ans, win, logs := eph.Stack.sendBuilt(t, req)
				// The unreachable listener's 503 is refused on every build, so a keyed route may keep it.
				r4RequireOwnWrites(t, role+" refusal/claim-holder-id/unreachable/"+rt.name, eph.Stack, req, ans, window.end(t), true)
				// No other build's request is compared with this one: its line binds to its own request.
				r4OutputsRequireRequestLog(t, role+" refusal/claim-holder-id/unreachable/"+rt.name, r4OutputsRequestLogOf(t, role, req, ans, win, logs))
				if ans.status != http.StatusServiceUnavailable {
					t.Errorf("%s unreachable %s status=%d, want 503 ENVOY_UNAVAILABLE", role, rt.name, ans.status)
				}
				out[rt.name] = unreachableAnswer{ans: ans, logs: logs}
			}
			return out
		}
		// The enforcement build's answers are held to the protection alone; the rehearsal holds the
		// head's to B's own answers to the same requests.
		var bUnreach map[string]unreachableAnswer
		if raw {
			bUnreach = runUnreachable("B", h.Inputs.Base)
		}
		hUnreach := runUnreachable("H", h.Inputs.Head)
		for _, name := range slices.Sorted(maps.Keys(hUnreach)) {
			hu, bu := hUnreach[name], bUnreach[name]
			if raw {
				r4NativeRequireRawError(t, "H unreachable "+name+" error", "D25", bu.ans.body, hu.ans.body)
			} else if _, errMsg := r4NativeJSONErrorField(t, hu.ans.body); !strings.Contains(errMsg, r4NativeLoneCRWords) {
				t.Errorf("H unreachable %s did not protect lone-CR holder ID with LoneCRWords", name)
			}
			r4NativeAssertShown(t, raw, "r4/refusal/claim-holder-id/unreachable/"+name, "D25",
				r4NativeShown{body: bu.ans.body, header: bu.ans.header, lines: bu.logs},
				r4NativeShown{body: hu.ans.body, header: hu.ans.header, lines: hu.logs},
				[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}}, nil)
		}
	})

	runStoredClaimReplay := func(t *testing.T, seederRole string, seederInput identifierRoleInput) {
		t.Helper()
		dbURL := storetest.Empty(t)
		sEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:        seederRole + "-d25",
			Input:       seederInput,
			Rig:         h.Rig,
			DatabaseURL: dbURL,
		})
		for _, id := range []string{holderOne, holderTwo, contender} {
			r4NativeRegisterSession(t, sEph.Stack, id, map[string]any{"title": id})
		}
		issueKey := r4NativeCreateIssue(t, sEph.Stack, "D25 "+seederRole+" contended")

		type storedCase struct {
			name       string
			holder     string
			origin     string
			key        string
			storedBody []byte
			hasLoneCR  bool
		}
		seeds := []struct {
			name, holder, origin, pref string
			hasLoneCR                  bool
		}{
			{"cr-nopref", holderCR, originCR, "", true},
			{"cr-pref", holderCR, originCR, r4NativePreferRecip, true},
			{"ordinary", "CLMORDAA-clean-CLMORDBB", "", "", false},
			{"mixed", "CLMMXAA\rCLMMXMID\r\nCLMMXBB", "", "", true},
			{"lf", "CLMLFAA\nCLMLFBB", "", "", false},
			{"crlf", "CLMCLAA\r\nCLMCLBB", "", "", false},
			{"literal", `CLMBSAA\rCLMBSBB`, "", "", false},
		}
		var saved []storedCase
		for _, sc := range seeds {
			idem := "r4-d25-" + strings.ToLower(seederRole) + "-" + sc.name
			ans, _ := runContendedRace(t, sEph, issueKey, sc.holder, sc.origin, idem, sc.pref)
			saved = append(saved, storedCase{
				name:       seederRole + "/" + sc.name,
				holder:     sc.holder,
				origin:     sc.origin,
				key:        idem,
				storedBody: bytes.Clone(ans.body),
				hasLoneCR:  sc.hasLoneCR,
			})
		}
		contenderBody, _ := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": contender}})
		prefs := []struct{ label, hdr string }{{"nopref", ""}, {"pref", r4NativePreferRecip}}
		replayReq := func(role string, sc storedCase, label, prefer string) identifierBuiltRequest {
			hdr := http.Header{}
			if prefer != "" {
				hdr.Set("Prefer", prefer)
			}
			return identifierBuiltRequest{
				Method: http.MethodPut, Path: "/api/v2/issues/" + issueKey + "/claim", Body: string(contenderBody),
				Headers: hdr, Credential: credSharedAgent, IdempotencyKey: sc.key,
				UserAgent: h.nextUserAgent("d25-" + strings.ToLower(role) + "-rep-" + sc.key + "-" + label),
			}
		}
		// The rehearsal holds the head's replay of each lone-CR key to the seeder's own replay of it,
		// made before the head serves the database.
		type seederReplay struct {
			ans  httpAnswer
			logs []string
		}
		seederReplays := map[string]seederReplay{}
		if raw {
			for _, sc := range saved {
				if !sc.hasLoneCR {
					continue
				}
				for _, pref := range prefs {
					ans, _, logs := sEph.Stack.sendBuilt(t, replayReq(seederRole, sc, pref.label, pref.hdr))
					seederReplays[sc.name+"/"+pref.label] = seederReplay{ans: ans, logs: logs}
				}
			}
		}
		sEph.stop(t)

		hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            "H-d25-from-" + seederRole,
			Input:           h.Inputs.Head,
			Rig:             h.Rig,
			DatabaseURL:     dbURL,
			NoListener:      true,
			SkipSeedProject: true,
		})
		defer hUp.stop(t)

		for _, sc := range saved {
			beforeKey := r4NativeRequestKeyDigest(t, hUp.Stack, sc.key)
			for _, pref := range prefs {
				if !sc.hasLoneCR && pref.label == "pref" {
					continue
				}
				req := replayReq("H", sc, pref.label, pref.hdr)
				window := beginR4Window(t, hUp.Stack.Pool, "H claim replay")
				ans, win, logs := hUp.Stack.sendBuilt(t, req)
				// A replay of a stored refusal stores nothing.
				r4RequireOwnWrites(t, "H replay "+sc.name+"/"+pref.label, hUp.Stack, req, ans, window.end(t), false)
				// No other build replays this stored key: H's line binds to its own request.
				r4OutputsRequireRequestLog(t, "H replay "+sc.name+"/"+pref.label, r4OutputsRequestLogOf(t, "H", req, ans, win, logs))
				if ans.status != http.StatusConflict || ans.header.Get("Idempotency-Key") != sc.key || ans.header.Get("Idempotency-Replayed") != "?1" {
					t.Errorf("H replay %s/%s status=%d key=%q replayed=%q",
						sc.name, pref.label, ans.status, ans.header.Get("Idempotency-Key"), ans.header.Get("Idempotency-Replayed"))
				}
				caseID := "r4/refusal/claim-holder-id/replay/" + sc.name + "/" + pref.label
				tokens := r4NativeLoneCRTokens("holder_session_id", sc.holder)
				exceptions := []identifierStructuredException{{JSONPath: "$.claim.actor.id", CallerReadSHA: sha256HexString(sc.holder)}}
				switch {
				case sc.hasLoneCR && raw:
					code, errMsg := r4NativeJSONErrorField(t, ans.body)
					_, storedErr := r4NativeJSONErrorField(t, sc.storedBody)
					if code != "CLAIM_CONTENDED" {
						t.Errorf("H replay %s/%s code=%q, want CLAIM_CONTENDED", sc.name, pref.label, code)
					}
					r4RequireRaw(t, "H replay "+sc.name+"/"+pref.label+" error", "D25", storedErr, errMsg)
					seeded := seederReplays[sc.name+"/"+pref.label]
					r4NativeAssertShown(t, raw, caseID, "D25",
						r4NativeShown{body: seeded.ans.body, header: seeded.ans.header, lines: seeded.logs},
						r4NativeShown{body: ans.body, header: ans.header, lines: logs}, tokens, exceptions)
				case sc.hasLoneCR:
					code, errMsg := r4NativeJSONErrorField(t, ans.body)
					_, storedErr := r4NativeJSONErrorField(t, sc.storedBody)
					if code != "CLAIM_CONTENDED" || errMsg != strings.ReplaceAll(storedErr, sc.holder, r4NativeLoneCRWords) {
						t.Errorf("H replay %s/%s error did not match stored answer with only holder replaced", sc.name, pref.label)
					}
					r4NativeAssertNoLeakOnH(t, caseID, ans.body, ans.header, logs, tokens, exceptions)
				case !bytes.Equal(ans.body, sc.storedBody):
					t.Errorf("H replay control %s/%s altered stored non-lone-CR body bytes", sc.name, pref.label)
				}
			}
			if afterKey := r4NativeRequestKeyDigest(t, hUp.Stack, sc.key); afterKey != beforeKey {
				t.Errorf("H replay %s mutated stored request_keys row", sc.name)
			}
		}
	}
	if identifierRunsWarning(h) {
		t.Run("stored-replay/from-W", func(t *testing.T) { runStoredClaimReplay(t, "W", h.Inputs.Warning) })
	}
	if identifierRunsBase(h) {
		t.Run("stored-replay/from-B", func(t *testing.T) { runStoredClaimReplay(t, "B", h.Inputs.Base) })
	}
}

func r4NativeCaseOutputsNoRoute(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)
	for _, form := range r4NativeOutputForms("NRCTRL", "NOROUTEAA\rNOROUTEBB") {
		t.Run(form.name, func(t *testing.T) {
			rawPath := "/api/v1/nonexistent/" + form.value
			req := identifierBuiltRequest{
				Method: http.MethodGet, Path: "/api/v1/nonexistent/" + url.PathEscape(form.value),
				Credential: credPersonalPerson, UserAgent: "r4-d13-no-route-" + form.name,
			}
			observe := func(s *identifierRoleStack) (httpAnswer, r4Observation, []string, map[string]r4OutputsRequestLog) {
				// The path is on no route, so its request names no pattern.
				ans, obs, logs, log := r4OutputsSendLogged(t, s, req, "")
				if ans.status != http.StatusNotFound {
					t.Fatalf("%s no-route status=%d, want 404", s.Role, ans.status)
				}
				out := r4Observation{Role: s.Role, Answers: map[string]identifierObservedAnswer{"no_route": obs}}
				reqLogs := map[string]r4OutputsRequestLog{"no_route": log}
				r4OutputsObserveRequestLogs(&out, reqLogs)
				return ans, out, logs, reqLogs
			}
			var wObs, bObs *r4Observation
			var wLogs, bLogs map[string]r4OutputsRequestLog
			if warn != nil {
				_, o, _, l := observe(warn)
				wObs, wLogs = &o, l
			}
			var bAns httpAnswer
			var bLines []string
			if base != nil {
				var o r4Observation
				bAns, o, bLines, bLogs = observe(base)
				bObs = &o
			}
			hAns, hObs, hLogs, hReqLogs := observe(head)
			_, errMsg := r4NativeJSONErrorField(t, hAns.body)
			want := "no route for GET " + rawPath
			var cfg r4ComparisonConfig
			if form.hasLoneCR {
				want = "no route for GET " + r4NativeLoneCRPathWords
				cfg.AnswerConfigs = map[string]identifierComparisonConfig{
					"no_route": {R4Permissions: []identifierR4Permission{
						r4NativeAnySlotPerm("D13", "$.error", rawPath, r4NativeLoneCRPathWords),
					}},
				}
			}
			if raw {
				r4NativeRequireRawError(t, "H no-route/"+form.name+" error", "D13", bAns.body, hAns.body)
			} else if errMsg != want {
				t.Errorf("H no-route/%s error mismatch: got_sha=%s want_sha=%s", form.name, sha256HexString(errMsg), sha256HexString(want))
			}
			if base != nil {
				var wb r4ComparisonConfig
				if wObs != nil {
					r4OutputsRequestLogConfig(&wb, wLogs, bLogs, false)
				}
				r4OutputsRequestLogConfig(&cfg, bLogs, hReqLogs, true)
				r4NativeAssertHead(t, raw, "r4/outputs/no-route/"+form.name, wObs, bObs, hObs, wb, cfg)
				r4OutputsLogControls(t, "r4/outputs/no-route/"+form.name, bLogs, hReqLogs, cfg.IDBinder)
			} else {
				r4OutputsRequireRequestLog(t, "H no-route/"+form.name, hReqLogs["no_route"])
				r4OutputsRequestLogConfig(&cfg, wLogs, hReqLogs, true)
				r4NativeAssertHead(t, raw, "r4/outputs/no-route/"+form.name, wObs, nil, hObs, r4WToBLoneCR(r4ComparisonConfig{}, req), cfg)
				r4OutputsLogControls(t, "r4/outputs/no-route/"+form.name, wLogs, hReqLogs, cfg.IDBinder)
			}
			if form.hasLoneCR {
				r4NativeAssertShown(t, raw, "r4/outputs/no-route/"+form.name, "D13",
					r4NativeShown{body: bAns.body, header: bAns.header, lines: bLines},
					r4NativeShown{body: hAns.body, header: hAns.header, lines: hLogs},
					r4NativeLoneCRTokens("path", form.value), nil)
			}
		})
	}
}

func r4NativeCaseOutputsSuccessorLink(t *testing.T, h *identifierRefusalsHarness) {
	hRole := h.Inputs.Head.Role
	raw := r4ExpectsRaw(h)
	createAsk := func(t *testing.T, s *identifierRoleStack) (string, identifierObservedAnswer) {
		t.Helper()
		issue := r4NativeCreateIssue(t, s, "D08 successor link")
		askBody, _ := json.Marshal(map[string]any{"question": "D08 ask?"})
		askAns, observed := r4OutputsSetupSend(t, s, "create D08 ask", http.StatusCreated, "/api/v1/issues/{key}/asks", identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issue + "/asks", Body: string(askBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d08-ask-" + s.Role),
		})
		return r4OutputsSetupID(t, s.Role, "create D08 ask", askAns), observed
	}

	const (
		wantUnfilled = `</api/v2>; rel="successor-version"; title="PUT /api/v2/asks/{id}/followers/{session_id}"`
		// parseAskID refuses an {id} that is no uuid before any build reads {session_id}
		// (api/ask_followers.go changeAskFollower at W, B and H), so every build gives this refusal.
		malformedAsk = "not-an-ask"
	)
	type sent struct {
		req identifierBuiltRequest
		ans httpAnswer
		obs r4Observation
		log map[string]r4OutputsRequestLog
	}
	follow := func(t *testing.T, role string, s *identifierRoleStack, ask, sess, label string) (sent, []string) {
		t.Helper()
		req := identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v1/asks/" + ask + "/followers/" + url.PathEscape(sess),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d08-" + label + "-" + strings.ToLower(s.Role)),
		}
		ans, observed, lines, log := r4OutputsSendLogged(t, s, req, "/api/v1/asks/{id}/followers/{session_id}")
		out := sent{req: req, ans: ans, obs: r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{"foll": observed}}, log: map[string]r4OutputsRequestLog{"foll": log}}
		r4OutputsObserveRequestLogs(&out.obs, out.log)
		return out, lines
	}
	filled := func(ask, sess string) string {
		return fmt.Sprintf(`</api/v2/asks/%s/followers/%s>; rel="successor-version"`, ask, url.PathEscape(sess))
	}
	// pair is the comparison of l's answer with r's, each to its own ask on its own stack; toHead is r
	// being the head. W-to-B, WB-1 holds the ask's creation to r4OutputsAskOpenedPrediction.
	pair := func(t *testing.T, l, r sent, lStack, rStack *identifierRoleStack, lAsk, rAsk string, perms []r4PermittedTransform, toHead bool) r4ComparisonConfig {
		t.Helper()
		binder := newIdentifierIDBinder()
		_ = binder.BindPair(lAsk, rAsk, "asks.id")
		fieldRowBindAskScope(t, lStack, rStack, lAsk, rAsk, binder)
		cfg := r4ComparisonConfig{IDBinder: binder, Permitted: perms}
		r4OutputsRequestLogConfig(&cfg, l.log, r.log, toHead)
		r4BindWindows(&cfg, l.obs, r.obs)
		r4OutputsBindAnswerValues(&cfg, l.obs, r.obs)
		if toHead {
			return cfg
		}
		return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
			c.Fixture.Predicted = map[string]identifierWToBPrediction{"setup:ask": r4OutputsAskOpenedPrediction()}
		})
	}

	for _, form := range []struct{ name, sess string }{
		{"lone-cr", "SUCLNKAA\rSUCLNKBB"},
		{"control/ordinary", "clean-follower-d08"},
		{"control/literal-backslash-r", `SUCLITAA\rSUCLITBB`},
		{"control/lf", "SUCLFAA\nSUCLFBB"},
		{"control/crlf", "SUCCLAA\r\nSUCCLBB"},
		{"control/mixed", "SUCMXAA\rSUCMXMID\r\nSUCMXBB"},
	} {
		t.Run(form.name, func(t *testing.T) {
			// Each form starts every side from an empty database with an issue and ask of its own: the
			// lone-CR form's follower, which W and B keep and H refuses, would otherwise move every
			// later form's event ids and seq on W and B, and a stack other cases wrote to numbers its
			// issues apart from the other build's.
			hEph := r4NativeStartProbeStack(t, h, hRole+"-d08", h.Inputs.Head)
			defer hEph.stop(t)
			head := hEph.Stack
			var warn *identifierRoleStack
			if identifierRunsWarning(h) {
				wEph := r4NativeStartProbeStack(t, h, "W-r4-d08", h.Inputs.Warning)
				defer wEph.stop(t)
				warn = wEph.Stack
			}
			var base *identifierRoleStack
			if identifierRunsBase(h) {
				bEph := r4NativeStartProbeStack(t, h, "B-d08", h.Inputs.Base)
				defer bEph.stop(t)
				base = bEph.Stack
			}
			// The ask's creation is compared beside the first comparison each form makes of all three
			// sides: its follower put, or, for a lone-CR form, whose put H refuses, its ask-id refusal.
			asks := map[*identifierRoleStack]identifierObservedAnswer{}
			var hAsk, wAsk, bAsk string
			hAsk, asks[head] = createAsk(t, head)
			if warn != nil {
				wAsk, asks[warn] = createAsk(t, warn)
			}
			if base != nil {
				bAsk, asks[base] = createAsk(t, base)
			}
			withAsk := func(s *identifierRoleStack, out sent) {
				if s != nil {
					out.obs.Answers["setup:ask"] = asks[s]
				}
			}
			caseID := "r4/outputs/successor-link/" + form.name
			hasCR := r4NativeHoldsLoneCR(form.sess)
			tokens := r4NativeLoneCRTokens("session_id", form.sess)
			hOut, hLines := follow(t, hRole, head, hAsk, form.sess, "foll")
			switch {
			case hasCR && !raw:
				// H refuses the lone CR itself, which no earlier build refuses: this answer and its
				// line have no B counterpart, so they bind to H's own request.
				if hOut.ans.status != http.StatusBadRequest {
					t.Errorf("H %s status=%d, want 400", form.name, hOut.ans.status)
				}
				if got := hOut.ans.header.Get("Link"); got != wantUnfilled {
					t.Errorf("H %s Link=%q, want exact unfilled %q", form.name, got, wantUnfilled)
				}
				r4NativeAssertNoLeakOnH(t, caseID, hOut.ans.body, hOut.ans.header, hLines, tokens, nil)
				r4OutputsRequireRequestLog(t, "H "+caseID, hOut.log["foll"])
			case hasCR:
				// The rehearsal head keeps the follower B keeps: its answer is held to B's below.
			default:
				if got := hOut.ans.header.Get("Link"); got != filled(hAsk, form.sess) {
					t.Errorf("H %s Link=%q, want %q", form.name, got, filled(hAsk, form.sess))
				}
			}
			type side struct {
				role, ask string
				out       sent
			}
			var sides []side
			var wOut, bOut sent
			var bLines []string
			if warn != nil {
				wOut, _ = follow(t, "W-r4", warn, wAsk, form.sess, "foll")
				sides = append(sides, side{"W", wAsk, wOut})
			}
			if base != nil {
				bOut, bLines = follow(t, "B", base, bAsk, form.sess, "foll")
				sides = append(sides, side{"B", bAsk, bOut})
			}
			for _, side := range sides {
				if side.out.ans.status != http.StatusNoContent {
					t.Errorf("%s %s status=%d, want 204", side.role, form.name, side.out.ans.status)
				}
				if got := side.out.ans.header.Get("Link"); got != filled(side.ask, form.sess) {
					t.Errorf("%s %s Link=%q, want %q", side.role, form.name, got, filled(side.ask, form.sess))
				}
			}
			onPut := !hasCR || raw
			if onPut {
				withAsk(head, hOut)
				withAsk(warn, wOut)
				withAsk(base, bOut)
			}
			if hasCR && raw {
				r4RequireRaw(t, "H "+form.name+" status", "D38", strconv.Itoa(bOut.ans.status), strconv.Itoa(hOut.ans.status))
				r4NativeAssertShown(t, raw, caseID, "D08, D38",
					r4NativeShown{body: bOut.ans.body, header: bOut.ans.header, lines: bLines},
					r4NativeShown{body: hOut.ans.body, header: hOut.ans.header, lines: hLines}, tokens, nil)
			}
			switch {
			case base != nil && hasCR && !raw:
				wb := r4WToBForCase(caseID, pair(t, wOut, bOut, warn, base, wAsk, bAsk, nil, false))
				if res := compareR4WToB(wOut.obs, bOut.obs, wb); !res.Equal {
					t.Errorf("%s W-to-B complete comparison failed: %s", caseID, strings.Join(res.Differences, "; "))
				}
			case base != nil:
				var wObs *r4Observation
				var wb r4ComparisonConfig
				if warn != nil {
					wObs, wb = &wOut.obs, pair(t, wOut, bOut, warn, base, wAsk, bAsk, nil, false)
				}
				bh := pair(t, bOut, hOut, base, head, bAsk, hAsk, nil, true)
				r4NativeAssertHead(t, raw, caseID, wObs, &bOut.obs, hOut.obs, wb, bh)
				r4OutputsLogControls(t, caseID, bOut.log, hOut.log, bh.IDBinder)
			case !hasCR:
				wh := pair(t, wOut, hOut, warn, head, wAsk, hAsk, nil, true)
				r4NativeAssertHead(t, raw, caseID, &wOut.obs, nil, hOut.obs, r4ComparisonConfig{}, wh)
				r4OutputsLogControls(t, caseID, wOut.log, hOut.log, wh.IDBinder)
			}
			if !hasCR {
				return
			}
			// The v1 refusal every build gives with this {session_id}: B fills its successor Link with
			// the escaped value, H answers the route's unfilled one.
			hRef, hRefLines := follow(t, hRole, head, malformedAsk, form.sess, "foll-ask-id")
			if code, _ := r4NativeJSONErrorField(t, hRef.ans.body); hRef.ans.status != http.StatusBadRequest || code != "ASK_ID_INPUT" {
				t.Errorf("H %s malformed-ask refusal status=%d code=%q, want 400 ASK_ID_INPUT", form.name, hRef.ans.status, code)
			}
			if !raw {
				if got := hRef.ans.header.Get("Link"); got != wantUnfilled {
					t.Errorf("H %s malformed-ask refusal Link=%q, want exact unfilled %q", form.name, got, wantUnfilled)
				}
				r4NativeAssertNoLeakOnH(t, caseID+"/ask-id-refusal", hRef.ans.body, hRef.ans.header, hRefLines, tokens, nil)
			}
			var wRef sent
			if warn != nil {
				wRef, _ = follow(t, "W-r4", warn, malformedAsk, form.sess, "foll-ask-id")
			}
			if !onPut {
				withAsk(head, hRef)
				withAsk(warn, wRef)
			}
			unfilled := []r4PermittedTransform{
				{RuleID: "D08", Location: r4HeaderLocation("foll", "Link"), Kind: r4TransformUnfilledSuccessorLink, Expected: wantUnfilled},
			}
			if base == nil {
				r4OutputsRequireRequestLog(t, "H "+caseID+"/ask-id-refusal", hRef.log["foll"])
				wh := pair(t, wRef, hRef, warn, head, wAsk, hAsk, unfilled, true)
				r4NativeAssertHead(t, raw, caseID+"/ask-id-refusal", &wRef.obs, nil, hRef.obs, r4WToBLoneCR(r4ComparisonConfig{}, hRef.req), wh)
				r4OutputsLogControls(t, caseID+"/ask-id-refusal", wRef.log, hRef.log, wh.IDBinder)
				return
			}
			bRef, bRefLines := follow(t, "B", base, malformedAsk, form.sess, "foll-ask-id")
			if got := bRef.ans.header.Get("Link"); got != filled(malformedAsk, form.sess) {
				t.Errorf("B %s malformed-ask refusal Link=%q, want %q", form.name, got, filled(malformedAsk, form.sess))
			}
			if !onPut {
				withAsk(base, bRef)
			}
			if raw {
				r4RequireRaw(t, "H "+form.name+" malformed-ask refusal Link", "D08", bRef.ans.header.Get("Link"), hRef.ans.header.Get("Link"))
				r4NativeAssertShown(t, raw, caseID+"/ask-id-refusal", "D08",
					r4NativeShown{body: bRef.ans.body, header: bRef.ans.header, lines: bRefLines},
					r4NativeShown{body: hRef.ans.body, header: hRef.ans.header, lines: hRefLines}, tokens, nil)
			}
			var wRefObs *r4Observation
			var wb r4ComparisonConfig
			if warn != nil {
				wRefObs, wb = &wRef.obs, pair(t, wRef, bRef, warn, base, wAsk, bAsk, nil, false)
			}
			bh := pair(t, bRef, hRef, base, head, bAsk, hAsk, unfilled, true)
			r4NativeAssertHead(t, raw, caseID+"/ask-id-refusal", wRefObs, &bRef.obs, hRef.obs, wb, bh)
			r4OutputsLogControls(t, caseID+"/ask-id-refusal", bRef.log, hRef.log, bh.IDBinder)
		})
	}
}

// r4OutputsAccessObservation is one side's two reads of the accesslog case: the observation that
// holds each read's whole answer on its window and its access line, the side's log lines, each
// read's window, the access fields each read's request source fixes, the requests the side sent,
// what each read's send settled of its identity statements, the issue and document the reads name,
// and the decoded path of the read no route matches.
type r4OutputsAccessObservation struct {
	obs             r4Observation
	logs            []string
	windows         map[string]identifierTimeWindow
	expected        map[string]map[string]string
	reqs            []identifierBuiltRequest
	statements      map[string]r4OutputsRequestLog
	issue, artifact string
	unmatched       string
}

// r4OutputsAccessConfig binds the matched and unmatched reads of left and right: each answer's
// issue and document to the other side's through the binder, and each window's own bindings
// (r4BindWindows); each access line's time to its request's window; host, address, peer and bytes
// to what each side's request source fixes; the timings to each side's own window; db_calls to the
// head (toHead) through each read's settled identity statements (r4OutputsStatements) and, from W
// to B, whose releases run different numbers of statements for one request, to a non-negative
// count on each side; and, where protect holds, D13's mounted route
// pattern, or '-' for the read no route matched, as the right side's access path, and D13's path
// words for the lone-CR path in the answer to that read (r4OutputsUnmatchedWords).
func r4OutputsAccessConfig(left, right r4OutputsAccessObservation, protect, toHead bool) r4ComparisonConfig {
	cfg := r4ComparisonConfig{IDBinder: newIdentifierIDBinder(), LogRunScopedAttrs: map[string]func(string, string) error{}, LogTimestampAttrs: map[string]identifierTimestampBinding{}}
	for _, pair := range []struct{ left, right, source string }{{left.issue, right.issue, "issues.key"}, {left.artifact, right.artifact, "artifacts.id"}} {
		if pair.left != "" && pair.right != "" {
			_ = cfg.IDBinder.BindPair(pair.left, pair.right, pair.source)
		}
	}
	r4BindWindows(&cfg, left.obs, right.obs)
	r4OutputsBindAnswerValues(&cfg, left.obs, right.obs)
	keys := []string{"host", "address", "peer", "bytes", "elapsed_ms", "db_ms", "db_wait_ms", "roster_wait_ms"}
	if !toHead {
		keys = append(keys, "db_calls")
	}
	for _, label := range []string{"matched", "unmatched"} {
		cfg.LogTimestampAttrs[label+".time"] = identifierTimestampBinding{}
		if l, r := left.statements[label], right.statements[label]; toHead && (l.cached || r.cached) {
			cfg.LogRunScopedAttrs[label+".db_calls"] = r4OutputsStatements(l, r)
		}
		for _, key := range keys {
			cfg.LogRunScopedAttrs[label+"."+key] = func(lv, rv string) error {
				for _, side := range []struct {
					value string
					out   r4OutputsAccessObservation
				}{{lv, left}, {rv, right}} {
					if want, ok := side.out.expected[label][key]; ok {
						if side.value != want {
							return fmt.Errorf("%s.%s differs from its request source", label, key)
						}
					} else {
						n, err := strconv.ParseInt(side.value, 10, 64)
						win := side.out.windows[label]
						switch {
						case key == "db_calls":
							if err != nil || n < 0 {
								return fmt.Errorf("%s.%s is no non-negative count", label, key)
							}
						case err != nil || n < 0 || n > win.End.Sub(win.Start).Milliseconds():
							return fmt.Errorf("%s.%s is outside its request window", label, key)
						}
					}
				}
				return nil
			}
		}
		if protect {
			want := right.obs.Logs[label][0].Attrs["route"].(string)
			if label == "unmatched" {
				want = "-"
			}
			cfg.Permitted = append(cfg.Permitted, r4PermittedTransform{
				RuleID: "D13", Location: r4LogLocation(label, 0, "path"), Kind: r4TransformAccessLogPath, Expected: want,
			})
		}
	}
	if protect {
		r4OutputsUnmatchedWords(&cfg, left.unmatched)
	}
	return cfg
}

// r4OutputsUnmatchedWords permits, in cfg, the head's answer to the accesslog read no route matches
// to name path, the read's decoded lone-CR path, in D13's path words, as no-route's answer does.
func r4OutputsUnmatchedWords(cfg *r4ComparisonConfig, path string) {
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	answer := cfg.AnswerConfigs["unmatched"]
	answer.R4Permissions = append(slices.Clone(answer.R4Permissions), r4NativeAnySlotPerm("D13", "$.error", path, r4NativeLoneCRPathWords))
	cfg.AnswerConfigs["unmatched"] = answer
}

func r4NativeCaseOutputsAccessLog(t *testing.T, h *identifierRefusalsHarness) {
	raw := r4ExpectsRaw(h)
	for _, form := range r4NativeOutputForms("ACCCTRL", "ACCLOGAA\rACCLOGBB") {
		t.Run(form.name, func(t *testing.T) {
			probe := func(role string, input identifierRoleInput) r4OutputsAccessObservation {
				eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{Role: role + "-d13-" + form.name, Input: input, Rig: h.Rig})
				defer eph.stop(t)
				s := eph.Stack
				issue := r4NativeCreateIssue(t, s, "D13 accesslog")
				body, _ := json.Marshal(map[string]any{
					"name": "d13-seed-clean.md", "content": "# Legacy doc\n",
					"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
				})
				upload, uploadObs := r4OutputsSetupSend(t, s, "accesslog seed upload", http.StatusCreated, "/api/v1/issues/{key}/artifacts", identifierBuiltRequest{
					Method: http.MethodPost, Path: "/api/v1/issues/" + issue + "/artifacts", Body: string(body),
					Credential: credPersonalPerson, UserAgent: "r4-d13-upload-" + form.name,
				})
				var uploaded struct {
					Artifact struct {
						ID string `json:"id"`
					} `json:"artifact"`
				}
				if json.Unmarshal(upload.body, &uploaded) != nil || uploaded.Artifact.ID == "" {
					t.Fatalf("%s setup accesslog seed upload answered no artifact id", role)
				}
				name := form.value + ".md"
				if _, err := s.Pool.Exec(context.Background(),
					`UPDATE artifacts SET name = $1, slug = $1 WHERE issue_key = $2 AND name = 'd13-seed-clean.md'`, name, issue); err != nil {
					t.Fatalf("%s seed exact legacy filename: %v", role, err)
				}
				out := r4OutputsAccessObservation{
					obs:        r4Observation{Role: role, Logs: map[string][]r4LogEntry{}, Answers: map[string]identifierObservedAnswer{"setup:upload": uploadObs}},
					windows:    map[string]identifierTimeWindow{},
					expected:   map[string]map[string]string{},
					statements: map[string]r4OutputsRequestLog{},
					issue:      issue,
					artifact:   uploaded.Artifact.ID,
					unmatched:  "/api/v1/no-such-route/" + form.value,
				}
				for _, route := range []struct{ label, path, pattern string }{
					{"matched", "/api/v1/issues/" + issue + "/artifacts/" + url.PathEscape(name), "/api/v1/issues/{key}/artifacts/{slug}"},
					{"unmatched", "/api/v1/no-such-route/" + url.PathEscape(form.value), ""},
				} {
					ua := "r4-d13-" + route.label + "-" + form.name
					req := identifierBuiltRequest{
						Method: http.MethodGet, Path: route.path, Credential: credPersonalPerson, UserAgent: ua, SettleIdentity: true,
					}
					out.reqs = append(out.reqs, req)
					ans, observed, logs := r4NativeSendRouted(t, s, req, route.pattern)
					out.obs.Answers[route.label] = observed
					win := observed.Window
					al := r4NativeFindAccessLine(t, logs, ua)
					fields := parseSlogTextLine(al.Raw)
					attrs := map[string]any{}
					for key, value := range fields {
						attrs[key] = value
					}
					out.obs.Logs[route.label] = []r4LogEntry{{Attrs: attrs, Window: win}}
					out.windows[route.label] = win
					out.statements[route.label] = r4OutputsRequestLog{cached: identifierIdentityCached[req.Credential], identity: identifierIdentityReads.of(ua, win.Start)}
					out.logs = append(out.logs, logs...)
					out.expected[route.label] = map[string]string{
						"host": idRefCanonicalHost, "address": "127.0.0.1", "peer": "127.0.0.1", "bytes": strconv.Itoa(len(ans.body)),
					}
					if fields["method"] != http.MethodGet || al.Status != ans.status || al.Bytes != len(ans.body) {
						t.Errorf("%s %s access line differs from its request/answer", role, route.label)
					}
					if route.label == "matched" && ans.status != http.StatusOK {
						t.Errorf("%s matched exact legacy read status=%d, want 200", role, ans.status)
					}
					if route.label == "unmatched" && ans.status != http.StatusNotFound {
						t.Errorf("%s unmatched read status=%d, want 404", role, ans.status)
					}
					for key, want := range out.expected[route.label] {
						if fields[key] != want {
							t.Errorf("%s %s access field %s differs from request source", role, route.label, key)
						}
					}
					at, err := time.Parse(time.RFC3339Nano, fields["time"])
					if err != nil || !win.contains(at) {
						t.Errorf("%s %s access time is outside its request window", role, route.label)
					}
					for _, key := range []string{"elapsed_ms", "db_ms", "db_wait_ms", "roster_wait_ms", "db_calls"} {
						n, err := strconv.ParseInt(fields[key], 10, 64)
						if err != nil || n < 0 {
							t.Errorf("%s %s access field %s is not a nonnegative counter", role, route.label, key)
						}
						if key != "db_calls" && n > win.End.Sub(win.Start).Milliseconds() {
							t.Errorf("%s %s access timing %s exceeds its observed request", role, route.label, key)
						}
						if route.label == "unmatched" && key != "elapsed_ms" && n != 0 {
							t.Errorf("%s unmatched request unexpectedly records %s=%d", role, key, n)
						}
						if key == "roster_wait_ms" && n != 0 {
							t.Errorf("%s artifact/no-route read unexpectedly waits on a roster", role)
						}
						if key == "db_calls" && route.label == "matched" && n == 0 {
							t.Errorf("%s exact artifact read records no database statement", role)
						}
					}
					if role == "H" && form.hasLoneCR && !raw {
						want := al.Route
						if route.label == "unmatched" {
							want = "-"
						}
						if al.Path != want {
							t.Errorf("H %s access path is not its mounted route/dash", route.label)
						}
					}
				}
				return out
			}
			// The head is compared with B, or in production mode, which runs no B, with W.
			var wObs, bObs *r4Observation
			var wOut, left r4OutputsAccessObservation
			if identifierRunsWarning(h) {
				wOut = probe("W", h.Inputs.Warning)
				wObs, left = &wOut.obs, wOut
			}
			var wb r4ComparisonConfig
			if identifierRunsBase(h) {
				bOut := probe("B", h.Inputs.Base)
				bObs, left = &bOut.obs, bOut
				if wObs != nil {
					wb = r4WithWToB(r4OutputsAccessConfig(wOut, bOut, false, false), func(c *identifierWToBObservationCase) {
						c.Fixture.Predicted = map[string]identifierWToBPrediction{"setup:upload": r4OutputsDocumentPrediction("artifact.created")}
					})
				}
			}
			hOut := probe("H", h.Inputs.Head)
			if raw && form.hasLoneCR {
				for _, label := range []string{"matched", "unmatched"} {
					bPath, _ := left.obs.Logs[label][0].Attrs["path"].(string)
					hPath, _ := hOut.obs.Logs[label][0].Attrs["path"].(string)
					r4RequireRaw(t, "H "+label+" access path", "D13", bPath, hPath)
				}
			}
			r4NativeAssertHead(t, raw, "r4/outputs/accesslog/"+form.name, wObs, bObs, hOut.obs, r4WToBLoneCR(wb, hOut.reqs...), r4OutputsAccessConfig(left, hOut, form.hasLoneCR, true))
			if form.hasLoneCR {
				r4NativeAssertShown(t, raw, "r4/outputs/accesslog/"+form.name, "D13", r4NativeShown{lines: left.logs}, r4NativeShown{lines: hOut.logs},
					r4NativeLoneCRTokens("path", form.value), nil)
			}
		})
	}
}

// TestIdentifierR4OutputsAccessLinesBindDBCallsByComparison holds the accesslog case's access lines
// (r4OutputsAccessConfig) to their db_calls: from W to B, a count of each side's own read compares
// equal to another; a negative, fractional or non-numeric count fails at db_calls on either side,
// also where both sides print the same one; to the head the counts compare exactly.
func TestIdentifierR4OutputsAccessLinesBindDBCallsByComparison(t *testing.T) {
	t.Parallel()
	const host = "dispatch.example.test"
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	side := func(role string, from time.Duration, matchedCalls string) r4OutputsAccessObservation {
		out := r4OutputsAccessObservation{
			obs:      r4Observation{Role: role, Logs: map[string][]r4LogEntry{}},
			windows:  map[string]identifierTimeWindow{},
			expected: map[string]map[string]string{},
		}
		for i, read := range []struct{ label, path, status, calls string }{
			{"matched", "/api/v1/issues/IDRF-1/artifacts/ACCCTRLORDAA.md", "200", matchedCalls},
			{"unmatched", "/api/v1/no-such-route/ACCCTRLORDAA", "404", "0"},
		} {
			at := start.Add(from + time.Duration(i)*time.Second)
			win := identifierTimeWindow{Start: at, End: at.Add(500 * time.Millisecond)}
			line := fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=GET path=%s status=%s bytes=42 host=%s address=127.0.0.1 peer=127.0.0.1 elapsed_ms=3 db_ms=1 db_wait_ms=0 roster_wait_ms=0 db_calls=%s`,
				at.Add(100*time.Millisecond).Format(time.RFC3339Nano), read.path, read.status, host, read.calls)
			attrs := map[string]any{}
			for key, value := range parseSlogTextLine(line) {
				attrs[key] = value
			}
			out.obs.Logs[read.label] = []r4LogEntry{{Attrs: attrs, Window: win}}
			out.windows[read.label] = win
			out.expected[read.label] = map[string]string{"host": host, "address": "127.0.0.1", "peer": "127.0.0.1", "bytes": "42"}
		}
		return out
	}
	atDBCalls := func(res identifierComparisonResult) bool {
		return !res.Equal && slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "log:matched[0].db_calls ") })
	}
	t.Run("w-to-b-6-and-8", func(t *testing.T) {
		w, b := side("W", 0, "6"), side("B", time.Minute, "8")
		if res := compareR4WToB(w.obs, b.obs, r4OutputsAccessConfig(w, b, false, false)); !res.Equal {
			t.Errorf("from W to B, 6 and 8 statements of each side's own read must compare equal: %v", res.Differences)
		}
	})
	for _, tc := range []struct{ name, w, b string }{
		{"w-to-b-a-negative-count-on-b", "6", "-8"},
		{"w-to-b-a-fractional-count-on-b", "6", "8.5"},
		{"w-to-b-no-number-on-w", "six", "8"},
		{"w-to-b-the-same-negative-count-on-each-side", "-8", "-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, b := side("W", 0, tc.w), side("B", time.Minute, tc.b)
			if res := compareR4WToB(w.obs, b.obs, r4OutputsAccessConfig(w, b, false, false)); !atDBCalls(res) {
				t.Errorf("db_calls %q and %q must fail at log:matched[0].db_calls: %v", tc.w, tc.b, res.Differences)
			}
		})
	}
	t.Run("b-to-h-8-and-8", func(t *testing.T) {
		b, h := side("B", 0, "8"), side("H", time.Minute, "8")
		if res := compareR4BToH(b.obs, h.obs, r4OutputsAccessConfig(b, h, false, true)); !res.Equal {
			t.Errorf("from B to the head, the same count must compare equal: %v", res.Differences)
		}
	})
	t.Run("b-to-h-8-and-9", func(t *testing.T) {
		b, h := side("B", 0, "8"), side("H", time.Minute, "9")
		if res := compareR4BToH(b.obs, h.obs, r4OutputsAccessConfig(b, h, false, true)); !atDBCalls(res) {
			t.Errorf("from B to the head, 8 and 9 statements must fail at log:matched[0].db_calls: %v", res.Differences)
		}
	})
}

// TestIdentifierR4OutputsUnmatchedReadTakesThePathWords holds the accesslog case's lone-CR read that
// no route matches (r4OutputsUnmatchedWords) to D13's path words: the head's answer that names the
// read's path in those words compares equal to B's, which names it raw, and a head answer that
// names it raw, as B's does, or names another path fails at its error.
func TestIdentifierR4OutputsUnmatchedReadTakesThePathWords(t *testing.T) {
	t.Parallel()
	const path = "/api/v1/no-such-route/ACCLOGAA\rACCLOGBB"
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	side := func(role string, from time.Duration, errText string) r4Observation {
		body, _ := json.Marshal(map[string]string{"error": errText})
		win := identifierTimeWindow{Start: start.Add(from), End: start.Add(from + time.Second)}
		return r4Observation{Role: role, Window: win, Answers: map[string]identifierObservedAnswer{"unmatched": {
			Method: http.MethodGet, Status: http.StatusNotFound, Header: http.Header{"Content-Type": {"application/json"}},
			Body: body, Window: win,
		}}}
	}
	b := side("B", 0, "no route for GET "+path)
	compare := func(h r4Observation, words bool) identifierComparisonResult {
		var cfg r4ComparisonConfig
		if words {
			r4OutputsUnmatchedWords(&cfg, path)
		}
		return compareR4BToH(b, h, cfg)
	}
	atError := func(res identifierComparisonResult) bool {
		return !res.Equal && slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "answer:unmatched: $.error") })
	}
	worded := side("H", time.Minute, "no route for GET "+r4NativeLoneCRPathWords)
	if res := compare(worded, true); !res.Equal {
		t.Fatalf("the head's path words must compare equal to B's raw path: %v", res.Differences)
	}
	if res := compare(worded, false); !atError(res) {
		t.Errorf("without the permission the path words must fail at the error: %v", res.Differences)
	}
	for name, errText := range map[string]string{
		"the-raw-path-as-b-names-it": "no route for GET " + path,
		"another-path":               "no route for GET /api/v1/no-such-route/OTHER",
	} {
		if res := compare(side("H", time.Minute, errText), true); !atError(res) {
			t.Errorf("%s must fail at the error: %v", name, res.Differences)
		}
	}
}

func r4NativeCaseOutputsKeyPaths(t *testing.T, h *identifierRefusalsHarness) {
	const (
		fLeft   = "KEYPTHAA"
		fRight  = "KEYPTHBB"
		badSess = fLeft + "\r" + fRight
		docL    = "KEYDOCAA"
		docR    = "KEYDOCBB"
		docName = docL + "\r" + docR + ".md"
		reusedK = "r4-d11-reused-key"
		commitK = "r4-d11-committed-key"
	)

	raw := r4ExpectsRaw(h)
	// The legacy keys are written by the oldest build the run has, which accepts the lone-CR
	// follower and file name: W, or in the rehearsal, which runs no W, B.
	seederRole, seederInput := "W", h.Inputs.Warning
	if !identifierRunsWarning(h) {
		seederRole, seederInput = "B", h.Inputs.Base
	}
	seeder := strings.ToLower(seederRole)
	type kpObs struct {
		reusedAns    httpAnswer
		reusedLogs   []string
		commitAns    httpAnswer
		commitLogs   []string
		storedReused string
		storedCommit string
		ask, issue   string
		// scope is the ask's scope document, made with its issue outside every window.
		scope string
		logs  map[string]r4OutputsRequestLog
		obs   r4Observation
		// reqs are the requests that sent the lone-CR session id and file name whose stored keys
		// the compared answers name.
		reqs []identifierBuiltRequest
	}

	probe := func(t *testing.T, role string, input identifierRoleInput) kpObs {
		t.Helper()
		var (
			eph           *r4NativeEphemeralStack
			issueKey      string
			askID         string
			reusedBadPath string
			editPath      string
			editBody      []byte
			storedDocPath string
		)
		upgradeDB := storetest.Empty(t)
		wEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:        seederRole + "-d11-" + role,
			Input:       seederInput,
			Rig:         h.Rig,
			DatabaseURL: upgradeDB,
		})
		issueKey = r4NativeCreateIssue(t, wEph.Stack, "D11 key paths")
		setups := map[string]identifierObservedAnswer{}
		askBody, _ := json.Marshal(map[string]any{"question": "D11 key paths ask?"})
		askAns, askObs := r4OutputsSetupSend(t, wEph.Stack, "D11 create ask", http.StatusCreated, "/api/v1/issues/{key}/asks", identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/asks", Body: string(askBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d11-ask-" + seeder + "-" + role),
		})
		setups["setup:ask"] = askObs
		askID = r4OutputsSetupID(t, seederRole, "D11 create ask", askAns)
		askScope := r4OutputsAskScope(t, wEph.Stack, askID)

		follReq := identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v2/asks/" + askID + "/followers/" + url.PathEscape(badSess),
			Credential: credPersonCookie, IdempotencyKey: reusedK,
			UserAgent: h.nextUserAgent("d11-foll-" + seeder + "-" + role),
		}
		_, setups["setup:follower"] = r4OutputsSetupSend(t, wEph.Stack, "D11 seed keyed v2 follower", http.StatusOK, "/api/v2/asks/{id}/followers/{session_id}", follReq)
		if err := wEph.Stack.Pool.QueryRow(context.Background(), `SELECT path FROM request_keys WHERE idempotency_key = $1`, reusedK).Scan(&reusedBadPath); err != nil {
			t.Fatalf("%s D11 read stored reused request_key: %v", seederRole, err)
		}
		if !r4NativeHoldsLoneCR(reusedBadPath) {
			t.Fatalf("%s D11 expected reused request_keys.path to hold decoded lone CR", seederRole)
		}

		upBody, _ := json.Marshal(map[string]any{
			"name":    docName,
			"content": "# Original D11\n",
			"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		})
		_, setups["setup:upload"] = r4OutputsSetupSend(t, wEph.Stack, "D11 upload lone-CR filename doc", http.StatusCreated, "/api/v1/issues/{key}/artifacts", identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/artifacts", Body: string(upBody),
			Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d11-doc-" + seeder + "-" + role),
		})
		editPath = "/api/v1/issues/" + issueKey + "/artifacts/" + url.PathEscape(docName) + "/versions"
		editBody, _ = json.Marshal(map[string]any{
			"summary": "Edited D11",
			"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		})
		keep := r4OutputsKeepIdleDuties(t, wEph.Stack)
		wEph.stop(t)

		eph = r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d11",
			Input:           input,
			Rig:             h.Rig,
			DatabaseURL:     upgradeDB,
			SkipSeedProject: true,
		})
		keep()
		defer eph.stop(t)
		// Verification places the committed legacy-filename edit on the target build, so its
		// stored path is the decoded name this build's keyed layer wrote, not W's.
		_, setups["setup:commit"] = r4OutputsSetupSend(t, eph.Stack, "D11 commit legacy filename version", http.StatusCreated, "/api/v1/issues/{key}/artifacts/{slug}/versions", identifierBuiltRequest{
			Method: http.MethodPost, Path: editPath, Body: string(editBody),
			Credential: credPersonalPerson, IdempotencyKey: commitK,
			UserAgent: h.nextUserAgent("d11-commit1-" + role),
		})
		if err := eph.Stack.Pool.QueryRow(context.Background(), `SELECT path FROM request_keys WHERE idempotency_key = $1`, commitK).Scan(&storedDocPath); err != nil {
			t.Fatalf("%s D11 read stored committed request_key: %v", role, err)
		}
		if !r4NativeHoldsLoneCR(storedDocPath) {
			t.Fatalf("%s D11 expected committed request_keys.path to hold decoded lone CR", role)
		}

		reusedBefore := r4NativeRequestKeyDigest(t, eph.Stack, reusedK)
		start := time.Now().UTC()
		reusedAns, reusedObs, reusedLogs, reusedLog := r4OutputsSendLogged(t, eph.Stack, identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v2/asks/" + askID + "/followers/clean-d11-other",
			Credential: credPersonalPerson, IdempotencyKey: reusedK,
			UserAgent: h.nextUserAgent("d11-reused-" + role),
		}, "/api/v2/asks/{id}/followers/{session_id}")
		if reusedAfter := r4NativeRequestKeyDigest(t, eph.Stack, reusedK); reusedAfter != reusedBefore {
			t.Errorf("%s KEY_REUSED mutated stored request_keys row", role)
		}
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE request_keys SET status = NULL, headers = NULL, response = NULL, leased_at = now() - interval '1 hour' WHERE idempotency_key = $1`,
			commitK); err != nil {
			t.Fatalf("%s age committed request_key: %v", role, err)
		}
		commitBefore := r4NativeRequestKeyDigest(t, eph.Stack, commitK)
		commReq := identifierBuiltRequest{
			Method: http.MethodPost, Path: editPath, Body: string(editBody),
			Credential: credPersonalPerson, IdempotencyKey: commitK,
			UserAgent: h.nextUserAgent("d11-commit2-" + role),
		}
		commAns, commObs, commLogs, commLog := r4OutputsSendLogged(t, eph.Stack, commReq, "/api/v1/issues/{key}/artifacts/{slug}/versions")
		if commitAfter := r4NativeRequestKeyDigest(t, eph.Stack, commitK); commitAfter != commitBefore {
			t.Errorf("%s KEY_COMMITTED mutated stored request_keys row", role)
		}

		out := kpObs{
			reusedAns:    reusedAns,
			reusedLogs:   reusedLogs,
			commitAns:    commAns,
			commitLogs:   commLogs,
			storedReused: reusedBadPath,
			storedCommit: storedDocPath,
			ask:          askID,
			scope:        askScope,
			issue:        issueKey,
			logs:         map[string]r4OutputsRequestLog{"key_reused": reusedLog, "key_committed": commLog},
			reqs:         []identifierBuiltRequest{follReq, commReq},
			obs: r4Observation{
				Role: role,
				Answers: map[string]identifierObservedAnswer{
					"key_reused":    reusedObs,
					"key_committed": commObs,
				},
				Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
			},
		}
		maps.Copy(out.obs.Answers, setups)
		r4OutputsObserveRequestLogs(&out.obs, out.logs)
		return out
	}

	// The head is compared with B, or in production mode, which runs no B, with W.
	var left kpObs
	complete := identifierRunsBase(h)
	if complete {
		left = probe(t, "B", h.Inputs.Base)
	} else {
		left = probe(t, "W", h.Inputs.Warning)
	}
	hOut := probe(t, "H", h.Inputs.Head)

	if hOut.reusedAns.status != http.StatusUnprocessableEntity {
		t.Errorf("H KEY_REUSED status=%d, want 422", hOut.reusedAns.status)
	}
	rCode, rErr := r4NativeJSONErrorField(t, hOut.reusedAns.body)
	cCode, cErr := r4NativeJSONErrorField(t, hOut.commitAns.body)
	if raw {
		if rCode != "KEY_REUSED" || cCode != "KEY_COMMITTED" {
			t.Errorf("H key refusal codes=%q/%q, want KEY_REUSED/KEY_COMMITTED", rCode, cCode)
		}
		_, lrErr := r4NativeJSONErrorField(t, left.reusedAns.body)
		_, lcErr := r4NativeJSONErrorField(t, left.commitAns.body)
		r4NativeRequireRawText(t, "H KEY_REUSED error", "D11", lrErr, rErr, fLeft, fRight, r4NativeLoneCRPathWords)
		r4NativeRequireRawText(t, "H KEY_COMMITTED error", "D11", lcErr, cErr, docL, docR, r4NativeLoneCRPathWords)
	} else {
		if rCode != "KEY_REUSED" || !strings.Contains(rErr, r4NativeLoneCRPathWords) {
			t.Errorf("H KEY_REUSED code=%q did not replace held.path with LoneCRPathWords", rCode)
		}
		if cCode != "KEY_COMMITTED" || !strings.Contains(cErr, r4NativeLoneCRPathWords) {
			t.Errorf("H KEY_COMMITTED code=%q did not replace held.path with LoneCRPathWords", cCode)
		}
	}
	bh := r4ComparisonConfig{
		IDBinder: newIdentifierIDBinder(),
		AnswerConfigs: map[string]identifierComparisonConfig{
			"key_reused":    {R4Permissions: []identifierR4Permission{r4NativeAnySlotPerm("D11", "$.error", left.storedReused, r4NativeLoneCRPathWords)}},
			"key_committed": {R4Permissions: []identifierR4Permission{r4NativeAnySlotPerm("D11", "$.error", left.storedCommit, r4NativeLoneCRPathWords)}},
		},
	}
	_ = bh.IDBinder.BindPair(left.ask, hOut.ask, "asks.id")
	_ = bh.IDBinder.BindPair(left.scope, hOut.scope, "artifacts.id")
	_ = bh.IDBinder.BindPair(left.issue, hOut.issue, "issues.key")
	r4OutputsRequestLogConfig(&bh, left.logs, hOut.logs, true)
	r4BindWindows(&bh, left.obs, hOut.obs)
	r4OutputsBindAnswerValues(&bh, left.obs, hOut.obs)
	if complete {
		r4NativeAssertHead(t, raw, "r4/outputs/key-paths", nil, &left.obs, hOut.obs, r4ComparisonConfig{}, bh)
	} else {
		r4NativeAssertHead(t, raw, "r4/outputs/key-paths", &left.obs, nil, hOut.obs, r4WToBLoneCR(r4ComparisonConfig{}, hOut.reqs...), bh)
		for name, log := range hOut.logs {
			r4OutputsRequireRequestLog(t, "H outputs/key-paths/"+name, log)
		}
	}
	r4OutputsLogControls(t, "r4/outputs/key-paths", left.logs, hOut.logs, bh.IDBinder)
	r4NativeAssertShown(t, raw, "r4/outputs/key-paths/key-reused", "D11",
		r4NativeShown{body: left.reusedAns.body, header: left.reusedAns.header, lines: left.reusedLogs},
		r4NativeShown{body: hOut.reusedAns.body, header: hOut.reusedAns.header, lines: hOut.reusedLogs},
		[]identifierSideTokenPair{{FieldID: "path", Left: fLeft, Right: fRight}}, nil)
	r4NativeAssertShown(t, raw, "r4/outputs/key-paths/key-committed", "D11",
		r4NativeShown{body: left.commitAns.body, header: left.commitAns.header, lines: left.commitLogs},
		r4NativeShown{body: hOut.commitAns.body, header: hOut.commitAns.header, lines: hOut.commitLogs},
		[]identifierSideTokenPair{{FieldID: "path", Left: docL, Right: docR}}, nil)

	type keyControl struct {
		ask, issue, scope string
		paths             []string
		reusedErr         string
		commitErr         string
		logs              map[string]r4OutputsRequestLog
		obs               r4Observation
	}
	controlProbe := func(t *testing.T, role string, input identifierRoleInput, name, value string) keyControl {
		t.Helper()
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{Role: role + "-d11-" + name, Input: input, Rig: h.Rig})
		defer eph.stop(t)
		s := eph.Stack
		out := keyControl{issue: r4NativeCreateIssue(t, s, "D11 key path control")}
		setups := map[string]identifierObservedAnswer{}
		askAns, askObs := r4OutputsSetupSend(t, s, "D11 "+name+" create ask", http.StatusCreated, "/api/v1/issues/{key}/asks", identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + out.issue + "/asks", Body: `{"question":"D11 key path control?"}`,
			Credential: credPersonCookie, UserAgent: "r4-d11-control-ask-" + name,
		})
		setups["setup:ask"] = askObs
		out.ask = r4OutputsSetupID(t, role, "D11 "+name+" create ask", askAns)
		out.scope = r4OutputsAskScope(t, s, out.ask)
		_, setups["setup:follower"] = r4OutputsSetupSend(t, s, "D11 "+name+" keyed follower", http.StatusOK, "/api/v2/asks/{id}/followers/{session_id}", identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v2/asks/" + out.ask + "/followers/" + url.PathEscape(value),
			Credential: credPersonCookie, IdempotencyKey: reusedK, UserAgent: "r4-d11-control-follow-" + name,
		})
		docName := value + ".md"
		upBody, _ := json.Marshal(map[string]any{
			"name": docName, "content": "# D11 control\n",
			"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		})
		_, setups["setup:upload"] = r4OutputsSetupSend(t, s, "D11 "+name+" upload control filename", http.StatusCreated, "/api/v1/issues/{key}/artifacts", identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + out.issue + "/artifacts", Body: string(upBody),
			Credential: credPersonalPerson, UserAgent: "r4-d11-control-doc-" + name,
		})
		edit := identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + out.issue + "/artifacts/" + url.PathEscape(docName) + "/versions",
			Body:       `{"summary":"Edited D11 control","actor":{"kind":"session","id":"` + idRefSharedAgentSess + `"}}`,
			Credential: credPersonalPerson, IdempotencyKey: commitK, UserAgent: "r4-d11-control-commit-" + name,
		}
		_, setups["setup:commit"] = r4OutputsSetupSend(t, s, "D11 "+name+" commit control filename version", http.StatusCreated, "/api/v1/issues/{key}/artifacts/{slug}/versions", edit)
		for _, key := range []string{reusedK, commitK} {
			var path string
			if err := s.Pool.QueryRow(context.Background(), `SELECT path FROM request_keys WHERE idempotency_key = $1`, key).Scan(&path); err != nil {
				t.Fatalf("%s D11 %s read stored request path: %v", role, name, err)
			}
			out.paths = append(out.paths, path)
		}
		if want := "/api/v2/asks/" + out.ask + "/followers/" + value; out.paths[0] != want {
			t.Errorf("%s D11 %s stored follower path is not the exact decoded path", role, name)
		}
		reusedBefore := r4NativeRequestKeyDigest(t, s, reusedK)
		start := time.Now().UTC()
		reusedAns, reusedObs, _, reusedLog := r4OutputsSendLogged(t, s, identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v2/asks/" + out.ask + "/followers/clean-d11-other",
			Credential: credPersonalPerson, IdempotencyKey: reusedK, UserAgent: "r4-d11-control-reused-" + name,
		}, "/api/v2/asks/{id}/followers/{session_id}")
		if r4NativeRequestKeyDigest(t, s, reusedK) != reusedBefore {
			t.Errorf("%s D11 %s KEY_REUSED mutated stored request_keys row", role, name)
		}
		if _, err := s.Pool.Exec(context.Background(),
			`UPDATE request_keys SET status = NULL, headers = NULL, response = NULL, leased_at = now() - interval '1 hour' WHERE idempotency_key = $1`,
			commitK); err != nil {
			t.Fatalf("%s D11 %s age committed request_key: %v", role, name, err)
		}
		commitBefore := r4NativeRequestKeyDigest(t, s, commitK)
		edit.UserAgent = "r4-d11-control-commit-repeat-" + name
		commitAns, commitObs, _, commitLog := r4OutputsSendLogged(t, s, edit, "/api/v1/issues/{key}/artifacts/{slug}/versions")
		if r4NativeRequestKeyDigest(t, s, commitK) != commitBefore {
			t.Errorf("%s D11 %s KEY_COMMITTED mutated stored request_keys row", role, name)
		}
		_, out.reusedErr = r4NativeJSONErrorField(t, reusedAns.body)
		_, out.commitErr = r4NativeJSONErrorField(t, commitAns.body)
		out.obs = r4Observation{
			Role:    role,
			Answers: map[string]identifierObservedAnswer{"key_reused": reusedObs, "key_committed": commitObs},
			Window:  identifierTimeWindow{Start: start, End: time.Now().UTC()},
		}
		maps.Copy(out.obs.Answers, setups)
		out.logs = map[string]r4OutputsRequestLog{"key_reused": reusedLog, "key_committed": commitLog}
		r4OutputsObserveRequestLogs(&out.obs, out.logs)
		return out
	}
	for _, ctrl := range []struct{ name, value string }{
		{"ordinary", "KEYORDAA-clean-KEYORDBB"},
		{"lf", "KEYLFAA\nKEYLFBB"},
		{"crlf", "KEYCLAA\r\nKEYCLBB"},
		{"literal", `KEYBSAA\rKEYBSBB`},
	} {
		t.Run("control/"+ctrl.name, func(t *testing.T) {
			// The head is compared with B, or in production mode, which runs no B, with W.
			var wOut, bOut *keyControl
			var left keyControl
			if identifierRunsWarning(h) {
				w := controlProbe(t, "W", h.Inputs.Warning, ctrl.name, ctrl.value)
				wOut, left = &w, w
			}
			if complete {
				b := controlProbe(t, "B", h.Inputs.Base, ctrl.name, ctrl.value)
				bOut, left = &b, b
			}
			hOut := controlProbe(t, "H", h.Inputs.Head, ctrl.name, ctrl.value)
			if !strings.Contains(hOut.reusedErr, hOut.paths[0]) || strings.Contains(hOut.reusedErr, r4NativeLoneCRPathWords) {
				t.Errorf("H D11 %s KEY_REUSED did not keep the stored control path", ctrl.name)
			}
			if !strings.Contains(hOut.commitErr, hOut.paths[1]) || strings.Contains(hOut.commitErr, r4NativeLoneCRPathWords) {
				t.Errorf("H D11 %s KEY_COMMITTED did not keep the stored control path", ctrl.name)
			}
			var wb r4ComparisonConfig
			var wObs, bObs *r4Observation
			// Each refusal's error names the stored request's path, which holds the side's own ask
			// or issue. A declared id path refuses two equal values, and probe stacks give both
			// sides the same issue key, so the issue binds through the error only where the keys
			// differ.
			errorIDs := func(l, r keyControl) map[string]identifierComparisonConfig {
				cfgs := map[string]identifierComparisonConfig{"key_reused": {IDPaths: map[string]string{"$.error": "asks.id"}}}
				if l.issue != r.issue {
					cfgs["key_committed"] = identifierComparisonConfig{IDPaths: map[string]string{"$.error": "issues.key"}}
				}
				return cfgs
			}
			if wOut != nil {
				wObs = &wOut.obs
			}
			if bOut != nil {
				if wOut != nil {
					wb = r4ComparisonConfig{IDBinder: newIdentifierIDBinder(), AnswerConfigs: errorIDs(*wOut, *bOut)}
					_ = wb.IDBinder.BindPair(wOut.ask, bOut.ask, "asks.id")
					_ = wb.IDBinder.BindPair(wOut.scope, bOut.scope, "artifacts.id")
					_ = wb.IDBinder.BindPair(wOut.issue, bOut.issue, "issues.key")
					r4OutputsRequestLogConfig(&wb, wOut.logs, bOut.logs, false)
					r4BindWindows(&wb, wOut.obs, bOut.obs)
					r4OutputsBindAnswerValues(&wb, wOut.obs, bOut.obs)
					wb = r4WithWToB(wb, func(c *identifierWToBObservationCase) {
						c.Fixture.Predicted = map[string]identifierWToBPrediction{
							"setup:ask":      r4OutputsAskOpenedPrediction(),
							"setup:follower": r4OutputsFollowerAddedPrediction(ctrl.value),
							"setup:upload":   r4OutputsDocumentPrediction("artifact.created"),
							"setup:commit":   r4OutputsDocumentPrediction("artifact.version"),
						}
					})
				}
				bObs = &bOut.obs
			} else {
				for name, log := range hOut.logs {
					r4OutputsRequireRequestLog(t, "H outputs/key-paths/control/"+ctrl.name+"/"+name, log)
				}
			}
			bh := r4ComparisonConfig{IDBinder: newIdentifierIDBinder(), AnswerConfigs: errorIDs(left, hOut)}
			_ = bh.IDBinder.BindPair(left.ask, hOut.ask, "asks.id")
			_ = bh.IDBinder.BindPair(left.scope, hOut.scope, "artifacts.id")
			_ = bh.IDBinder.BindPair(left.issue, hOut.issue, "issues.key")
			r4OutputsRequestLogConfig(&bh, left.logs, hOut.logs, true)
			r4BindWindows(&bh, left.obs, hOut.obs)
			r4OutputsBindAnswerValues(&bh, left.obs, hOut.obs)
			r4NativeAssertHead(t, raw, "r4/outputs/key-paths/control/"+ctrl.name, wObs, bObs, hOut.obs, wb, bh)
			r4OutputsLogControls(t, "r4/outputs/key-paths/control/"+ctrl.name, left.logs, hOut.logs, bh.IDBinder)
		})
	}
}

func r4NativeCaseOutputsKeyedLostAnswerAndInflight(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok  = "D12KEYAA"
		rightTok = "D12KEYBB"
		badLabel = leftTok + "\r" + rightTok
		wKey     = "r4-d12-w-committed-key"
		freshKey = "r4-d12-fresh-key"
	)

	body, _ := json.Marshal(map[string]any{
		"project": idRefProjectKey,
		"title":   "D12 lost W commit",
		"labels":  []string{badLabel},
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	cleanBody, _ := json.Marshal(map[string]any{
		"project": idRefProjectKey,
		"title":   "D12 clean reuse of fresh key",
		"labels":  []string{"clean-d12"},
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})

	raw := r4ExpectsRaw(h)
	labelTokens := []identifierSideTokenPair{{FieldID: "labels[]", Left: leftTok, Right: rightTok}}
	if raw {
		// The rehearsal head keeps B's lone-CR label, so the fresh key holds the issue that request
		// creates and B's answer to the clean request under it is the head's too: B and the head
		// each send both on a probe stack of their own, whose empty database gives each side the
		// same issue key, and the head's answers, rows and lines are held to B's.
		type freshSide struct {
			stack *identifierRoleStack
			reqs  map[string]identifierBuiltRequest
			ans   map[string]httpAnswer
			lines map[string][]string
			logs  map[string]r4OutputsRequestLog
			obs   r4Observation
		}
		run := func(t *testing.T, role string, s *identifierRoleStack) freshSide {
			t.Helper()
			out := freshSide{
				stack: s, reqs: map[string]identifierBuiltRequest{}, ans: map[string]httpAnswer{},
				lines: map[string][]string{}, logs: map[string]r4OutputsRequestLog{},
				obs: r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{}},
			}
			for _, step := range []struct {
				name string
				body []byte
			}{{"fresh_bad", body}, {"clean", cleanBody}} {
				req := identifierBuiltRequest{
					Method: http.MethodPost, Path: "/api/v1/issues", Body: string(step.body),
					Credential: credPersonalPerson, IdempotencyKey: freshKey,
					UserAgent: h.nextUserAgent("d12-" + strings.ToLower(role) + "-" + step.name),
				}
				ans, observed, lines, log := r4OutputsSendLogged(t, s, req, "/api/v1/issues")
				out.reqs[step.name], out.ans[step.name], out.lines[step.name], out.logs[step.name] = req, ans, lines, log
				out.obs.Answers[step.name] = observed
			}
			r4OutputsObserveRequestLogs(&out.obs, out.logs)
			return out
		}
		bEph := r4NativeStartProbeStack(t, h, "B-d12-fresh", h.Inputs.Base)
		hEph := r4NativeStartProbeStack(t, h, "H-d12-fresh", h.Inputs.Head)
		bSide, hSide := run(t, "B", bEph.Stack), run(t, "H", hEph.Stack)
		bh := r4ComparisonConfig{IDBinder: newIdentifierIDBinder(), AnswerConfigs: map[string]identifierComparisonConfig{}}
		for _, name := range []string{"fresh_bad", "clean"} {
			built := bSide.reqs[name]
			built.IDPaths, built.TimestampPaths = map[string]string{}, map[string]identifierTimestampBinding{}
			fieldRowBindIssueAfterComparison(t, &built, bSide.stack, hSide.stack, bSide.ans[name], hSide.ans[name], bh.IDBinder)
			bh.AnswerConfigs[name] = identifierComparisonConfig{IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths}
			r4RequireRaw(t, "H D12 "+name+" status", "D12", strconv.Itoa(bSide.ans[name].status), strconv.Itoa(hSide.ans[name].status))
		}
		bEph.stop(t)
		hEph.stop(t)
		r4OutputsRequestLogConfig(&bh, bSide.logs, hSide.logs, true)
		r4NativeAssertHead(t, raw, "r4/outputs/keyed-fresh", nil, &bSide.obs, hSide.obs, r4ComparisonConfig{}, bh)
		r4OutputsLogControls(t, "r4/outputs/keyed-fresh", bSide.logs, hSide.logs, bh.IDBinder)
		r4NativeAssertShown(t, raw, "r4/outputs/keyed-fresh-bad", "D12",
			r4NativeShown{body: bSide.ans["fresh_bad"].body, header: bSide.ans["fresh_bad"].header, lines: bSide.lines["fresh_bad"]},
			r4NativeShown{body: hSide.ans["fresh_bad"].body, header: hSide.ans["fresh_bad"].header, lines: hSide.lines["fresh_bad"]},
			labelTokens, nil)
	} else {
		// The fresh-key steps run on probe stacks of their own: the clean follow-up is an issue
		// creation, whose rows and server-computed values no own-write check explains, so it is
		// compared with the same request on the other build, and each side starting from an empty
		// database generates the same issue key and event ids.
		hEph := r4NativeStartProbeStack(t, h, "H-d12-fresh", h.Inputs.Head)
		head := hEph.Stack
		head.openWindow(t, "r4/outputs/keyed-fresh-bad")
		freshBefore := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, []string{"issues", "request_keys"})
		// keyed-fresh-bad is one H refuses and no earlier build does (an approved refusal): its line
		// binds to H's own request rather than to a B line.
		freshReq := identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues", Body: string(body),
			Credential: credPersonalPerson, IdempotencyKey: freshKey,
			UserAgent: h.nextUserAgent("d12-h-fresh-bad"),
		}
		freshWindow := beginR4Window(t, head.Pool, "H keyed fresh refusal")
		freshRef, freshWin, freshLogs := head.sendBuilt(t, freshReq)
		// A newly refused lone-CR form stores nothing, request_keys among it.
		r4RequireOwnWrites(t, "r4/outputs/keyed-fresh-bad", head, freshReq, freshRef, freshWindow.end(t), false)
		r4OutputsRequireRequestLog(t, "H outputs/keyed-fresh-bad", r4OutputsRequestLogOf(t, "H", freshReq, freshRef, freshWin, freshLogs))
		freshAfter := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, []string{"issues", "request_keys"})
		if freshRef.status != http.StatusBadRequest {
			t.Errorf("H D12 fresh key lone-CR status=%d, want 400", freshRef.status)
		}
		if freshRef.header.Get("Idempotency-Key") != "" {
			t.Errorf("H D12 fresh pre-claim refusal echoed Idempotency-Key header")
		}
		assertEffectSnapshotEqual(t, "r4/outputs/keyed-fresh-bad", freshBefore, freshAfter)
		r4NativeAssertNoLeakOnH(t, "r4/outputs/keyed-fresh-bad", freshRef.body, freshRef.header, freshLogs, labelTokens, nil)

		cleanReq := identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues", Body: string(cleanBody),
			Credential: credPersonalPerson, IdempotencyKey: freshKey,
		}
		type cleanObs struct {
			stack *identifierRoleStack
			ans   httpAnswer
			logs  map[string]r4OutputsRequestLog
			obs   r4Observation
		}
		clean := func(t *testing.T, role string, s *identifierRoleStack) cleanObs {
			t.Helper()
			req := cleanReq
			req.UserAgent = h.nextUserAgent("d12-fresh-clean-" + strings.ToLower(role))
			ans, observed, _, log := r4OutputsSendLogged(t, s, req, "/api/v1/issues")
			if ans.status != http.StatusCreated {
				t.Errorf("%s D12 clean request under unheld key status=%d, want 201 (not 422 KEY_REUSED)", role, ans.status)
			}
			out := cleanObs{
				stack: s, ans: ans, logs: map[string]r4OutputsRequestLog{"clean": log},
				obs: r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{"clean": observed}},
			}
			r4OutputsObserveRequestLogs(&out.obs, out.logs)
			return out
		}
		hClean := clean(t, "H", head)
		// The head is compared with B, or in production mode, which runs no B, with W.
		complete := identifierRunsBase(h)
		leftRole, leftInput := "W", h.Inputs.Warning
		if complete {
			leftRole, leftInput = "B", h.Inputs.Base
		}
		lEph := r4NativeStartProbeStack(t, h, leftRole+"-d12-fresh", leftInput)
		left := clean(t, leftRole, lEph.Stack)
		built := cleanReq
		built.IDPaths, built.TimestampPaths = map[string]string{}, map[string]identifierTimestampBinding{}
		bh := r4ComparisonConfig{IDBinder: newIdentifierIDBinder()}
		fieldRowBindIssueAfterComparison(t, &built, left.stack, hClean.stack, left.ans, hClean.ans, bh.IDBinder)
		lEph.stop(t)
		hEph.stop(t)
		bh.AnswerConfigs = map[string]identifierComparisonConfig{"clean": {IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths}}
		r4OutputsRequestLogConfig(&bh, left.logs, hClean.logs, true)
		if complete {
			r4NativeAssertCompareTriple(t, "r4/outputs/keyed-fresh-clean", nil, &left.obs, hClean.obs, r4ComparisonConfig{}, bh)
		} else {
			r4NativeAssertCompareTriple(t, "r4/outputs/keyed-fresh-clean", &left.obs, nil, hClean.obs, r4ComparisonConfig{}, bh)
			r4OutputsRequireRequestLog(t, "H outputs/keyed-fresh-clean", hClean.logs["clean"])
		}
		r4OutputsLogControls(t, "r4/outputs/keyed-fresh-clean", left.logs, hClean.logs, bh.IDBinder)
	}

	// The lost answer's key is committed by the oldest build the run has, which accepts the lone-CR
	// label: W, or in the rehearsal, which runs no W, B.
	seederRole, seederInput := "W", h.Inputs.Warning
	if !identifierRunsWarning(h) {
		seederRole, seederInput = "B", h.Inputs.Base
	}
	upgradeDB := storetest.Empty(t)
	wEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:        seederRole + "-d12",
		Input:       seederInput,
		Rig:         h.Rig,
		DatabaseURL: upgradeDB,
	})
	wAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues", Body: string(body),
		Credential: credPersonalPerson, IdempotencyKey: wKey,
		UserAgent: h.nextUserAgent("d12-" + strings.ToLower(seederRole) + "-commit"),
	})
	if wAns.status != http.StatusCreated {
		t.Fatalf("%s D12 commit status=%d, want 201", seederRole, wAns.status)
	}
	// The rehearsal holds the head's retry to the seeder's own retry of the key it committed.
	var seederRetry httpAnswer
	var seederRetryWin identifierTimeWindow
	var seederRetryLines []string
	if raw {
		seederRetry, seederRetryWin, seederRetryLines = wEph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues", Body: string(body),
			Credential: credPersonalPerson, IdempotencyKey: wKey,
			UserAgent: h.nextUserAgent("d12-" + strings.ToLower(seederRole) + "-retry"),
		})
	}
	wEph.stop(t)

	hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:            "H-d12",
		Input:           h.Inputs.Head,
		Rig:             h.Rig,
		DatabaseURL:     upgradeDB,
		SkipSeedProject: true,
	})
	defer hUp.stop(t)

	hUp.Stack.openWindow(t, "r4/outputs/keyed-lost-answer")
	before := captureEffectSnapshot(t, context.Background(), hUp.Stack.Pool, hUp.Stack.Probes, []string{"issues", "request_keys"})
	retryReq := identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues", Body: string(body),
		Credential: credPersonalPerson, IdempotencyKey: wKey,
		UserAgent: h.nextUserAgent("d12-h-retry"),
	}
	retryWindow := beginR4Window(t, hUp.Stack.Pool, "H keyed lost answer")
	retryAns, retryWin, retryLogs := hUp.Stack.sendBuilt(t, retryReq)
	r4RequireOwnWrites(t, "r4/outputs/keyed-lost-answer", hUp.Stack, retryReq, retryAns, retryWindow.end(t), false)
	r4OutputsRequireRequestLog(t, "H outputs/keyed-lost-answer", r4OutputsRequestLogOf(t, "H", retryReq, retryAns, retryWin, retryLogs))
	after := captureEffectSnapshot(t, context.Background(), hUp.Stack.Pool, hUp.Stack.Probes, []string{"issues", "request_keys"})
	if raw {
		retried := func(role string, ans httpAnswer, win identifierTimeWindow) r4Observation {
			return r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{"retry": r4NativeObservedFromAnswer(http.MethodPost, ans, nil, win, "")}}
		}
		r4AssertRaw(t, "r4/outputs/keyed-lost-answer", retried(seederRole, seederRetry, seederRetryWin), retried("H", retryAns, retryWin), r4ComparisonConfig{})
	} else {
		if retryAns.status != http.StatusBadRequest {
			t.Errorf("H D12 retry after W commit status=%d, want 400 LABELS_INPUT", retryAns.status)
		}
		if retryAns.header.Get("Idempotency-Key") != "" {
			t.Errorf("H D12 pre-claim refusal echoed Idempotency-Key header")
		}
	}
	assertEffectSnapshotEqual(t, "r4/outputs/keyed-lost-answer", before, after)
	r4NativeAssertShown(t, raw, "r4/outputs/keyed-lost-answer", "D12",
		r4NativeShown{body: seederRetry.body, header: seederRetry.header, lines: seederRetryLines},
		r4NativeShown{body: retryAns.body, header: retryAns.header, lines: retryLogs}, labelTokens, nil)
}

// r4OutputsSetupSend sends req, a step a case takes before what it compares, to the route of
// pattern, inside an R4 window of its own (r4NativeSendRouted, so the list reads the request the
// answer came from), and fails t, naming the step, where the answer's status is not want: the case
// goes on only from the state it set up. The case compares the answer whole beside its others, as
// setup:<name>, its ids and times bound to each side's own window (r4OutputsBindAnswerValues).
func r4OutputsSetupSend(t *testing.T, s *identifierRoleStack, name string, want int, pattern string, req identifierBuiltRequest) (httpAnswer, identifierObservedAnswer) {
	t.Helper()
	ans, observed, _ := r4NativeSendRouted(t, s, req, pattern)
	if err := r4OutputsSetupStatus(s.Role, name, ans.status, want); err != nil {
		t.Fatal(err)
	}
	return ans, observed
}

// r4OutputsSetupAlone is r4OutputsSetupSend for a step whose effects no window can hold, as a
// write the case keeps waiting on purpose: sent outside every window, its answer is compared alone,
// its ids and times bound to its own side's (r4OutputsBindAnswerValues).
func r4OutputsSetupAlone(t *testing.T, s *identifierRoleStack, name string, want int, pattern string, req identifierBuiltRequest) (httpAnswer, identifierObservedAnswer) {
	t.Helper()
	ans, win, _ := s.sendBuilt(t, req)
	if err := r4OutputsSetupStatus(s.Role, name, ans.status, want); err != nil {
		t.Fatal(err)
	}
	observed := r4NativeObservedFromAnswer(req.Method, ans, nil, win, s.Health.Commit)
	observed.BuiltCommit, observed.Sent = s.Input.DispatchCommit, s.sentRequest(req, pattern)
	return ans, observed
}

// r4OutputsSetupStatus is the failure of role's setup step name, whose answer's status got is not
// want, nil where it is.
func r4OutputsSetupStatus(role, name string, got, want int) error {
	if got != want {
		return fmt.Errorf("%s setup %s answered status %d, want %d", role, name, got, want)
	}
	return nil
}

// r4OutputsSetupID is the id member of a setup step's JSON answer, failing t, naming the step,
// where the answer holds none.
func r4OutputsSetupID(t *testing.T, role, name string, ans httpAnswer) string {
	t.Helper()
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s setup %s answered no id: %v", role, name, err)
	}
	return out.ID
}

// r4OutputsAskScope is the scope document of ask on s's database (fieldRowAskScope), which the
// ask's issue made outside every window: each side's own, bound to the other's by the case.
func r4OutputsAskScope(t *testing.T, s *identifierRoleStack, ask string) string {
	t.Helper()
	var scope *string
	if err := s.Pool.QueryRow(context.Background(), fieldRowAskScope, ask).Scan(&scope); err != nil || scope == nil {
		t.Fatalf("%s read the scope of ask %s: scope=%v err=%v", s.Role, ask, scope, err)
	}
	return *scope
}

// r4OutputsKeepIdleDuties keeps the idle duty leases of s's database (holdIdleDuties) held past s's
// stop until the release it returns, so the next stack started on that database shares them from
// its launch. Without it the next process's block index ticks at start in a race with that stack's
// take of the lease (docs' RunBlockIndexReconciliation), and drains the owed work s's writes left
// before one side's next window but not the other's.
func r4OutputsKeepIdleDuties(t *testing.T, s *identifierRoleStack) func() {
	t.Helper()
	s.Rig.dutyMu.Lock()
	defer s.Rig.dutyMu.Unlock()
	holder := s.Rig.dutyHolders[s.DatabaseURL]
	if holder == nil {
		t.Fatalf("%s holds no idle duty leases to keep", s.Role)
	}
	holder.users++
	var once sync.Once
	release := func() {
		once.Do(func() {
			s.Rig.dutyMu.Lock()
			defer s.Rig.dutyMu.Unlock()
			holder.users--
			if holder.users == 0 {
				_ = holder.conn.Close(context.Background())
				delete(s.Rig.dutyHolders, s.DatabaseURL)
			}
		})
	}
	t.Cleanup(release)
	return release
}

// TestIdentifierR4OutputsSetupOfAnotherStatusFailsByName holds a case's setup step to the status
// the case expects of it: a step that answers another status fails, naming the step and status.
func TestIdentifierR4OutputsSetupOfAnotherStatusFailsByName(t *testing.T) {
	t.Parallel()
	if err := r4OutputsSetupStatus("H", "create ask", http.StatusCreated, http.StatusCreated); err != nil {
		t.Fatalf("a setup step of the expected status failed: %v", err)
	}
	err := r4OutputsSetupStatus("H", "create ask", http.StatusServiceUnavailable, http.StatusCreated)
	if err == nil || !strings.Contains(err.Error(), "create ask") || !strings.Contains(err.Error(), "503") {
		t.Errorf("a setup step of another status did not fail by its name and status: %v", err)
	}
}

// r4OutputsBindAnswerValues adds to cfg, which compares left with right, a binding at each path of
// each answer both sides hold under one name where the two values differ: the pair's own
// source where cfg's binder already pairs the two values, or where each is an id of one column of
// a row its own answer's window wrote (r4OutputsWindowValueSources), a number only a table's own id
// (r4NativeBindNumberID); the window binding where both
// are times inside their own answers' windows, so written by the requests that answered them; and
// the source binding where both are the two sides' times at one path of an answer whose windows
// hold them so, a time an earlier step wrote that this step reads back, or the two sides' stored
// values of one source cfg holds (r4OutputsBindSources). Each such pair of times is also a source
// the answer's window effects bind by, where a row or notification of the window copies it.
// Any other pair stays a difference.
func r4OutputsBindAnswerValues(cfg *r4ComparisonConfig, left, right r4Observation) {
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	cfg.AnswerConfigs = maps.Clone(cfg.AnswerConfigs)
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	bodies := func(name string) (any, any, bool) {
		l, r := left.Answers[name], right.Answers[name]
		lBody, lErr := decodeStrictJSON(l.Body)
		rBody, rErr := decodeStrictJSON(r.Body)
		return lBody, rBody, len(l.Body) > 0 && len(r.Body) > 0 && lErr == nil && rErr == nil
	}
	var stored []identifierTimestampBinding
	for _, key := range slices.Sorted(maps.Keys(cfg.TableTimestamps)) {
		if bind := cfg.TableTimestamps[key]; strings.HasPrefix(key, "source:") && !bind.LeftExpected.IsZero() && !bind.RightExpected.IsZero() {
			stored = append(stored, bind)
		}
	}
	for _, name := range sortedMapKeys(left.Answers, nil) {
		l, r := left.Answers[name], right.Answers[name]
		if lBody, rBody, ok := bodies(name); ok {
			r4OutputsEachPaired("$", lBody, rBody, func(path, lv, rv string) {
				lAt, lErr := time.Parse(time.RFC3339Nano, lv)
				rAt, rErr := time.Parse(time.RFC3339Nano, rv)
				if lErr == nil && rErr == nil && l.Window.contains(lAt) && r.Window.contains(rAt) {
					stored = append(stored, identifierTimestampBinding{SourceColumn: "answer " + name + " " + path, LeftExpected: lAt, RightExpected: rAt, Preexisting: true})
				}
			})
		}
	}
	for _, name := range sortedMapKeys(left.Answers, nil) {
		l, r := left.Answers[name], right.Answers[name]
		lBody, rBody, ok := bodies(name)
		if !ok {
			continue
		}
		answer := cfg.AnswerConfigs[name]
		answer.IDPaths = maps.Clone(answer.IDPaths)
		if answer.IDPaths == nil {
			answer.IDPaths = map[string]string{}
		}
		answer.TimestampPaths = maps.Clone(answer.TimestampPaths)
		if answer.TimestampPaths == nil {
			answer.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		for _, bind := range stored {
			answer.TimestampPaths["source:"+bind.SourceColumn] = bind
		}
		r4OutputsEachPaired("$", lBody, rBody, func(path string, lv, rv json.Number) {
			r4NativeBindNumberID(cfg.IDBinder, &answer, path, l, r, lv, rv)
		})
		r4OutputsEachPaired("$", lBody, rBody, func(path, lv, rv string) {
			_, id := answer.IDPaths[path]
			_, at := answer.TimestampPaths[path]
			if lv == rv || id || at {
				return
			}
			if source, paired := cfg.IDBinder.match(lv, rv); paired {
				answer.IDPaths[path] = source
				return
			}
			for _, source := range r4OutputsWindowValueSources(l.RequestEffects, lv) {
				if slices.Contains(r4OutputsWindowValueSources(r.RequestEffects, rv), source) && cfg.IDBinder.BindPair(lv, rv, source) == nil {
					answer.IDPaths[path] = source
					return
				}
			}
			lAt, lErr := time.Parse(time.RFC3339Nano, lv)
			rAt, rErr := time.Parse(time.RFC3339Nano, rv)
			if lErr != nil || rErr != nil {
				return
			}
			if l.Window.contains(lAt) && r.Window.contains(rAt) {
				answer.TimestampPaths[path] = identifierTimestampBinding{}
				return
			}
			for _, bind := range stored {
				if lAt.Equal(bind.LeftExpected) && rAt.Equal(bind.RightExpected) {
					answer.TimestampPaths[path] = bind
					return
				}
			}
		})
		cfg.AnswerConfigs[name] = answer
	}
}

// r4OutputsEachPaired calls found with the path and the two values of each scalar of type V left
// and right, decoded JSON values at path, hold at one path.
func r4OutputsEachPaired[V string | json.Number](path string, left, right any, found func(path string, l, r V)) {
	switch lv := left.(type) {
	case map[string]any:
		rv, _ := right.(map[string]any)
		for key, member := range lv {
			if other, ok := rv[key]; ok {
				r4OutputsEachPaired(path+"."+key, member, other, found)
			}
		}
	case []any:
		rv, _ := right.([]any)
		for index := range min(len(lv), len(rv)) {
			r4OutputsEachPaired(fmt.Sprintf("%s[%d]", path, index), lv[index], rv[index], found)
		}
	case V:
		if rv, ok := right.(V); ok {
			found(path, lv, rv)
		}
	}
}

// r4OutputsWindowValueSources is each id column, table.column, of a row delta's window wrote whose
// image after the window holds value there, a table's own id or key column first: an id the
// window's request drew, as an issue's key is.
func r4OutputsWindowValueSources(delta *identifierRequestEffectDelta, value string) []string {
	if delta == nil {
		return nil
	}
	var sources []string
	for table, rows := range delta.Tables {
		for _, row := range rows {
			after, _ := row.Columns["after"].(map[string]any)
			for column, held := range after {
				if (column == "id" || column == "key" || strings.HasSuffix(column, "_id") || strings.HasSuffix(column, "_key")) && fmt.Sprint(held) == value {
					sources = append(sources, table+"."+column)
				}
			}
		}
	}
	own := func(source string) bool { return strings.HasSuffix(source, ".id") || strings.HasSuffix(source, ".key") }
	slices.SortFunc(sources, func(a, b string) int {
		if aOwn, bOwn := own(a), own(b); aOwn != bOwn {
			if aOwn {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	return slices.Compact(sources)
}

// TestIdentifierR4OutputsAnswerValuesBindEachSidesOwn holds two sides' answers to their
// bindings (r4OutputsBindAnswerValues): an id each side's window wrote, a time inside each side's
// own window, and a later read's time that is the earlier step's on each side compare equal; a
// member that differs otherwise, a time outside its window, and a read's time that is not its own
// side's earlier step's each fail by path.
func TestIdentifierR4OutputsAnswerValuesBindEachSidesOwn(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	type step struct {
		at, readShift time.Duration
		question      string
	}
	side := func(role, id string, from time.Duration, s step) r4Observation {
		answer := func(win identifierTimeWindow, body string, delta *identifierRequestEffectDelta) identifierObservedAnswer {
			return identifierObservedAnswer{
				Method: http.MethodPost, Status: http.StatusCreated, Header: http.Header{"Content-Type": {"application/json"}},
				Body: []byte(body), Window: win, RequestEffects: delta,
			}
		}
		askWin := identifierTimeWindow{Start: start.Add(from), End: start.Add(from + 10*time.Second)}
		readWin := identifierTimeWindow{Start: start.Add(from + 20*time.Second), End: start.Add(from + 30*time.Second)}
		created := askWin.Start.Add(s.at)
		delta := &identifierRequestEffectDelta{Window: askWin, Tables: map[string][]r4TableRow{
			"asks": {{Key: "id=" + id, Columns: map[string]any{"operation": "added", "after": map[string]any{"id": id}}}},
		}}
		return r4Observation{Role: role, Window: askWin, Answers: map[string]identifierObservedAnswer{
			"setup:ask":  answer(askWin, fmt.Sprintf(`{"id":%q,"created_at":%q,"question":%q}`, id, created.Format(time.RFC3339Nano), s.question), delta),
			"setup:read": answer(readWin, fmt.Sprintf(`{"id":%q,"created_at":%q}`, id, created.Add(s.readShift).Format(time.RFC3339Nano)), nil),
		}}
	}
	compare := func(right r4Observation) identifierComparisonResult {
		left := side("B", "a-1", 0, step{at: time.Second, question: "Q?"})
		var cfg r4ComparisonConfig
		r4OutputsBindAnswerValues(&cfg, left, right)
		answers := func(o r4Observation) r4Observation {
			out := o
			out.Answers = map[string]identifierObservedAnswer{}
			for name, a := range o.Answers {
				a.RequestEffects = nil
				out.Answers[name] = a
			}
			return out
		}
		return compareR4BToH(answers(left), answers(right), cfg)
	}
	own := step{at: 2 * time.Second, question: "Q?"}
	if res := compare(side("H", "a-2", time.Minute, own)); !res.Equal {
		t.Fatalf("each side's own ids and times must compare equal: %v", res.Differences)
	}
	question, late, misread := own, own, own
	question.question = "Other?"
	late.at = 20 * time.Second
	misread.readShift = time.Millisecond
	for _, tc := range []struct {
		name, at string
		right    step
	}{
		{"another-question", "answer:setup:ask: $.question", question},
		{"a-time-outside-its-window", "answer:setup:ask: $.created_at", late},
		{"a-read-time-not-its-own-sides-step", "answer:setup:read: $.created_at", misread},
	} {
		res := compare(side("H", "a-2", time.Minute, tc.right))
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, tc.at) }) {
			t.Errorf("%s must fail at %s: %v", tc.name, tc.at, res.Differences)
		}
	}
}

// r4OutputsBackground is one side of a case whose outputs a background pass writes: its
// observation, whose lines keep every attribute their producer wrote (r4OutputsLine) and whose
// rows keep every column (r4OutputsRows), the generated IDs those lines and rows name, by source,
// listed in the same order on each side, and the times of the side's fixtures made outside every
// window, by column (r4OutputsIssueRow).
type r4OutputsBackground struct {
	obs     r4Observation
	ids     map[string][]string
	sources map[string]time.Time
}

// r4OutputsIssueRow is what an issue a case made outside every window holds that the case's
// answers and windows print, read on its side's database: the document its creation made, the
// first of its artifacts, and its times and its document's and that document's first version's,
// by column.
type r4OutputsIssueRow struct {
	key, document string
	times         map[string]time.Time
}

// r4OutputsReadIssue is the issue key of s's database as r4OutputsIssueRow holds it.
func r4OutputsReadIssue(t *testing.T, s *identifierRoleStack, key string) r4OutputsIssueRow {
	t.Helper()
	row := r4OutputsIssueRow{key: key, times: map[string]time.Time{}}
	var created, documentCreated time.Time
	var claimed, versionCreated *time.Time
	if err := s.Pool.QueryRow(context.Background(), `
		SELECT a.id::text, a.created_at, (SELECT min(v.created_at) FROM artifact_versions v WHERE v.artifact_id = a.id), i.created_at, i.claimed_at
		FROM issues i, LATERAL (SELECT id, created_at FROM artifacts WHERE issue_key = i.key ORDER BY created_at, id LIMIT 1) a
		WHERE i.key = $1`, key).Scan(&row.document, &documentCreated, &versionCreated, &created, &claimed); err != nil {
		t.Fatalf("%s read issue %s: %v", s.Role, key, err)
	}
	row.times["issues.created_at"] = created
	row.times["artifacts.created_at"] = documentCreated
	if versionCreated != nil {
		row.times["artifact_versions.created_at"] = *versionCreated
	}
	if claimed != nil {
		row.times["issues.claimed_at"] = *claimed
	}
	return row
}

// r4OutputsBindSources adds to cfg each time left and right hold under one column as a source the
// answers and their windows' effects bind by (r4OutputsBindAnswerValues): each side's own stored
// value, as the request found it.
func r4OutputsBindSources(cfg *r4ComparisonConfig, left, right map[string]time.Time) {
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	for column, lt := range left {
		if rt, ok := right[column]; ok {
			cfg.TableTimestamps["source:"+column] = identifierTimestampBinding{SourceColumn: column, LeftExpected: lt, RightExpected: rt, Preexisting: true}
		}
	}
}

// r4OutputsBindIssue binds, in cfg, the issue left's case made to right's: its key and document
// through the binder, and its times as sources (r4OutputsBindSources).
func r4OutputsBindIssue(cfg *r4ComparisonConfig, left, right r4OutputsIssueRow) {
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	_ = cfg.IDBinder.BindPair(left.key, right.key, "issues.key")
	_ = cfg.IDBinder.BindPair(left.document, right.document, "artifacts.id")
	r4OutputsBindSources(cfg, left.times, right.times)
}

// r4OutputsLine is line as its producer wrote it, every attribute kept, bound to win.
func r4OutputsLine(line string, win identifierTimeWindow) r4LogEntry {
	return parseR4LogEntries([]string{line}, win)[0]
}

// r4OutputsRows is each row of table that where selects on s's database, every column kept
// (row_to_json), in the order where gives: the first keyed label, each after it label and its
// place.
func r4OutputsRows(t *testing.T, s *identifierRoleStack, table, label, where string, args ...any) []r4TableRow {
	t.Helper()
	identifierInventoryPhase(t, "snapshot")
	if !isSafeSQLIdent(table) {
		t.Fatalf("r4OutputsRows: invalid table %q", table)
	}
	rows, err := s.Pool.Query(context.Background(), `SELECT row_to_json(r)::text FROM "`+table+`" r WHERE `+where, args...)
	if err != nil {
		t.Fatalf("%s read %s: %v", s.Role, table, err)
	}
	defer rows.Close()
	var out []r4TableRow
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("%s read %s: %v", s.Role, table, err)
		}
		decoded, err := decodeStrictJSON([]byte(raw))
		columns, ok := decoded.(map[string]any)
		if err != nil || !ok {
			t.Fatalf("%s read %s: row %s is no object: %v", s.Role, table, raw, err)
		}
		key := label
		if len(out) > 0 {
			key = fmt.Sprintf("%s,row=%d", label, len(out))
		}
		out = append(out, r4TableRow{Key: key, Columns: columns})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s read %s: %v", s.Role, table, err)
	}
	return out
}

// r4OutputsRowsBind binds, in cfg, each column of each row left and right hold under one key as a
// column of a row a window changed binds (identifierEffectContext.bind): a value cfg's binder
// pairs, a string carrying only such pairs, and a time inside its own side's window; an envelope
// the stream stored binds as a notification a window's request sent, epoch milliseconds included.
// A column cfg.TableIDPaths names keeps that binding.
func r4OutputsRowsBind(cfg *r4ComparisonConfig, left, right r4Observation) {
	ctx := &identifierEffectContext{
		binder: cfg.IDBinder,
		left:   &identifierRequestEffectDelta{Window: left.Window},
		right:  &identifierRequestEffectDelta{Window: right.Window},
	}
	for _, table := range sortedMapKeys(left.Tables, right.Tables) {
		place := identifierEffectAfter
		if table == r4OutputsEnvelopesTable {
			place = identifierEffectSent
		}
		rRows, _ := indexR4TableRows(right.Tables[table])
		for _, row := range left.Tables[table] {
			key, ok := resolveR4RightRowKey(table, row.Key, rRows, cfg.IDBinder)
			if !ok {
				continue
			}
			root := fmt.Sprintf("table:%s[%s]", table, row.Key)
			for col, lv := range row.Columns {
				rv, has := rRows[key].Columns[col]
				if _, named := cfg.TableIDPaths[table+"."+col]; !has || named {
					continue
				}
				ctx.bind(root+"."+col, col, table+"."+col, lv, rv, nil, nil, place, cfg.TableIDPaths, cfg.TableTimestamps)
			}
		}
	}
}

// r4OutputsRowTime binds, in cfg, col of each row of table that left and right hold under one key
// by holds, which judges one side's value, given its row and its side's window: a time held null
// on both sides is equal. It takes the place of the window's own binding of that time
// (r4OutputsRowsBind), for a time the case wrote or a worker set beyond the window.
func r4OutputsRowTime(cfg *r4ComparisonConfig, left, right r4Observation, table, col, source string, holds func(at time.Time, row map[string]any, win identifierTimeWindow) error) {
	rRows, _ := indexR4TableRows(right.Tables[table])
	for _, row := range left.Tables[table] {
		key, ok := resolveR4RightRowKey(table, row.Key, rRows, cfg.IDBinder)
		if !ok {
			continue
		}
		lRow, rRow := row.Columns, rRows[key].Columns
		cfg.TableTimestamps[fmt.Sprintf("table:%s[%s].%s", table, row.Key, col)] = identifierTimestampBinding{Derived: func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
			if l == nil && r == nil {
				return
			}
			var errs []string
			for _, side := range []struct {
				name  string
				value any
				row   map[string]any
				win   identifierTimeWindow
			}{{"left", l, lRow, left.Window}, {"right", r, rRow, right.Window}} {
				text, _ := side.value.(string)
				at, err := time.Parse(time.RFC3339Nano, text)
				if err == nil {
					err = holds(at, side.row, side.win)
				}
				if err != nil {
					errs = append(errs, fmt.Sprintf("%s %v: %v", side.name, side.value, err))
				}
			}
			if len(errs) > 0 {
				res.differ(fmt.Sprintf("%s is not %s: %s", path, source, strings.Join(errs, "; ")), identifierGeneratedFact("timestamp", path, "time is not "+source, l, r))
				return
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "timestamp", Source: source})
		}}
	}
}

// r4OutputsBackgroundConfig binds, in cfg, which compares left with right, what a background
// case's lines and rows hold beyond exact bytes. Each generated ID of left binds to the one right
// lists at its place under the same source, through cfg's binder; each line's time binds to its
// side's window; each attribute logIDs names, and each column tableIDs names (<table>.<column>),
// holds one of those IDs, by its source; every other column binds as a window's rows bind
// (r4OutputsRowsBind); each held_for lies within its side's window (r4OutputsHeldFor); each
// window both sides' answers of one name hold takes its own bindings (r4BindWindows), and each
// answer its ids and times (r4OutputsBindAnswerValues), the fixtures' times as sources
// (r4OutputsBindSources); and the metrics entry's timings bind to each side's run
// (r4OutputsMetricsConfig). Every other attribute and column is exact.
func r4OutputsBackgroundConfig(t *testing.T, cfg *r4ComparisonConfig, left, right r4OutputsBackground, logIDs, tableIDs map[string]string) {
	t.Helper()
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	for _, source := range sortedMapKeys(left.ids, right.ids) {
		ls, rs := left.ids[source], right.ids[source]
		if len(ls) != len(rs) {
			t.Errorf("%s: left names %d generated IDs and right %d", source, len(ls), len(rs))
			continue
		}
		for i := range ls {
			if err := cfg.IDBinder.BindPair(ls[i], rs[i], source); err != nil {
				t.Errorf("bind %s: %v", source, err)
			}
		}
	}
	if cfg.LogTimestampAttrs == nil {
		cfg.LogTimestampAttrs = map[string]identifierTimestampBinding{}
	}
	if cfg.LogIDAttrs == nil {
		cfg.LogIDAttrs = map[string]string{}
	}
	if cfg.LogRunScopedAttrs == nil {
		cfg.LogRunScopedAttrs = map[string]func(string, string) error{}
	}
	heldFor := r4OutputsHeldFor(left.obs.Window, right.obs.Window)
	for _, stream := range sortedMapKeys(left.obs.Logs, right.obs.Logs) {
		cfg.LogTimestampAttrs[stream+".time"] = identifierTimestampBinding{}
		cfg.LogRunScopedAttrs[stream+".held_for"] = heldFor
		for attr, source := range logIDs {
			cfg.LogIDAttrs[stream+"."+attr] = source
		}
	}
	if cfg.TableIDPaths == nil {
		cfg.TableIDPaths = map[string]string{}
	}
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	maps.Copy(cfg.TableIDPaths, tableIDs)
	r4OutputsBindSources(cfg, left.sources, right.sources)
	r4OutputsRowsBind(cfg, left.obs, right.obs)
	r4BindWindows(cfg, left.obs, right.obs)
	r4OutputsBindAnswerValues(cfg, left.obs, right.obs)
	r4OutputsMetricsConfig(cfg, left.obs, right.obs)
}

// r4OutputsBackgroundConfigs is the W-to-B and B-to-H configurations of a background case
// (r4OutputsBackgroundConfig); b is nil in production mode, which runs no B, where the head is
// compared with W, and w is nil in the rehearsal, which runs no W.
func r4OutputsBackgroundConfigs(t *testing.T, w, b *r4OutputsBackground, h r4OutputsBackground, logIDs, tableIDs map[string]string) (wb, bh r4ComparisonConfig) {
	t.Helper()
	var left r4OutputsBackground
	if w != nil {
		left = *w
	}
	if b != nil {
		if w != nil {
			r4OutputsBackgroundConfig(t, &wb, *w, *b, logIDs, tableIDs)
		}
		left = *b
	}
	r4OutputsBackgroundConfig(t, &bh, left, h, logIDs, tableIDs)
	return wb, bh
}

// r4OutputsConfigsBind applies bind to each configuration r4OutputsBackgroundConfigs made of w, b
// and h, with the two sides it compares.
func r4OutputsConfigsBind(wb, bh *r4ComparisonConfig, w, b *r4OutputsBackground, h r4OutputsBackground, bind func(cfg *r4ComparisonConfig, left, right r4Observation)) {
	if w != nil && b != nil {
		bind(wb, w.obs, b.obs)
	}
	left := w
	if b != nil {
		left = b
	}
	if left != nil {
		bind(bh, left.obs, h.obs)
	}
}

// r4OutputsBackedOff binds, in cfg, the next_attempt_at of each row of table that left and right
// hold under one key as a window binds a backed-off row's (identifierBackoffOwn): a write time
// inside its own side's window plus its build's back-off of the row's own attempt.
func r4OutputsBackedOff(cfg *r4ComparisonConfig, left, right r4Observation, table string) {
	r4OutputsRowTime(cfg, left, right, table, "next_attempt_at", "its own write time inside its window plus its build's back-off of its own attempt",
		func(_ time.Time, row map[string]any, win identifierTimeWindow) error {
			return identifierBackoffOwn(row, win)
		})
}

// r4OutputsHeldFor checks the held_for of a line on each side: how long the producer held what the
// line reports, rounded to the second (api/comment_mention_held.go warnHeld,
// outbox/held_copies.go hold), a hold that began and was reported inside that side's window, so no
// longer than it.
func r4OutputsHeldFor(lWin, rWin identifierTimeWindow) func(left, right string) error {
	within := func(side, value string, win identifierTimeWindow) error {
		held, err := time.ParseDuration(value)
		span := win.End.Sub(win.Start)
		if err != nil || held < 0 || held > span+time.Second/2 {
			return fmt.Errorf("%s held_for %q is no elapsed time within its window of %s", side, value, span)
		}
		return nil
	}
	return func(left, right string) error {
		if err := within("left", left, lWin); err != nil {
			return err
		}
		return within("right", right, rWin)
	}
}

// r4OutputsPublishFailures is the outbox's count of the sends that did not reach NATS, by reason
// (outbox/publisher.go countPublishFailure).
const r4OutputsPublishFailures = "envoy_dispatch_outbox_publish_failures_total"

// r4OutputsMetricsStream is the stream whose one entry is a scrape of a case's stack's Dispatch
// process (r4OutputsMetrics).
const r4OutputsMetricsStream = "metrics"

// r4OutputsMetricPrefix names Dispatch's own families: on a stack its case starts, they count that
// case's outputs alone, where the process's and the Go runtime's series count the process.
const r4OutputsMetricPrefix = "envoy_dispatch_"

// r4OutputsMetrics scrapes s's Dispatch process into an entry within win whose attributes are its
// envoy_dispatch_ series, each named by its name and labels as written and holding its value as
// written (r4OutputsMetricSamples).
func r4OutputsMetrics(t *testing.T, s *identifierRoleStack, win identifierTimeWindow) r4LogEntry {
	t.Helper()
	ans := doHTTPRequest(t, s.DirectHTTP, http.MethodGet, s.Process.url("/metrics"), "", http.Header{}, "")
	if ans.status != http.StatusOK {
		t.Fatalf("%s GET /metrics status=%d", s.Role, ans.status)
	}
	samples, err := r4OutputsMetricSamples(ans.body, r4OutputsMetricPrefix)
	if err != nil {
		t.Fatalf("%s read /metrics: %v", s.Role, err)
	}
	attrs := make(map[string]any, len(samples))
	for series, value := range samples {
		attrs[series] = value
	}
	return r4LogEntry{Attrs: attrs, Window: win}
}

// r4OutputsMetricSamples is each sample of a family named under prefix in a Prometheus text
// exposition, by its series, its name with its labels as written, holding its value as written. A
// value that is no number, and a series written twice, are refused.
func r4OutputsMetricSamples(body []byte, prefix string) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		end := strings.IndexByte(line, ' ')
		if open := strings.IndexByte(line, '{'); open >= 0 && (end < 0 || open < end) {
			_, rest, err := r4OutputsMetricLabels(line[open:])
			if err != nil {
				return nil, fmt.Errorf("sample %q: %w", line, err)
			}
			end = len(line) - len(rest)
		}
		if end < 0 {
			return nil, fmt.Errorf("sample %q holds no value", line)
		}
		series := line[:end]
		value, _, _ := strings.Cut(strings.TrimSpace(line[end:]), " ")
		if _, err := strconv.ParseFloat(value, 64); err != nil {
			return nil, fmt.Errorf("series %s holds %q, which is no number", series, value)
		}
		if _, twice := out[series]; twice {
			return nil, fmt.Errorf("series %s is written twice", series)
		}
		out[series] = value
	}
	return out, nil
}

// r4OutputsMetricLabels reads the label set that opens text, `{name="value",...}`, into its
// name="value" pairs as written, and answers the text after it.
func r4OutputsMetricLabels(text string) (pairs []string, rest string, err error) {
	if !strings.HasPrefix(text, "{") {
		return nil, text, nil
	}
	start, quoted := 1, false
	for i := 1; i < len(text); i++ {
		switch c := text[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case !quoted && (c == ',' || c == '}'):
			if i > start {
				pairs = append(pairs, text[start:i])
			}
			start = i + 1
			if c == '}' {
				return pairs, text[i+1:], nil
			}
		}
	}
	return nil, "", errors.New("its label set is not closed")
}

// r4OutputsMetricSeriesParts is series's name and its name="value" pairs as written.
func r4OutputsMetricSeriesParts(series string) (string, []string) {
	name, labels, found := strings.Cut(series, "{")
	if !found {
		return series, nil
	}
	pairs, _, _ := r4OutputsMetricLabels("{" + labels)
	return name, pairs
}

// r4OutputsMetricSeriesName is the series of name with pairs, as an exposition writes it.
func r4OutputsMetricSeriesName(name string, pairs []string) string {
	if len(pairs) == 0 {
		return name
	}
	return name + "{" + strings.Join(pairs, ",") + "}"
}

// r4OutputsMetricLabel is the value pairs give label and its place among them, "" and -1 where
// they name none.
func r4OutputsMetricLabel(pairs []string, label string) (value string, at int) {
	for i, pair := range pairs {
		if quoted, ok := strings.CutPrefix(pair, label+"="); ok {
			value, _ = strconv.Unquote(quoted)
			return value, i
		}
	}
	return "", -1
}

// r4OutputsMetricTiming reports whether series, among its side's samples, times that side's run:
// a histogram's bucket or sum, a summary's quantile or sum, and a gauge in seconds. Counts, a
// histogram's _count among them, count what the case did, the same on every build.
func r4OutputsMetricTiming(series string, samples map[string]string) bool {
	name, pairs := r4OutputsMetricSeriesParts(series)
	if le, _ := r4OutputsMetricLabel(pairs, "le"); le != "" && strings.HasSuffix(name, "_bucket") {
		return true
	}
	if quantile, _ := r4OutputsMetricLabel(pairs, "quantile"); quantile != "" {
		return true
	}
	if base, ok := strings.CutSuffix(name, "_sum"); ok {
		_, counted := samples[r4OutputsMetricSeriesName(base+"_count", pairs)]
		return counted
	}
	return strings.HasSuffix(name, "_seconds")
}

// r4OutputsMetricTimingHolds is nil where series, a timing of its side's run, holds a non-negative
// number and, as a histogram's bucket, no less than the bucket of a lower bound of its histogram
// and, at +Inf, its histogram's _count.
func r4OutputsMetricTimingHolds(series string, samples map[string]string) error {
	value, err := strconv.ParseFloat(samples[series], 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return fmt.Errorf("%s holds %q, which is no non-negative number", series, samples[series])
	}
	name, pairs := r4OutputsMetricSeriesParts(series)
	le, at := r4OutputsMetricLabel(pairs, "le")
	base, isBucket := strings.CutSuffix(name, "_bucket")
	if !isBucket || at < 0 {
		return nil
	}
	bound, err := strconv.ParseFloat(le, 64)
	if err != nil {
		return fmt.Errorf("%s names a bound %q that is no number", series, le)
	}
	group := slices.Delete(slices.Clone(pairs), at, at+1)
	for other, raw := range samples {
		otherName, otherPairs := r4OutputsMetricSeriesParts(other)
		otherLE, otherAt := r4OutputsMetricLabel(otherPairs, "le")
		if otherName != name || otherAt < 0 || !slices.Equal(slices.Delete(slices.Clone(otherPairs), otherAt, otherAt+1), group) {
			continue
		}
		otherBound, boundErr := strconv.ParseFloat(otherLE, 64)
		otherValue, valueErr := strconv.ParseFloat(raw, 64)
		if boundErr == nil && valueErr == nil && otherBound < bound && otherValue > value {
			return fmt.Errorf("%s holds %s, less than the %s of the lower bound %s", series, samples[series], raw, otherLE)
		}
	}
	if math.IsInf(bound, 1) {
		count := r4OutputsMetricSeriesName(base+"_count", group)
		if total, err := strconv.ParseFloat(samples[count], 64); err != nil || total != value {
			return fmt.Errorf("%s holds %s, which is not its histogram's %s %q", series, samples[series], count, samples[count])
		}
	}
	return nil
}

// r4OutputsMetricEntry is the samples the metrics entry of obs holds, nil where it holds none.
func r4OutputsMetricEntry(obs r4Observation) map[string]string {
	entries := obs.Logs[r4OutputsMetricsStream]
	if len(entries) != 1 {
		return nil
	}
	samples := make(map[string]string, len(entries[0].Attrs))
	for series, value := range entries[0].Attrs {
		samples[series], _ = value.(string)
	}
	return samples
}

// r4OutputsMetricsConfig binds, in cfg, which compares left with right, each series of their
// metrics entries that times a side's run (r4OutputsMetricTiming) to that side's own run as a
// non-negative number, a bucket also to its histogram (r4OutputsMetricTimingHolds), as an access
// line's timings bind, and each count of the github_rate publications both sides serve to a whole
// number of 0 or more on its own side (wtobWB86Counts). Every other series, counts and every
// histogram's _count among them, stays exact, every label set too, and a series one side lacks
// differs.
func r4OutputsMetricsConfig(cfg *r4ComparisonConfig, left, right r4Observation) {
	lSamples, rSamples := r4OutputsMetricEntry(left), r4OutputsMetricEntry(right)
	if lSamples == nil || rSamples == nil {
		return
	}
	if cfg.LogRunScopedAttrs == nil {
		cfg.LogRunScopedAttrs = map[string]func(string, string) error{}
	}
	for series := range lSamples {
		if _, both := rSamples[series]; !both {
			continue
		}
		if wtobWB86Series(series) {
			cfg.LogRunScopedAttrs[r4OutputsMetricsStream+"."+series] = wtobWB86Counts
			continue
		}
		if !r4OutputsMetricTiming(series, lSamples) || !r4OutputsMetricTiming(series, rSamples) {
			continue
		}
		cfg.LogRunScopedAttrs[r4OutputsMetricsStream+"."+series] = func(string, string) error {
			if err := r4OutputsMetricTimingHolds(series, lSamples); err != nil {
				return fmt.Errorf("left %w", err)
			}
			if err := r4OutputsMetricTimingHolds(series, rSamples); err != nil {
				return fmt.Errorf("right %w", err)
			}
			return nil
		}
	}
}

// TestIdentifierR4OutputsBackgroundLinesBindEachSide holds a background case's lines, kept whole
// (r4OutputsLine), to their bindings (r4OutputsBackgroundConfig): two sides whose held line names
// each side's own comment, event and owner within its window compare equal from B to H; an
// attribute only one side wrote, an event the sides do not list at one place, a held_for longer than
// its window and a time outside it each fail.
func TestIdentifierR4OutputsBackgroundLinesBindEachSide(t *testing.T) {
	t.Parallel()
	const (
		msg      = "dispatch outbox: a fallback copy of a mention waits behind an earlier event of its owner"
		bComment = "0195d1a0-3242-7000-8000-0000000000f1"
		hComment = "0195d1a0-3242-7000-8000-0000000000f2"
	)
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	type held struct {
		at                    time.Duration
		comment, event, extra string
		heldFor, listed       string
	}
	side := func(role string, from time.Duration, l held) r4OutputsBackground {
		win := identifierTimeWindow{Start: start.Add(from), End: start.Add(from + 10*time.Second)}
		line := fmt.Sprintf(`time=%s level=WARN msg=%q owner=LGN-7 comment_id=%s destination=notifications.agent.r4-d36-fb-ordinary event_id=%s publish_error="publish route" held_for=%s%s`,
			win.Start.Add(l.at).Format(time.RFC3339Nano), msg, l.comment, l.event, l.heldFor, l.extra)
		return r4OutputsBackground{
			obs: r4Observation{Role: role, Window: win, Logs: map[string][]r4LogEntry{"held_warn": {r4OutputsLine(line, win)}}},
			ids: map[string][]string{"comments.id": {l.comment}, "events.id": {l.listed}, "issues.key": {"LGN-7"}},
		}
	}
	equal := func(b, h r4OutputsBackground) bool {
		var cfg r4ComparisonConfig
		r4OutputsBackgroundConfig(t, &cfg, b, h, map[string]string{"comment_id": "comments.id", "event_id": "events.id", "owner": "issues.key"}, nil)
		return compareR4BToH(b.obs, h.obs, cfg).Equal
	}
	b := side("B", 0, held{at: 5 * time.Second, comment: bComment, event: "41", heldFor: "6s", listed: "41"})
	hHeld := held{at: 4 * time.Second, comment: hComment, event: "57", heldFor: "7s", listed: "57"}
	if got := b.obs.Logs["held_warn"][0].Attrs["owner"]; got != "LGN-7" {
		t.Fatalf("a background line kept owner=%v, want every attribute its producer wrote", got)
	}
	if !equal(b, side("H", time.Minute, hHeld)) {
		t.Fatal("lines naming each side's own comment, event and owner within its window must compare equal")
	}
	extra, unlisted, long, late := hHeld, hHeld, hHeld, hHeld
	extra.extra = " kept_role=reviewer"
	unlisted.event = "58"
	long.heldFor = "11s"
	late.at = 12 * time.Second
	for name, h := range map[string]held{
		"an-attribute-only-the-head-wrote": extra,
		"an-event-not-listed-at-its-place": unlisted,
		"held-longer-than-its-window":      long,
		"a-time-outside-its-window":        late,
	} {
		if equal(b, side("H", time.Minute, h)) {
			t.Errorf("%s compared equal", name)
		}
	}
}

// TestIdentifierR4OutputsMetricSamplesReadDispatchFamilies holds the scrape's reading
// (r4OutputsMetricSamples): each sample of a family named under the prefix, by its name and labels
// as written, a label value holding a comma or a brace included, and no other family's sample or
// comment line; a value that is no number and a series written twice are refused.
func TestIdentifierR4OutputsMetricSamplesReadDispatchFamilies(t *testing.T) {
	t.Parallel()
	body := strings.Join([]string{
		"# HELP " + r4OutputsPublishFailures + " Sends that did not reach NATS.",
		"# TYPE " + r4OutputsPublishFailures + " counter",
		r4OutputsPublishFailures + `{reason="refused"} 1`,
		r4OutputsPublishFailures + `{reason="failed"} 3`,
		`envoy_dispatch_http_request_duration_seconds_count{method="GET",route="/api/v1/{a,b}",code="2xx"} 2`,
		"envoy_dispatch_outbox_fallback_copies_held 2 1766318400000",
		"go_goroutines 40",
		`process_cpu_seconds_total 0.3`,
	}, "\n")
	want := map[string]string{
		r4OutputsPublishFailures + `{reason="refused"}`:                                                     "1",
		r4OutputsPublishFailures + `{reason="failed"}`:                                                      "3",
		`envoy_dispatch_http_request_duration_seconds_count{method="GET",route="/api/v1/{a,b}",code="2xx"}`: "2",
		"envoy_dispatch_outbox_fallback_copies_held":                                                        "2",
	}
	if got, err := r4OutputsMetricSamples([]byte(body), r4OutputsMetricPrefix); err != nil || !maps.Equal(got, want) {
		t.Fatalf("samples=%v err=%v, want %v", got, err, want)
	}
	for name, body := range map[string]string{
		"a-value-that-is-no-number": r4OutputsPublishFailures + `{reason="refused"} one`,
		"a-series-written-twice":    r4OutputsPublishFailures + `{reason="refused"} 1` + "\n" + r4OutputsPublishFailures + `{reason="refused"} 2`,
		"an-unclosed-label-set":     r4OutputsPublishFailures + `{reason="refused" 1`,
	} {
		if _, err := r4OutputsMetricSamples([]byte(body), r4OutputsMetricPrefix); err == nil {
			t.Errorf("%s was read", name)
		}
	}
}

// TestIdentifierR4OutputsMetricsBindTimingsAndCompareCounts holds the metrics entries of two sides
// to their bindings (r4OutputsMetricsConfig): each side's own timings of its run, a histogram's
// buckets and sum and a gauge in seconds, bind as non-negative numbers whose buckets hold their
// histogram, and every count, label set and series is exact. Two sides whose timings differ and
// whose counts match compare equal; each near miss fails, naming its series.
func TestIdentifierR4OutputsMetricsBindTimingsAndCompareCounts(t *testing.T) {
	t.Parallel()
	const (
		labels  = `method="GET",route="/api/v1/issues/{key}",code="2xx"`
		hist    = "envoy_dispatch_http_request_duration_seconds"
		counter = r4OutputsPublishFailures + `{reason="refused"}`
		gauge   = "envoy_dispatch_outbox_fallback_copies_held"
		oldest  = "envoy_dispatch_mention_send_held_oldest_seconds"
	)
	bucket := func(le string) string { return hist + `_bucket{` + labels + `,le="` + le + `"}` }
	sum, count := hist+"_sum{"+labels+"}", hist+"_count{"+labels+"}"
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	side := func(role string, samples map[string]string) r4Observation {
		var lines []string
		for series, value := range samples {
			lines = append(lines, series+" "+value)
		}
		read, err := r4OutputsMetricSamples([]byte(strings.Join(lines, "\n")), r4OutputsMetricPrefix)
		if err != nil {
			t.Fatalf("%s samples: %v", role, err)
		}
		attrs := map[string]any{}
		for series, value := range read {
			attrs[series] = value
		}
		win := identifierTimeWindow{Start: start, End: start.Add(time.Minute)}
		return r4Observation{Role: role, Window: win, Logs: map[string][]r4LogEntry{r4OutputsMetricsStream: {{Attrs: attrs, Window: win}}}}
	}
	b := map[string]string{
		bucket("0.05"): "2", bucket("0.5"): "3", bucket("+Inf"): "3", sum: "0.12", count: "3",
		counter: "1", gauge: "2", oldest: "1.5",
	}
	h := map[string]string{
		bucket("0.05"): "1", bucket("0.5"): "3", bucket("+Inf"): "3", sum: "0.3", count: "3",
		counter: "1", gauge: "2", oldest: "2.5",
	}
	compare := func(h map[string]string) identifierComparisonResult {
		left, right := side("B", b), side("H", h)
		var cfg r4ComparisonConfig
		r4OutputsMetricsConfig(&cfg, left, right)
		return compareR4BToH(left, right, cfg)
	}
	if res := compare(h); !res.Equal {
		t.Fatalf("timings that differ with counts that match must compare equal: %v", res.Differences)
	}
	with := func(series, value string) map[string]string {
		out := maps.Clone(h)
		if value == "" {
			delete(out, series)
		} else {
			out[series] = value
		}
		return out
	}
	plus := maps.Clone(h)
	plus[r4OutputsPublishFailures+`{reason="failed"}`] = "1"
	for _, tc := range []struct {
		name, series string
		h            map[string]string
	}{
		{"a-counter-differing", counter, with(counter, "2")},
		{"a-plain-gauge-differing", gauge, with(gauge, "3")},
		{"a-histogram-count-differing", count, with(count, "4")},
		{"a-bucket-that-decreases-as-its-bound-rises", bucket("0.5"), with(bucket("0.5"), "0")},
		{"an-infinite-bucket-not-equal-to-its-count", bucket("+Inf"), with(bucket("+Inf"), "2")},
		{"a-negative-sum", sum, with(sum, "-0.1")},
		{"a-negative-gauge-in-seconds", oldest, with(oldest, "-1")},
		{"a-series-on-one-side-only", r4OutputsPublishFailures + `{reason="failed"}`, plus},
		{"a-series-the-other-side-lacks", gauge, with(gauge, "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := compare(tc.h)
			at := "log:" + r4OutputsMetricsStream + "[0]." + tc.series
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, at+" ") }) {
				t.Fatalf("must fail at %s: %v", at, res.Differences)
			}
		})
	}
}

func r4NativeCaseOutputsDestination(t *testing.T, h *identifierRefusalsHarness) {
	forms := r4NativeOutputForms("DESTCTRL..", "DESTREFAA\rDESTREFBB")
	forms = append(forms, r4NativeOutputForm{"other-refusal-too-large", strings.Repeat("s", 5000), false})
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) { r4NativeOutputsDestinationForm(t, h, form) })
	}
}

func r4NativeOutputsDestinationForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeOutputForm) {
	badSess := form.value
	badTopic := contracts.AgentTopicPrefix + badSess

	type destObs struct {
		r4OutputsBackground
		firstLine  string
		secondLine string
		refusedMap map[string]string
		allLines   []string
		askCreated time.Time
	}

	probe := func(t *testing.T, role string, input identifierRoleInput) destObs {
		t.Helper()
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:  role + "-d10",
			Input: input,
			Rig:   h.Rig,
		})
		defer eph.stop(t)

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D10 destination refusal")
		askBody, _ := json.Marshal(map[string]any{"question": "D10 destination ask?"})
		askAns, askObs := r4OutputsSetupSend(t, eph.Stack, "D10 create ask", http.StatusCreated, "/api/v1/issues/{key}/asks", identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/asks", Body: string(askBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d10-ask-" + role),
		})
		askID := r4OutputsSetupID(t, role, "D10 create ask", askAns)
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`INSERT INTO ask_followers (ask_id, session_id) VALUES ($1, $2)`, askID, badSess); err != nil {
			t.Fatalf("%s seed lone-CR ask_followers: %v", role, err)
		}
		// The answer prints the ask the setup made before the window opened, so its creation time
		// binds to the stored value each side read here, and its scope document to its counterpart.
		var askCreated time.Time
		if err := eph.Stack.Pool.QueryRow(context.Background(), `SELECT created_at FROM asks WHERE id = $1::uuid`, askID).Scan(&askCreated); err != nil {
			t.Fatalf("%s read D10 ask created_at: %v", role, err)
		}
		var askScope *string
		if err := eph.Stack.Pool.QueryRow(context.Background(), fieldRowAskScope, askID).Scan(&askScope); err != nil || askScope == nil {
			t.Fatalf("%s read D10 ask scope: scope=%v err=%v", role, askScope, err)
		}

		start := time.Now().UTC()
		beforeLen := len(eph.Stack.Process.Output.String())
		ansBody, _ := json.Marshal(map[string]any{"text": "clean answer triggering destination fan-out", "expected_edited_at": nil})
		// The outbox publishes the answer's event once each send reached NATS or was refused
		// (outbox/publisher.go settleEvent), and the answer's window ends once its events are
		// published, so the refusal and what it wrote are the answer's effects.
		cAns, cObs, _ := r4NativeSendRouted(t, eph.Stack, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/asks/" + askID + "/answer", Body: string(ansBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d10-answer-" + role),
		}, "/api/v1/asks/{id}/answer")
		if cAns.status != http.StatusOK && cAns.status != http.StatusCreated {
			t.Fatalf("%s D10 answer ask status=%d", role, cAns.status)
		}

		r4NativeWaitUntil(t, 12*time.Second, role+" outbox destination refused + stand-in refused logs", func() bool {
			out := eph.Stack.Process.Output.String()
			if beforeLen > len(out) {
				return false
			}
			slice := out[beforeLen:]
			return strings.Contains(slice, "dispatch outbox: destination refused") &&
				strings.Contains(slice, "dispatch outbox: the stand-in was refused too")
		})

		slice := eph.Stack.Process.Output.String()[beforeLen:]
		lines := strings.Split(slice, "\n")
		var firstLine, secondLine string
		var firstCount, secondCount int
		for _, line := range lines {
			if strings.Contains(line, "dispatch outbox: destination refused") {
				firstCount++
				firstLine = line
			}
			if strings.Contains(line, "dispatch outbox: the stand-in was refused too") {
				secondCount++
				secondLine = line
			}
		}
		if firstCount != 1 || secondCount != 1 {
			t.Errorf("%s D10 expected 1 refusal and 1 stand-in refusal line, got %d and %d", role, firstCount, secondCount)
		}

		var eventID int64
		var refusedRaw []byte
		r4NativeWaitUntil(t, 10*time.Second, role+" events.refused_destinations recorded", func() bool {
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT id, refused_destinations::text FROM events WHERE issue_key = $1 AND type = 'ask.answered' AND refused_destinations IS NOT NULL ORDER BY id DESC LIMIT 1`,
				issueKey).Scan(&eventID, &refusedRaw)
			return err == nil && len(refusedRaw) > 0
		})
		refusedMap := map[string]string{}
		if err := json.Unmarshal(refusedRaw, &refusedMap); err != nil {
			t.Fatalf("%s decode events.refused_destinations: %v", role, err)
		}

		win := identifierTimeWindow{Start: start, End: time.Now().UTC()}
		return destObs{
			r4OutputsBackground: r4OutputsBackground{
				obs: r4Observation{
					Role:    role,
					Answers: map[string]identifierObservedAnswer{"answer": cObs, "setup:ask": askObs},
					Logs: map[string][]r4LogEntry{
						"dest_refused":         {r4OutputsLine(firstLine, win), r4OutputsLine(secondLine, win)},
						r4OutputsMetricsStream: {r4OutputsMetrics(t, eph.Stack, win)},
					},
					Tables: map[string][]r4TableRow{
						"events": {{
							Key: "event=ask.answered",
							Columns: map[string]any{
								"refused_destinations": string(refusedRaw),
							},
						}},
					},
					Window: win,
				},
				ids: map[string][]string{"asks.id": {askID}, "issues.key": {issueKey}, "events.id": {strconv.FormatInt(eventID, 10)}, "artifacts.id": {*askScope}},
			},
			firstLine:  firstLine,
			secondLine: secondLine,
			refusedMap: refusedMap,
			allLines:   lines,
			askCreated: askCreated,
		}
	}

	raw := r4ExpectsRaw(h)
	var wOut, bOut *destObs
	if identifierRunsWarning(h) {
		w := probe(t, "W", h.Inputs.Warning)
		wOut = &w
	}
	if identifierRunsBase(h) {
		b := probe(t, "B", h.Inputs.Base)
		bOut = &b
	}
	hOut := probe(t, "H", h.Inputs.Head)
	var left destObs
	if wOut != nil {
		left = *wOut
	}
	if bOut != nil {
		left = *bOut
	}

	wantErr := fmt.Sprintf("not a subject NATS accepts: %q", r4NativeLoneCRWords)
	for label, pair := range map[string][2]string{"destination refused": {left.firstLine, hOut.firstLine}, "stand-in refused": {left.secondLine, hOut.secondLine}} {
		lFields, fields := parseSlogTextLine(pair[0]), parseSlogTextLine(pair[1])
		if raw {
			for _, attr := range []string{"topic", "error"} {
				r4RequireRaw(t, "H D10 "+label+" "+attr, "D10", lFields[attr], fields[attr])
			}
			continue
		}
		if form.hasLoneCR && fields["topic"] != r4NativeLoneCRWords {
			t.Errorf("H D10 %s topic=%q, want %q", label, fields["topic"], r4NativeLoneCRWords)
		}
		if form.hasLoneCR && fields["error"] != wantErr {
			t.Errorf("H D10 %s error=%q, want %q", label, fields["error"], wantErr)
		}
	}
	if _, ok := hOut.refusedMap[badTopic]; !ok || len(hOut.refusedMap) != 1 {
		t.Errorf("H D10 events.refused_destinations must retain raw lone-CR subject unchanged (keys=%d)", len(hOut.refusedMap))
	}
	if refused := r4OutputsMetricEntry(hOut.obs)[r4OutputsPublishFailures+`{reason="refused"}`]; refused != "1" {
		t.Errorf("H D10 refusal counted %q times, want once", refused)
	}
	var perms []r4PermittedTransform
	if form.hasLoneCR {
		perms = []r4PermittedTransform{
			{RuleID: "D10", Location: r4LogLocation("dest_refused", 0, "topic"), Kind: r4TransformWholeIdentifier, Slot: badTopic},
			{RuleID: "D10", Location: r4LogLocation("dest_refused", 0, "error"), Kind: r4TransformWholeIdentifier, Slot: badTopic, Quoted: true},
			{RuleID: "D10", Location: r4LogLocation("dest_refused", 1, "topic"), Kind: r4TransformWholeIdentifier, Slot: badTopic},
			{RuleID: "D10", Location: r4LogLocation("dest_refused", 1, "error"), Kind: r4TransformWholeIdentifier, Slot: badTopic, Quoted: true},
		}
	}
	var wSide, bSide *r4OutputsBackground
	var wObs, bObs *r4Observation
	if wOut != nil {
		wObs, wSide = &wOut.obs, &wOut.r4OutputsBackground
	}
	if bOut != nil {
		bObs, bSide = &bOut.obs, &bOut.r4OutputsBackground
	}
	bindAsk := func(cfg *r4ComparisonConfig, l, r destObs) {
		answer := cfg.AnswerConfigs["answer"]
		answer.IDPaths = map[string]string{"$.id": "asks.id"}
		answer.TimestampPaths = maps.Clone(answer.TimestampPaths)
		if answer.TimestampPaths == nil {
			answer.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		answer.TimestampPaths["$.created_at"] = identifierTimestampBinding{SourceColumn: "asks.created_at", LeftExpected: l.askCreated, RightExpected: r.askCreated, Preexisting: true}
		answer.TimestampPaths["$.answer.at"] = identifierTimestampBinding{SourceColumn: "asks.answer.at"}
		cfg.AnswerConfigs["answer"] = answer
	}
	configs := func() (wb, bh r4ComparisonConfig) {
		wb, bh = r4OutputsBackgroundConfigs(t, wSide, bSide, hOut.r4OutputsBackground, map[string]string{"event_id": "events.id"}, nil)
		if wOut != nil && bOut != nil {
			bindAsk(&wb, *wOut, *bOut)
			// The answer's ask.answered reaches the follower the case seeded, as a routed session.
			wb = r4WithWToB(wb, func(c *identifierWToBObservationCase) {
				c.Fixture.Predicted = map[string]identifierWToBPrediction{
					"setup:ask": r4OutputsAskOpenedPrediction(),
					"answer":    wtobPredictEvents(wtobPredictedEventOf("ask.answered")).Routed(badSess),
				}
			})
		}
		bindAsk(&bh, left, hOut)
		bh.Permitted = perms
		return wb, bh
	}
	wb, bh := configs()
	r4NativeAssertHead(t, raw, "r4/outputs/destination/"+form.name, wObs, bObs, hOut.obs, wb, bh)
	// The control changes the last seconds digit of the head answer's created_at, keeping its
	// length, so only the binding to the setup ask's stored value can refuse it.
	_, control := configs()
	if raw {
		control = r4RawComparison(control)
	}
	control.Control = true
	moved := hOut.obs
	moved.Answers = maps.Clone(hOut.obs.Answers)
	answer := moved.Answers["answer"]
	var printed struct {
		CreatedAt string `json:"created_at"`
	}
	if err := json.Unmarshal(answer.Body, &printed); err != nil || len(printed.CreatedAt) < len("2006-01-02T15:04:05") {
		t.Fatalf("r4/outputs/destination/%s: read the head answer's created_at %q: %v", form.name, printed.CreatedAt, err)
	}
	shifted := []byte(printed.CreatedAt)
	shifted[18] = '0' + (shifted[18]-'0'+1)%10
	quoted := []byte(`"created_at":"` + printed.CreatedAt + `"`)
	if !bytes.Contains(answer.Body, quoted) {
		t.Fatalf("r4/outputs/destination/%s: the head answer prints no %s", form.name, quoted)
	}
	answer.Body = bytes.Replace(answer.Body, quoted, []byte(`"created_at":"`+string(shifted)+`"`), 1)
	moved.Answers["answer"] = answer
	if res := compareR4BToH(left.obs, moved, control); res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "$.created_at") }) {
		t.Errorf("r4/outputs/destination/%s: an answer whose created_at is not the setup ask's stored value was not refused at $.created_at: %q", form.name, res.Differences)
	}
	if form.hasLoneCR {
		r4NativeAssertShown(t, raw, "r4/outputs/destination/"+form.name, "D10", r4NativeShown{lines: left.allLines}, r4NativeShown{lines: hOut.allLines},
			r4NativeLoneCRTokens("destination", form.value), nil)
	}
}

// r4OutputsDecidePasses is how many fallback passes over its decide copy each side's fallback window
// holds: the copy fails each pass and waits retry.Delay of its new attempt count, 1 s doubled per
// attempt, so its fifth pass comes about 15 s after its first and its sixth 16 s after that, far
// past the window's end.
const r4OutputsDecidePasses = 5

// r4OutputsDecideLine is the line the outbox logs for each fallback pass whose decide step fails
// over a copy (outbox/mentions.go publishFallbackCopies).
const r4OutputsDecideLine = "dispatch outbox: decide fallback copy"

// r4OutputsWindowAttempts is the attempt_count delta's after image holds for the fallback copy of
// comment to destination, and whether delta holds that copy.
func r4OutputsWindowAttempts(delta *identifierRequestEffectDelta, comment, destination string) (int, bool) {
	if delta == nil {
		return 0, false
	}
	for _, row := range delta.Tables["comment_fallback_copies"] {
		after, _ := row.Columns["after"].(map[string]any)
		if after["comment_id"] != comment || after["destination"] != destination {
			continue
		}
		text, _ := jsonScalarString(after["attempt_count"])
		n, err := strconv.Atoi(text)
		return n, err == nil
	}
	return 0, false
}

// r4OutputsDecidePassesLogged is nil where lines, a side's process output over its fallback window,
// hold exactly r4OutputsDecidePasses decide failures of comment's copy, and names the count where
// they hold another.
func r4OutputsDecidePassesLogged(lines []string, comment string) error {
	n := 0
	for _, line := range lines {
		if strings.Contains(line, r4OutputsDecideLine) && strings.Contains(line, comment) {
			n++
		}
	}
	if n != r4OutputsDecidePasses {
		return fmt.Errorf("the fallback window logged %d decide failures of the copy, want %d", n, r4OutputsDecidePasses)
	}
	return nil
}

// TestIdentifierR4OutputsDecidePassesCountEachLine holds the fallback window's count of decide
// passes (r4OutputsDecidePassesLogged) to exactly r4OutputsDecidePasses lines of the copy's own
// comment: one pass more or less fails, naming the count, and another comment's line counts none.
func TestIdentifierR4OutputsDecidePassesCountEachLine(t *testing.T) {
	t.Parallel()
	const comment = "0195d1a0-3242-7000-8000-00000000d30d"
	line := `level=ERROR msg="` + r4OutputsDecideLine + `" comment_id=` + comment + ` error="validate envelope: issued_at must be set"`
	other := strings.Replace(line, comment, "0195d1a0-3242-7000-8000-00000000d30e", 1)
	passes := func(n int) []string {
		out := []string{"level=INFO msg=\"dispatch outbox: fallback copy refused\" comment_id=" + comment, other}
		for range n {
			out = append(out, line)
		}
		return out
	}
	if err := r4OutputsDecidePassesLogged(passes(r4OutputsDecidePasses), comment); err != nil {
		t.Fatalf("exactly %d passes must hold: %v", r4OutputsDecidePasses, err)
	}
	for _, n := range []int{r4OutputsDecidePasses - 1, r4OutputsDecidePasses + 1} {
		if err := r4OutputsDecidePassesLogged(passes(n), comment); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("logged %d decide failures", n)) {
			t.Errorf("%d passes must fail naming the count: %v", n, err)
		}
	}
}

// TestIdentifierR4OutputsWindowAttemptsReadsTheCopysRow holds the fallback window's end check
// (r4OutputsWindowAttempts) to the attempt count of the decide copy's own row in the window's after
// image: another destination's row of the same comment is not it, and a window without the row
// reports none, so a sixth pass before the window ends fails the case by its count.
func TestIdentifierR4OutputsWindowAttemptsReadsTheCopysRow(t *testing.T) {
	t.Parallel()
	const comment, dest = "0195d1a0-3242-7000-8000-00000000d30d", "notifications.agent.FBCTRL..decide"
	row := func(destination, attempts string) r4TableRow {
		return r4TableRow{Columns: map[string]any{"operation": "added", "after": map[string]any{
			"comment_id": comment, "destination": destination, "attempt_count": json.Number(attempts),
		}}}
	}
	delta := &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{
		"comment_fallback_copies": {row(dest+".dead", "10"), row(dest, "6")},
	}}
	if got, ok := r4OutputsWindowAttempts(delta, comment, dest); !ok || got != 6 {
		t.Errorf("the decide copy's row holds 6 attempts, read %d (found=%t)", got, ok)
	}
	if got, ok := r4OutputsWindowAttempts(&identifierRequestEffectDelta{}, comment, dest); ok {
		t.Errorf("a window without the copy's row must report none, read %d", got)
	}
}

// TestIdentifierR4OutputsFallbackAnswerHoldsEachSidesPasses holds the answer that fallback's wake
// issue creation gives its pass window (r4ObserveWindow puts that window's delta on it) to each
// side's own passes of the decide copy, as the comparison binds the copy's row: the same attempt
// count, each next attempt its own side's write time inside its window plus that attempt's back-off,
// binds; counts that differ fail, as the wake's own short window held 3 on B and 2 on H in run
// 20261221T103050Z-fb733720feb4-2e28; and a fifth attempt whose next attempt no write inside its
// window plus the fifth attempt's back-off gives, a pass the row does not record, fails.
func TestIdentifierR4OutputsFallbackAnswerHoldsEachSidesPasses(t *testing.T) {
	t.Parallel()
	const lComment, rComment = "0195d1a0-3242-7000-8000-00000000d301", "0195d1a0-3242-7000-8000-00000000d302"
	const dest = "notifications.agent.FBCTRL..BSAA\\rFBCTRL..BSBB.decide"
	start := time.Date(2026, 12, 21, 11, 6, 9, 0, time.UTC)
	// side is one side's pass window of 16 s from start plus from, whose decide copy holds attempts
	// and next attempt next past the window's start.
	side := func(role, comment string, from time.Duration, attempts int, next time.Duration) r4OutputsBackground {
		win := identifierTimeWindow{Start: start.Add(from), End: start.Add(from + 16*time.Second)}
		row := r4TableRow{Key: "comment_id=" + comment + ",destination=" + dest, Columns: map[string]any{"operation": "added", "after": map[string]any{
			"comment_id": comment, "destination": dest, "attempt_count": json.Number(strconv.Itoa(attempts)),
			"next_attempt_at": win.Start.Add(next).Format(time.RFC3339Nano),
		}}}
		delta := wtobFxDelta(win, map[string][]r4TableRow{"comment_fallback_copies": {row}}, nil, nil)
		answer := identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusCreated, Header: http.Header{}, Body: []byte(`{}`), Window: win, RequestEffects: delta}
		return r4OutputsBackground{
			obs: r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{"fallback": answer}, Window: win},
			ids: map[string][]string{"comments.id": {comment}},
		}
	}
	equal := func(b, h r4OutputsBackground) identifierComparisonResult {
		var cfg r4ComparisonConfig
		r4OutputsBackgroundConfig(t, &cfg, b, h, map[string]string{"comment_id": "comments.id"}, nil)
		return compareR4BToH(b.obs, h.obs, cfg)
	}
	// Each fifth pass writes at 15 s into its window and waits 16 s.
	b := side("B", lComment, 0, r4OutputsDecidePasses, 31*time.Second)
	if res := equal(b, side("H", rComment, time.Minute, r4OutputsDecidePasses, 30*time.Second)); !res.Equal {
		t.Fatalf("each side's fifth pass, its next attempt its own write time plus the fifth attempt's back-off, must bind: %v", res.Differences)
	}
	for name, h := range map[string]r4OutputsBackground{
		"the-head's-fourth-pass-where-b-ran-five":               side("H", rComment, time.Minute, r4OutputsDecidePasses-1, 23*time.Second),
		"the-wake-window's-count-of-two-against-five":           side("H", rComment, time.Minute, 2, 17*time.Second),
		"a-fifth-attempt-whose-next-attempt-no-fifth-pass-gave": side("H", rComment, time.Minute, r4OutputsDecidePasses, 10*time.Second),
	} {
		if equal(b, h).Equal {
			t.Errorf("%s compared equal", name)
		}
	}
	if equal(side("B", lComment, 0, 3, 7*time.Second), side("H", rComment, time.Minute, 2, 3*time.Second)).Equal {
		t.Error("the wake's own window's counts, 3 on B and 2 on H, compared equal")
	}
}

func r4NativeCaseOutputsFallback(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeOutputForms("FBCTRL..", "FBCOPYAA\rFBCOPYBB") {
		t.Run(form.name, func(t *testing.T) { r4NativeOutputsFallbackForm(t, h, form) })
	}
}

func r4NativeOutputsFallbackForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeOutputForm) {
	badDest := contracts.AgentTopicPrefix + form.value

	type fbObs struct {
		r4OutputsBackground
		refusedLine    string
		withdrawnLine  string
		deadLetterLine string
		decideLine     string
		allLines       []string
	}

	// No pass ever settles the dead-letter and decide rows a probe seeds, so each role's probe runs
	// on a stack of its own that ends with it, where no later case's settle waits on them.
	probe := func(t *testing.T, role string, input identifierRoleInput) fbObs {
		t.Helper()
		eph := r4NativeStartProbeStack(t, h, role+"-d30", input)
		defer eph.stop(t)
		s := eph.Stack
		issueKey := r4NativeCreateIssueForced(t, s, "D30 fallback destination")

		setups := map[string]identifierObservedAnswer{}
		comment := func(name, text string) string {
			ans, observed := r4OutputsSetupSend(t, s, "D30 "+name+" comment", http.StatusCreated, "/api/v1/issues/{key}/comments", identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/comments", Body: `{"body":` + strconv.Quote(text) + `}`,
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d30-" + name + "-" + s.Role),
			})
			setups["setup:"+name] = observed
			return r4OutputsSetupID(t, s.Role, "D30 "+name+" comment", ans)
		}
		var cOut, dcOut, decideComment struct{ ID string }
		cOut.ID = comment("refused", "D30 fallback refused comment")
		var eventID int64
		if err := s.Pool.QueryRow(context.Background(),
			`SELECT id FROM events WHERE issue_key = $1 AND type = 'comment.created' ORDER BY id DESC LIMIT 1`, issueKey).Scan(&eventID); err != nil {
			t.Fatalf("%s find D30 refused event_id: %v", s.Role, err)
		}

		dcOut.ID = comment("withdrawn", "D30 fallback withdrawn comment")
		var delEventID int64
		if err := s.Pool.QueryRow(context.Background(),
			`SELECT id FROM events WHERE issue_key = $1 AND type = 'comment.created' ORDER BY id DESC LIMIT 1`, issueKey).Scan(&delEventID); err != nil {
			t.Fatalf("%s find D30 withdrawn event_id: %v", s.Role, err)
		}
		_, setups["setup:withdraw"] = r4OutputsSetupSend(t, s, "D30 withdraw comment", http.StatusOK, "/api/v1/comments/{id}", identifierBuiltRequest{
			Method: http.MethodDelete, Path: "/api/v1/comments/" + dcOut.ID,
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d30-del-" + s.Role),
		})

		decideComment.ID = comment("decide", "D30 fallback envelope failure")
		var decideEventID int64
		r4NativeWaitUntil(t, 15*time.Second, s.Role+" D30 decide event's initial publication", func() bool {
			return s.Pool.QueryRow(context.Background(), `
				SELECT id FROM events WHERE issue_key = $1 AND type = 'comment.created'
				AND id > $2 AND published_at IS NOT NULL ORDER BY id DESC LIMIT 1`, issueKey, delEventID).Scan(&decideEventID) == nil
		})
		// An epoch issue time makes the native envelope validator fail before any send.
		if _, err := s.Pool.Exec(context.Background(), `UPDATE events SET created_at = 'epoch' WHERE id = $1`, decideEventID); err != nil {
			t.Fatalf("%s inject D30 envelope validation failure: %v", s.Role, err)
		}
		// The keyword fill and the persisted event horizon key what they stored on this event's
		// created_at, so to them the epoch is a reset of the log, which each takes up here rather
		// than inside the window (r4EventLogResetOwed).
		if err := r4AwaitEventLogReset(context.Background(), s.Pool, identifierKeywordFillBound, r4EventLogResetPoll); err != nil {
			t.Fatalf("%s D30: %v", s.Role, err)
		}
		release := r4RequireAtWindows(t, s.Pool, "the event log's readers taking up the decide event's epoch time", func(ctx context.Context) (string, error) {
			return r4EventLogResetOwed(ctx, s.Pool)
		})

		start := time.Now().UTC()
		beforeLen := len(s.Process.Output.String())
		// The pass's writes, from the copies the case seeds to the records the pass makes, are the
		// case's effects. The decide copy fails each pass and backs off by retry.Delay of its new
		// attempt count, so the window ends once that copy holds r4OutputsDecidePasses attempts,
		// with its next pass 16 s away: every side's window holds the same passes. Its
		// next_attempt_at, and the dead-letter copy's, bind through the back-off of each row's own
		// attempt count (bindBackoff).
		window := beginR4Window(t, s.Pool, s.Role+" D30 fallback pass")
		release()
		if _, err := s.Pool.Exec(context.Background(), `
			INSERT INTO comment_fallback_copies
				(comment_id, destination, event_id, session_id, next_attempt_at, attempt_count)
			VALUES ($1, $2, -1, 'r4-d30-dead-sid', now(), 9)
		`, cOut.ID, badDest+".dead"); err != nil {
			t.Fatalf("%s seed missing-event fallback failure: %v", s.Role, err)
		}
		if _, err := s.Pool.Exec(context.Background(), `
			INSERT INTO comment_fallback_copies (comment_id, destination, event_id, session_id, next_attempt_at)
			VALUES ($1, $2, $3, 'r4-d30-refused-sid', now()), ($4, $2, $5, 'r4-d30-withdrawn-sid', now())
		`, cOut.ID, badDest, eventID, dcOut.ID, delEventID); err != nil {
			t.Fatalf("%s seed D30 comment_fallback_copies rows: %v", s.Role, err)
		}
		if _, err := s.Pool.Exec(context.Background(), `
			INSERT INTO comment_fallback_copies (comment_id, destination, event_id, session_id, next_attempt_at)
			VALUES ($1, $2, $3, 'r4-d30-decide-sid', now())`,
			decideComment.ID, badDest+".decide", decideEventID); err != nil {
			t.Fatalf("%s seed D30 decide fallback row: %v", s.Role, err)
		}
		// The wake's answer is the pass window's own (r4ObserveWindow puts the window's delta on
		// it), compared beside the case's others: its send's own window ends where its settle does,
		// with the decide copy still backing off, so it holds a pass count of its own on each side,
		// where the pass window ends at r4OutputsDecidePasses. Its title shares no word with the
		// case's comments: two of them would match a word alike and rank level in its related-item
		// check, which offers each side's own least id of them.
		_, setups["fallback"] = r4NativeCreateIssueForcedAnswer(t, s, "outbox wake")

		var refPublished, wdPublished bool
		var refAttempts, wdAttempts int
		r4NativeWaitUntil(t, 15*time.Second, s.Role+" outbox fallback pass settles both rows", func() bool {
			var s1, s2 bool
			err1 := s.Pool.QueryRow(context.Background(),
				`SELECT settled_at IS NOT NULL, published, attempt_count FROM comment_fallback_copies WHERE comment_id = $1 AND destination = $2`,
				cOut.ID, badDest).Scan(&s1, &refPublished, &refAttempts)
			err2 := s.Pool.QueryRow(context.Background(),
				`SELECT settled_at IS NOT NULL, published, attempt_count FROM comment_fallback_copies WHERE comment_id = $1 AND destination = $2`,
				dcOut.ID, badDest).Scan(&s2, &wdPublished, &wdAttempts)
			return err1 == nil && err2 == nil && s1 && s2
		})
		var deadAttempts int
		r4NativeWaitUntil(t, 10*time.Second, s.Role+" fallback dead-letter threshold", func() bool {
			return s.Pool.QueryRow(context.Background(), `
				SELECT attempt_count FROM comment_fallback_copies WHERE comment_id = $1 AND destination = $2
			`, cOut.ID, badDest+".dead").Scan(&deadAttempts) == nil && deadAttempts == 10
		})
		var decideAttempts int
		var decideUnsettled, decidePublished, decideRetry bool
		r4NativeWaitUntil(t, 40*time.Second, fmt.Sprintf("%s D30 decide copy holds %d failed attempts", s.Role, r4OutputsDecidePasses), func() bool {
			return s.Pool.QueryRow(context.Background(), `
				SELECT attempt_count, settled_at IS NULL, published, next_attempt_at > clock_timestamp()
				FROM comment_fallback_copies WHERE comment_id = $1 AND destination = $2`,
				decideComment.ID, badDest+".decide").Scan(&decideAttempts, &decideUnsettled, &decidePublished, &decideRetry) == nil &&
				decideAttempts >= r4OutputsDecidePasses && decideUnsettled && !decidePublished && decideRetry
		})
		effects := window.end(t)
		if got, ok := r4OutputsWindowAttempts(effects, decideComment.ID, badDest+".decide"); !ok || got != r4OutputsDecidePasses {
			t.Fatalf("%s D30 the decide copy's window ended at attempt_count %d (found=%t), want %d", s.Role, got, ok, r4OutputsDecidePasses)
		}

		lines := strings.Split(s.Process.Output.String()[beforeLen:], "\n")
		var refusedLine, withdrawnLine string
		var deadLetterLine, decideLine string
		for _, line := range lines {
			if strings.Contains(line, "dispatch outbox: fallback copy refused") && strings.Contains(line, cOut.ID) {
				refusedLine = line
			}
			if strings.Contains(line, "dispatch outbox: a fallback copy of a deleted comment is withdrawn, so nothing is sent") && strings.Contains(line, dcOut.ID) {
				withdrawnLine = line
			}
			if strings.Contains(line, "dispatch outbox: fallback copy reached dead-letter threshold") && strings.Contains(line, cOut.ID) {
				deadLetterLine = line
			}
			if strings.Contains(line, r4OutputsDecideLine) && strings.Contains(line, decideComment.ID) {
				decideLine = line
			}
		}
		if refusedLine == "" || withdrawnLine == "" {
			t.Fatalf("%s D30 missing fallback log lines (refused=%v withdrawn=%v)", s.Role, refusedLine != "", withdrawnLine != "")
		}
		if deadLetterLine == "" {
			t.Fatalf("%s D30 missing native dead-letter log", s.Role)
		}
		if decideLine == "" || parseSlogTextLine(decideLine)["error"] != "validate envelope: issued_at must be set" {
			t.Fatalf("%s D30 missing native decide/validation failure", s.Role)
		}
		if err := r4OutputsDecidePassesLogged(lines, decideComment.ID); err != nil {
			t.Fatalf("%s D30 %v", s.Role, err)
		}
		win := identifierTimeWindow{Start: start, End: time.Now().UTC()}
		obs := r4Observation{
			Role:    role,
			Answers: setups,
			Logs: map[string][]r4LogEntry{
				"fallback":             {r4OutputsLine(refusedLine, win), r4OutputsLine(withdrawnLine, win)},
				"dead_letter":          {r4OutputsLine(deadLetterLine, win)},
				"decide":               {r4OutputsLine(decideLine, win)},
				r4OutputsMetricsStream: {r4OutputsMetrics(t, s, win)},
			},
			Tables: map[string][]r4TableRow{
				"comment_fallback_copies": {
					{Key: "row=refused", Columns: map[string]any{"published": refPublished, "attempt_count": float64(refAttempts)}},
					{Key: "row=withdrawn", Columns: map[string]any{"published": wdPublished, "attempt_count": float64(wdAttempts)}},
					{Key: "row=dead-letter", Columns: map[string]any{"attempt_count": float64(deadAttempts)}},
					{Key: "row=decide", Columns: map[string]any{
						"attempt_count": float64(decideAttempts), "unsettled": decideUnsettled,
						"published": decidePublished, "retry_scheduled": decideRetry,
					}},
				},
			},
			Window: win,
		}
		r4ObserveWindow(&obs, "fallback", effects)
		return fbObs{
			r4OutputsBackground: r4OutputsBackground{
				obs: obs,
				ids: map[string][]string{
					"comments.id": {cOut.ID, dcOut.ID, decideComment.ID},
					"events.id":   {strconv.FormatInt(eventID, 10), strconv.FormatInt(delEventID, 10), strconv.FormatInt(decideEventID, 10)},
					"issues.key":  {issueKey},
				},
			},
			refusedLine:    refusedLine,
			withdrawnLine:  withdrawnLine,
			deadLetterLine: deadLetterLine,
			decideLine:     decideLine,
			allLines:       lines,
		}
	}

	raw := r4ExpectsRaw(h)
	var wOut, bOut *fbObs
	var wSide, bSide *r4OutputsBackground
	var wObs, bObs *r4Observation
	var left fbObs
	if identifierRunsWarning(h) {
		w := probe(t, "W-r4", h.Inputs.Warning)
		wOut, left = &w, w
		wSide, wObs = &wOut.r4OutputsBackground, &wOut.obs
	}
	if identifierRunsBase(h) {
		b := probe(t, "B", h.Inputs.Base)
		bOut, left = &b, b
		bSide, bObs = &bOut.r4OutputsBackground, &bOut.obs
	}
	hOut := probe(t, h.Inputs.Head.Role, h.Inputs.Head)

	if raw {
		for label, pair := range map[string][2]string{
			"refused":     {left.refusedLine, hOut.refusedLine},
			"withdrawn":   {left.withdrawnLine, hOut.withdrawnLine},
			"dead-letter": {left.deadLetterLine, hOut.deadLetterLine},
			"decide":      {left.decideLine, hOut.decideLine},
		} {
			lFields, hFields := parseSlogTextLine(pair[0]), parseSlogTextLine(pair[1])
			for _, attr := range []string{"destination", "error"} {
				r4RequireRaw(t, "H D30 "+label+" line "+attr, "D30", lFields[attr], hFields[attr])
			}
		}
	} else {
		rf := parseSlogTextLine(hOut.refusedLine)
		wf := parseSlogTextLine(hOut.withdrawnLine)
		wantErr := fmt.Sprintf("not a subject NATS accepts: %q", r4NativeLoneCRWords)
		if form.hasLoneCR && (rf["destination"] != r4NativeLoneCRWords || rf["error"] != wantErr) {
			t.Errorf("H D30 refused line destination=%q error=%q, want %q / %q", rf["destination"], rf["error"], r4NativeLoneCRWords, wantErr)
		}
		if form.hasLoneCR && wf["destination"] != r4NativeLoneCRWords {
			t.Errorf("H D30 withdrawn line destination=%q, want %q", wf["destination"], r4NativeLoneCRWords)
		}
		if form.hasLoneCR && parseSlogTextLine(hOut.deadLetterLine)["destination"] != r4NativeLoneCRWords {
			t.Error("H D30 dead-letter destination did not protect the whole identifier")
		}
		if form.hasLoneCR && parseSlogTextLine(hOut.decideLine)["destination"] != r4NativeLoneCRWords {
			t.Error("H D30 decide destination did not protect the whole identifier")
		}
	}
	var perms []r4PermittedTransform
	if form.hasLoneCR {
		perms = []r4PermittedTransform{
			{RuleID: "D30", Location: r4LogLocation("fallback", 0, "destination"), Kind: r4TransformWholeIdentifier, Slot: badDest},
			{RuleID: "D30", Location: r4LogLocation("fallback", 0, "error"), Kind: r4TransformWholeIdentifier, Slot: badDest, Quoted: true},
			{RuleID: "D30", Location: r4LogLocation("fallback", 1, "destination"), Kind: r4TransformWholeIdentifier, Slot: badDest},
			{RuleID: "D30", Location: r4LogLocation("dead_letter", 0, "destination"), Kind: r4TransformWholeIdentifier, Slot: badDest + ".dead"},
			{RuleID: "D30", Location: r4LogLocation("decide", 0, "destination"), Kind: r4TransformWholeIdentifier, Slot: badDest + ".decide"},
		}
	}
	wb, bh := r4OutputsBackgroundConfigs(t, wSide, bSide, hOut.r4OutputsBackground, map[string]string{"comment_id": "comments.id"}, nil)
	if wSide != nil && bSide != nil {
		// A person's comment, and its withdrawal, on an issue r4NativeCreateIssueForced made reach the
		// issue's creator, whom its primary document credits, as a routed session.
		comment := wtobPredictEvents(wtobPredictedEventOf("comment.created")).Routed(idRefSharedAgentSess)
		wb = r4WithWToB(wb, func(c *identifierWToBObservationCase) {
			c.Fixture.Predicted = map[string]identifierWToBPrediction{
				"setup:refused":   comment,
				"setup:withdrawn": comment,
				"setup:decide":    comment,
				"setup:withdraw":  wtobPredictEvents(wtobPredictedEventOf("comment.deleted")).Routed(idRefSharedAgentSess),
				"fallback":        *r4NativeIssueCreatedPrediction(),
			}
		})
	}
	bh.Permitted = perms
	r4NativeAssertHead(t, raw, "r4/outputs/fallback/"+form.name, wObs, bObs, hOut.obs, wb, bh)
	if form.hasLoneCR {
		r4NativeAssertShown(t, raw, "r4/outputs/fallback/"+form.name, "D30", r4NativeShown{lines: left.allLines}, r4NativeShown{lines: hOut.allLines},
			r4NativeLoneCRTokens("destination", form.value), nil)
	}
}

// r4OutputsHeldRecipients is the write_recipients the held case's comment answer carries on B
// (identifierWToBFixture.AnswerRecipients), built from the case's setup, never from B's answer: a
// person's comment on an issue with no route and no claim reaches each session the issue's primary
// document credits, here its creator alone, as a routed session (outbox/recipients.go:45-55 and
// :100-112, outbox/write_recipients.go:100-103 at B); and its one mention, which the comment's write
// opens as attempt 1, pending (api/delivery_intents.go:65-66), and whose send waits behind the
// case's staged event, is that session's attempt (api/write_recipients.go:328-343). The fixture
// sessions follow no topic, so nobody is subscribed, and nobody else wrote in the comment's thread,
// so no Inbox is named.
func r4OutputsHeldRecipients(creator, mentioned, delivery, comment string, event int64) expectedWriteRecipients {
	return expectedWriteRecipients{Known: true, EventIDs: []int64{event}, Items: []expectedRecipientItem{
		{Kind: "session", ID: creator, State: "routed"},
		{Kind: "session", ID: mentioned, State: "attempted", Attempts: []expectedRecipientAttempt{{
			ItemID: comment, Target: "session:" + mentioned, SessionID: &mentioned, State: "pending", Delivery: delivery, Attempt: 1,
		}}},
	}}
}

func r4NativeCaseOutputsHeld(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok  = "HELDERRAA"
		rightTok = "HELDERRBB"
		destL    = "HELDDSTAA"
		destR    = "HELDDSTBB"
		badDest  = contracts.AgentTopicPrefix + destL + "\r" + destR
		sid      = "r4-d36-sess"
		delivery = "aside"
	)
	type heldControl struct {
		name       string
		errText    string
		hasLoneCR  bool
		destLoneCR bool
	}
	controls := []heldControl{
		{name: "lone-cr", errText: `publish route "role:test": holder "` + leftTok + "\r" + rightTok + `" has not heartbeated`, hasLoneCR: true, destLoneCR: true},
		{name: "lone-cr-error-clean-destination", errText: `publish route "role:test": holder "` + leftTok + "\r" + rightTok + `" has not heartbeated`, hasLoneCR: true},
		{name: "clean-error-lone-cr-destination", errText: `publish route "role:test": holder "HELDDSTORD-clean" has not heartbeated`, destLoneCR: true},
		{name: "ordinary", errText: `publish route "role:test": holder "HELDORDAA-clean" has not heartbeated`, hasLoneCR: false},
		{name: "lf", errText: "publish route \"role:test\": LFAA\nLFBB", hasLoneCR: false},
		{name: "mixed", errText: "publish route \"role:test\": MXAA\rMID\r\nMXBB", hasLoneCR: true, destLoneCR: true},
		{name: "crlf", errText: "publish route \"role:test\": line1\r\nline2", hasLoneCR: false},
		{name: "literal", errText: `publish route "role:test": lit\rvalue`, hasLoneCR: false},
	}

	type heldResult struct {
		apiLines    map[string]string
		outboxLines map[string]string
		allLines    []string
		rows        map[string]map[string][]r4TableRow
		setups      map[string]identifierObservedAnswer
		recipients  map[string]expectedWriteRecipients
		metrics     r4LogEntry
		ids         map[string][]string
		window      identifierTimeWindow
	}

	driveRole := func(t *testing.T, role string, input identifierRoleInput) heldResult {
		t.Helper()
		_, directNATS := testnats.Start(t)
		bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
		bustest.ProvisionURL(t, directNATS, 1)
		dispNATSProxy := testnats.StartProxy(t, directNATS)

		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d36",
			Input:           input,
			Rig:             h.Rig,
			NATSURL:         directNATS,
			ListenerNATSURL: directNATS,
			DispatchNATSURL: dispNATSProxy.URL(),
		})
		defer eph.stop(t)
		// The window opens before the seeds, so every time the compared rows hold falls in it.
		seeded := time.Now().UTC()

		if reg := r4NativeRegisterSession(t, eph.Stack, sid, map[string]any{"capabilities": []string{"aside"}}); reg.status != http.StatusOK {
			t.Fatalf("%s register D36 session status=%d", role, reg.status)
		}

		issueByCtrl := map[string]string{}
		documentByCtrl := map[string]string{}
		commentByCtrl := map[string]string{}
		earlierByCtrl := map[string]int64{}
		commentEventByCtrl := map[string]int64{}

		for _, tc := range controls {
			ikey := r4NativeCreateIssueForced(t, eph.Stack, "D36 held "+tc.name)
			issueByCtrl[tc.name] = ikey
			// The staged event's payload names the issue's primary document, made with the issue.
			documentByCtrl[tc.name] = r4OutputsReadIssue(t, eph.Stack, ikey).document
			var earlierID int64
			if err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT id FROM events WHERE issue_key = $1 ORDER BY id DESC LIMIT 1`, ikey).Scan(&earlierID); err != nil {
				t.Fatalf("%s find D36 earlier event for %s: %v", role, tc.name, err)
			}
			earlierByCtrl[tc.name] = earlierID
			// Wait for initial publish then rewind the earlier event to unpublished with its control publish_error and future retry.
			r4NativeWaitUntil(t, 10*time.Second, role+" "+tc.name+" initial event published", func() bool {
				var pub bool
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT published_at IS NOT NULL FROM events WHERE id = $1`, earlierID).Scan(&pub) == nil && pub
			})
			topicKey := "notifications.dispatch.issue." + ikey
			if _, err := eph.Stack.Pool.Exec(context.Background(), `
				UPDATE events
				SET published_at = NULL,
				    publish_error = $2,
				    attempt_count = 3,
				    next_attempt_at = now() + interval '1 hour',
				    published_destinations = '{}'::text[],
				    owed_keys = ARRAY[$3::text],
				    owed_seq = (SELECT last_seq FROM issues WHERE key = $4)
				WHERE id = $1
			`, earlierID, tc.errText, topicKey, ikey); err != nil {
				t.Fatalf("%s stage earlier unpublished event %s: %v", role, tc.name, err)
			}
		}

		beforeLen := len(eph.Stack.Process.Output.String())
		// Each comment's event and mention send wait behind its issue's staged event from its commit
		// on, as the case means them to, which a window's settle and opening read as work owed, so
		// each comment is a setup step compared alone (r4OutputsSetupAlone).
		setups := map[string]identifierObservedAnswer{}
		recipients := map[string]expectedWriteRecipients{}
		for _, tc := range controls {
			ikey := issueByCtrl[tc.name]
			cmtBody, _ := json.Marshal(map[string]any{
				"body":     "D36 held mention " + tc.name,
				"delivery": delivery,
				"mentions": []map[string]any{{"target": "session:" + sid}},
			})
			name := "D36 create comment " + tc.name
			cAns, observed := r4OutputsSetupAlone(t, eph.Stack, name, http.StatusCreated, "/api/v1/issues/{key}/comments", identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + ikey + "/comments", Body: string(cmtBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d36-cmt-" + role + "-" + tc.name),
			})
			setups[tc.name] = observed
			commentByCtrl[tc.name] = r4OutputsSetupID(t, role, name, cAns)
			var cmtEventID int64
			if err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT id FROM events WHERE issue_key = $1 AND type = 'comment.created' ORDER BY id DESC LIMIT 1`, ikey).Scan(&cmtEventID); err != nil {
				t.Fatalf("%s find D36 comment event %s: %v", role, tc.name, err)
			}
			commentEventByCtrl[tc.name] = cmtEventID
			recipients[tc.name] = r4OutputsHeldRecipients(idRefSharedAgentSess, sid, delivery, commentByCtrl[tc.name], cmtEventID)
			fbDest := contracts.AgentTopicPrefix + "r4-d36-fb-" + tc.name
			if tc.destLoneCR {
				fbDest = badDest
			}
			if _, err := eph.Stack.Pool.Exec(context.Background(), `
				INSERT INTO comment_fallback_copies (comment_id, destination, event_id, session_id, next_attempt_at)
				VALUES ($1, $2, $3, $4, now())
			`, commentByCtrl[tc.name], fbDest, cmtEventID, "r4-d36-fb-"+tc.name); err != nil {
				t.Fatalf("%s seed D36 fallback copy %s: %v", role, tc.name, err)
			}
		}

		// W writes an API held-WARN line at the comment's create and the outbox's line later; B and H
		// write the outbox's alone, since the relay sends a mention after the write commits
		// (8c455a1c, #10316), so the wait holds W to both and B and H to the outbox's.
		const (
			apiMarker    = "dispatch: a comment mention's send waits behind an earlier event of its owner"
			outboxMarker = "dispatch outbox: a fallback copy of a mention waits behind an earlier event of its owner"
		)
		apiLines := map[string]string{}
		outboxLines := map[string]string{}
		writesAPILine := role == "W"
		sites := role + " the outbox held-WARN site for every control"
		if writesAPILine {
			sites = role + " both API and outbox held-WARN sites for every control"
		}

		r4NativeWaitUntil(t, 95*time.Second, sites, func() bool {
			out := eph.Stack.Process.Output.String()
			if beforeLen > len(out) {
				return false
			}
			for _, line := range strings.Split(out[beforeLen:], "\n") {
				if strings.Contains(line, apiMarker) {
					f := parseSlogTextLine(line)
					for _, tc := range controls {
						if f["comment"] == commentByCtrl[tc.name] {
							apiLines[tc.name] = line
						}
					}
				}
				if strings.Contains(line, outboxMarker) {
					f := parseSlogTextLine(line)
					for _, tc := range controls {
						if f["comment_id"] == commentByCtrl[tc.name] {
							outboxLines[tc.name] = line
						}
					}
				}
			}
			return (!writesAPILine || len(apiLines) == len(controls)) && len(outboxLines) == len(controls)
		})
		if !writesAPILine && len(apiLines) > 0 {
			t.Errorf("%s wrote an API held-WARN line for %d controls, which its build no longer writes", role, len(apiLines))
		}

		rows := map[string]map[string][]r4TableRow{}
		for _, tc := range controls {
			var readBack string
			if err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT publish_error FROM events WHERE id = $1`, earlierByCtrl[tc.name]).Scan(&readBack); err != nil {
				t.Fatalf("%s read back D36 publish_error %s: %v", role, tc.name, err)
			}
			if readBack != tc.errText {
				t.Errorf("%s D36 %s rewrote historical events.publish_error", role, tc.name)
			}
			label := "control=" + tc.name
			rows[tc.name] = map[string][]r4TableRow{
				"events":                  r4OutputsRows(t, eph.Stack, "events", label, `id = $1`, earlierByCtrl[tc.name]),
				"comment_fallback_copies": r4OutputsRows(t, eph.Stack, "comment_fallback_copies", label, `comment_id = $1`, commentByCtrl[tc.name]),
				"comment_deliveries":      r4OutputsRows(t, eph.Stack, "comment_deliveries", label, `comment_id = $1 ORDER BY attempt`, commentByCtrl[tc.name]),
			}
		}
		metrics := r4OutputsMetrics(t, eph.Stack, identifierTimeWindow{})

		ids := map[string][]string{}
		for _, tc := range controls {
			ids["comments.id"] = append(ids["comments.id"], commentByCtrl[tc.name])
			ids["events.id"] = append(ids["events.id"], strconv.FormatInt(earlierByCtrl[tc.name], 10), strconv.FormatInt(commentEventByCtrl[tc.name], 10))
			ids["issues.key"] = append(ids["issues.key"], issueByCtrl[tc.name])
			ids["artifacts.id"] = append(ids["artifacts.id"], documentByCtrl[tc.name])
		}
		window := identifierTimeWindow{Start: seeded, End: time.Now().UTC()}
		metrics.Window = window
		return heldResult{
			apiLines:    apiLines,
			outboxLines: outboxLines,
			allLines:    strings.Split(eph.Stack.Process.Output.String()[beforeLen:], "\n"),
			rows:        rows,
			setups:      setups,
			recipients:  recipients,
			metrics:     metrics,
			ids:         ids,
			window:      window,
		}
	}

	raw := r4ExpectsRaw(h)
	var wRes, bRes, hRes heldResult
	if identifierRunsWarning(h) {
		wRes = driveRole(t, "W", h.Inputs.Warning)
	}
	complete := identifierRunsBase(h)
	if complete {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			bRes = driveRole(t, "B", h.Inputs.Base)
		}()
		go func() {
			defer wg.Done()
			hRes = driveRole(t, "H", h.Inputs.Head)
		}()
		wg.Wait()
	} else {
		hRes = driveRole(t, "H", h.Inputs.Head)
	}
	// wRight is the right side of the W comparison, the head in production mode, which runs no B.
	leftRes, wRight := wRes, hRes
	if complete {
		leftRes, wRight = bRes, bRes
	}

	for _, tc := range controls {
		obxH := parseSlogTextLine(hRes.outboxLines[tc.name])
		if raw {
			obxL := parseSlogTextLine(leftRes.outboxLines[tc.name])
			r4RequireRaw(t, "H D36 "+tc.name+" outbox held-WARN publish_error", "D36", obxL["publish_error"], obxH["publish_error"])
			r4RequireRaw(t, "H D36 "+tc.name+" outbox held-WARN destination", "D36", obxL["destination"], obxH["destination"])
		} else {
			wantErr := tc.errText
			if tc.hasLoneCR {
				wantErr = r4NativeLoneCRWords
			}
			if obxH["publish_error"] != wantErr {
				t.Errorf("H D36 %s outbox held-WARN publish_error mismatch (hasLoneCR=%v got_sha=%s want_sha=%s)",
					tc.name, tc.hasLoneCR, sha256HexString(obxH["publish_error"])[:12], sha256HexString(wantErr)[:12])
			}
			if tc.destLoneCR && obxH["destination"] != r4NativeLoneCRWords {
				t.Errorf("H D36 %s outbox held-WARN destination did not protect the whole lone-CR destination", tc.name)
			}
			if tc.hasLoneCR && r4NativeHoldsLoneCR(obxH["publish_error"]) {
				t.Errorf("H D36 %s held-WARN still holds raw lone CR", tc.name)
			}
		}
		if !tc.destLoneCR && obxH["destination"] != contracts.AgentTopicPrefix+"r4-d36-fb-"+tc.name {
			t.Errorf("H D36 %s outbox held-WARN changed a clean destination", tc.name)
		}
		// Each build's held_warn stream holds the lines it wrote in order: W's API line and its
		// outbox line, and B's and H's outbox line alone, so B-to-H reads the outbox line at 0.
		observation := func(role string, res heldResult) r4OutputsBackground {
			var held []r4LogEntry
			if line := res.apiLines[tc.name]; line != "" {
				held = append(held, r4OutputsLine(line, res.window))
			}
			held = append(held, r4OutputsLine(res.outboxLines[tc.name], res.window))
			return r4OutputsBackground{
				obs: r4Observation{
					Role:    role,
					Answers: map[string]identifierObservedAnswer{"setup:comment": res.setups[tc.name]},
					Logs: map[string][]r4LogEntry{
						"held_warn":            held,
						r4OutputsMetricsStream: {res.metrics},
					},
					Tables: res.rows[tc.name],
					Window: res.window,
				},
				ids: res.ids,
			}
		}
		hSide := observation("H", hRes)
		var wSide, bSide *r4OutputsBackground
		var wObs, bObs *r4Observation
		if identifierRunsWarning(h) {
			w := observation("W", wRes)
			wSide, wObs = &w, &w.obs
		}
		if complete {
			b := observation("B", bRes)
			bSide, bObs = &b, &b.obs
		}
		var perms []r4PermittedTransform
		if tc.hasLoneCR {
			perms = append(perms,
				r4PermittedTransform{RuleID: "D36", Location: r4LogLocation("held_warn", 0, "publish_error"), Kind: r4TransformWholeIdentifier, Slot: tc.errText})
		}
		if tc.destLoneCR {
			perms = append(perms,
				r4PermittedTransform{RuleID: "D36", Location: r4LogLocation("held_warn", 0, "destination"), Kind: r4TransformWholeIdentifier, Slot: badDest})
		}
		wb, bh := r4OutputsBackgroundConfigs(t, wSide, bSide, hSide,
			map[string]string{"comment": "comments.id", "comment_id": "comments.id", "event_id": "events.id", "owner": "issues.key"}, nil)
		r4OutputsConfigsBind(&wb, &bh, wSide, bSide, hSide, func(cfg *r4ComparisonConfig, left, right r4Observation) {
			r4OutputsRowTime(cfg, left, right, "events", "next_attempt_at", "the hour past its own write the case staged it at",
				func(at time.Time, _ map[string]any, win identifierTimeWindow) error {
					if !win.contains(at.Add(-time.Hour)) {
						return errors.New("an hour before it is outside its window")
					}
					return nil
				})
			r4OutputsRowTime(cfg, left, right, "comment_fallback_copies", "next_attempt_at", "a wait past its own row's creation",
				func(at time.Time, row map[string]any, _ identifierTimeWindow) error {
					text, _ := row["created_at"].(string)
					created, err := time.Parse(time.RFC3339Nano, text)
					if err != nil || !at.After(created) {
						return fmt.Errorf("not after its row's created_at %q", text)
					}
					return nil
				})
		})
		wb = r4WithWToB(wb, func(c *identifierWToBObservationCase) {
			c.Fixture.AnswerRecipients = map[string]expectedWriteRecipients{"setup:comment": wRight.recipients[tc.name]}
		})
		bh.Permitted = perms
		r4NativeAssertHead(t, raw, "r4/outputs/held/"+tc.name, wObs, bObs, hSide.obs, wb, bh)
	}
	heldTokens := []identifierSideTokenPair{
		{FieldID: "destination", Left: destL, Right: destR},
		{FieldID: "publish_error", Left: leftTok, Right: rightTok},
		{FieldID: "publish_error", Left: "MXAA", Right: "MID"},
	}
	r4NativeAssertShown(t, raw, "r4/outputs/held", "D36", r4NativeShown{lines: leftRes.allLines}, r4NativeShown{lines: hRes.allLines}, heldTokens, nil)
}

// r4OutputsAskOpenedPrediction is the write_recipients B names for a person's ask, naming nobody
// to ask, on an issue r4NativeCreateIssue made: its ask.opened event, and the Inbox of the person
// B asks it of, the seed project's default assignee, the fixture person (askedOfPersonExpression,
// inbox/inboxsql/asks.go:97 at B).
func r4OutputsAskOpenedPrediction() identifierWToBPrediction {
	return wtobPredictEvents(wtobPredictedEventOf("ask.opened")).Person(idRefPersonEmail)
}

// r4OutputsFollowerAddedPrediction is the write_recipients B names for a person's put of session as
// an ask's follower: its ask.follower_added event, which B routes to that session's own topic.
func r4OutputsFollowerAddedPrediction(session string) identifierWToBPrediction {
	return wtobPredictEvents(wtobPredictedEventOf("ask.follower_added")).Routed(session)
}

// r4OutputsDocumentPrediction is the write_recipients B names for the shared session's document
// write that appends one event of kind (an upload's artifact.created, a version's artifact.version):
// that event and nobody, since a document event routes to no session or person and no session the
// stacks register follows the project.
func r4OutputsDocumentPrediction(kind string) identifierWToBPrediction {
	return wtobPredictEvents(wtobPredictedEventOf(kind))
}

// r4OutputsHolderRecipients is the write_recipients the outbox-holder case's comment answer carries
// on B, built from the case's setup, never from B's answer: the issue's route is role, whose claim
// the case seeds after the route with holder, a session with no record, so the role's forward stays
// pending on a holder nothing dates and names that holder (roles/roles.go:236-261,
// outbox/role.go:739-742, outbox/write_recipients.go:113-128 at B). An issue with a route takes no
// claimant's or document author's copy of a person's comment, and the comment mentions nobody.
func r4OutputsHolderRecipients(role, holder string, event int64) expectedWriteRecipients {
	return expectedWriteRecipients{Known: true, EventIDs: []int64{event}, Items: []expectedRecipientItem{
		{Kind: "role", ID: role, State: "pending", SessionID: &holder},
	}}
}

// r4OutputsHolderRoleRoutes is the role route the outbox-holder case's setup gives issue before each
// answer WB-1 judges (identifierWToBFixture.RoleRoutes): the route PATCH is sent before the case
// seeds any claim of role, so B keeps its event's copy for the role's next holder, and the comment
// after the case seeded holder's claim, so B holds its copy for that holder.
func r4OutputsHolderRoleRoutes(issue, role, holder string) map[string]identifierWToBRoleRoute {
	return map[string]identifierWToBRoleRoute{
		"setup:route":   {Issue: issue, Role: role, Claim: wtobRoleUnclaimed},
		"setup:comment": {Issue: issue, Role: role, Claim: wtobRoleClaimed, Holder: holder},
	}
}

// TestIdentifierR4OutputsSetupCommentsHoldBToTheirSetup holds WB-1's value rule (wtobContractRule),
// built from the held and outbox-holder cases' setup recipients (r4OutputsHeldRecipients,
// r4OutputsHolderRecipients), to the write_recipients B answered each case's comment with: B's value
// passes, and an expected value with a recipient too few or too many, or another state, delivery,
// attempt, holder or event, fails, naming WB-1.
func TestIdentifierR4OutputsSetupCommentsHoldBToTheirSetup(t *testing.T) {
	t.Parallel()
	const (
		comment    = "5ed4c736-e633-42ef-8f2d-96cbd2315d62"
		heldB      = `{"known":true,"items":[{"kind":"session","id":"` + idRefSharedAgentSess + `","state":"routed"},{"kind":"session","id":"r4-d36-sess","state":"attempted","attempts":[{"item_id":"` + comment + `","target":"session:r4-d36-sess","session_id":"r4-d36-sess","state":"pending","kept":false,"attempt":1,"delivery":"aside"}]}],"event_ids":[13]}`
		role       = "r4-d32-outbox-role-lone-cr"
		holderID   = "OBXHLDAA\rOBXHLDBB"
		holderB    = `{"known":true,"items":[{"kind":"role","id":"` + role + `","state":"pending","session_id":"OBXHLDAA\rOBXHLDBB"}],"event_ids":[4]}`
		wComment   = `{"id":"c-w","body":"D36 held mention ordinary"}`
		bCommentAt = `{"id":"c-w","body":"D36 held mention ordinary","write_recipients":`
	)
	unwrap := func(want expectedWriteRecipients, recipients string) error {
		left, err := decodeStrictJSON([]byte(wComment))
		if err != nil {
			t.Fatal(err)
		}
		right, err := decodeStrictJSON([]byte(bCommentAt + recipients + "}"))
		if err != nil {
			t.Fatal(err)
		}
		_, _, _, err = wtobContractRule("WB-1", want, "", false).UnwrapBody(left, right, identifierComparisonConfig{Mode: compareWToB}, &identifierComparisonResult{})
		return err
	}
	held := func(edit func(*expectedWriteRecipients)) expectedWriteRecipients {
		want := r4OutputsHeldRecipients(idRefSharedAgentSess, "r4-d36-sess", "aside", comment, 13)
		if edit != nil {
			edit(&want)
		}
		return want
	}
	holder := func(edit func(*expectedWriteRecipients)) expectedWriteRecipients {
		want := r4OutputsHolderRecipients(role, holderID, 4)
		if edit != nil {
			edit(&want)
		}
		return want
	}
	if err := unwrap(held(nil), heldB); err != nil {
		t.Fatalf("held: B's write_recipients failed the setup's: %v", err)
	}
	if err := unwrap(holder(nil), holderB); err != nil {
		t.Fatalf("outbox-holder: B's write_recipients failed the setup's: %v", err)
	}
	other := "r4-d32-other"
	for name, c := range map[string]struct {
		want       expectedWriteRecipients
		recipients string
	}{
		"held/the-mention-alone": {held(func(w *expectedWriteRecipients) { w.Items = w.Items[1:] }), heldB},
		"held/a-subscriber-beside-them": {held(func(w *expectedWriteRecipients) {
			w.Items = append(w.Items, expectedRecipientItem{Kind: "session", ID: "r4-d36-sub", State: "subscribed"})
		}), heldB},
		"held/the-creator-subscribed": {held(func(w *expectedWriteRecipients) { w.Items[0].State = "subscribed" }), heldB},
		"held/the-attempt-queued": {held(func(w *expectedWriteRecipients) {
			w.Items[1].Attempts[0].State, w.Items[1].Attempts[0].Kept = "queued", true
		}), heldB},
		"held/another-delivery":          {held(func(w *expectedWriteRecipients) { w.Items[1].Attempts[0].Delivery = "steer" }), heldB},
		"held/a-second-attempt":          {held(func(w *expectedWriteRecipients) { w.Items[1].Attempts[0].Attempt = 2 }), heldB},
		"held/another-event":             {held(func(w *expectedWriteRecipients) { w.EventIDs = []int64{12} }), heldB},
		"outbox-holder/no-holder-named":  {holder(func(w *expectedWriteRecipients) { w.Items[0].SessionID = nil }), holderB},
		"outbox-holder/another-holder":   {holder(func(w *expectedWriteRecipients) { w.Items[0].SessionID = &other }), holderB},
		"outbox-holder/kept-for-a-claim": {holder(func(w *expectedWriteRecipients) { w.Items[0].State = "will_keep" }), holderB},
		"outbox-holder/nobody":           {holder(func(w *expectedWriteRecipients) { w.Items = []expectedRecipientItem{} }), holderB},
	} {
		err := unwrap(c.want, c.recipients)
		if err == nil || !strings.HasPrefix(err.Error(), "WB-1 positive contract at $.write_recipients: ") {
			t.Errorf("%s: a wrong expected value did not fail WB-1 by name: %v", name, err)
		}
	}
}

// TestIdentifierR4OutputsHolderRoleRoutesGiveWB1ItsPatterns holds the role routes the outbox-holder
// case gives its W-to-B fixture (r4OutputsHolderRoleRoutes) to WB-1's kept-role and pending-role
// patterns: B's route PATCH answer, which keeps its issue.updated copy for the role as the case
// predicts, and B's comment answer, pending on the seeded holder, pass under those routes. Under no
// route, or under the other answer's claim, neither value is a pattern WB-1 admits.
func TestIdentifierR4OutputsHolderRoleRoutesGiveWB1ItsPatterns(t *testing.T) {
	t.Parallel()
	const (
		role       = "r4-d32-outbox-role-lone-cr"
		holderJSON = `OBXHLDAA\rOBXHLDBB`
		holder     = "OBXHLDAA\rOBXHLDBB"
	)
	routes := r4OutputsHolderRoleRoutes("K-1", role, holder)
	swapped := map[string]identifierWToBRoleRoute{"setup:route": routes["setup:comment"], "setup:comment": routes["setup:route"]}
	issue := `{"key":"K-1","route":"role:` + role + `"`
	routeCase := func(fixtureRoutes map[string]identifierWToBRoleRoute) identifierWToBCase {
		route := wtobTestUnkeyed(http.MethodPatch, "/api/v1/issues/{key}", "/api/v1/issues/K-1").with(func(r *wtobTestRequest) {
			r.cred, r.body = credPersonCookie, `{"route":"role:`+role+`"}`
		})
		w := wtobTestAnswer(0, http.StatusOK, issue+"}\n", nil)
		w.RequestEffects = wtobTestDelta(0, nil, nil)
		b := wtobTestAnswer(1, http.StatusOK, issue+`,"write_recipients":{"known":true,"items":[{"kind":"role","id":"`+role+`","state":"will_keep"}],"event_ids":[3]}}`+"\n", nil)
		b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": {{Key: "id=3", Columns: map[string]any{"operation": "added", "after": map[string]any{
			"id": json.Number("3"), "type": "issue.updated", "issue_key": "K-1", "notify": true, "payload": map[string]any{"key": "K-1"},
			"published_destinations": []any{wtobTestSubjectKey, wtobTestSubjectProject},
		}}}}}, map[string][]map[string]any{"listener": {wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectProject)}})
		c := wtobTestCase(route, w, b, identifierWToBFixture{RoleRoutes: fixtureRoutes, Predicted: map[string]identifierWToBPrediction{
			"setup:route": wtobPredictEvents(wtobPredictedEventOf("issue.updated")).RoleKept(role),
		}})
		c.Answer = "setup:route"
		return c
	}
	commentCase := func(fixtureRoutes map[string]identifierWToBRoleRoute) identifierWToBCase {
		comment := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues/{key}/comments", "/api/v1/issues/K-1/comments").with(func(r *wtobTestRequest) {
			r.cred, r.body = credPersonCookie, `{"body":"D32 outbox event on role-routed issue"}`
		})
		const body = `{"id":"c-1","issue_key":"K-1"`
		fixture := identifierWToBFixture{
			AnswerRecipients: map[string]expectedWriteRecipients{"setup:comment": r4OutputsHolderRecipients(role, holder, 4)},
			RoleRoutes:       fixtureRoutes,
		}
		c := wtobTestCase(comment, wtobTestAnswer(0, http.StatusCreated, body+"}\n", nil), wtobTestAnswer(1, http.StatusCreated,
			body+`,"write_recipients":{"known":true,"items":[{"kind":"role","id":"`+role+`","state":"pending","session_id":"`+holderJSON+`"}],"event_ids":[4]}}`+"\n", nil), fixture)
		c.Answer = "setup:comment"
		return c
	}
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"the-route-patch-keeps-its-copy-for-the-role", routeCase(routes), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"the-route-patch-with-no-role-route", routeCase(nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"the-route-patch-under-the-comment's-claim", routeCase(swapped), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"the-comment-pends-on-the-seeded-holder", commentCase(routes), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"the-comment-with-no-role-route", commentCase(nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"the-comment-under-the-route's-claim", commentCase(swapped), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
	})
}

func r4NativeCaseOutputsOutboxHolder(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeOutputForms("OBXCTRL", "OBXHLDAA\rOBXHLDBB") {
		t.Run(form.name, func(t *testing.T) { r4NativeOutputsOutboxHolderForm(t, h, form) })
	}
}

func r4NativeOutputsOutboxHolderForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeOutputForm) {
	holderID := form.value
	roleName := "r4-d32-outbox-role-" + form.name

	type obxObs struct {
		r4OutputsBackground
		publishErr string
		lapsedLine string
		waitsLine  string
		allLines   []string
		recipients expectedWriteRecipients
		roleRoutes map[string]identifierWToBRoleRoute
	}

	// The role's holder has no session record, so the outbox retries the probe's event for ever; each
	// role's probe runs on a stack of its own that ends with it, where no later case's window meets
	// a retry.
	probe := func(t *testing.T, role string, input identifierRoleInput) obxObs {
		t.Helper()
		eph := r4NativeStartProbeStack(t, h, role+"-d32", input)
		defer eph.stop(t)
		s := eph.Stack
		issueKey := r4NativeCreateIssueForced(t, s, "D32 outbox holder")
		routeBody, _ := json.Marshal(map[string]any{"route": "role:" + roleName})
		_, routeObs := r4OutputsSetupSend(t, s, "D32 set issue route", http.StatusOK, "/api/v1/issues/{key}", identifierBuiltRequest{
			Method: http.MethodPatch, Path: "/api/v1/issues/" + issueKey, Body: string(routeBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d32-route-" + s.Role),
		})
		r4NativeWaitUntil(t, 10*time.Second, s.Role+" D32 issue.updated published before seeding lone-CR holder", func() bool {
			var pub bool
			return s.Pool.QueryRow(context.Background(),
				`SELECT published_at IS NOT NULL FROM events WHERE issue_key = $1 AND type = 'issue.updated' ORDER BY id DESC LIMIT 1`,
				issueKey).Scan(&pub) == nil && pub
		})
		issue := r4OutputsReadIssue(t, s, issueKey)
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		start := time.Now().UTC()
		beforeLen := len(s.Process.Output.String())
		// The outbox retries the comment's event from its commit on, at times of its own, so a
		// window around the comment would end holding one of those retries or another: it is a
		// setup step compared alone (r4OutputsSetupAlone).
		cmtBody, _ := json.Marshal(map[string]any{"body": "D32 outbox event on role-routed issue"})
		cAns, commentObs := r4OutputsSetupAlone(t, s, "D32 create comment", http.StatusCreated, "/api/v1/issues/{key}/comments", identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/comments", Body: string(cmtBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d32-cmt-" + s.Role),
		})
		commentID := r4OutputsSetupID(t, s.Role, "D32 create comment", cAns)

		waitsFor := func(line string, eventID int64) bool {
			f := parseSlogTextLine(line)
			return f["msg"] == "dispatch outbox: event waits for its role's holder" &&
				f["event_id"] == strconv.FormatInt(eventID, 10) && strings.Contains(f["error"], strconv.Quote("role:"+roleName))
		}
		var publishErr string
		var attemptCount int
		var eventID int64
		r4NativeWaitUntil(t, 15*time.Second, s.Role+" events.publish_error and outbox holder logs", func() bool {
			var pe *string
			if err := s.Pool.QueryRow(context.Background(),
				`SELECT id, publish_error, attempt_count FROM events WHERE issue_key = $1 AND type = 'comment.created' AND publish_error IS NOT NULL ORDER BY id DESC LIMIT 1`,
				issueKey).Scan(&eventID, &pe, &attemptCount); err != nil || pe == nil || *pe == "" {
				return false
			}
			publishErr = *pe
			lapsed, waits := false, false
			for _, line := range strings.Split(s.Process.Output.String()[beforeLen:], "\n") {
				lapsed = lapsed || strings.Contains(line, "dispatch outbox: a role's holder is not answering") && strings.Contains(line, roleName)
				waits = waits || waitsFor(line, eventID)
			}
			return lapsed && waits
		})
		var latestID int64
		var unpublished, retryScheduled bool
		if err := s.Pool.QueryRow(context.Background(), `
			SELECT id, published_at IS NULL, next_attempt_at > clock_timestamp()
			FROM events WHERE issue_key = $1 AND type = 'comment.created' ORDER BY id DESC LIMIT 1`,
			issueKey).Scan(&latestID, &unpublished, &retryScheduled); err != nil {
			t.Fatalf("%s read outbox retry classification: %v", s.Role, err)
		}
		if latestID != eventID {
			t.Fatalf("%s D32 the issue's newest comment.created event %d is not the held event %d", s.Role, latestID, eventID)
		}
		if !unpublished || !retryScheduled || attemptCount < 1 {
			t.Errorf("%s holder refusal did not retain its unpublished retry", s.Role)
		}
		event := r4OutputsRows(t, s, "events", "event=comment.created", `id = $1`, eventID)
		envelopes := r4NativeOutputStoredEvents(t, s, eventID, 0)

		lines := strings.Split(s.Process.Output.String()[beforeLen:], "\n")
		var lapsedLine, waitsLine string
		for _, line := range lines {
			if strings.Contains(line, "dispatch outbox: a role's holder is not answering") && strings.Contains(line, roleName) {
				lapsedLine = line
			}
			if waitsLine == "" && waitsFor(line, eventID) {
				waitsLine = line
			}
		}
		if lapsedLine == "" || waitsLine == "" {
			t.Fatalf("%s D32 missing expected holder log lines (lapsed=%v waits=%v)", s.Role, lapsedLine != "", waitsLine != "")
		}
		win := identifierTimeWindow{Start: start, End: time.Now().UTC()}
		return obxObs{
			r4OutputsBackground: r4OutputsBackground{
				obs: r4Observation{
					Role:    role,
					Answers: map[string]identifierObservedAnswer{"setup:route": routeObs, "setup:comment": commentObs},
					Logs:    map[string][]r4LogEntry{"holder": {r4OutputsLine(lapsedLine, win), r4OutputsLine(waitsLine, win)}},
					Tables:  map[string][]r4TableRow{"events": event, r4OutputsEnvelopesTable: envelopes},
					Window:  win,
				},
				ids: map[string][]string{
					"events.id": {strconv.FormatInt(eventID, 10)}, "issues.key": {issueKey}, "comments.id": {commentID},
					"artifacts.id": {issue.document},
				},
				sources: issue.times,
			},
			publishErr: publishErr,
			lapsedLine: lapsedLine,
			waitsLine:  waitsLine,
			allLines:   lines,
			recipients: r4OutputsHolderRecipients(roleName, holderID, eventID),
			roleRoutes: r4OutputsHolderRoleRoutes(issueKey, roleName, holderID),
		}
	}

	raw := r4ExpectsRaw(h)
	var wSide, bSide *r4OutputsBackground
	var wObs, bObs *r4Observation
	var left obxObs
	if identifierRunsWarning(h) {
		w := probe(t, "W-r4", h.Inputs.Warning)
		left = w
		wSide, wObs = &w.r4OutputsBackground, &w.obs
	}
	if identifierRunsBase(h) {
		bOut := probe(t, "B", h.Inputs.Base)
		left = bOut
		bSide, bObs = &bOut.r4OutputsBackground, &bOut.obs
	}
	hOut := probe(t, h.Inputs.Head.Role, h.Inputs.Head)

	lf := parseSlogTextLine(hOut.lapsedLine)
	wf := parseSlogTextLine(hOut.waitsLine)
	if raw {
		llf, lwf := parseSlogTextLine(left.lapsedLine), parseSlogTextLine(left.waitsLine)
		r4RequireRaw(t, "H D32 outbox events.publish_error", "D32", left.publishErr, hOut.publishErr)
		r4RequireRaw(t, "H D32 role.go lapsed log holder", "D32", llf["holder"], lf["holder"])
		r4RequireRaw(t, "H D32 publisher.go waits log holder", "D32", lwf["holder"], wf["holder"])
		r4RequireRaw(t, "H D32 publisher.go waits log error", "D32", lwf["error"], wf["error"])
	} else {
		if form.hasLoneCR {
			tokens := r4NativeLoneCRTokens("holder", holderID)
			if !strings.Contains(hOut.publishErr, r4NativeLoneCRWords) || (len(tokens) > 0 && (strings.Contains(hOut.publishErr, tokens[0].Left) || strings.Contains(hOut.publishErr, tokens[0].Right))) {
				t.Errorf("H D32 outbox events.publish_error did not protect lone-CR holder with LoneCRWords")
			}
		}
		if form.hasLoneCR && lf["holder"] != r4NativeLoneCRWords {
			t.Errorf("H D32 role.go lapsed log holder=%q, want %q", lf["holder"], r4NativeLoneCRWords)
		}
		if form.hasLoneCR && (wf["holder"] != r4NativeLoneCRWords || !strings.Contains(wf["error"], r4NativeLoneCRWords)) {
			t.Errorf("H D32 publisher.go waits log holder=%q did not protect lone-CR holder", wf["holder"])
		}
	}
	var perms []r4PermittedTransform
	if form.hasLoneCR {
		perms = []r4PermittedTransform{
			{RuleID: "D32", Location: r4TableLocation("events", "event=comment.created", "publish_error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
			{RuleID: "D32", Location: r4LogLocation("holder", 0, "holder"), Kind: r4TransformWholeIdentifier, Slot: holderID},
			{RuleID: "D32", Location: r4LogLocation("holder", 1, "holder"), Kind: r4TransformWholeIdentifier, Slot: holderID},
			{RuleID: "D32", Location: r4LogLocation("holder", 1, "error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
		}
	}
	wb, bh := r4OutputsBackgroundConfigs(t, wSide, bSide, hOut.r4OutputsBackground, map[string]string{"event_id": "events.id"}, nil)
	r4OutputsConfigsBind(&wb, &bh, wSide, bSide, hOut.r4OutputsBackground, func(cfg *r4ComparisonConfig, left, right r4Observation) {
		r4OutputsBackedOff(cfg, left, right, "events")
	})
	// The W comparison's right side is B, or the head in production mode, which runs no B.
	wRight := hOut
	if bSide != nil {
		wRight = left
	}
	wb = r4WithWToB(wb, func(c *identifierWToBObservationCase) {
		c.Fixture.AnswerRecipients = map[string]expectedWriteRecipients{"setup:comment": wRight.recipients}
		c.Fixture.RoleRoutes = wRight.roleRoutes
		// The route PATCH, sent before the case seeds any claim of the role, appends issue.updated,
		// whose copy B keeps for the role's next holder (r4OutputsHolderRoleRoutes).
		c.Fixture.Predicted = map[string]identifierWToBPrediction{
			"setup:route": wtobPredictEvents(wtobPredictedEventOf("issue.updated")).RoleKept(roleName),
		}
	})
	bh.Permitted = perms
	r4NativeAssertHead(t, raw, "r4/outputs/outbox-holder/"+form.name, wObs, bObs, hOut.obs, wb, bh)
	if form.hasLoneCR {
		r4NativeAssertShown(t, raw, "r4/outputs/outbox-holder/"+form.name, "D32", r4NativeShown{lines: left.allLines}, r4NativeShown{lines: hOut.allLines},
			r4NativeLoneCRTokens("holder", holderID), nil)
	}
}

// r4OutputsEnvelopesTable is the rows of an observation that hold the Dispatch envelopes of the
// case's event its stack's notification stream stored (r4NativeOutputStoredEvents).
const r4OutputsEnvelopesTable = "stored_envelopes"

// r4NativeOutputStoredEvents is each Dispatch envelope of event eventID that s's notification
// stream stores past sequence after, whole: its subject, its headers as a window records a
// notification's, and its data decoded, keyed by its place among them.
func r4NativeOutputStoredEvents(t *testing.T, s *identifierRoleStack, eventID int64, after uint64) []r4TableRow {
	t.Helper()
	info, err := s.Probes.NATSJetStream.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("%s read notification stream: %v", s.Role, err)
	}
	var out []r4TableRow
	for seq := max(info.State.FirstSeq, after+1); seq <= info.State.LastSeq; seq++ {
		msg, err := s.Probes.NATSJetStream.GetMsg(bus.Stream, seq)
		if err != nil {
			continue
		}
		var envelope struct {
			Source        string `json:"source"`
			SourceEventID string `json:"source_event_id"`
		}
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatalf("%s decode native stored envelope: %v", s.Role, err)
		}
		if envelope.Source == "dispatch" && envelope.SourceEventID == strconv.FormatInt(eventID, 10) {
			data, err := decodeStrictJSON(msg.Data)
			if err != nil {
				t.Fatalf("%s decode native stored envelope: %v", s.Role, err)
			}
			out = append(out, r4TableRow{Key: fmt.Sprintf("envelope=%d", len(out)), Columns: map[string]any{
				"subject": msg.Subject, "headers": identifierEffectHeaders(msg.Header), "data": data,
			}})
		}
	}
	return out
}

// What the expiry-role case's line and cursor row name of each side's own run: the stream sequence
// its notice was stored at, the one its cursor stood at before that notice, and its stream's
// identity (bus.StreamIDMetadataKey).
const (
	r4OutputsNoticeSequence = "ENVOY_NOTIFICATIONS sequence of the expiry notice"
	r4OutputsPriorCursor    = "ENVOY_NOTIFICATIONS sequence the expiry cursor stood at before the notice"
	r4OutputsStreamID       = "ENVOY_NOTIFICATIONS stream identity"
)

var (
	r4OutputsExpiryLogIDs   = map[string]string{"sequence": r4OutputsNoticeSequence}
	r4OutputsExpiryTableIDs = map[string]string{
		"outbox_kept_expiry_cursor.sequence":  r4OutputsNoticeSequence,
		"outbox_kept_expiry_cursor.stream_id": r4OutputsStreamID,
	}
)

// r4OutputsExpiryRead is what the expiry-role case reads of one side's run once its notice was
// passed over: the notice's line; the stream sequence the notice was stored at, the one the cursor
// stood at before it, and the stream's identity; the cursor row the pass moved; the
// outbox_role_copy_expiries rows naming the notice's event, whole, which a notice passed over
// writes none of (outbox/role_expiry_notices.go recordKeptExpiry); and the Dispatch envelopes of
// that event the stream stored past the notice, whole.
type r4OutputsExpiryRead struct {
	line         string
	notice       uint64
	prior        int64
	stream       string
	cursor       int64
	cursorStream string
	copies       []r4TableRow
	envelopes    []r4TableRow
}

// side is r observed within win, with the IDs its line and cursor name of the side's own run.
func (r r4OutputsExpiryRead) side(role string, win identifierTimeWindow) r4OutputsBackground {
	return r4OutputsBackground{
		obs: r4Observation{
			Role: role,
			Logs: map[string][]r4LogEntry{"expiry": {r4OutputsLine(r.line, win)}},
			Tables: map[string][]r4TableRow{
				"outbox_kept_expiry_cursor": {{Key: "id=true", Columns: map[string]any{
					"sequence": json.Number(strconv.FormatInt(r.cursor, 10)), "stream_id": r.cursorStream,
				}}},
				"outbox_role_copy_expiries": r.copies,
				r4OutputsEnvelopesTable:     r.envelopes,
			},
			Window: win,
		},
		ids: map[string][]string{
			r4OutputsNoticeSequence: {strconv.FormatUint(r.notice, 10)},
			r4OutputsPriorCursor:    {strconv.FormatInt(r.prior, 10)},
			r4OutputsStreamID:       {r.stream},
		},
	}
}

func r4NativeCaseOutputsExpiryRole(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeOutputForms("invalid/EXPCTRL", "EXPROLAA\rEXPROLBB") {
		t.Run(form.name, func(t *testing.T) { r4NativeOutputsExpiryRoleForm(t, h, form) })
	}
}

func r4NativeOutputsExpiryRoleForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeOutputForm) {
	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)
	badRole := form.value

	type expObs struct {
		r4OutputsBackground
		logLine  string
		allLines []string
	}

	probe := func(t *testing.T, s *identifierRoleStack) expObs {
		t.Helper()
		var beforeCursor int64
		_ = s.Pool.QueryRow(context.Background(), `SELECT coalesce((SELECT sequence FROM outbox_kept_expiry_cursor WHERE id), 0)`).Scan(&beforeCursor)

		notice := bus.KeptCopyExpiry{
			EventID:       "r4-d35-expiry-evt-" + form.name,
			SourceEventID: "999999",
			Role:          badRole,
			Attempt:       1,
			DedupeKey:     "dispatch-999999",
			Sequence:      1,
			KeptAt:        time.Now().Add(-time.Hour).UnixMilli(),
			DroppedAt:     time.Now().UnixMilli(),
		}
		raw, err := json.Marshal(notice)
		if err != nil {
			t.Fatal(err)
		}

		start := time.Now().UTC()
		beforeLen := len(s.Process.Output.String())
		ack, err := s.Probes.NATSJetStream.Publish(bus.KeptExpiredSubject("r4-d35-trigger"), raw)
		if err != nil {
			t.Fatalf("%s publish D35 expiry notice: %v", s.Role, err)
		}
		info, err := s.Probes.NATSJetStream.StreamInfo(bus.Stream)
		if err != nil {
			t.Fatalf("%s read notification stream: %v", s.Role, err)
		}
		read := r4OutputsExpiryRead{notice: ack.Sequence, prior: beforeCursor, stream: info.Config.Metadata[bus.StreamIDMetadataKey]}
		// A pass runs after any scan and every keptExpiryReadEvery besides, so nothing orders the
		// pass the notice owes against the wake's window but this wait: the window then holds only
		// what the wake itself writes, a cursor move among it compared as written.
		r4OutputsAwaitExpiryPass(t, s, read.notice, read.stream)
		_, wake := r4NativeCreateIssueForcedAnswer(t, s, "D35 wake outbox")
		if err := r4OutputsOwedPassInWindow(s.Role, read.notice, wake.RequestEffects); err != nil {
			t.Error(err)
		}

		if err := s.Pool.QueryRow(context.Background(), `SELECT sequence, stream_id FROM outbox_kept_expiry_cursor WHERE id`).Scan(&read.cursor, &read.cursorStream); err != nil {
			t.Fatalf("%s read the expiry notices' cursor: %v", s.Role, err)
		}
		read.copies = r4OutputsRows(t, s, "outbox_role_copy_expiries", "event=999999", `event_id = 999999 ORDER BY role, keep_attempt`)
		read.envelopes = r4NativeOutputStoredEvents(t, s, 999999, ack.Sequence)

		lines := strings.Split(s.Process.Output.String()[beforeLen:], "\n")
		for _, line := range lines {
			if strings.Contains(line, "dispatch outbox: an expiry notice names no copy this outbox") {
				read.line = line
			}
		}
		if read.line == "" {
			t.Fatalf("%s D35 did not observe expiry-notice refusal log line", s.Role)
		}
		side := read.side(s.Role, identifierTimeWindow{Start: start, End: time.Now().UTC()})
		side.obs.Answers = map[string]identifierObservedAnswer{"setup:wake": wake}
		return expObs{
			r4OutputsBackground: side,
			logLine:             read.line,
			allLines:            lines,
		}
	}

	// The head is compared with B, or in production mode, which runs no B, with W.
	var wSide, bSide *r4OutputsBackground
	var wObs, bObs *r4Observation
	var left expObs
	var leftRole string
	if warn != nil {
		wOut := probe(t, warn)
		wSide, wObs, left, leftRole = &wOut.r4OutputsBackground, &wOut.obs, wOut, "W"
	}
	if base != nil {
		bOut := probe(t, base)
		bSide, bObs, left, leftRole = &bOut.r4OutputsBackground, &bOut.obs, bOut, "B"
	}
	hOut := probe(t, head)

	fields := parseSlogTextLine(hOut.logLine)
	leftFields := parseSlogTextLine(left.logLine)
	if raw {
		for _, attr := range []string{"role", "error"} {
			r4RequireRaw(t, "H D35 expiry log "+attr, "D35", leftFields[attr], fields[attr])
		}
	} else {
		if form.hasLoneCR && fields["role"] != r4NativeLoneCRWords {
			t.Errorf("H D35 expiry log role=%q, want %q", fields["role"], r4NativeLoneCRWords)
		}
		if form.hasLoneCR && !strings.Contains(fields["error"], r4NativeLoneCRWords) {
			t.Errorf("H D35 expiry log error did not replace lone-CR role with LoneCRWords")
		}
		wantErr := leftFields["error"]
		if form.hasLoneCR && strings.Contains(wantErr, strconv.Quote(badRole)) {
			wantErr = strings.ReplaceAll(wantErr, strconv.Quote(badRole), strconv.Quote(r4NativeLoneCRWords))
		}
		if form.hasLoneCR {
			wantErr = strings.ReplaceAll(wantErr, badRole, r4NativeLoneCRWords)
		}
		if fields["error"] != wantErr {
			t.Errorf("H D35 expiry log error differs from %s with only role replaced", leftRole)
		}
	}
	var perms []r4PermittedTransform
	if form.hasLoneCR {
		perms = []r4PermittedTransform{
			{RuleID: "D35", Location: r4LogLocation("expiry", 0, "role"), Kind: r4TransformWholeIdentifier, Slot: badRole},
			{RuleID: "D35", Location: r4LogLocation("expiry", 0, "error"), Kind: r4TransformWholeIdentifier, Slot: badRole, Quoted: strings.Contains(leftFields["error"], strconv.Quote(badRole))},
		}
	}
	wb, bh := r4OutputsBackgroundConfigs(t, wSide, bSide, hOut.r4OutputsBackground, r4OutputsExpiryLogIDs, r4OutputsExpiryTableIDs)
	if wSide != nil && bSide != nil {
		wb = r4WithWToB(wb, func(c *identifierWToBObservationCase) {
			c.Fixture.Predicted = map[string]identifierWToBPrediction{"setup:wake": *r4NativeIssueCreatedPrediction()}
		})
	}
	bh.Permitted = perms
	r4NativeAssertHead(t, raw, "r4/outputs/expiry-role/"+form.name, wObs, bObs, hOut.obs, wb, bh)
	if form.hasLoneCR {
		r4NativeAssertShown(t, raw, "r4/outputs/expiry-role/"+form.name, "D35", r4NativeShown{lines: left.allLines}, r4NativeShown{lines: hOut.allLines},
			r4NativeLoneCRTokens("role", badRole), nil)
	}
}

// TestIdentifierR4OutputsExpiryCursorNamesEachSidesNotice holds the expiry-role case's cursor row
// and line (r4OutputsExpiryRead) to each side's own run: cursors at each side's notice in each
// side's stream, and lines naming that notice, compare equal from B to H; a cursor one past its
// notice, a cursor naming the other side's stream and a line naming another sequence each fail.
// The sequence each side's cursor stood at before its notice, from which the pass the notice owes
// moves it, binds to the other side's own and to no other sequence.
func TestIdentifierR4OutputsExpiryCursorNamesEachSidesNotice(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	type run struct {
		notice, logged       uint64
		prior, cursor        int64
		cursorStream, stream string
	}
	side := func(role string, from time.Duration, r run) r4OutputsBackground {
		win := identifierTimeWindow{Start: start.Add(from), End: start.Add(from + 5*time.Second)}
		line := fmt.Sprintf(`time=%s level=ERROR msg="dispatch outbox: an expiry notice names no copy this outbox answers for on a role; it is passed over" sequence=%d subject=notifications.kept_expired.r4-d35-trigger event_id=r4-d35-expiry-evt-ordinary role=invalid/EXPCTRLORD copy_sequence=1 error="its role is no role name"`,
			win.Start.Add(time.Second).Format(time.RFC3339Nano), r.logged)
		return r4OutputsExpiryRead{line: line, notice: r.notice, prior: r.prior, stream: r.stream, cursor: r.cursor, cursorStream: r.cursorStream}.side(role, win)
	}
	config := func(b, h r4OutputsBackground) r4ComparisonConfig {
		var cfg r4ComparisonConfig
		r4OutputsBackgroundConfig(t, &cfg, b, h, r4OutputsExpiryLogIDs, r4OutputsExpiryTableIDs)
		return cfg
	}
	equal := func(b, h r4OutputsBackground) bool {
		return compareR4BToH(b.obs, h.obs, config(b, h)).Equal
	}
	b := side("B", 0, run{notice: 120, logged: 120, prior: 117, cursor: 120, cursorStream: "stream-b", stream: "stream-b"})
	hRun := run{notice: 7, logged: 7, prior: 4, cursor: 7, cursorStream: "stream-h", stream: "stream-h"}
	if !equal(b, side("H", time.Minute, hRun)) {
		t.Fatal("cursors at each side's own notice in its own stream, and lines naming it, must compare equal")
	}
	past, otherStream, otherLine := hRun, hRun, hRun
	past.cursor = 8
	otherStream.cursorStream = "stream-b"
	otherLine.logged = 8
	for name, h := range map[string]run{
		"a-cursor-one-past-its-notice":       past,
		"a-cursor-in-the-other-sides-stream": otherStream,
		"a-line-naming-another-sequence":     otherLine,
	} {
		if equal(b, side("H", time.Minute, h)) {
			t.Errorf("%s compared equal", name)
		}
	}
	binder := config(b, side("H", time.Minute, hRun)).IDBinder
	if source, bound := binder.match("117", "4"); !bound || source != r4OutputsPriorCursor {
		t.Errorf("each side's cursor before its notice must bind to the other's: source=%q bound=%t", source, bound)
	}
	if _, bound := binder.match("117", "5"); bound {
		t.Error("a cursor one past the other side's prior one must not bind")
	}
}

// r4OutputsExpiryPassBound is how long the expiry-role case waits for the pass its notice owes
// before the wake's window: with nothing else waking it, the publisher hold's holder runs the
// pass every keptExpiryReadEvery, 30 s at W, B and H (outbox/role_expiry.go; Outbox.serve,
// outbox/lease.go), and bounds each read of the stream at probeTimeout, 2 s (lease.go).
const r4OutputsExpiryPassBound = 45 * time.Second

// r4OutputsExpiryCursorShort is the failure of role's wait for the pass its notice owes, while
// its cursor (cursor, in cursorStream) stands short of the notice, stored at sequence notice of
// stream: no pass has read it. Nil once the cursor is at the notice or past it in that stream; a
// cursor past it is the expiry read's comparison's to judge.
func r4OutputsExpiryCursorShort(role string, notice uint64, stream string, cursor int64, cursorStream string) error {
	if cursorStream == stream && cursor >= int64(notice) {
		return nil
	}
	return fmt.Errorf("%s: outbox_kept_expiry_cursor stands at %d in stream %q, short of its expiry notice at %d in stream %q, as the setup:wake window would open",
		role, cursor, cursorStream, notice, stream)
}

// r4OutputsAwaitExpiryPass waits, within r4OutputsExpiryPassBound, for s's expiry pass to move its
// cursor to the notice at sequence notice of stream, and fails t naming s's role where the cursor
// still stands short of it (r4OutputsExpiryCursorShort).
func r4OutputsAwaitExpiryPass(t *testing.T, s *identifierRoleStack, notice uint64, stream string) {
	t.Helper()
	deadline := time.Now().Add(r4OutputsExpiryPassBound)
	short := testwait.UntilPolling(t, 50*time.Millisecond, s.Role+" expiry pass moves outbox_kept_expiry_cursor to its notice, or "+r4OutputsExpiryPassBound.String()+" to pass", func() (error, bool) {
		var cursor int64
		var cursorStream string
		if err := s.Pool.QueryRow(context.Background(),
			`SELECT coalesce((SELECT sequence FROM outbox_kept_expiry_cursor WHERE id), 0), coalesce((SELECT stream_id FROM outbox_kept_expiry_cursor WHERE id), '')`).Scan(&cursor, &cursorStream); err != nil {
			t.Fatalf("%s read the expiry notices' cursor: %v", s.Role, err)
		}
		err := r4OutputsExpiryCursorShort(s.Role, notice, stream, cursor, cursorStream)
		return err, err == nil || !time.Now().Before(deadline)
	})
	if short != nil {
		t.Fatalf("%v, after %s", short, r4OutputsExpiryPassBound)
	}
}

// r4OutputsOwedPassInWindow is the failure of role's wake whose window, delta, holds the pass the
// notice at sequence notice owes: the cursor row written to the notice from short of it, or added
// at it. Nil where the window holds no such write; a cursor move from the notice on, which the
// wake itself caused, is the window's comparison's.
func r4OutputsOwedPassInWindow(role string, notice uint64, delta *identifierRequestEffectDelta) error {
	if delta == nil {
		return nil
	}
	sequence := func(image map[string]any) (int64, bool) {
		n, err := strconv.ParseInt(fmt.Sprint(image["sequence"]), 10, 64)
		return n, image != nil && err == nil
	}
	for _, row := range delta.Tables["outbox_kept_expiry_cursor"] {
		before, _ := row.Columns["before"].(map[string]any)
		after, _ := row.Columns["after"].(map[string]any)
		to, written := sequence(after)
		if !written || to < int64(notice) {
			continue
		}
		if from, had := sequence(before); !had || from < int64(notice) {
			return fmt.Errorf("%s setup:wake window holds the expiry pass its notice at %d owes: outbox_kept_expiry_cursor written from %v to %d inside it",
				role, notice, before["sequence"], to)
		}
	}
	return nil
}

// TestIdentifierR4OutputsExpiryPassLandsBeforeTheWake holds the expiry-role case's order: the pass
// a side's notice owes lands before the setup:wake window opens. A cursor at its notice or past it
// in its own stream ends the wait; a cursor short of the notice, in another stream or not yet
// written fails, naming the side. A wake window that holds the owed pass, as W's lf form recorded
// it with no wait before the window (cursor 6 to its notice 8, run 20261221T150107Z-6c765ce1e64a-
// 94da) or as a first pass adds the row, fails naming the side; a window with no cursor row, or
// one whose move starts at the notice, passes to the window's comparison.
func TestIdentifierR4OutputsExpiryPassLandsBeforeTheWake(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		cursor       int64
		cursorStream string
		short        bool
	}{
		"at-the-notice":         {cursor: 8, cursorStream: "stream-w"},
		"past-the-notice":       {cursor: 9, cursorStream: "stream-w"},
		"short-of-the-notice":   {cursor: 6, cursorStream: "stream-w", short: true},
		"in-another-stream":     {cursor: 8, cursorStream: "stream-b", short: true},
		"no-cursor-written-yet": {short: true},
	} {
		err := r4OutputsExpiryCursorShort("W", 8, "stream-w", c.cursor, c.cursorStream)
		if (err != nil) != c.short {
			t.Errorf("%s: short=%v, want %t", name, err, c.short)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "W: ") {
			t.Errorf("%s: the failure must name the side: %v", name, err)
		}
	}
	image := func(sequence int) map[string]any {
		return map[string]any{"id": true, "sequence": json.Number(strconv.Itoa(sequence)), "stream_id": "stream-w"}
	}
	window := func(rows ...r4TableRow) *identifierRequestEffectDelta {
		return &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{"outbox_kept_expiry_cursor": rows}}
	}
	for name, c := range map[string]struct {
		delta *identifierRequestEffectDelta
		owed  bool
	}{
		"the-owed-pass-with-no-wait":  {window(r4TableRow{Key: "id=true", Columns: map[string]any{"operation": "changed", "before": image(6), "after": image(8)}}), true},
		"a-first-pass-adding-the-row": {window(r4TableRow{Key: "id=true", Columns: map[string]any{"operation": "added", "after": image(8)}}), true},
		"no-cursor-row":               {window(), false},
		"a-move-the-wake-caused":      {window(r4TableRow{Key: "id=true", Columns: map[string]any{"operation": "changed", "before": image(8), "after": image(9)}}), false},
		"a-move-short-of-the-notice":  {window(r4TableRow{Key: "id=true", Columns: map[string]any{"operation": "changed", "before": image(5), "after": image(6)}}), false},
		"no-window":                   {nil, false},
	} {
		err := r4OutputsOwedPassInWindow("W", 8, c.delta)
		if (err != nil) != c.owed {
			t.Errorf("%s: owed=%v, want %t", name, err, c.owed)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "W setup:wake window") {
			t.Errorf("%s: the failure must name the side and the window: %v", name, err)
		}
	}
}

func r4NativeCaseStructuredExceptions(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok  = "STRCHGAA"
		rightTok = "STRCHGBB"
		holderCR = leftTok + "\r" + rightTok
		idem     = "r4-d38-status-change-key"
	)
	type changedOut struct {
		answers map[string]httpAnswer
		logs    []string
		issue   string
		reqLogs map[string]r4OutputsRequestLog
		obs     r4Observation
		// facts is what the case expects of the head's answers, read from each answer: its status,
		// code and replay mark, and whether its changed issue's claim is the caller's read of the
		// stored claim, holder spelled as stored.
		facts map[string]map[string]any
		// issueRow is the claimed issue as the case left it before its first window.
		issueRow r4OutputsIssueRow
		// replaySent is the replay as sent, statusEvents the events the first status change
		// appended and subjects each one's dispatch subjects: the stored audience the replay
		// answers from, which its window does not hold.
		replaySent   *identifierSentRequest
		statusEvents []int64
		subjects     map[int64][]string
	}
	probe := func(role string, input identifierRoleInput) changedOut {
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{Role: role + "-d38-changed", Input: input, Rig: h.Rig})
		defer eph.stop(t)
		s := eph.Stack
		issue := r4NativeCreateIssue(t, s, "D38 status change")
		holder, _ := json.Marshal(map[string]any{"kind": "session", "id": holderCR})
		if _, err := s.Pool.Exec(context.Background(),
			`UPDATE issues SET claimed_by = $1::jsonb, claimed_at = now() WHERE key = $2`, string(holder), issue); err != nil {
			t.Fatalf("%s seed lone-CR claim holder: %v", role, err)
		}
		issueRow := r4OutputsReadIssue(t, s, issue)
		change := identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issue + "/status-change", Body: `{"status":"in_progress"}`,
			Credential: credPersonCookie, IdempotencyKey: idem, UserAgent: "r4-d38-status-change-" + role, SettleIdentity: true,
		}
		eventsBefore := r4NativeEventsHighWater(t, s)
		_, firstObs := r4OutputsSetupSend(t, s, "keyed status change", http.StatusOK, "/api/v1/issues/{key}/status-change", change)
		eventsWritten := r4NativeEventsHighWater(t, s)
		// The read records the issue route's listener answer in route_roster for the TTL of its
		// process's settings, which no R4 window records, so it is compared alone.
		readAns, readObs := r4OutputsSetupAlone(t, s, "caller read of the claimed issue", http.StatusOK, "/api/v1/issues/{key}", identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/issues/" + issue, Credential: credPersonalPerson, UserAgent: "r4-d38-read-" + role,
		})
		var read struct {
			Claim json.RawMessage `json:"claim"`
		}
		if json.Unmarshal(readAns.body, &read) != nil || len(read.Claim) == 0 {
			t.Fatalf("%s caller read of the claimed issue holds no claim", role)
		}
		change.UserAgent = "r4-d38-status-change-replay-" + role
		replay, replayObs, replayLogs := r4NativeSendRouted(t, s, change, "/api/v1/issues/{key}/status-change")
		replaySent := replayObs.Sent
		statusEvents, subjects := r4NativeEventSubjects(t, s, eventsBefore, eventsWritten)
		replayLog := r4OutputsRequestLogOf(t, role, change, replay, replayObs.Window, replayLogs)
		if _, err := s.Pool.Exec(context.Background(), `
			UPDATE request_keys SET status = NULL, headers = NULL, response = NULL, leased_at = now()
			WHERE idempotency_key = $1`, idem); err != nil {
			t.Fatalf("%s hold the status change key in flight: %v", role, err)
		}
		change.UserAgent = "r4-d38-status-change-in-flight-" + role
		inFlight, inFlightObs, inFlightLogs := r4NativeSendRouted(t, s, change, "/api/v1/issues/{key}/status-change")
		out := changedOut{
			answers:  map[string]httpAnswer{"replay": replay, "in_flight": inFlight},
			logs:     append(replayLogs, inFlightLogs...),
			issue:    issue,
			issueRow: issueRow,
			reqLogs:  map[string]r4OutputsRequestLog{"replay": replayLog, "in_flight": r4OutputsRequestLogOf(t, role, change, inFlight, inFlightObs.Window, inFlightLogs)},
			obs: r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{
				"window:replay": replayObs, "window:in_flight": inFlightObs,
				"setup:status-change": firstObs, "setup:caller-read": readObs,
			}},
			facts:        map[string]map[string]any{},
			replaySent:   replaySent,
			statusEvents: statusEvents,
			subjects:     subjects,
		}
		r4OutputsObserveRequestLogs(&out.obs, out.reqLogs)
		for _, label := range []string{"replay", "in_flight"} {
			ans := out.answers[label]
			var body struct {
				Code    string `json:"code"`
				Changed []struct {
					Status string          `json:"status"`
					Issue  json.RawMessage `json:"issue"`
				} `json:"changed"`
			}
			if err := json.Unmarshal(ans.body, &body); err != nil {
				t.Fatalf("%s decode %s status change answer: %v", role, label, err)
			}
			var snapshot struct {
				Claim json.RawMessage `json:"claim"`
			}
			if len(body.Changed) == 1 {
				_ = json.Unmarshal(body.Changed[0].Issue, &snapshot)
			}
			var claim struct {
				Actor struct {
					ID string `json:"id"`
				} `json:"actor"`
			}
			_ = json.Unmarshal(snapshot.Claim, &claim)
			out.facts["answer="+label] = map[string]any{
				"status": ans.status, "code": body.Code, "replayed": ans.header.Get(contracts.IdempotencyReplayedHeader),
				"changed":                   len(body.Changed),
				"claim_is_caller_read":      r4NativeSameJSON(snapshot.Claim, read.Claim),
				"holder_is_stored_spelling": claim.Actor.ID == holderCR,
			}
		}
		return out
	}

	raw := r4ExpectsRaw(h)
	// The head is compared with B, or in production mode, which runs no B, with W.
	var wOut, bOut *changedOut
	var left changedOut
	if identifierRunsWarning(h) {
		w := probe("W", h.Inputs.Warning)
		wOut, left = &w, w
	}
	if identifierRunsBase(h) {
		b := probe("B", h.Inputs.Base)
		bOut, left = &b, b
	}
	hOut := probe("H", h.Inputs.Head)
	want := map[string]map[string]any{
		"answer=replay":    {"status": http.StatusOK, "replayed": "?1"},
		"answer=in_flight": {"status": http.StatusConflict, "code": "KEY_IN_FLIGHT"},
	}
	for _, key := range slices.Sorted(maps.Keys(hOut.facts)) {
		facts := hOut.facts[key]
		for column, value := range want[key] {
			if facts[column] != value {
				t.Errorf("H D38 status change %s %s=%v, want %v", key, column, facts[column], value)
			}
		}
		if facts["changed"] != 1 || facts["claim_is_caller_read"] != true || facts["holder_is_stored_spelling"] != true {
			t.Errorf("H D38 status change %s changed[].issue.claim is not the caller's read of the stored claim", key)
		}
	}
	// The replay repeats the key the first status change wrote on its own build, which answers it
	// from the change's recovery point beside its stored success; the list reads that state, the
	// stored audience and its events' subjects from the right side's own run.
	right := hOut
	if bOut != nil {
		right = *bOut
	}
	replay := identifierWToBRequestOf(right.replaySent)
	replay.KeyOrigin, replay.Replay = wtobReplayBCreated, wtobReplayRecovered
	wb := r4WithWToB(r4WToBRequest(r4ComparisonConfig{}, "window:replay", replay), func(c *identifierWToBObservationCase) {
		c.Fixture.AnswerRecipients = map[string]expectedWriteRecipients{
			"window:replay": {Known: true, Items: []expectedRecipientItem{}, EventIDs: right.statusEvents},
		}
		c.Fixture.EventSubjects = right.subjects
		// A person's status change of an issue whose claim the case seeded appends issue.updated,
		// which reaches no claimant (a claimant hears answers, comments and messages) and nobody else.
		c.Fixture.Predicted = map[string]identifierWToBPrediction{
			"setup:status-change": wtobPredictEvents(wtobPredictedEventOf("issue.updated")),
		}
	})
	var wObs, bObs *r4Observation
	if wOut != nil {
		wObs = &wOut.obs
	}
	if bOut != nil {
		if wOut != nil {
			wb.IDBinder = newIdentifierIDBinder()
			r4OutputsBindIssue(&wb, wOut.issueRow, bOut.issueRow)
			r4OutputsRequestLogConfig(&wb, wOut.reqLogs, bOut.reqLogs, false)
			r4BindWindows(&wb, wOut.obs, bOut.obs)
			r4OutputsBindAnswerValues(&wb, wOut.obs, bOut.obs)
		}
		bObs = &bOut.obs
	} else {
		for name, log := range hOut.reqLogs {
			r4OutputsRequireRequestLog(t, "H refusal/structured-exceptions/"+name, log)
		}
	}
	bh := r4ComparisonConfig{IDBinder: newIdentifierIDBinder()}
	r4OutputsBindIssue(&bh, left.issueRow, hOut.issueRow)
	r4OutputsRequestLogConfig(&bh, left.reqLogs, hOut.reqLogs, true)
	r4BindWindows(&bh, left.obs, hOut.obs)
	r4OutputsBindAnswerValues(&bh, left.obs, hOut.obs)
	r4NativeAssertHead(t, raw, "r4/refusal/structured-exceptions/status-change", wObs, bObs, hOut.obs, wb, bh)
	r4OutputsLogControls(t, "r4/refusal/structured-exceptions/status-change", left.reqLogs, hOut.reqLogs, bh.IDBinder)
	for _, label := range []string{"replay", "in_flight"} {
		ans, lAns := hOut.answers[label], left.answers[label]
		exceptions := []identifierStructuredException{{JSONPath: "$.changed[0].issue.claim.actor.id", CallerReadSHA: sha256HexString(holderCR)}}
		if label == "replay" {
			exceptions = append(exceptions, identifierStructuredException{JSONPath: "$.issue.claim.actor.id", CallerReadSHA: sha256HexString(holderCR)})
		}
		r4NativeAssertShown(t, raw, "r4/refusal/structured-exceptions/status-change/"+label, "D38",
			r4NativeShown{body: lAns.body, header: lAns.header, lines: left.logs},
			r4NativeShown{body: ans.body, header: ans.header, lines: hOut.logs},
			[]identifierSideTokenPair{{FieldID: "claim_holder", Left: leftTok, Right: rightTok}}, exceptions)
	}
}

func r4NativeSameJSON(left, right json.RawMessage) bool {
	var l, r any
	if json.Unmarshal(left, &l) != nil || json.Unmarshal(right, &r) != nil {
		return false
	}
	return jsonEqualExact(l, r)
}

// An active fill owns this lease until its inserts and retention finish. Keeping the lease across
// the read also excludes a startup tick that has not reached its gate, even across an hour change.
func r4AwaitTextTreeFill(t *testing.T, s *identifierRoleStack) (release func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), r4PreparedWait)
	defer cancel()
	conn, err := pgx.Connect(ctx, s.DatabaseURL)
	if err != nil {
		t.Fatalf("%s open the display tree fill lease holder: %v", s.Role, err)
	}
	var once sync.Once
	var uncheck func()
	release = func() {
		once.Do(func() {
			if uncheck != nil {
				uncheck()
			}
			if err := conn.Close(context.Background()); err != nil {
				t.Errorf("%s close the display tree fill lease holder: %v", s.Role, err)
			}
		})
	}
	t.Cleanup(release)
	pending := func(ctx context.Context) (string, error) {
		return r4TextTreeFillPending(ctx, s.Pool, s.Health.Commit, conn.PgConn().PID())
	}
	r4PreparedPoll(t, s.Role+" display tree fill drained and its lease retained for the read", r4PreparedWait, func() (string, bool) {
		took, err := r4TryHoldTextTreeFill(ctx, conn)
		if err != nil {
			t.Fatalf("%s take the display tree fill lease: %v", s.Role, err)
		}
		if took {
			return "", true
		}
		reading, err := pending(ctx)
		if err != nil {
			t.Fatalf("%s: %v", s.Role, err)
		}
		return reading, false
	})
	uncheck = r4RequireAtWindows(t, s.Pool, "the read retains the display tree fill lease", pending)
	return release
}

// r4CommentListWarmSource is the comment-list warm-up a starting Dispatch process runs
// (warmCommentLists, started at startup_late_background.go:78), in a build that has one: B d00d0711
// and H hold it, W 6cece6d2 does not.
const r4CommentListWarmSource = "packages/envoy/internal/dispatch/api/comment_list_warm.go"

// r4CommentListWarmEnd is the message warmCommentLists logs as it ends (comment_list_warm.go:69 at
// B and H).
const r4CommentListWarmEnd = "dispatch: warmed comment lists"

// r4BuildWarmsCommentLists is whether the build of tree runs the comment-list warm-up, read from its
// verified source. A warm-up that logs no r4CommentListWarmEnd is refused: no reading could see it
// end.
func r4BuildWarmsCommentLists(tree identifierSourceTree) (bool, error) {
	// readFile's own check wraps the directory read's error, which is fs.ErrNotExist for a missing
	// directory, and that must not read as a build without the warm-up.
	if err := tree.verify(); err != nil {
		return false, fmt.Errorf("read whether the build runs the comment-list warm-up: %w", err)
	}
	source, err := tree.readFile(r4CommentListWarmSource)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the build's comment-list warm-up: %w", err)
	}
	if !bytes.Contains(source, []byte(strconv.Quote(r4CommentListWarmEnd))) {
		return false, fmt.Errorf("the build's %s logs no %q, the end of its warm-up", r4CommentListWarmSource, r4CommentListWarmEnd)
	}
	return true, nil
}

// r4CommentListWarmPending is empty once s's serving Dispatch process has logged
// r4CommentListWarmEnd as a message of its own and no statement on its database names text_trees,
// and otherwise names what is still owed. The warm-up hands each list's trees to a store of their
// own as it builds the list (storeTreesDetached), so that store can outlast the end line.
func r4CommentListWarmPending(ctx context.Context, s *identifierRoleStack) (string, error) {
	logged, err := s.servingLines(r4CommentListWarmEnd)
	if err != nil {
		return "", err
	}
	ended := false
	for line := range strings.Lines(logged) {
		if parts := identifierProcessLogLine.FindStringSubmatch(strings.TrimRight(line, "\n")); parts != nil && parts[2] == r4CommentListWarmEnd {
			ended = true
			break
		}
	}
	if !ended {
		return fmt.Sprintf("%s's serving Dispatch process has not logged %q", s.Role, r4CommentListWarmEnd), nil
	}
	var active int
	if err := s.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid() and state <> 'idle' and query ilike '%text_trees%'`).Scan(&active); err != nil {
		return "", fmt.Errorf("read the running display tree stores: %w", err)
	}
	reason, _ := identifierDisplayTreeStoreBusy(active)
	return reason, nil
}

// r4AwaitCommentListWarmEnd reads r4CommentListWarmPending every poll until it is empty, and fails
// naming it once bound has passed.
func r4AwaitCommentListWarmEnd(s *identifierRoleStack, bound, poll time.Duration) error {
	var pending string
	var err error
	testwait.Holds(bound, poll, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
		defer cancel()
		pending, err = r4CommentListWarmPending(ctx, s)
		return err != nil || pending == ""
	})
	switch {
	case err != nil:
		return fmt.Errorf("read the end of the comment-list warm-up: %w", err)
	case pending != "":
		return fmt.Errorf("the comment-list warm-up did not end within %s: %s", bound, pending)
	}
	return nil
}

// r4AwaitCommentListWarm waits, on a stack whose build runs the comment-list warm-up, until its
// serving process has ended it, and holds each window on its database to that end until release
// (r4RequireAtWindows). The warm-up starts up to 30 s after its process (comment_list_warm.go:26)
// and stores the display tree of each comment of the lists it builds, keeping a stored one
// (texttrees.Table.StoreModeTrees). So the first build at a display tree version to read comments
// whose trees are not stored at it writes them in whichever window is open then, and a later build
// on the database writes none.
func r4AwaitCommentListWarm(t *testing.T, s *identifierRoleStack) (release func()) {
	t.Helper()
	warms, err := r4BuildWarmsCommentLists(s.Input.SourceTree)
	if err != nil {
		t.Fatalf("%s: %v", s.Role, err)
	}
	if !warms {
		t.Logf("comment-list-warm: role=%s none: its build has no %s", s.Role, r4CommentListWarmSource)
		return func() {}
	}
	began := time.Now()
	if err := r4AwaitCommentListWarmEnd(s, r4PreparedWait, 200*time.Millisecond); err != nil {
		t.Fatalf("%s: %v", s.Role, err)
	}
	t.Logf("comment-list-warm: role=%s ended waited=%s", s.Role, time.Since(began).Round(time.Millisecond))
	return r4RequireAtWindows(t, s.Pool, "the comment-list warm-up ends", func(ctx context.Context) (string, error) {
		return r4CommentListWarmPending(ctx, s)
	})
}

// TestR4CommentListWarmWaitNamesWhatTheWarmUpOwes holds the wait for a serving process's
// comment-list warm-up (r4AwaitCommentListWarmEnd) to that process's own end line and to the
// display tree stores it may leave running: an output that holds a list the warm-up could not build
// and a line that quotes the end line in an attribute, but no end line, fails the wait at its bound
// naming the role and the line; with the end line, a text_trees insert held behind a lock fails it
// naming the running store; once that insert commits, the wait ends. A stack with no serving process
// is refused.
func TestR4CommentListWarmWaitNamesWhatTheWarmUpOwes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	output := &cmdtest.LockedBuffer{}
	s := &identifierRoleStack{Role: "B-control", Pool: pool, Process: &dispatchProcess{Process: &cmdtest.Process{Output: output}}}
	for _, line := range []string{
		`time=2026-12-20T03:52:49.512Z level=INFO msg="dispatch: registered this server process" process=0195d1a0-3242-7000-8000-00000000c0de`,
		`time=2026-12-20T03:53:13.795Z level=WARN msg="dispatch: a comment list was not warmed" issue=IDRF-3 error="context deadline exceeded"`,
		`time=2026-12-20T03:53:14.001Z level=INFO msg="dispatch: request" note="dispatch: warmed comment lists"`,
	} {
		fmt.Fprintln(output, line)
	}
	err = r4AwaitCommentListWarmEnd(s, 300*time.Millisecond, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "did not end within 300ms") ||
		!strings.Contains(err.Error(), `B-control's serving Dispatch process has not logged "dispatch: warmed comment lists"`) {
		t.Errorf("an output with no end line must fail the wait at its bound naming the role and the line, got %v", err)
	}
	t.Logf("an output with no end line fails the wait: %v", err)
	fmt.Fprintln(output, `time=2026-12-20T03:53:14.897Z level=INFO msg="dispatch: warmed comment lists" lists=31 counted=31 elapsed_ms=1102`)

	// text_trees keeps a version's rows only in that version's partition, which a fresh database lacks.
	if err := store.EnsureTextTreePartition(ctx, database.Pool, 10); err != nil {
		t.Fatalf("make the text_trees partition of version 10: %v", err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table text_trees in access exclusive mode`); err != nil {
		t.Fatalf("hold text_trees: %v", err)
	}
	inserter, err := pgx.Connect(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer inserter.Close(ctx)
	stored := make(chan error, 1)
	go func() {
		_, err := inserter.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('r4-comment-list-warm'::bytea), 2, 10, '\x7b7d'::bytea) on conflict do nothing`)
		stored <- err
	}()
	testwait.Until(t, "the display tree store to wait behind the lock", func() (string, bool) {
		var waiting bool
		if err := pool.QueryRow(ctx, `select exists (select from pg_stat_activity where pid = $1 and wait_event_type = 'Lock')`, inserter.PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("waiting=%t", waiting), waiting
	})
	err = r4AwaitCommentListWarmEnd(s, 300*time.Millisecond, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "did not end within 300ms") || !strings.Contains(err.Error(), "display tree store active queries:") {
		t.Errorf("an ended warm-up whose display tree store still runs must fail the wait naming the store, got %v", err)
	}
	t.Logf("an ended warm-up with a running display tree store fails the wait: %v", err)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the display tree store to commit", stored); err != nil {
		t.Fatalf("the held display tree store: %v", err)
	}
	if err := r4AwaitCommentListWarmEnd(s, time.Minute, 50*time.Millisecond); err != nil {
		t.Errorf("an ended warm-up whose stores have committed must end the wait, got %v", err)
	}
	if _, err := r4CommentListWarmPending(ctx, &identifierRoleStack{Role: "B-none"}); err == nil {
		t.Error("a stack with no serving Dispatch process must refuse the reading")
	}
}

// TestR4BuildWarmsCommentListsReadsItsOwnSource holds the choice of the builds whose comment-list
// warm-up a case waits for (r4BuildWarmsCommentLists) to each build's verified source: a source
// without the warm-up has none, one whose warm-up logs its end line has one, one whose warm-up logs
// no end line is refused, and a source that cannot be read is refused rather than read as one
// without the warm-up.
func TestR4BuildWarmsCommentListsReadsItsOwnSource(t *testing.T) {
	t.Parallel()
	source := func(warm string) identifierSourceTree {
		dir := t.TempDir()
		files := map[string]string{"README.md": "source\n"}
		if warm != "" {
			files[r4CommentListWarmSource] = warm
		}
		for name, text := range files {
			file := filepath.Join(dir, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		id, err := identifierGitTreeID(dir)
		if err != nil {
			t.Fatal(err)
		}
		return identifierSourceTree{Dir: dir, TreeID: id}
	}
	if warms, err := r4BuildWarmsCommentLists(source("")); err != nil || warms {
		t.Errorf("a source without the warm-up reads warms=%t (%v), want none", warms, err)
	}
	if warms, err := r4BuildWarmsCommentLists(source(`slog.Info("dispatch: warmed comment lists", "lists", warmed)`)); err != nil || !warms {
		t.Errorf("a source whose warm-up logs its end line reads warms=%t (%v), want the warm-up", warms, err)
	}
	if _, err := r4BuildWarmsCommentLists(source(`slog.Info("dispatch: built comment lists")`)); err == nil || !strings.Contains(err.Error(), `logs no "dispatch: warmed comment lists"`) {
		t.Errorf("a warm-up that logs no end line must be refused naming the line, got %v", err)
	}
	absent := identifierSourceTree{Dir: filepath.Join(t.TempDir(), "absent"), TreeID: strings.Repeat("0", 40)}
	if warms, err := r4BuildWarmsCommentLists(absent); err == nil {
		t.Errorf("a source that cannot be read reads warms=%t with no error, want a refusal", warms)
	}
}

func r4NativeCaseIDAmbiguousDeletedBy(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok    = "AMBDELAA"
		rightTok   = "AMBDELBB"
		perIssue   = 2000
		batch      = 10000
		maxCreated = 300000
		workers    = 24
	)
	writerID := leftTok + "\r" + rightTok
	actor := map[string]string{"kind": "session", "id": writerID}
	db := storetest.Empty(t)
	client := &http.Client{
		Transport: &http.Transport{MaxIdleConns: workers, MaxIdleConnsPerHost: workers},
		Timeout:   time.Minute,
	}
	call := func(s *identifierRoleStack, method, path string, body any) (httpAnswer, error) {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req, err := http.NewRequest(method, s.Process.url(path), bytes.NewReader(raw))
		if err != nil {
			return httpAnswer{}, err
		}
		req.Host = idRefCanonicalHost
		req.Header = s.credentialHeaders(t, credPersonalPerson, method, path)
		req.Header.Set("User-Agent", "r4-d38-ambiguous-"+s.Role)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		identifierRecordPresentation(req.URL.String(), req.Header)
		resp, err := client.Do(req)
		if err != nil {
			return httpAnswer{}, err
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		if _, err := out.ReadFrom(resp.Body); err != nil {
			return httpAnswer{}, err
		}
		return httpAnswer{status: resp.StatusCode, header: resp.Header, body: out.Bytes()}, nil
	}
	createComment := func(s *identifierRoleStack, issue string, n int) (string, error) {
		ans, err := call(s, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": fmt.Sprintf("D38 collision %d", n), "actor": actor})
		if err != nil {
			return "", err
		}
		var out struct {
			ID string `json:"id"`
		}
		if ans.status != http.StatusCreated || json.Unmarshal(ans.body, &out) != nil || out.ID == "" {
			return "", fmt.Errorf("create comment status=%d", ans.status)
		}
		return out.ID, nil
	}
	deletedBy := func(s *identifierRoleStack, id string) json.RawMessage {
		ans, err := call(s, http.MethodGet, "/api/v1/comments/"+id, nil)
		var read struct {
			Comment struct {
				DeletedBy json.RawMessage `json:"deleted_by"`
			} `json:"comment"`
		}
		if err != nil || ans.status != http.StatusOK || json.Unmarshal(ans.body, &read) != nil {
			t.Fatalf("%s caller read of the deleted comment status=%d err=%v", s.Role, ans.status, err)
		}
		return read.Comment.DeletedBy
	}

	// The writer is the oldest build the run has, which accepts the lone-CR actor id: W, or in the
	// rehearsal, which runs no W, B on a process of its own.
	writerRole, writerInput := "W", h.Inputs.Warning
	if !identifierRunsWarning(h) {
		writerRole, writerInput = "B-writer", h.Inputs.Base
	}
	raw := r4ExpectsRaw(h)
	writer := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{Role: writerRole + "-d38-ambiguous", Input: writerInput, Rig: h.Rig, DatabaseURL: db})
	ws := writer.Stack
	var issues []string
	newIssue := func() string {
		issue := r4NativeCreateIssueForced(t, ws, "D38 ambiguous")
		issues = append(issues, issue)
		return issue
	}
	probeID, err := createComment(ws, newIssue(), 0)
	if err != nil {
		t.Fatalf("%s D38 writer's first comment: %v", ws.Role, err)
	}
	if ans, err := call(ws, http.MethodDelete, "/api/v1/comments/"+probeID, map[string]any{"actor": actor}); err != nil || ans.status != http.StatusOK {
		t.Fatalf("%s D38 writer cannot delete its own comment: status=%d err=%v", ws.Role, ans.status, err)
	}
	var probeActor struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(deletedBy(ws, probeID), &probeActor) != nil || probeActor.ID != writerID {
		t.Fatalf("%s D38 deleted_by is not the writing actor", ws.Role)
	}

	// The writer's process serves the GitHub App, whose next rate reading comes 10 minutes after
	// the process starts, and no request group of it may reach that reading. As W's seeding does
	// between its groups (seedWarningOnce), the writer's process stops by its own shutdown and W
	// starts again on the same database, NATS and listener, read from the two processes' logs to
	// have handed over (restartHandedOver), before a batch that could reach the reading and
	// before the compared read; each process's App group time is logged against its window.
	const appWindow = 10 * time.Minute
	restartWriter := func(why string) {
		t.Logf("App entry group r4/d38-ambiguous role=%s elapsed=%s window=%s next=%s", ws.Role, time.Since(ws.githubWindowStart).Round(time.Millisecond), appWindow, why)
		record, err := writer.restartHandedOver(t)
		if err != nil {
			t.Fatalf("%s D38 writer restart before %s: %v", ws.Role, why, err)
		}
		t.Logf("r4/d38-ambiguous role=%s: %s", ws.Role, record)
	}
	start := time.Now()
	created, batches := 1, 0
	var pair []string
	var longest time.Duration
	for pair == nil && created < maxCreated {
		if time.Since(ws.githubWindowStart)+2*longest >= appWindow {
			restartWriter(fmt.Sprintf("batch %d", batches+1))
		}
		batches++
		batchStart := time.Now()
		jobs := make(chan [2]any)
		var mu sync.Mutex
		var firstErr error
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range jobs {
					if _, err := createComment(ws, job[0].(string), job[1].(int)); err != nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						mu.Unlock()
					}
				}
			}()
		}
		issue := issues[len(issues)-1]
		for n := created; n < created+batch; n++ {
			if n%perIssue == 0 {
				issue = newIssue()
			}
			jobs <- [2]any{issue, n}
		}
		close(jobs)
		wg.Wait()
		if firstErr != nil {
			t.Fatalf("%s D38 bulk create batch %d: %v", ws.Role, batches, firstErr)
		}
		longest = max(longest, time.Since(batchStart))
		created += batch
		var ids []string
		err := ws.Pool.QueryRow(context.Background(), `
			SELECT coalesce(array_agg(id::text ORDER BY id), '{}') FROM comments
			WHERE issue_key = any($1) AND left(id::text, 8) = (
				SELECT left(id::text, 8) FROM comments WHERE issue_key = any($1)
				GROUP BY 1 HAVING count(*) > 1 ORDER BY 1 LIMIT 1)`, issues).Scan(&ids)
		if err != nil {
			t.Fatalf("%s D38 read-only prefix query: %v", ws.Role, err)
		}
		if len(ids) > 1 {
			pair = ids
		}
	}
	t.Logf("r4/d38-ambiguous writer=%s comments=%d batches=%d batch_size=%d workers=%d issues=%d elapsed=%s",
		ws.Role, created, batches, batch, workers, len(issues), time.Since(start).Round(time.Second))
	if pair == nil {
		t.Fatalf("%s D38 no two of %d native comment IDs share 8 hex digits", ws.Role, created)
	}
	target, prefix := pair[0], pair[0][:8]
	deleteBody, _ := json.Marshal(map[string]any{"actor": actor})
	deleteReq := identifierBuiltRequest{Method: http.MethodDelete, Path: "/api/v1/comments/" + target, Body: string(deleteBody), Credential: credPersonalPerson}
	if ans, err := call(ws, deleteReq.Method, deleteReq.Path, map[string]any{"actor": actor}); err != nil || ans.status != http.StatusOK {
		t.Fatalf("%s D38 delete one comment of the colliding pair: status=%d err=%v", ws.Role, ans.status, err)
	}
	t.Logf("r4/d38-ambiguous prefix_sha=%s candidates_sha=%s deleted_sha=%s",
		sha256HexString(prefix)[:16], sha256HexString(strings.Join(pair, ","))[:16], sha256HexString(target)[:16])

	type ambiguousOut struct {
		ans     httpAnswer
		logs    []string
		reqLogs map[string]r4OutputsRequestLog
		obs     r4Observation
		at      int
	}
	observe := func(s *identifierRoleStack) ambiguousOut {
		ans, obs, logs, reqLog := r4OutputsSendLogged(t, s, identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/comments/" + prefix,
			Credential: credPersonalPerson, UserAgent: "r4-d38-ambiguous-prefix-" + s.Role,
		}, "/api/v1/comments/{id}")
		var refusal struct {
			Code       string `json:"code"`
			Candidates []struct {
				ID        string          `json:"id"`
				DeletedBy json.RawMessage `json:"deleted_by"`
			} `json:"candidates"`
		}
		if ans.status != http.StatusConflict || json.Unmarshal(ans.body, &refusal) != nil || refusal.Code != "ID_AMBIGUOUS" {
			t.Fatalf("%s D38 prefix read status=%d, want 409 ID_AMBIGUOUS", s.Role, ans.status)
		}
		readAns, readObs, _ := r4NativeSendRouted(t, s, identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/comments/" + target,
			Credential: credPersonalPerson, UserAgent: "r4-d38-ambiguous-read-" + s.Role,
		}, "/api/v1/comments/{id}")
		var caller struct {
			Comment struct {
				DeletedBy json.RawMessage `json:"deleted_by"`
			} `json:"comment"`
		}
		if readAns.status != http.StatusOK || json.Unmarshal(readAns.body, &caller) != nil {
			t.Fatalf("%s caller read of the deleted comment status=%d", s.Role, readAns.status)
		}
		read := caller.Comment.DeletedBy
		at := -1
		var ids []string
		for i, candidate := range refusal.Candidates {
			ids = append(ids, candidate.ID)
			if candidate.ID == target {
				at = i
				if !r4NativeSameJSON(candidate.DeletedBy, read) {
					t.Errorf("%s D38 candidate deleted_by differs from the caller's read of the post", s.Role)
				}
			}
		}
		if strings.Join(ids, ",") != strings.Join(pair, ",") || at < 0 {
			t.Errorf("%s D38 ID_AMBIGUOUS candidates are not the native colliding pair", s.Role)
		}
		var stored struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(read, &stored) != nil || stored.ID != writerID {
			t.Errorf("%s D38 caller-readable deleted_by is not the stored writer", s.Role)
		}
		out := ambiguousOut{ans: ans, logs: logs, at: at, reqLogs: map[string]r4OutputsRequestLog{"prefix": reqLog}, obs: r4Observation{
			Role: s.Role, Answers: map[string]identifierObservedAnswer{"prefix": obs, "caller_read": readObs},
		}}
		r4OutputsObserveRequestLogs(&out.obs, out.reqLogs)
		return out
	}
	restartWriter("the compared read")
	warmed := r4AwaitCommentListWarm(t, ws)
	release := r4AwaitTextTreeFill(t, ws)
	writerOut := observe(ws)
	release()
	warmed()
	t.Logf("App entry group r4/d38-ambiguous role=%s elapsed=%s window=%s next=stop", ws.Role, time.Since(ws.githubWindowStart).Round(time.Millisecond), appWindow)
	writer.stop(t)
	readOn := func(role string, input identifierRoleInput) ambiguousOut {
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role: role + "-d38-ambiguous", Input: input, Rig: h.Rig, DatabaseURL: db, SkipSeedProject: true,
		})
		defer eph.stop(t)
		warmed := r4AwaitCommentListWarm(t, eph.Stack)
		defer warmed()
		release := r4AwaitTextTreeFill(t, eph.Stack)
		defer release()
		return observe(eph.Stack)
	}
	var bOut *ambiguousOut
	if identifierRunsBase(h) {
		b := readOn("B", h.Inputs.Base)
		bOut = &b
	}
	hOut := readOn("H", h.Inputs.Head)
	// The builds read one database, so the prefix path names the same comment ids on each. The head
	// is compared with B, or in production mode, which runs no B, with W.
	var wb, bh r4ComparisonConfig
	var wObs, bObs *r4Observation
	if identifierRunsWarning(h) {
		wObs = &writerOut.obs
	}
	left := writerOut
	if bOut != nil {
		if wObs != nil {
			r4OutputsRequestLogConfig(&wb, writerOut.reqLogs, bOut.reqLogs, false)
		}
		bObs, left = &bOut.obs, *bOut
	} else {
		r4OutputsRequireRequestLog(t, "H refusal/id-ambiguous-deleted-by", hOut.reqLogs["prefix"])
	}
	r4OutputsRequestLogConfig(&bh, left.reqLogs, hOut.reqLogs, true)
	// The compared candidates name the writer by the lone-CR actor id its delete sent.
	r4NativeAssertHead(t, raw, "r4/refusal/id-ambiguous-deleted-by", wObs, bObs, hOut.obs, r4WToBLoneCR(wb, deleteReq), bh)
	r4OutputsLogControls(t, "r4/refusal/id-ambiguous-deleted-by", left.reqLogs, hOut.reqLogs, bh.IDBinder)
	r4NativeAssertShown(t, raw, "r4/refusal/id-ambiguous-deleted-by", "D38",
		r4NativeShown{body: left.ans.body, header: left.ans.header, lines: left.logs},
		r4NativeShown{body: hOut.ans.body, header: hOut.ans.header, lines: hOut.logs},
		[]identifierSideTokenPair{{FieldID: "deleted_by", Left: leftTok, Right: rightTok}},
		[]identifierStructuredException{{JSONPath: fmt.Sprintf("$.candidates[%d].deleted_by.id", hOut.at), CallerReadSHA: sha256HexString(writerID)}})
}
