package githubrate

import (
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

// meterRig is a Counter on a clock the test moves, counting the calls of installation 101's token
// to a stand-in GitHub whose answers name, on both counters (byPath), the reset the test sets.
type meterRig struct {
	now     time.Time
	counter *Counter
	limits  *limitServer
	url     string
	client  *http.Client
}

// newMeterRig is a meterRig at start whose stand-in answers reset; keep says whether its Counter
// keeps its ended windows, as githubmeter's does (KeepEndedWindows).
func newMeterRig(t *testing.T, start, reset time.Time, keep bool) *meterRig {
	t.Helper()
	limits, server := newLimitServer(t, byPath(reset))
	rig := &meterRig{now: start, limits: limits, url: server.URL}
	rig.counter = NewCounterWithClock(func() time.Time { return rig.now })
	if keep {
		rig.counter.KeepEndedWindows()
	}
	rig.counter.Register("ghs_first", "101")
	rig.client = &http.Client{Transport: rig.counter.Transport(ownTransport(t))}
	return rig
}

// at moves the clock to now and the stand-in's answers to reset.
func (r *meterRig) at(now, reset time.Time) {
	r.now = now
	r.limits.answerWith(byPath(reset))
}

// get is one REST read of caller's.
func (r *meterRig) get(t *testing.T, caller string) {
	t.Helper()
	sendWith(t, r.client, http.MethodGet, r.url+"/repos/acme/proofs/keys", "ghs_first", caller, "", nil)
}

// post is one REST write of caller's.
func (r *meterRig) post(t *testing.T, caller string) {
	t.Helper()
	sendWith(t, r.client, http.MethodPost, r.url+"/repos/acme/proofs/statuses/abc123", "ghs_first", caller, `{"state":"success"}`, nil)
}

// graphQL is one POST /graphql of caller's, body its body.
func (r *meterRig) graphQL(t *testing.T, caller, body string) {
	t.Helper()
	sendWith(t, r.client, http.MethodPost, r.url+"/graphql", "ghs_first", caller, body, nil)
}

// line is the line WriteCipherd logs for reading once the Counter has filled it for its
// installation (Fill), as githubmeter writes every line: the line as written, and decoded without
// its time.
func (r *meterRig) line(t *testing.T, reading CipherdReading) (string, map[string]any) {
	t.Helper()
	r.counter.Fill(reading.InstallationID, &reading.Reading)
	var out logtest.Buffer
	WriteCipherd(slog.New(slog.NewJSONHandler(&out, nil)), reading)
	lines := logtest.JSONLines(t, out.String())
	if len(lines) != 1 {
		t.Fatalf("WriteCipherd wrote %d lines, want one:\n%s", len(lines), out.String())
	}
	delete(lines[0], "time")
	return strings.TrimSpace(out.String()), lines[0]
}

// lineKeys is the keys of the JSON object text, in the order they were written.
func lineKeys(t *testing.T, text string) []string {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(text))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		t.Fatalf("%s is no JSON object: %v", text, err)
	}
	var keys []string
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			t.Fatalf("read a key of %s: %v", text, err)
		}
		keys = append(keys, key.(string))
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("read the value of %v in %s: %v", key, text, err)
		}
	}
	return keys
}

// checkKeys holds that the JSON object text holds the keys want, in that order, and no others.
func checkKeys(t *testing.T, what, text string, want []string) {
	t.Helper()
	if got := lineKeys(t, text); !slices.Equal(got, want) {
		t.Fatalf("%s holds the keys\n %v\nwant\n %v", what, got, want)
	}
}

// checkEndedKeys holds that each window of both ended lists of the line text is an object of
// reset, own and own_writes, in that order.
func checkEndedKeys(t *testing.T, text string) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &fields); err != nil {
		t.Fatal(err)
	}
	for _, list := range []string{"core_ended", "graphql_ended"} {
		var windows []json.RawMessage
		if err := json.Unmarshal(fields[list], &windows); err != nil || len(windows) == 0 {
			t.Fatalf("%s is %s, want a list of windows: %v", list, fields[list], err)
		}
		for _, window := range windows {
			if got := lineKeys(t, string(window)); !slices.Equal(got, []string{"reset", "own", "own_writes"}) {
				t.Errorf("a window of %s holds the keys %v, want reset, own and own_writes", list, got)
			}
		}
	}
}

// endedWindow is one window of a line's ended list as the line decodes.
func endedWindow(reset time.Time, own, writes map[string]any) map[string]any {
	return map[string]any{"reset": reset.Format(time.RFC3339), "own": own, "own_writes": writes}
}

// The keys of a cipherd line, in the order of the spec's Design, "The line", after the JSON
// handler's own three.
var (
	cipherdIdentity = []string{"time", "level", "msg", "program", "process", "incarnation", "seq", "final", "project",
		"app_id", "app_slug", "owner", "installation_id", "installations", "permissions", "before_reset"}
	cipherdQuota     = []string{"core_used", "core_limit", "core_reset", "graphql_used", "graphql_limit", "graphql_reset"}
	cipherdOwn       = []string{"core_own", "core_own_writes", "graphql_own", "graphql_own_writes"}
	cipherdOwnResets = []string{"core_own_reset", "graphql_own_reset"}
	cipherdEnded     = []string{"core_ended", "graphql_ended"}
)

// cipherd's line (WriteCipherd) holds the fields of the spec's Design, "The line", and no others,
// in that order, each of its type: the identity, with the incarnation, the seq from 1 and final,
// true on the stop line alone; GitHub's quota; the own calls and content writes of both counters,
// as objects of consumer to number; the reset of the window each counter's own counts count in,
// where they are not empty, as GitHub's answers to those calls named it; mints; and the windows
// that ended since the last line, as lists of reset, own and own_writes. A reading whose quota
// read failed holds error and none of the six quota fields, never a zero, and still the own
// counts, their resets, mints and the ended windows; its own resets are those of the windows its
// calls were counted in, not the reset its core read answered. A line whose own counts are empty
// holds no own reset, and one where no window ended no ended list. A daemon reading's line (Write)
// keeps its own form, with the two write fields, and holds no own reset and no ended window,
// whatever its buckets hold of them.
func TestWriteLogsTheCipherdLineShape(t *testing.T) {
	const airlock, cipherd = "airlock:GITHUB_WRITE:legion-implementer", "cipherd"
	const mutation, query = `{"query":"mutation { __typename }"}`, `{"query":"query { viewer { login } }"}`
	first := time.Date(2026, 12, 7, 12, 30, 0, 0, time.UTC)
	second, third := first.Add(time.Hour), first.Add(2*time.Hour)
	at := func(reset time.Time) string { return reset.Format(time.RFC3339) }
	rig := newMeterRig(t, first.Add(-30*time.Minute), first, true)
	rig.get(t, airlock)
	rig.post(t, airlock)
	rig.graphQL(t, cipherd, mutation)
	rig.at(first.Add(time.Second), second)
	rig.get(t, airlock)
	rig.post(t, airlock)
	rig.get(t, cipherd)
	rig.graphQL(t, cipherd, query)

	identity := CipherdReading{
		Reading: Reading{
			Program: "cipherd", Process: "cipherd-0",
			AppID: "4242", AppSlug: "example-app", Owner: "acme", InstallationID: "101", Installations: 2,
			Permissions: map[string]string{"contents": "write", "metadata": "read"},
		},
		Incarnation: "6f1c2a9d4e7b40c58a3f2e1d0c9b8a76",
	}
	want := func(seq int, final bool, fields map[string]any) map[string]any {
		record := map[string]any{
			"level": "INFO", "msg": Msg, "program": "cipherd", "process": "cipherd-0", "incarnation": identity.Incarnation,
			"seq": float64(seq), "final": final, "project": "", "app_id": "4242", "app_slug": "example-app",
			"owner": "acme", "installation_id": "101", "installations": float64(2),
			"permissions": map[string]any{"contents": "write", "metadata": "read"}, "before_reset": false,
		}
		maps.Copy(record, fields)
		return record
	}

	read := identity
	read.Seq, read.Mints = 1, 2
	read.Core = Bucket{Used: 4213, Limit: 15000, Reset: second}
	read.GraphQL = Bucket{Used: 812, Limit: 5000, Reset: second.Add(10 * time.Minute)}
	text, line := rig.line(t, read)
	checkKeys(t, "a read line", text, slices.Concat(cipherdIdentity, cipherdQuota, cipherdOwn, cipherdOwnResets, []string{"mints"}, cipherdEnded))
	checkEndedKeys(t, text)
	assertRecord(t, line, want(1, false, map[string]any{
		"core_used": float64(4213), "core_limit": float64(15000), "core_reset": at(second),
		"graphql_used": float64(812), "graphql_limit": float64(5000), "graphql_reset": at(second.Add(10 * time.Minute)),
		"core_own": map[string]any{airlock: float64(2), cipherd: float64(1)}, "core_own_writes": map[string]any{airlock: float64(1)},
		"graphql_own": map[string]any{cipherd: float64(1)}, "graphql_own_writes": map[string]any{},
		"core_own_reset": at(second), "graphql_own_reset": at(second),
		"mints":         float64(2),
		"core_ended":    []any{endedWindow(first, map[string]any{airlock: float64(2)}, map[string]any{airlock: float64(1)})},
		"graphql_ended": []any{endedWindow(first, map[string]any{cipherd: float64(1)}, map[string]any{cipherd: float64(1)})},
	}))

	// The next window, then a reading whose GraphQL read failed after its core read answered a
	// reset that no call was counted under.
	rig.at(second.Add(time.Second), third)
	rig.post(t, airlock)
	rig.graphQL(t, cipherd, mutation)
	failed := identity
	failed.Seq, failed.Mints = 2, 1
	failed.Core = Bucket{Used: 4300, Limit: 15000, Reset: third.Add(3 * time.Minute)}
	failed.Error = "read the GraphQL counter: GET /rate_limit: context deadline exceeded"
	text, line = rig.line(t, failed)
	checkKeys(t, "a failed reading's line", text, slices.Concat(cipherdIdentity, []string{"error"}, cipherdOwn, cipherdOwnResets, []string{"mints"}, cipherdEnded))
	checkEndedKeys(t, text)
	assertRecord(t, line, want(2, false, map[string]any{
		"error":    failed.Error,
		"core_own": map[string]any{airlock: float64(1)}, "core_own_writes": map[string]any{airlock: float64(1)},
		"graphql_own": map[string]any{cipherd: float64(1)}, "graphql_own_writes": map[string]any{cipherd: float64(1)},
		"core_own_reset": at(third), "graphql_own_reset": at(third),
		"mints":         float64(1),
		"core_ended":    []any{endedWindow(second, map[string]any{airlock: float64(2), cipherd: float64(1)}, map[string]any{airlock: float64(1)})},
		"graphql_ended": []any{endedWindow(second, map[string]any{cipherd: float64(1)}, map[string]any{})},
	}))

	// The next line of the installation, where no window ended since the last.
	again := identity
	again.Seq, again.Mints = 3, 0
	again.Core = Bucket{Used: 4301, Limit: 15000, Reset: third}
	again.GraphQL = Bucket{Used: 820, Limit: 5000, Reset: third}
	text, _ = rig.line(t, again)
	checkKeys(t, "a line where no window ended", text, slices.Concat(cipherdIdentity, cipherdQuota, cipherdOwn, cipherdOwnResets, []string{"mints"}))

	// The stop line of an installation with no call of the process's own.
	idle := identity
	idle.Owner, idle.InstallationID, idle.Seq, idle.Final, idle.Mints = "globex", "202", 1, true, 0
	idle.Core = Bucket{Used: 10, Limit: 15000, Reset: third}
	idle.GraphQL = Bucket{Used: 3, Limit: 5000, Reset: third}
	text, line = rig.line(t, idle)
	checkKeys(t, "a stop line with no own call", text, slices.Concat(cipherdIdentity, cipherdQuota, cipherdOwn, []string{"mints"}))
	assertRecord(t, line, want(1, true, map[string]any{
		"owner": "globex", "installation_id": "202",
		"core_used": float64(10), "core_limit": float64(15000), "core_reset": at(third),
		"graphql_used": float64(3), "graphql_limit": float64(5000), "graphql_reset": at(third),
		"core_own": map[string]any{}, "core_own_writes": map[string]any{}, "graphql_own": map[string]any{}, "graphql_own_writes": map[string]any{},
		"mints": float64(0),
	}))

	// A daemon reading's line, whatever its buckets hold of an own reset and ended windows.
	var out logtest.Buffer
	Write(slog.New(slog.NewJSONHandler(&out, nil)), Reading{
		Program: "daemon", Process: "legion-acme-daemon-0", Project: "ACME", AppID: "4242", AppSlug: "example-app",
		Owner: "acme", InstallationID: "101", Installations: 2, Permissions: map[string]string{"metadata": "read"},
		Core: Bucket{Used: 4213, Limit: 15000, Reset: third, Own: map[string]int{"outbox": 2}, OwnWrites: map[string]int{"outbox": 1},
			OwnReset: third, Ended: []EndedWindow{{Reset: second, Own: map[string]int{"outbox": 1}, OwnWrites: map[string]int{}}}},
		GraphQL: Bucket{Used: 812, Limit: 5000, Reset: third, Own: map[string]int{"other": 1}},
	})
	text = strings.TrimSpace(out.String())
	checkKeys(t, "a daemon reading's line", text, []string{"time", "level", "msg", "program", "process", "project", "app_id", "app_slug",
		"owner", "installation_id", "installations", "permissions", "before_reset",
		"core_used", "core_limit", "core_reset", "core_own", "core_own_writes", "graphql_used", "graphql_limit", "graphql_reset", "graphql_own", "graphql_own_writes"})
	line = logtest.JSONLines(t, text)[0]
	delete(line, "time")
	assertRecord(t, line, map[string]any{
		"level": "INFO", "msg": Msg, "program": "daemon", "process": "legion-acme-daemon-0", "project": "ACME",
		"app_id": "4242", "app_slug": "example-app", "owner": "acme", "installation_id": "101", "installations": float64(2),
		"permissions": map[string]any{"metadata": "read"}, "before_reset": false,
		"core_used": float64(4213), "core_limit": float64(15000), "core_reset": at(third),
		"core_own": map[string]any{"outbox": float64(2)}, "core_own_writes": map[string]any{"outbox": float64(1)},
		"graphql_used": float64(812), "graphql_limit": float64(5000), "graphql_reset": at(third),
		"graphql_own": map[string]any{"other": float64(1)}, "graphql_own_writes": map[string]any{},
	})
}
