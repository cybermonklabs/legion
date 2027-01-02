package hook

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	staleTestHour = 3600
	staleTestDay  = 86_400_000
	staleTestAsOf = "2026-12-04T08:00:00.000Z"
)

var staleTestAsOfMs = float64(time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC).UnixMilli())

func staleTestID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

func staleTestAsk(n int, ageHours float64, fields map[string]any) map[string]any {
	id := staleTestID(n)
	ask := map[string]any{
		"id":            id,
		"ref":           "/issues/DSP-1/asks/" + id,
		"question":      fmt.Sprintf("Ship release %d on Friday?", n),
		"kind":          "question",
		"age_seconds":   ageHours * staleTestHour,
		"owner":         map[string]any{"issue": map[string]any{"key": "DSP-1", "title": "Ship the reminder", "assignee": nil}},
		"human_replied": false,
		"last_reply":    nil,
		"waiting_on":    "human",
	}
	for key, value := range fields {
		ask[key] = value
	}
	return ask
}

func staleTestSnapshot(t *testing.T, asks []map[string]any, asOf string) any {
	t.Helper()
	var list any = asks
	if asks == nil {
		list = nil
	}
	raw, err := json.Marshal(map[string]any{"as_of": asOf, "asks": list, "count": len(asks)})
	if err != nil {
		t.Fatal(err)
	}
	value, err := hookkit.DecodeJS(raw)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func staleTestOptions() staleAskOptions {
	return staleAskOptions{thresholdSeconds: staleAskDefaultSeconds, nowMs: staleTestAsOfMs, host: Claude}
}

func staleTestLedger(pairs ...string) hookkit.Object {
	ledger := hookkit.Object{}
	for i := 0; i+1 < len(pairs); i += 2 {
		ledger = append(ledger, hookkit.Field{Key: pairs[i], Value: pairs[i+1]})
	}
	return ledger
}

func staleTestEvaluate(t *testing.T, snapshot any, ledger hookkit.Object, options staleAskOptions) staleAskResult {
	t.Helper()
	result, err := evaluateStaleAsks(snapshot, ledger, options)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func staleTestISO(ms float64) string {
	return time.UnixMilli(int64(ms)).UTC().Format("2006-01-02T15:04:05.000Z")
}

func TestStaleAskThresholdSeconds(t *testing.T) {
	rows := []struct {
		value    *string
		expected float64
	}{
		{nil, 86_400}, {new(""), 86_400}, {new("   "), 86_400}, {new("0"), 0}, {new(" 0 "), 0},
		{new("0.0"), 0}, {new("2"), 7_200}, {new("0.0001"), 1}, {new("-3"), 86_400}, {new("abc"), 86_400},
		{new("Infinity"), 86_400}, {new("NaN"), 86_400}, {new("1e308"), 86_400},
	}
	for _, row := range rows {
		run := &Run{Process: &Process{Lookup: func(name string) (string, bool) {
			if name != staleAskHoursVariable || row.value == nil {
				return "", false
			}
			return *row.value, true
		}}}
		if got := run.staleAskThresholdSeconds(); got != row.expected {
			t.Errorf("%v: got %v, want %v", row.value, got, row.expected)
		}
	}
}

func TestSanitizeAskQuestionHead(t *testing.T) {
	rows := []struct {
		in   string
		max  int
		want string
	}{
		{"first\r\nsecond", 120, "first"},
		{"first\rsecond", 120, "first"},
		{"first\nsecond", 120, "first"},
		{"first\u0085second", 120, "first"},
		{"first\u2028second", 120, "first"},
		{"first\u2029second", 120, "first"},
		{"a\tb\u0007c\u009bd", 120, "a b c d"},
		{"\t  padded  \u0007", 120, "padded"},
		{strings.Repeat("x", 130), 120, strings.Repeat("x", 119) + "…"},
		{strings.Repeat("x", 120), 120, strings.Repeat("x", 120)},
		{strings.Repeat("x", 130), 80, strings.Repeat("x", 79) + "…"},
		{strings.Repeat("a", 118) + "🚀 launch", 120, strings.Repeat("a", 118) + "…"},
		{strings.Repeat("a", 117) + "🚀 launch", 120, strings.Repeat("a", 117) + "🚀…"},
	}
	for _, row := range rows {
		if got := sanitizeAskQuestionHead(row.in, row.max); got != row.want {
			t.Errorf("sanitizeAskQuestionHead(%q, %d) = %q, want %q", row.in, row.max, got, row.want)
		}
	}
}

func TestStaleAsksDue(t *testing.T) {
	young := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{staleTestAsk(1, 23, nil)}, staleTestAsOf), hookkit.Object{}, staleTestOptions())
	if young.prompt != nil || len(young.nextLedger) != 0 || young.displayedDue != nil {
		t.Errorf("a question 23 hours old: got %+v", young)
	}

	old := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{staleTestAsk(1, 25, nil)}, staleTestAsOf), hookkit.Object{}, staleTestOptions())
	if old.prompt == nil || !strings.Contains(*old.prompt, "ask "+staleTestID(1)) {
		t.Errorf("a question 25 hours old names its id: %+v", old)
	}
	if !reflect.DeepEqual(old.nextLedger, staleTestLedger(staleTestID(1), staleTestAsOf)) {
		t.Errorf("a question 25 hours old is stamped at as_of: %v", old.nextLedger)
	}

	exact := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{
		staleTestAsk(2, 24, nil), staleTestAsk(1, 24, nil), staleTestAsk(3, 24, map[string]any{"age_seconds": 24*staleTestHour - 1}),
	}, staleTestAsOf), hookkit.Object{}, staleTestOptions())
	if !reflect.DeepEqual(exact.displayedDue, []string{staleTestID(1), staleTestID(2)}) {
		t.Errorf("asks exactly the threshold old list by id: %v", exact.displayedDue)
	}

	zero := staleTestOptions()
	zero.thresholdSeconds = 0
	none := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{staleTestAsk(1, 500, nil)}, staleTestAsOf), hookkit.Object{}, zero)
	if none.prompt != nil || none.displayedDue != nil {
		t.Errorf("a threshold of 0 makes nothing due: %+v", none)
	}

	if empty := staleTestEvaluate(t, staleTestSnapshot(t, nil, staleTestAsOf), hookkit.Object{}, staleTestOptions()); empty.prompt != nil {
		t.Errorf("a snapshot with no asks prompts nothing")
	}

	unparsed := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{staleTestAsk(1, 25, nil)}, staleTestAsOf), staleTestLedger(staleTestID(1), "yesterday"), staleTestOptions())
	if !reflect.DeepEqual(unparsed.displayedDue, []string{staleTestID(1)}) || !reflect.DeepEqual(unparsed.nextLedger, staleTestLedger(staleTestID(1), staleTestAsOf)) {
		t.Errorf("a stamp that does not parse is no cooldown: %+v", unparsed)
	}
}

func TestStaleAsksBounds(t *testing.T) {
	var asks []map[string]any
	for i := range 21 {
		asks = append(asks, staleTestAsk(i+1, float64(25+i), nil))
	}
	result := staleTestEvaluate(t, staleTestSnapshot(t, asks, staleTestAsOf), hookkit.Object{}, staleTestOptions())
	var listed []string
	for i := 21; i >= 2; i-- {
		listed = append(listed, staleTestID(i))
	}
	if !reflect.DeepEqual(result.displayedDue, listed) {
		t.Errorf("21 due asks list the oldest 20: %v", result.displayedDue)
	}
	if strings.Contains(*result.prompt, staleTestID(1)) {
		t.Errorf("the youngest of 21 is not listed")
	}
	if !strings.Contains(*result.prompt, "+1 more open ask not listed here (1 of them due for a check): run `dispatch open-asks`") {
		t.Errorf("the overflow line counts the youngest: %s", *result.prompt)
	}
	var keys []string
	for _, field := range result.nextLedger {
		keys = append(keys, field.Key)
	}
	sort.Strings(keys)
	sort.Strings(listed)
	if !reflect.DeepEqual(keys, listed) {
		t.Errorf("only the 20 listed are stamped: %v", keys)
	}
}

func TestStaleAsksCooldown(t *testing.T) {
	first := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{staleTestAsk(1, 25, nil)}, staleTestAsOf), hookkit.Object{}, staleTestOptions())
	almost := staleTestOptions()
	almost.nowMs = staleTestAsOfMs + staleTestDay - 1000
	quiet := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{staleTestAsk(1, 49, map[string]any{"age_seconds": 49*staleTestHour - 1})}, staleTestISO(almost.nowMs)), first.nextLedger, almost)
	if quiet.prompt != nil || !reflect.DeepEqual(quiet.nextLedger, first.nextLedger) {
		t.Errorf("an ask stamped at T is quiet before T plus the threshold: %+v", quiet)
	}
	day := staleTestOptions()
	day.nowMs = staleTestAsOfMs + staleTestDay
	again := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{staleTestAsk(1, 49, nil)}, staleTestISO(day.nowMs)), quiet.nextLedger, day)
	if !reflect.DeepEqual(again.displayedDue, []string{staleTestID(1)}) || !reflect.DeepEqual(again.nextLedger, staleTestLedger(staleTestID(1), staleTestISO(day.nowMs))) {
		t.Errorf("an ask is due again at T plus the threshold: %+v", again)
	}

	late := staleTestOptions()
	late.nowMs = staleTestAsOfMs + 2*staleTestDay
	byAsOf := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{staleTestAsk(1, 49, nil)}, staleTestISO(staleTestAsOfMs+staleTestDay-1000)), staleTestLedger(staleTestID(1), staleTestAsOf), late)
	if byAsOf.prompt != nil {
		t.Errorf("the cooldown reads the snapshot's as_of, not the host's clock")
	}

	now := staleTestAsOfMs + 3*staleTestHour*1000
	clock := staleTestOptions()
	clock.nowMs = now
	unreadable := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{staleTestAsk(1, 25, nil)}, "not a time"), hookkit.Object{}, clock)
	if !reflect.DeepEqual(unreadable.nextLedger, staleTestLedger(staleTestID(1), staleTestISO(now))) {
		t.Errorf("an unreadable as_of stamps the host's clock: %v", unreadable.nextLedger)
	}

	firstStamp := staleTestISO(staleTestAsOfMs - 2*staleTestHour*1000)
	second := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{staleTestAsk(1, 30, nil), staleTestAsk(2, 25, nil)}, staleTestAsOf), staleTestLedger(staleTestID(1), firstStamp), staleTestOptions())
	if !reflect.DeepEqual(second.displayedDue, []string{staleTestID(2)}) {
		t.Errorf("a second ask due while the first cools down is the only due one: %v", second.displayedDue)
	}
	others := strings.Index(*second.prompt, "Your other open asks, not due now:")
	if others < 0 || strings.Index(*second.prompt, staleTestID(2)) > others || strings.Index(*second.prompt, staleTestID(1)) < others {
		t.Errorf("the cooling ask is listed among the others: %s", *second.prompt)
	}
	if !reflect.DeepEqual(second.nextLedger, staleTestLedger(staleTestID(1), firstStamp, staleTestID(2), staleTestAsOf)) {
		t.Errorf("only the second ask is stamped: %v", second.nextLedger)
	}
}

func TestStaleAsksLedgerKeepsSnapshotAsks(t *testing.T) {
	gone := staleTestID(99)
	prompts := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{staleTestAsk(1, 25, nil)}, staleTestAsOf), staleTestLedger(gone, staleTestAsOf), staleTestOptions())
	if !reflect.DeepEqual(prompts.nextLedger, staleTestLedger(staleTestID(1), staleTestAsOf)) {
		t.Errorf("when it prompts: %v", prompts.nextLedger)
	}
	kept := staleTestISO(staleTestAsOfMs - staleTestHour*1000)
	silent := staleTestEvaluate(t, staleTestSnapshot(t, []map[string]any{staleTestAsk(1, 25, nil)}, staleTestAsOf), staleTestLedger(gone, staleTestAsOf, staleTestID(1), kept), staleTestOptions())
	if silent.prompt != nil || !reflect.DeepEqual(silent.nextLedger, staleTestLedger(staleTestID(1), kept)) {
		t.Errorf("when it prompts nothing: %+v", silent)
	}
}

func TestStaleAskLedgerFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions", "session-1")
	ledger := staleTestLedger(staleTestID(1), staleTestAsOf, staleTestID(2), "2026-12-03T08:00:00.000Z")
	if err := writeStaleAskLedger(dir, ledger); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the ledger's directory is owner-only: %v %v", info, err)
	}
	if got := readStaleAskLedger(dir); !reflect.DeepEqual(got, ledger) {
		t.Errorf("a read gives the ledger back: %v", got)
	}
	if err := writeStaleAskLedger(dir, hookkit.Object{}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != staleAskLedgerFile || len(readStaleAskLedger(dir)) != 0 {
		t.Errorf("an empty ledger leaves one file and no temporary: %v", entries)
	}
	if got := readStaleAskLedger(filepath.Join(t.TempDir(), "absent")); len(got) != 0 {
		t.Errorf("a missing file reads as an empty ledger: %v", got)
	}
	for _, text := range []string{"{ not json", "[]", "null", "{}", `{"prompted": []}`, `{"prompted": "x"}`} {
		corrupt := t.TempDir()
		if err := os.WriteFile(filepath.Join(corrupt, staleAskLedgerFile), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := readStaleAskLedger(corrupt); len(got) != 0 {
			t.Errorf("a file holding %s reads as an empty ledger: %v", text, got)
		}
	}
	mixed := t.TempDir()
	text := `{"prompted":{"a":"` + staleTestAsOf + `","b":5,"c":null,"d":{"at":"` + staleTestAsOf + `"}}}`
	if err := os.WriteFile(filepath.Join(mixed, staleAskLedgerFile), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readStaleAskLedger(mixed); !reflect.DeepEqual(got, staleTestLedger("a", staleTestAsOf)) {
		t.Errorf("an entry whose time is no string is dropped: %v", got)
	}
}
