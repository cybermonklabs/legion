package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/docs/queries"
	"github.com/sjawhar/envoy/internal/testwait"
)

// day is the synthetic copy's measured window: ten minutes, so each minute's answer is known by
// hand.
var (
	dayStart = time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	dayEnd   = dayStart.Add(10 * time.Minute)
)

func at(offset time.Duration) time.Time { return dayStart.Add(offset) }

// The pods of the synthetic copy: p1 and p2 serve the day; p3 has gauge points and writes no line;
// p0 ran three hours before the day and wrote one line; old served long before it and wrote the
// oldest session lines.
const (
	pod0   = "envoy-listener-6b1-p0zzz"
	pod1   = "envoy-listener-7d9-p1aaa"
	pod2   = "listener-5c4-p2bbb"
	pod3   = "envoy-listener-7d9-p3ccc"
	podOld = "envoy-listener-6b1-oldzz"
)

type copyFiles struct{ stream, logs, gauge string }

func writeLines(t *testing.T, path string, rows ...any) {
	t.Helper()
	var data bytes.Buffer
	for _, row := range rows {
		if err := appendLine(&data, row); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func sessionRow(offset time.Duration, pod, session string, topics ...string) map[string]any {
	row := map[string]any{"timestamp": at(offset), "namespace": "ns", "pod": pod, "container": "listener", "session_id": session}
	if topics != nil {
		row["topics"] = topics
	}
	return row
}

func message(seq uint64, offset time.Duration, subject string, bytes int, source string, deadLetter bool, roleForward string) streamRow {
	return streamRow{Seq: seq, Time: at(offset), Subject: subject, DataBytes: bytes, HeaderNames: []string{}, Source: source, DeadLetter: deadLetter, RoleForward: roleForward}
}

// writeCopy writes the synthetic copy. Pods 1 and 2 run through the day. Pod 0, started 35 hours
// before it, ran for the hour from three hours before it and no pod ran after that until the day,
// so the 61 minutes in which a pod ran before each minute of the day reach back to pod 0, and S is
// its start through minute 7. Pod 3, started 60 hours before the day, has a gauge point at minute
// 5, and its first subscribe line, ses_q's, at minute 8, so its start is S from minute 8 and not
// before: at minute 6, ses_v is older than S. Before pod 0 ran, S bounds nothing.
//
//   - ses_a follows a GitHub repository's wildcard, which the listener expands without its CI kind;
//     it registers again at 2:30;
//   - ses_b follows team.alpha until the reaper deletes it at minute 3;
//   - ses_c names a controller notice lane, which only the kept lane gives it;
//   - ses_d follows team.beta and holds a role, whose forward is stored on its agent subject; it
//     registers again three minutes before the day;
//   - ses_e (80 hours before, unsubscribed after), ses_h (100 hours) and ses_v (45 hours) registered
//     before S, so none is a candidate in the day, though each was in the 72 hours before it;
//   - ses_f registered after S and later unsubscribed, which ends nothing; it registers again at
//     2:02, which the proven window of 295.25 s holds from minute 3 to 6, and a window of 300 s
//     to 7;
//   - ses_g follows team.alpha, adds team.beta at minute 6 and unsubscribes team.alpha at 8:30; its
//     topics are the union of its subscribe lines, at every time;
//   - ses_r was refused twenty minutes before the day and has no subscribe line, so it takes the
//     day's heaviest topic set, ses_g's union;
//   - ses_k registered 40 hours before the day, before S, but the reaper kept its record, so it
//     stays a candidate;
//   - ses_w registered through pod 0, 32 hours before, after S;
//   - ses_v holds a role at minute 4 and ses_h claims one at 6:30, though neither is a candidate;
//     ses_d's claim at minute 1 is a candidate's.
func writeCopy(t *testing.T) copyFiles {
	t.Helper()
	dir := t.TempDir()
	files := copyFiles{filepath.Join(dir, "stream"), filepath.Join(dir, "logs"), filepath.Join(dir, "gauge")}
	for _, d := range []string{files.stream, files.logs, files.gauge} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeLines(t, filepath.Join(files.stream, "stream-00000000000000000001-00000000000000000010.jsonl"),
		message(1, time.Minute, "notifications.team.alpha", 100, "legion", false, ""),
		message(2, 2*time.Minute, "notifications.legion.proj.controller", 50, "legion", false, ""),
		message(3, 4*time.Minute, "notifications.agent.ses_d", 30, "dispatch", false, "role"),
		message(4, 5*time.Minute, "notifications.team.alpha", 100, "legion", false, ""),
		message(5, 7*time.Minute, "notifications.team.beta", 10, "legion", false, ""),
		message(6, 8*time.Minute, "notifications.github.acme.widgets.ci.run1", 1000, "github", false, ""),
		message(7, 8*time.Minute, "notifications.github.acme.widgets.pr.1", 200, "github", false, ""),
		message(8, 9*time.Minute, "notifications.team.alpha", 100, "legion", false, ""),
		message(9, 7*time.Minute+30*time.Second, "notifications.team.alpha", 20, "legion", false, ""),
		message(10, 9*time.Minute+30*time.Second, "notifications.agent.ses_b", 40, "envoy", true, ""),
		message(11, 11*time.Minute, "notifications.team.alpha", 100, "legion", false, ""),
		message(12, 3*time.Minute, "notifications.team.epsilon", 5, "legion", false, ""),
		message(13, 4*time.Minute, "notifications.team.zeta", 7, "legion", false, ""),
		message(14, 6*time.Minute, "notifications.team.eta", 3, "legion", false, ""),
	)
	const span = "2026-12-19T00-00-00Z.jsonl"
	writeLines(t, filepath.Join(files.logs, "subscribe-"+span),
		sessionRow(-100*time.Hour, podOld, "ses_h", "notifications.team.gamma"),
		sessionRow(-45*time.Hour, podOld, "ses_v", "notifications.team.eta"),
		sessionRow(-40*time.Hour, podOld, "ses_k", "notifications.team.epsilon"),
		sessionRow(-32*time.Hour, pod0, "ses_w", "notifications.team.zeta"),
		sessionRow(-80*time.Hour, podOld, "ses_e", "notifications.team.alpha"),
		sessionRow(-30*time.Hour, pod1, "ses_f", "notifications.team.delta"),
		sessionRow(-2*time.Hour, pod1, "ses_b", "notifications.team.alpha"),
		sessionRow(-time.Hour, pod1, "ses_a", "notifications.github.acme.widgets.>"),
		sessionRow(-time.Hour, pod2, "ses_g", "notifications.team.alpha"),
		sessionRow(-10*time.Minute, pod1, "ses_c", "notifications.legion.proj.controller"),
		sessionRow(-5*time.Minute, pod1, "ses_d", "notifications.team.beta"),
		sessionRow(-3*time.Minute, pod1, "ses_d", "notifications.team.beta"),
		sessionRow(2*time.Minute+2*time.Second, pod1, "ses_f", "notifications.team.delta"),
		sessionRow(2*time.Minute+30*time.Second, pod1, "ses_a", "notifications.github.acme.widgets.>"),
		sessionRow(6*time.Minute, pod2, "ses_g", "notifications.team.beta"),
		sessionRow(8*time.Minute, pod3, "ses_q", "notifications.team.theta"),
	)
	writeLines(t, filepath.Join(files.logs, "refused-principal-"+span), sessionRow(-20*time.Minute, pod2, "ses_r"))
	writeLines(t, filepath.Join(files.logs, "unsubscribe-"+span),
		map[string]any{"timestamp": at(-79 * time.Hour), "namespace": "ns", "pod": podOld, "container": "listener", "session_id": "ses_e", "topics": nil},
		sessionRow(-time.Hour, pod1, "ses_f", "notifications.team.delta"),
		sessionRow(8*time.Minute+30*time.Second, pod2, "ses_g", "notifications.team.alpha"),
	)
	writeLines(t, filepath.Join(files.logs, "reaped-"+span), sessionRow(3*time.Minute, pod1, "ses_b"))
	writeLines(t, filepath.Join(files.logs, "kept-"+span), sessionRow(-35*time.Hour-30*time.Minute, pod0, "ses_k"))
	writeLines(t, filepath.Join(files.logs, "relay-gone-"+span),
		sessionRow(-time.Hour, pod1, "ses_x"), sessionRow(time.Minute, pod1, "ses_x"), sessionRow(9*time.Minute, pod2, "ses_y"))
	writeLines(t, filepath.Join(files.logs, "role-send-"+span), sessionRow(4*time.Minute, pod1, "ses_v"))
	writeLines(t, filepath.Join(files.logs, "role-claims-"+span),
		sessionRow(time.Minute, pod1, "ses_d"), sessionRow(6*time.Minute+30*time.Second, pod2, "ses_h"))
	started := func(offset time.Duration, pod string) any {
		return map[string]any{"timestamp": at(offset), "namespace": "ns", "pod": pod, "container": "listener", "live_window": "5m0s"}
	}
	writeLines(t, filepath.Join(files.logs, "lifetime-"+span),
		started(-35*time.Hour, pod0), started(-30*time.Hour, pod1), started(-time.Hour, pod2), started(-60*time.Hour, pod3))
	// Pod 2's count at minute 2 is 0: it wrote no line then.
	var entries []any
	for minute := range 10 {
		lines := 100
		if minute == 2 {
			lines = 0
		}
		entries = append(entries,
			entryRow{Minute: at(time.Duration(minute) * time.Minute), Namespace: "ns", Container: "listener", Pod: pod1, Lines: 500},
			entryRow{Minute: at(time.Duration(minute) * time.Minute), Namespace: "ns", Container: "listener", Pod: pod2, Lines: float64(lines)})
	}
	writeLines(t, filepath.Join(files.gauge, "entries-2026-12-23T00-00-00Z.jsonl"), entries...)
	point := func(gauge string, minute int, pod string, value float64) any {
		return gaugeRow{Gauge: gauge, Time: at(time.Duration(minute)*time.Minute + 15*time.Second), Value: value, Namespace: "ns", Pod: pod}
	}
	sessions := func(minute int, pod string, value float64) any {
		return point("envoy_active_sessions", minute, pod, value)
	}
	pod0Ran := []any{}
	for minute := -180; minute < -120; minute++ {
		pod0Ran = append(pod0Ran, sessions(minute, pod0, 3))
	}
	writeLines(t, filepath.Join(files.gauge, "gauge-envoy_active_sessions-2026-12-23T00-00-00Z.jsonl"), append(pod0Ran,
		sessions(0, pod1, 5), sessions(0, pod2, 6), sessions(1, pod1, 7), sessions(2, pod1, 2), sessions(2, pod2, 3),
		sessions(3, pod1, 6), sessions(4, pod1, 6), sessions(5, pod1, 6), sessions(5, pod3, 1), sessions(6, pod1, 6),
		sessions(8, pod1, 4), sessions(8, pod2, 6), sessions(9, pod1, 6),
	)...)
	return files
}

// runPastday prepares the copy of the day from dayStart to end with filterOf and runs each query
// file, with each control edit, which must occur once in its file, applied; it returns each file's
// rows.
func runPastday(t *testing.T, files copyFiles, end time.Time, filterOf func(string, []string) []string, edits map[string][2]string) map[string][]map[string]any {
	t.Helper()
	duckdb := os.Getenv("DUCKDB")
	if duckdb == "" {
		t.Fatal("DUCKDB names no DuckDB: set it to the duckdb of .github/ci-tools.yaml's duckdb row")
	}
	if !filepath.IsAbs(duckdb) {
		// Bazel's $(rlocationpath) names it in the test's runfiles.
		duckdb = filepath.Join(cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR")), filepath.FromSlash(duckdb))
	}
	prepared := t.TempDir()
	if err := prepare(prepareRun{stream: files.stream, logs: files.logs, gauge: files.gauge, out: prepared, from: dayStart, to: end, filterOf: filterOf}, io.Discard); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	run := queryRun{duckdb: duckdb, stream: files.stream, logs: files.logs, gauge: files.gauge, prepared: prepared, from: dayStart, to: end}
	variables, err := run.variables(t.TempDir(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	results := map[string][]map[string]any{}
	for _, name := range pastdayFiles {
		text, err := queries.Files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		sql := string(text)
		if edit, ok := edits[name]; ok {
			if n := strings.Count(sql, edit[0]); n != 1 {
				t.Fatalf("the control's text %q occurs %d times in %s, not once", edit[0], n, name)
			}
			sql = strings.Replace(sql, edit[0], edit[1], 1)
		}
		rows, err := runSQL(testwait.Context(t), duckdb, sql, variables)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		results[name] = rows
	}
	return results
}

func find(rows []map[string]any, keys map[string]any) map[string]any {
	for _, row := range rows {
		matches := true
		for key, want := range keys {
			if fmt.Sprint(row[key]) != fmt.Sprint(want) {
				matches = false
				break
			}
		}
		if matches {
			return row
		}
	}
	return nil
}

// knownAnswers holds each result to what the synthetic copy gives by hand, and returns each
// difference.
func knownAnswers(results map[string][]map[string]any) []string {
	var wrong []string
	expect := func(file string, keys map[string]any, field string, want any) {
		row := find(results[file], keys)
		if row == nil {
			wrong = append(wrong, fmt.Sprintf("%s: no row %v (want %s %v)", file, keys, field, want))
			return
		}
		got := row[field]
		if w, ok := want.(float64); ok {
			if g, ok := got.(float64); ok && math.Abs(g-w) < 1e-9 {
				return
			}
		} else if fmt.Sprint(got) == fmt.Sprint(want) {
			return
		}
		wrong = append(wrong, fmt.Sprintf("%s %v: %s = %v, want %v", file, keys, field, got, want))
	}
	const fanout, absent, registrations = "pastday_fanout.sql", "pastday_absent.sql", "pastday_registrations.sql"

	// κ_f: each family's messages at each number of session recipients. team.alpha reaches ses_b
	// until it is reaped, ses_g and ses_r; team.beta ses_d, ses_g and ses_r; team.epsilon the kept
	// ses_k; team.zeta ses_w; team.eta no one: ses_v, like ses_e and ses_h, is older than S.
	for _, h := range []struct {
		family               string
		recipients, messages int
	}{
		{"agent", 1, 1}, {"github", 0, 1}, {"github", 1, 1}, {"legion", 1, 1}, {"sender_notice", 0, 1},
		{"team", 0, 1}, {"team", 1, 2}, {"team", 2, 3}, {"team", 3, 2},
	} {
		expect(fanout, map[string]any{"part": "histogram", "family": h.family, "recipients": h.recipients}, "messages", h.messages)
	}
	if n := len(find2(results[fanout], "histogram")); n != 9 {
		wrong = append(wrong, fmt.Sprintf("%s: %d histogram rows, want 9", fanout, n))
	}
	// Session copies and β_f, a second over the 600 seconds.
	for _, c := range []struct {
		family        string
		copies, bytes int
	}{
		{"agent", 1, 30}, {"github", 1, 200}, {"legion", 1, 50}, {"sender_notice", 0, 0}, {"team", 14, 782},
	} {
		expect(fanout, map[string]any{"part": "copies", "family": c.family}, "copies", c.copies)
		expect(fanout, map[string]any{"part": "copies", "family": c.family}, "per_second", float64(c.copies)/600)
		expect(fanout, map[string]any{"part": "bytes", "family": c.family}, "bytes", c.bytes)
		expect(fanout, map[string]any{"part": "bytes", "family": c.family}, "per_second", float64(c.bytes)/600)
	}
	expect(fanout, map[string]any{"part": "lanes", "family": "legion"}, "copies", 1)
	expect(fanout, map[string]any{"part": "lanes", "family": "legion"}, "bytes", 50)
	expect(fanout, map[string]any{"part": "role_forwards", "family": "agent"}, "copies", 1)
	expect(fanout, map[string]any{"part": "role_forwards", "family": "agent"}, "bytes", 30)

	// A: twelve sessions were candidates in the 72 hours (ses_e, ses_h and ses_v before pod 0 ran,
	// where S bounds nothing), and ses_q from minute 8; A(m) leaves out those with a line in the
	// proven window of 295.25 s before m (the start lines' live window of 5m0s less 4.75 s), which
	// are also the sessions the window proves live. From minute 8, S is pod 3's start, so ses_v is
	// a candidate again. Minute 2 masks for pod 2's count of 0, minute 5 for pod 3, which has a
	// point and no count; minute 7 has no envoy_active_sessions point.
	for m, want := range []struct {
		seen, recent, candidates int
		live, diagnostic         any
		masked                   bool
	}{
		{12, 1, 9, 5.0, 7.0, false}, {12, 1, 9, 7.0, 5.0, false}, {12, 0, 9, 2.0, 10.0, true}, {12, 2, 8, 6.0, 6.0, false},
		{12, 2, 8, 6.0, 6.0, false}, {12, 2, 8, 1.0, 11.0, true}, {12, 3, 8, 6.0, 6.0, false}, {12, 2, 8, nil, nil, false},
		{13, 2, 10, 4.0, 9.0, false}, {13, 2, 10, 6.0, 7.0, false},
	} {
		keys := map[string]any{"part": "minute", "minute": at(time.Duration(m) * time.Minute).Format("2006-01-02 15:04:05+00")}
		expect(absent, keys, "candidates_72h", want.seen)
		expect(absent, keys, "recent", want.recent)
		expect(absent, keys, "candidates", want.candidates)
		expect(absent, keys, "absent", float64(want.seen-want.recent))
		expect(absent, keys, "live", want.live)
		expect(absent, keys, "diagnostic", want.diagnostic)
		expect(absent, keys, "masked", want.masked)
	}
	expect(absent, map[string]any{"part": "masked", "pod": pod2}, "minute", "2026-12-23 00:02:00+00")
	expect(absent, map[string]any{"part": "masked", "pod": pod3}, "minute", "2026-12-23 00:05:00+00")
	if n := len(find2(results[absent], "masked")); n != 2 {
		wrong = append(wrong, fmt.Sprintf("%s: %d masked rows, want 2", absent, n))
	}
	expect(absent, map[string]any{"part": "a"}, "absent", 11.0)
	expect(absent, map[string]any{"part": "a"}, "diagnostic", 9.0)
	expect(absent, map[string]any{"part": "a"}, "ratio", 295.25)
	expect(absent, map[string]any{"part": "live"}, "ratio", 3.0)
	expect(absent, map[string]any{"part": "proven"}, "ratio", 0.5)
	if row := find(results[absent], map[string]any{"part": "proven"}); row == nil || !strings.Contains(fmt.Sprint(row["note"]), " line in the 295.25 seconds before; ") ||
		!strings.Contains(fmt.Sprint(row["note"]), " over 9 minutes") {
		wrong = append(wrong, fmt.Sprintf("%s: proven note %v", absent, row))
	}
	expect(absent, map[string]any{"part": "relay_gone"}, "candidates_72h", 2)
	if row := find(results[absent], map[string]any{"part": "live"}); row == nil || !strings.Contains(fmt.Sprint(row["note"]), " over 9 minutes; gone horizon 1h0m0s plus a reap interval of 1m0s") {
		wrong = append(wrong, fmt.Sprintf("%s: live note %v", absent, row))
	}
	// Role claims: ses_v's held role shows it alive at minutes 4 to 7 (a candidate from 8) and
	// ses_h's claim at 7 to 9, neither a candidate then; ses_d's claim is a candidate's.
	expect(absent, map[string]any{"part": "role_claims"}, "candidates_72h", 2)
	expect(absent, map[string]any{"part": "role_claims"}, "recent", 2)
	expect(absent, map[string]any{"part": "inputs", "pod": "role_claims"}, "candidates_72h", 3)
	// S is pod 3's start at minutes 8 and 9 and pod 0's, 25 hours later, before them.
	expect(absent, map[string]any{"part": "start_spacing", "pod": pod3}, "minute", at(-60*time.Hour).Format("2006-01-02 15:04:05+00"))
	expect(absent, map[string]any{"part": "start_spacing", "pod": pod0}, "minute", at(-35*time.Hour).Format("2006-01-02 15:04:05+00"))
	expect(absent, map[string]any{"part": "start_spacing", "pod": pod0}, "ratio", 90000.0)
	if n := len(find2(results[absent], "start_spacing")); n != 2 {
		wrong = append(wrong, fmt.Sprintf("%s: %d start_spacing rows, want 2", absent, n))
	}
	expect(absent, map[string]any{"part": "pod", "pod": pod1}, "minute", at(-30*time.Hour).Format("2006-01-02 15:04:05+00"))
	expect(absent, map[string]any{"part": "pod", "pod": pod2}, "minute", at(-time.Hour).Format("2006-01-02 15:04:05+00"))
	expect(absent, map[string]any{"part": "pod", "pod": pod3}, "minute", at(-60*time.Hour).Format("2006-01-02 15:04:05+00"))
	expect(absent, map[string]any{"part": "oldest_pod"}, "pod", pod3)
	expect(absent, map[string]any{"part": "oldest_pod"}, "note", "every pod started inside the 30 days the log keeps")

	// Kept unsubscribed topics: ses_g unsubscribes team.alpha at 8:30, so the team.alpha message at
	// minute 9 is the one copy the union of its topics adds; ses_f's unsubscribe of team.delta
	// before the day names no subject of it.
	expect(fanout, map[string]any{"part": "unsubscribed", "family": "team"}, "messages", 1)
	expect(fanout, map[string]any{"part": "unsubscribed", "family": "team"}, "copies", 1)
	expect(fanout, map[string]any{"part": "unsubscribed", "family": "team"}, "bytes", 100)
	if n := len(find2(results[fanout], "unsubscribed")); n != 1 {
		wrong = append(wrong, fmt.Sprintf("%s: %d unsubscribed rows, want 1", fanout, n))
	}
	// Refusal-only candidates: ses_r alone, at each minute, takes the heaviest topic set, ses_g's
	// union, whose filters match the five team.alpha and team.beta messages of the day (330 bytes);
	// ses_g's is epoch 5.
	expect(fanout, map[string]any{"part": "refusal_only", "family": "team"}, "copies", 5)
	expect(fanout, map[string]any{"part": "refusal_only", "family": "team"}, "bytes", 330)
	if n := len(find2(results[fanout], "refusal_only")); n != 1 {
		wrong = append(wrong, fmt.Sprintf("%s: %d refusal_only rows, want 1", fanout, n))
	}
	expect(fanout, map[string]any{"part": "heavy"}, "family", "ses_g notifications.team.alpha,notifications.team.beta")
	expect(fanout, map[string]any{"part": "heavy"}, "recipients", 5)
	expect(fanout, map[string]any{"part": "heavy"}, "messages", 5)
	expect(fanout, map[string]any{"part": "heavy"}, "bytes", 330)
	expect(absent, map[string]any{"part": "refusal_only"}, "candidates", 1)
	expect(absent, map[string]any{"part": "refusal_only"}, "candidates_72h", 1)
	// A's excess: A is largest first at minute 0, where the pods' largest point is pod 2's 6; the
	// largest in the 72 hours before is pod 0's 3.
	expect(absent, map[string]any{"part": "a"}, "minute", "2026-12-23 00:00:00+00")
	expect(absent, map[string]any{"part": "a_excess"}, "minute", "2026-12-23 00:00:00+00")
	expect(absent, map[string]any{"part": "a_excess"}, "live", 6.0)
	expect(absent, map[string]any{"part": "a_excess"}, "ratio", 3.0)

	expect(registrations, map[string]any{"part": "registrations"}, "full_lines", 10)
	expect(registrations, map[string]any{"part": "registrations"}, "per_second", 10.0/259200)
	return wrong
}

func find2(rows []map[string]any, part string) []map[string]any {
	var found []map[string]any
	for _, row := range rows {
		if row["part"] == part {
			found = append(found, row)
		}
	}
	return found
}

// rawTopics is a filter built without the listener's code: the topics as the line names them.
func rawTopics(_ string, topics []string) []string { return topics }

// The past-day queries answer, over a synthetic copy, the κ_f, β_f, A, bounds and registrations
// worked out by hand; each control, a filter built without the listener's code or a query file
// with one rule taken out, answers otherwise.
func TestThePastDayQueriesAnswerTheHandKnownNumbers(t *testing.T) {
	files := writeCopy(t)
	if wrong := knownAnswers(runPastday(t, files, dayEnd, listenerFilter, nil)); len(wrong) > 0 {
		t.Errorf("the queries differ from the known answers:\n%s", strings.Join(wrong, "\n"))
	}
	for _, control := range []struct {
		name     string
		filterOf func(string, []string) []string
		file     string
		edit     [2]string
	}{
		{name: "a filter built without the listener's code", filterOf: rawTopics},
		{name: "a window of 61 clock minutes, not widened over minutes no pod ran in", filterOf: listenerFilter, file: "pastday_fanout.sql",
			edit: [2]string{"rm.idx > i.k - 61 AND rm.idx <= i.k", "rm.minute > i.minute - INTERVAL 61 MINUTE AND rm.minute <= i.minute"}},
		{name: "a kept record that S bounds", filterOf: listenerFilter, file: "pastday_fanout.sql",
			edit: [2]string{" OR (e.kept_ts IS NOT NULL AND e.kept_ts < coalesce(e.next_ts, TIMESTAMPTZ 'infinity'))", ""}},
		{name: "S over pods that wrote no subscribe or refusal line", filterOf: listenerFilter, file: "pastday_fanout.sql",
			edit: [2]string{" AND p.first_mark < i.minute + INTERVAL 1 MINUTE", ""}},
		{name: "A over every minute, the masked ones among them", filterOf: listenerFilter, file: "pastday_absent.sql",
			edit: [2]string{"WHERE NOT masked", "WHERE true"}},
		{name: "a proven window of 300 seconds, not the live window less the line's lag", filterOf: listenerFilter, file: "pastday_absent.sql",
			edit: [2]string{"k.ts > m.minute - proven", "k.ts > m.minute - INTERVAL 300 SECOND"}},
		{name: "role claims of candidates counted", filterOf: listenerFilter, file: "pastday_absent.sql",
			edit: [2]string{"    ANTI JOIN candidate_minutes cm ON cm.minute = m.minute AND cm.session_id = c.session_id\n", ""}},
		{name: "an unsubscribe applied before its line's time", filterOf: listenerFilter, file: "pastday_fanout.sql",
			edit: [2]string{"v.since <= m.time AND ", ""}},
		{name: "every candidate's copies counted as a refusal-only one's", filterOf: listenerFilter, file: "pastday_fanout.sql",
			edit: [2]string{" AND e.refusal_only", ""}},
		{name: "every candidate counted as refusal-only", filterOf: listenerFilter, file: "pastday_absent.sql",
			edit: [2]string{" AND e.refusal_only", ""}},
		{name: "the pods' points summed at a minute", filterOf: listenerFilter, file: "pastday_absent.sql",
			edit: [2]string{"max(value) FILTER (WHERE gauge = 'envoy_active_sessions') AS sessions_most", "sum(value) FILTER (WHERE gauge = 'envoy_active_sessions') AS sessions_most"}},
	} {
		t.Run("control: "+control.name, func(t *testing.T) {
			var edits map[string][2]string
			if control.file != "" {
				edits = map[string][2]string{control.file: control.edit}
			}
			wrong := knownAnswers(runPastday(t, files, dayEnd, control.filterOf, edits))
			if len(wrong) == 0 {
				t.Fatalf("the control answers the known numbers, so the case cannot tell the rule is there")
			}
			t.Logf("the control fails the known answers at:\n%s", strings.Join(wrong, "\n"))
		})
	}
}

// The proven window is the live window the listener's start lines before the day's end name,
// less 4.75 s; start lines that name none, or several, stop the run unless -live-window names one.
func TestTheProvenWindowIsTheStartLinesLiveWindowLessTheLag(t *testing.T) {
	variables := func(liveWindow time.Duration, windows ...string) (map[string]string, error) {
		logs := t.TempDir()
		var lines []any
		for i, window := range windows {
			lines = append(lines, map[string]any{"timestamp": at(-time.Duration(i+1) * time.Hour), "pod": pod1, "live_window": window})
		}
		lines = append(lines, map[string]any{"timestamp": dayEnd, "pod": pod2, "live_window": "9m0s"})
		writeLines(t, filepath.Join(logs, "lifetime-2026-12-23T00-00-00Z.jsonl"), lines...)
		run := queryRun{stream: t.TempDir(), logs: logs, gauge: t.TempDir(), prepared: t.TempDir(), from: dayStart, to: dayEnd, liveWindow: liveWindow}
		return run.variables(t.TempDir(), io.Discard)
	}
	got, err := variables(0, "5m0s", "5m0s")
	if err != nil || got["live_window"] != "300" || got["proven_window"] != "295.25" {
		t.Errorf("start lines of 5m0s give live_window %q and proven_window %q (%v), want 300 and 295.25", got["live_window"], got["proven_window"], err)
	}
	if _, err := variables(0, "5m0s", "4m0s"); err == nil || !strings.Contains(err.Error(), "-live-window") {
		t.Errorf("start lines of two live windows gave %v, want an error naming -live-window", err)
	}
	if _, err := variables(0); err == nil || !strings.Contains(err.Error(), "-live-window") {
		t.Errorf("no start line before the day's end gave %v, want an error naming -live-window", err)
	}
	if got, err := variables(2*time.Minute, "5m0s", "4m0s"); err != nil || got["proven_window"] != "115.25" {
		t.Errorf("-live-window 2m0s gives proven_window %q (%v), want 115.25", got["proven_window"], err)
	}
}

// The reads can be made with different -split, so a span's file of one read can hold the lines of
// many spans of another; prepare keeps each session's newest lines by time, not by the order it
// reads the spans in. ses_z's refusal at 12-22 follows its reap at 12-15, which follows its
// subscribe line at 12-10, so it can be a candidate in the day; ses_y's newest line before the 72
// hours is its refusal at 12-18, not its older subscribe line.
func TestPrepareKeepsTheNewestLinesWhateverTheSpansOfTheReads(t *testing.T) {
	logs, prepared := t.TempDir(), t.TempDir()
	row := func(at, session string, topics ...string) map[string]any {
		r := map[string]any{"timestamp": at, "namespace": "ns", "pod": pod1, "container": "listener", "session_id": session}
		if topics != nil {
			r["topics"] = topics
		}
		return r
	}
	writeLines(t, filepath.Join(logs, "refused-principal-2026-11-24T00-00-00Z.jsonl"),
		row("2026-12-18T00:00:00Z", "ses_y"), row("2026-12-22T12:00:00Z", "ses_z"))
	writeLines(t, filepath.Join(logs, "reaped-2026-11-24T00-00-00Z.jsonl"), row("2026-12-15T00:00:00Z", "ses_z"))
	writeLines(t, filepath.Join(logs, "subscribe-2026-12-10T00-00-00Z.jsonl"),
		row("2026-12-10T00:10:00Z", "ses_z", "notifications.team.alpha"), row("2026-12-10T00:20:00Z", "ses_y", "notifications.team.beta"))
	if err := prepare(prepareRun{stream: t.TempDir(), logs: logs, gauge: t.TempDir(), out: prepared, from: dayStart, to: dayStart.Add(24 * time.Hour), filterOf: listenerFilter}, io.Discard); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	var epochs []string
	if err := eachLine(filepath.Join(prepared, "epochs.jsonl"), func(data []byte) error {
		var e epoch
		if err := json.Unmarshal(data, &e); err != nil {
			return err
		}
		epochs = append(epochs, e.SessionID+" "+strings.Join(e.Topics, ","))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(epochs, []string{"ses_y notifications.team.beta", "ses_z notifications.team.alpha"}) {
		t.Errorf("prepare gave the epochs %q, want ses_y's and ses_z's, each with its topics", epochs)
	}
	var kept []string
	if err := eachLine(filepath.Join(prepared, "lines.jsonl"), func(data []byte) error {
		var line struct {
			Timestamp time.Time `json:"timestamp"`
			SessionID string    `json:"session_id"`
			Kind      string    `json:"kind"`
		}
		if err := json.Unmarshal(data, &line); err != nil {
			return err
		}
		if line.SessionID == "ses_y" {
			kept = append(kept, line.Kind+" "+line.Timestamp.Format(time.RFC3339))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kept, []string{"refusal 2026-12-18T00:00:00Z"}) {
		t.Errorf("lines.jsonl holds ses_y's %q, want its newest line before the 72 hours, the refusal at 12-18", kept)
	}
}

// Prepare makes no epoch of a session that no minute of the day can make a candidate: one whose
// newest subscribe or refusal line is older than every S of the day, with no kept line after it.
// Pod 1, started two hours before the day, is the one pod that ran, so its start is S at each
// minute it bounds: ses_old and the refused ses_gone registered before it, and so did ses_kept,
// whose record the reaper kept; ses_new and ses_day registered after it. Where pod 1 ran only
// from minute 5, minutes 0 to 4 have no S, which bounds nothing.
func TestPrepareMakesNoEpochOfASessionOlderThanEverySOfTheDay(t *testing.T) {
	for _, c := range []struct {
		name     string
		ranSince int
		want     []string
	}{
		{"pod 1 ran each minute of the day", 0, []string{"ses_day", "ses_kept", "ses_new"}},
		{"no pod ran before minute 5", 5, []string{"ses_day", "ses_gone", "ses_kept", "ses_new", "ses_old"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			logs, gauge, prepared := t.TempDir(), t.TempDir(), t.TempDir()
			const span = "2026-12-19T00-00-00Z.jsonl"
			writeLines(t, filepath.Join(logs, "subscribe-"+span),
				sessionRow(-4*time.Hour, podOld, "ses_kept", "notifications.team.beta"),
				sessionRow(-3*time.Hour, podOld, "ses_old", "notifications.team.alpha"),
				sessionRow(-90*time.Minute, pod1, "ses_new", "notifications.team.gamma"),
				sessionRow(3*time.Minute, pod1, "ses_day", "notifications.team.delta"))
			writeLines(t, filepath.Join(logs, "refused-store-"+span), sessionRow(-3*time.Hour, podOld, "ses_gone"))
			writeLines(t, filepath.Join(logs, "kept-"+span), sessionRow(-210*time.Minute, podOld, "ses_kept"))
			writeLines(t, filepath.Join(logs, "lifetime-"+span),
				map[string]any{"timestamp": at(-2 * time.Hour), "namespace": "ns", "pod": pod1, "container": "listener", "live_window": "5m0s"})
			var entries []any
			for minute := c.ranSince; minute < 10; minute++ {
				entries = append(entries, entryRow{Minute: at(time.Duration(minute) * time.Minute), Namespace: "ns", Container: "listener", Pod: pod1, Lines: 10})
			}
			writeLines(t, filepath.Join(gauge, "entries-2026-12-23T00-00-00Z.jsonl"), entries...)
			if err := prepare(prepareRun{stream: t.TempDir(), logs: logs, gauge: gauge, out: prepared, from: dayStart, to: dayEnd, filterOf: listenerFilter}, io.Discard); err != nil {
				t.Fatalf("prepare: %v", err)
			}
			var sessions []string
			if err := eachLine(filepath.Join(prepared, "epochs.jsonl"), func(data []byte) error {
				var e epoch
				if err := json.Unmarshal(data, &e); err != nil {
					return err
				}
				sessions = append(sessions, e.SessionID)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			slices.Sort(sessions)
			if !slices.Equal(sessions, c.want) {
				t.Errorf("prepare made epochs of %q, want %q", sessions, c.want)
			}
		})
	}
}

// The absent query holds each span to the S of each minute it covers. Pod 1, started two hours
// before the day, runs at each of its minutes; pod o, started 50 hours before it, ran at minute 5,
// so S is pod 1's start through minute 4 and pod o's from minute 5; no pod ran before the day, so S
// bounds nothing there. ses_new registered through pod 1 after its start, and ses_day at 3:30.
// ses_mid (20 hours before the day) and ses_reaped (30 hours before, reaped at minute 7) registered
// through pod o before pod 1 started, so each is a candidate from minute 5, ses_reaped until its
// reaper line. The reaper kept ses_kept's record, so S bounds it at no minute; ses_dead registered
// 70 hours before, older than S at every minute of the day. Each control, a span held past its end,
// a minute with no S that bounds every line, or each span held to the least S of the grid, answers
// otherwise.
func TestTheAbsentQueryHoldsEachSpanToTheSOfEachMinute(t *testing.T) {
	const podO = "envoy-listener-6b1-pooooo"
	dir := t.TempDir()
	files := copyFiles{filepath.Join(dir, "stream"), filepath.Join(dir, "logs"), filepath.Join(dir, "gauge")}
	for _, d := range []string{files.stream, files.logs, files.gauge} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const span = "2026-12-19T00-00-00Z.jsonl"
	writeLines(t, filepath.Join(files.logs, "subscribe-"+span),
		sessionRow(-70*time.Hour, podOld, "ses_dead", "notifications.team.alpha"),
		sessionRow(-60*time.Hour, podOld, "ses_kept", "notifications.team.alpha"),
		sessionRow(-30*time.Hour, podO, "ses_reaped", "notifications.team.alpha"),
		sessionRow(-20*time.Hour, podO, "ses_mid", "notifications.team.alpha"),
		sessionRow(-90*time.Minute, pod1, "ses_new", "notifications.team.alpha"),
		sessionRow(3*time.Minute+30*time.Second, pod1, "ses_day", "notifications.team.alpha"))
	writeLines(t, filepath.Join(files.logs, "kept-"+span), sessionRow(-59*time.Hour, podOld, "ses_kept"))
	writeLines(t, filepath.Join(files.logs, "reaped-"+span), sessionRow(7*time.Minute, pod1, "ses_reaped"))
	writeLines(t, filepath.Join(files.logs, "lifetime-"+span),
		map[string]any{"timestamp": at(-2 * time.Hour), "namespace": "ns", "pod": pod1, "container": "listener", "live_window": "5m0s"},
		map[string]any{"timestamp": at(-50 * time.Hour), "namespace": "ns", "pod": podO, "container": "listener", "live_window": "5m0s"})
	entries := []any{entryRow{Minute: at(5 * time.Minute), Namespace: "ns", Container: "listener", Pod: podO, Lines: 10}}
	for minute := range 10 {
		entries = append(entries, entryRow{Minute: at(time.Duration(minute) * time.Minute), Namespace: "ns", Container: "listener", Pod: pod1, Lines: 10})
	}
	writeLines(t, filepath.Join(files.gauge, "entries-2026-12-23T00-00-00Z.jsonl"), entries...)

	answers := func(results map[string][]map[string]any) []string {
		var wrong []string
		for m, want := range []struct{ candidates, seen, recent int }{
			{2, 5, 0}, {2, 5, 0}, {2, 5, 0}, {2, 5, 0}, {3, 6, 1}, {5, 6, 1}, {5, 6, 1}, {4, 6, 1}, {4, 6, 1}, {4, 6, 0},
		} {
			keys := map[string]any{"part": "minute", "minute": at(time.Duration(m) * time.Minute).Format("2006-01-02 15:04:05+00")}
			row := find(results["pastday_absent.sql"], keys)
			if row == nil {
				wrong = append(wrong, fmt.Sprintf("no row %v", keys))
				continue
			}
			for field, value := range map[string]int{"candidates": want.candidates, "candidates_72h": want.seen, "recent": want.recent} {
				if fmt.Sprint(row[field]) != fmt.Sprint(value) {
					wrong = append(wrong, fmt.Sprintf("minute %d: %s = %v, want %d", m, field, row[field], value))
				}
			}
		}
		return wrong
	}
	if wrong := answers(runPastday(t, files, dayEnd, listenerFilter, nil)); len(wrong) > 0 {
		t.Errorf("the absent query differs from the known answers:\n%s", strings.Join(wrong, "\n"))
	}
	for _, control := range []struct {
		name string
		edit [2]string
	}{
		{"a span held to S past its end", [2]string{"least(c.run_to, l.minute) AS until", "c.run_to AS until"}},
		{"a minute with no S that bounds every line", [2]string{"coalesce(b.since, TIMESTAMPTZ '-infinity') AS since", "b.since AS since"}},
		{"each span held to the least S of the grid", [2]string{"s.mark_ts >= r.since", "s.mark_ts >= (SELECT min(since) FROM s_runs)"}},
	} {
		t.Run("control: "+control.name, func(t *testing.T) {
			wrong := answers(runPastday(t, files, dayEnd, listenerFilter, map[string][2]string{"pastday_absent.sql": control.edit}))
			if len(wrong) == 0 {
				t.Fatalf("the control answers the known numbers, so the case cannot tell the rule is there")
			}
			t.Logf("the control fails the known answers at:\n%s", strings.Join(wrong, "\n"))
		})
	}
}

// The absent query counts the session starts and ends of each minute of a whole day. A subscribe
// or refusal line starts its session when the session has no such line in the 61 minutes before
// it, a reaper line being none of its lines, and each reaper delete line ends one. Pod 2's lines
// were lost at 2:20, 2:21 and 3:15, which mask.
//
//   - ses_pre registered 30 minutes before the day and again at 0:20, which starts nothing;
//   - ses_back registered at 0:30, was reaped at 1:36 and registered again at 2:35, a start: its
//     line before is 125 minutes older, though its reaper line is 59;
//   - ses_late registered at 0:35 and again at 2:05, 90 minutes later, a start;
//   - ses_again registered at 1:40 and again at 2:10, 30 minutes later, no start;
//   - ses_h1b to ses_h1e first registered from 1:45 to 1:58, and the reaper deleted two of them at
//     5:20 and two at 7:10, beside a kept line at 7:10 that ends nothing;
//   - ses_h2b, ses_h2c, ses_h2e and ses_h2f first registered from 2:10 to 2:45;
//   - ses_m1 and ses_m2 registered and ses_m3 was refused at 3:15, and ses_n1 to ses_n3
//     registered at 22:00.
//
// So 19 sessions start: 3 at 3:15, the busiest minute, which masks, and the earliest of its tie
// with 22:00; hour 2 is the busiest hour with 6 and the masked 2:20 and 2:21, against hour 1's 5,
// all from 1:30, and hour 3's 3, all in its one minute. Five end: 2 at 5:20, in hour 5, the
// earliest of their ties with 7:10. Each control, a gap of 1 minute in place of 61, a reaper line
// taken as its session's line before, each hour weighed by its busiest minute or a window of 30
// minutes in place of the clock hour, answers otherwise.
func TestTheAbsentQueryCountsTheSessionStartsAndEndsOfEachMinute(t *testing.T) {
	dir := t.TempDir()
	files := copyFiles{filepath.Join(dir, "stream"), filepath.Join(dir, "logs"), filepath.Join(dir, "gauge")}
	for _, d := range []string{files.stream, files.logs, files.gauge} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	clock := func(hour, minute, second int) time.Duration {
		return time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute + time.Duration(second)*time.Second
	}
	subscribe := func(offset time.Duration, session string) any {
		return sessionRow(offset, pod1, session, "notifications.team.alpha")
	}
	const span = "2026-12-19T00-00-00Z.jsonl"
	writeLines(t, filepath.Join(files.logs, "subscribe-"+span),
		subscribe(-30*time.Minute, "ses_pre"), subscribe(clock(0, 20, 0), "ses_pre"),
		subscribe(clock(0, 30, 0), "ses_back"), subscribe(clock(2, 35, 0), "ses_back"),
		subscribe(clock(0, 35, 0), "ses_late"), subscribe(clock(2, 5, 0), "ses_late"),
		subscribe(clock(1, 40, 0), "ses_again"), subscribe(clock(2, 10, 0), "ses_again"),
		subscribe(clock(1, 45, 0), "ses_h1b"), subscribe(clock(1, 50, 0), "ses_h1c"),
		subscribe(clock(1, 55, 0), "ses_h1d"), subscribe(clock(1, 58, 0), "ses_h1e"),
		subscribe(clock(2, 10, 0), "ses_h2b"), subscribe(clock(2, 15, 0), "ses_h2c"),
		subscribe(clock(2, 40, 0), "ses_h2e"), subscribe(clock(2, 45, 0), "ses_h2f"),
		subscribe(clock(3, 15, 5), "ses_m1"), subscribe(clock(3, 15, 30), "ses_m2"),
		subscribe(clock(22, 0, 10), "ses_n1"), subscribe(clock(22, 0, 20), "ses_n2"), subscribe(clock(22, 0, 30), "ses_n3"),
	)
	writeLines(t, filepath.Join(files.logs, "refused-principal-"+span), sessionRow(clock(3, 15, 50), pod1, "ses_m3"))
	writeLines(t, filepath.Join(files.logs, "reaped-"+span),
		sessionRow(clock(1, 36, 0), pod1, "ses_back"),
		sessionRow(clock(5, 20, 10), pod1, "ses_h1b"), sessionRow(clock(5, 20, 40), pod1, "ses_h1c"),
		sessionRow(clock(7, 10, 5), pod1, "ses_h1d"), sessionRow(clock(7, 10, 50), pod1, "ses_h1e"))
	writeLines(t, filepath.Join(files.logs, "kept-"+span), sessionRow(clock(7, 10, 30), pod1, "ses_h2e"))
	writeLines(t, filepath.Join(files.logs, "lifetime-"+span),
		map[string]any{"timestamp": at(-2 * time.Hour), "namespace": "ns", "pod": pod1, "container": "listener", "live_window": "5m0s"},
		map[string]any{"timestamp": at(-2 * time.Hour), "namespace": "ns", "pod": pod2, "container": "listener", "live_window": "5m0s"})
	var entries []any
	for minute := range 24 * 60 {
		lines := 10.0
		if minute == 140 || minute == 141 || minute == 195 {
			lines = 0
		}
		entries = append(entries,
			entryRow{Minute: at(time.Duration(minute) * time.Minute), Namespace: "ns", Container: "listener", Pod: pod1, Lines: 10},
			entryRow{Minute: at(time.Duration(minute) * time.Minute), Namespace: "ns", Container: "listener", Pod: pod2, Lines: lines})
	}
	writeLines(t, filepath.Join(files.gauge, "entries-2026-12-23T00-00-00Z.jsonl"), entries...)

	stamp := func(offset time.Duration) string { return at(offset).Format("2006-01-02 15:04:05+00") }
	answers := func(results map[string][]map[string]any) []string {
		var wrong []string
		for _, want := range []struct {
			part       string
			lines      int
			minute     time.Duration
			peak       int
			masked     bool
			hour       time.Duration
			hourLines  int
			hourMasked string
		}{
			{"session_starts", 19, clock(3, 15, 0), 3, true, clock(2, 0, 0), 6, "02:20, 02:21"},
			{"session_ends", 5, clock(5, 20, 0), 2, false, clock(5, 0, 0), 2, "none"},
		} {
			if n := len(find2(results["pastday_absent.sql"], want.part)); n != 1 {
				wrong = append(wrong, fmt.Sprintf("%d %s rows, want 1", n, want.part))
				continue
			}
			row := find2(results["pastday_absent.sql"], want.part)[0]
			for _, field := range []struct {
				name string
				want any
			}{
				{"candidates_72h", want.lines}, {"ratio", float64(want.lines) / 1440},
				{"minute", stamp(want.minute)}, {"candidates", want.peak}, {"masked", want.masked},
				{"pod", stamp(want.hour)}, {"recent", want.hourLines}, {"live", float64(want.hourLines) / 60},
				{"note", "masked minutes in that hour: " + want.hourMasked},
			} {
				got := row[field.name]
				switch w := field.want.(type) {
				case float64:
					if g, ok := got.(float64); ok && math.Abs(g-w) < 1e-12 {
						continue
					}
				case string:
					if field.name == "note" && strings.HasSuffix(fmt.Sprint(got), w) || fmt.Sprint(got) == w {
						continue
					}
				default:
					if fmt.Sprint(got) == fmt.Sprint(w) {
						continue
					}
				}
				wrong = append(wrong, fmt.Sprintf("%s: %s = %v, want %v", want.part, field.name, got, field.want))
			}
		}
		return wrong
	}
	end := dayStart.Add(24 * time.Hour)
	if wrong := answers(runPastday(t, files, end, listenerFilter, nil)); len(wrong) > 0 {
		t.Errorf("the absent query differs from the known answers:\n%s", strings.Join(wrong, "\n"))
	}
	for _, control := range []struct {
		name string
		edit [2]string
	}{
		{"a gap of 1 minute in place of 61", [2]string{"k.ts - INTERVAL 61 MINUTE", "k.ts - INTERVAL 1 MINUTE"}},
		{"a reaper line taken as its session's line before", [2]string{
			"SELECT ts, lag(ts) OVER (PARTITION BY session_id ORDER BY ts) AS previous FROM marks",
			"SELECT ts, previous FROM (SELECT ts, kind, lag(ts) OVER (PARTITION BY session_id ORDER BY ts) AS previous FROM lines WHERE kind IN ('subscribe', 'refusal', 'reaped')) WHERE kind <> 'reaped'"}},
		{"each hour weighed by its busiest minute", [2]string{"sum(lines) AS hour_lines", "max(lines) AS hour_lines"}},
		{"a window of 30 minutes in place of the clock hour", [2]string{"date_trunc('hour', minute) AS hour", "time_bucket(INTERVAL 30 MINUTE, minute) AS hour"}},
	} {
		t.Run("control: "+control.name, func(t *testing.T) {
			wrong := answers(runPastday(t, files, end, listenerFilter, map[string][2]string{"pastday_absent.sql": control.edit}))
			if len(wrong) == 0 {
				t.Fatalf("the control answers the known numbers, so the case cannot tell the rule is there")
			}
			t.Logf("the control fails the known answers at:\n%s", strings.Join(wrong, "\n"))
		})
	}
}

// Prepare writes each epoch's topics after each unsubscribe line of its session before the day's
// end, as the listener removes them (store.Remove), with the day's subjects their filter matches,
// and the day's most recipient-heavy topic set with the session and epoch that hold it. In the
// synthetic copy ses_f (epoch 4) unsubscribes its one topic an hour before the day, and ses_g
// (epoch 5) team.alpha at 8:30; ses_e's unsubscribe of every topic is no epoch's. The heaviest set
// is ses_g's union.
func TestPrepareWritesTheTopicsLeftAfterEachUnsubscribeAndTheHeaviestSet(t *testing.T) {
	files := writeCopy(t)
	prepared := t.TempDir()
	if err := prepare(prepareRun{stream: files.stream, logs: files.logs, gauge: files.gauge, out: prepared, from: dayStart, to: dayEnd, filterOf: listenerFilter}, io.Discard); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	var versions []string
	if err := eachLine(filepath.Join(prepared, "versions.jsonl"), func(data []byte) error {
		var v struct {
			Epoch     int        `json:"epoch"`
			SessionID string     `json:"session_id"`
			Since     time.Time  `json:"since"`
			Until     *time.Time `json:"until"`
			Topics    []string   `json:"topics"`
			Subjects  []string   `json:"subjects"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		versions = append(versions, fmt.Sprintf("%d %s %s %v [%s] [%s]", v.Epoch, v.SessionID, v.Since.Sub(dayStart), v.Until,
			strings.Join(v.Topics, ","), strings.Join(v.Subjects, ",")))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"4 ses_f -1h0m0s <nil> [] []", "5 ses_g 8m30s <nil> [notifications.team.beta] [notifications.team.beta]"}; !slices.Equal(versions, want) {
		t.Errorf("versions.jsonl holds %q, want %q", versions, want)
	}
	data, err := os.ReadFile(filepath.Join(prepared, "heavy.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(data)), `{"bytes":330,"epoch":5,"messages":5,"session_id":"ses_g","topics":["notifications.team.alpha","notifications.team.beta"]}`; got != want {
		t.Errorf("heavy.jsonl holds %s, want %s", got, want)
	}
}
