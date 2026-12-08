package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Recorder rows JR1 to JR12 and run enumeration row RE11 are named in each test's comment.
// The relay rows run `legion gh` as a role runs it, against the capture proxy standing in for
// api.github.com (ghRelayRig), and read the journal the run left.
// testdata/gh-journal/README.md names how each fixture was made.

// ghJournalOracleDigest and ghJournalOracleCount are what the independent oracle, Python's
// json and hashlib (testdata/gh-journal/README.md), computed over oracle-journal.jsonl: the
// SHA-256 of oracle-canonical.json, its RFC 8785 array of 20 observations.
const (
	ghJournalOracleDigest = "67dbfa88829f7111d40fb5d88b58d1dd4109e329483600523b2fd370e076bd7e"
	ghJournalOracleCount  = 20
)

// ghJournalToken is a token-shaped canary built at run time: an installation token's prefix
// joined to rest. The run hands the recorder a value of a token's shape, and no literal of this
// file has that shape for a leak check to read as a credential.
func ghJournalToken(rest string) string { return "gh" + "s_" + rest }

// ghJournalHeader is a request header's line, built at run time for the same reason.
func ghJournalHeader(name, value string) string { return name + ": " + value }

// ghJournalOpenUnit registers unit under env's state directory with `legion gh-journal open`,
// as the controller does, with the extra flags given.
func ghJournalOpenUnit(t *testing.T, env map[string]string, unit string, extra ...string) {
	t.Helper()
	args := append([]string{"gh-journal", "open", "--unit", unit, "--session", "controller-session-1",
		"--trigger", "tick", "--producer", "rev-0123abc"}, extra...)
	code, stdout, stderr := legionIn(t, t.TempDir(), env, "", args...)
	if code != 0 || stdout != unit+"\n" {
		t.Fatalf("legion %s = exit %d, stdout %q, stderr %q; want exit 0 and the unit ID", strings.Join(args, " "), code, stdout, stderr)
	}
}

func ghJournalPath(env map[string]string, unit string) string {
	return filepath.Join(env["XDG_STATE_HOME"], ghJournalDirName, unit, ghJournalFile)
}

// ghJournalRead is every record of unit's journal, each checked to carry every column.
func ghJournalRead(t *testing.T, env map[string]string, unit string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for line := range strings.Lines(readRecord(t, ghJournalPath(env, unit))) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a journal line is no JSON object: %q: %v", line, err)
		}
		if len(record) != len(ghJournalColumns) {
			t.Errorf("the record %v has %d keys, want every one of the %d columns", record["observation_id"], len(record), len(ghJournalColumns))
		}
		records = append(records, record)
	}
	return records
}

// ghJournalShape is each record as its kind and its sequence number.
func ghJournalShape(records []map[string]any) []string {
	shape := make([]string, 0, len(records))
	for _, record := range records {
		item := fmt.Sprint(record["kind"])
		if seq, ok := record["request_seq"].(string); ok {
			item += " " + seq
		}
		shape = append(shape, item)
	}
	return shape
}

// ghJournalCaptured reads a captured status line and headers of testdata/gh-journal with
// net/textproto, not with the recorder's own reader.
func ghJournalCaptured(t *testing.T, name string) (int, http.Header) {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", "gh-journal", name))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader := textproto.NewReader(bufio.NewReader(io.MultiReader(file, strings.NewReader("\r\n"))))
	line, err := reader.ReadLine()
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(line)
	status, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("%s's status line %q: %v", name, line, err)
	}
	header, err := reader.ReadMIMEHeader()
	if err != nil {
		t.Fatalf("%s's headers: %v", name, err)
	}
	return status, http.Header(header)
}

// ghJournalAnswerOf is what a response record must carry from a captured answer.
type ghJournalAnswerOf struct {
	status, requestID, limit, remaining, used, reset, resource string
}

// The three captures' values, as the files hold them.
var (
	ghJournalFX5      = ghJournalAnswerOf{"200", "D008:2B6E58:EA8A56:17F5969:6B162FFD", "15000", "11119", "3881", "1796617385", "core"}
	ghJournalFX5Again = ghJournalAnswerOf{"304", "D007:3E7DBE:EAB52C:17F6AD8:6B163004", "15000", "11096", "3904", "1796617385", "core"}
	ghJournalCurl404  = ghJournalAnswerOf{"404", "D006:EE2B8:F38122:18817DD:6B16300B", "60", "42", "18", "1796619660", "core"}
)

func ghJournalCheckAnswer(t *testing.T, record map[string]any, want ghJournalAnswerOf) {
	t.Helper()
	for column, value := range map[string]string{
		"status": want.status, "github_request_id": want.requestID, "rate_limit": want.limit,
		"rate_remaining": want.remaining, "rate_used": want.used, "rate_reset": want.reset, "rate_resource": want.resource,
	} {
		if record[column] != value {
			t.Errorf("%v's %s = %#v, want %q", record["observation_id"], column, record[column], value)
		}
	}
}

// ghJournalCheckPair holds a start and its response to one request: one sequence number, the
// request's fields alike, the start with no answer, and the answer no earlier than the start.
func ghJournalCheckPair(t *testing.T, unit string, start, response map[string]any, seq int, client, method, route string) {
	t.Helper()
	for _, record := range []map[string]any{start, response} {
		for column, value := range map[string]any{
			"unit_id": unit, "schema_version": "1", "request_seq": strconv.Itoa(seq), "client": client, "method": method,
			"api_host": "api.github.com", "route": route, "session": nil, "summary": nil,
		} {
			if record[column] != value {
				t.Errorf("%v's %s = %#v, want %#v", record["observation_id"], column, record[column], value)
			}
		}
	}
	if start["observation_id"] != fmt.Sprintf("%s/%d/start", unit, seq) || response["observation_id"] != fmt.Sprintf("%s/%d/response", unit, seq) {
		t.Errorf("the pair's IDs are %v and %v", start["observation_id"], response["observation_id"])
	}
	if start["response_at"] != nil || start["status"] != nil || start["github_request_id"] != nil {
		t.Errorf("the start %v carries an answer: %v", start["observation_id"], start)
	}
	if start["request_started_at"] != response["request_started_at"] {
		t.Errorf("the start and response of %d name two start times: %v, %v", seq, start["request_started_at"], response["request_started_at"])
	}
	started := ghJournalParseTime(t, start["request_started_at"])
	if answered := ghJournalParseTime(t, response["response_at"]); answered.Before(started) {
		t.Errorf("request %d was answered at %s, before its start at %s", seq, answered, started)
	}
}

// ghJournalParseTime reads a journal time, which must be UTC with exactly six fractional digits.
func ghJournalParseTime(t *testing.T, value any) time.Time {
	t.Helper()
	text, _ := value.(string)
	parsed, err := time.Parse("2006-01-02T15:04:05.000000Z", text)
	if err != nil || len(text) != len("2006-01-02T15:04:05.000000Z") {
		t.Fatalf("the journal time %#v is not UTC with six fractional digits: %v", value, err)
	}
	return parsed
}

// ghJournalSummary is the close's summary, from the journal's last record.
func ghJournalSummary(t *testing.T, records []map[string]any, unit string) map[string]any {
	t.Helper()
	last := records[len(records)-1]
	if last["kind"] != "unit_close" || last["observation_id"] != unit+"/close" {
		t.Fatalf("the journal's last record is %v %v, want the unit's close", last["kind"], last["observation_id"])
	}
	summary, _ := last["summary"].(map[string]any)
	return summary
}

func ghJournalCheckSummary(t *testing.T, summary map[string]any, expected, responses, last string, unacknowledged ...string) {
	t.Helper()
	if summary["expected_request_count"] != expected || summary["response_count"] != responses || summary["last_request_seq"] != last {
		t.Errorf("the close counts %v requests, %v responses, last %v; want %s, %s, %s",
			summary["expected_request_count"], summary["response_count"], summary["last_request_seq"], expected, responses, last)
	}
	var listed []string
	ids, ok := summary["unacknowledged_ids"].([]any)
	if !ok {
		t.Fatalf("the close's unacknowledged_ids is %#v, want an array", summary["unacknowledged_ids"])
	}
	for _, id := range ids {
		listed = append(listed, fmt.Sprint(id))
	}
	if !slices.Equal(listed, unacknowledged) && (len(listed) != 0 || len(unacknowledged) != 0) {
		t.Errorf("the close lists unacknowledged %q, want %q", listed, unacknowledged)
	}
	if digest, _ := summary["observation_digest"].(string); len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" {
		t.Errorf("the close's digest %q is no lowercase hexadecimal SHA-256", digest)
	}
}

func ghJournalClose(t *testing.T, env map[string]string, unit string) {
	t.Helper()
	if code, stdout, stderr := legionIn(t, t.TempDir(), env, "", "gh-journal", "close", "--unit", unit); code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("legion gh-journal close --unit %s = exit %d, stdout %q, stderr %q; want exit 0 and nothing printed", unit, code, stdout, stderr)
	}
}

// JR1: `open` writes the controller session, the producer revision, the trigger, the observed UTC
// start and the unit's ID, and for a unit of one pull request's work its --subject, which an event
// unit must name and a reconcile's list unit does not, and for such a unit a reconcile opens its
// list unit's ID (--reconcile), which needs --subject; it prints the ID and refuses an ID taken
// or no ID at all.
func TestGhJournalOpenRegistersTheUnit(t *testing.T) {
	t.Parallel()
	env := map[string]string{"XDG_STATE_HOME": t.TempDir()}
	before := time.Now().UTC().Truncate(time.Microsecond)
	ghJournalOpenUnit(t, env, "reconcile-20261207T040000Z")
	after := time.Now().UTC()
	records := ghJournalRead(t, env, "reconcile-20261207T040000Z")
	if len(records) != 1 {
		t.Fatalf("the journal holds %d records after open, want the registration alone", len(records))
	}
	open := records[0]
	for column, value := range map[string]any{
		"schema_version": "1", "observation_id": "reconcile-20261207T040000Z/open", "kind": "unit_open",
		"unit_id": "reconcile-20261207T040000Z", "session": "controller-session-1", "trigger": "tick",
		"producer_revision": "rev-0123abc", "subject": nil, "reconcile_unit": nil, "request_seq": nil, "summary": nil,
	} {
		if open[column] != value {
			t.Errorf("the registration's %s = %#v, want %#v", column, open[column], value)
		}
	}
	if started := ghJournalParseTime(t, open["unit_started_at"]); started.Before(before) || started.After(after) {
		t.Errorf("the registration's start %s is not between %s and %s", started, before, after)
	}
	dir := filepath.Dir(ghJournalPath(env, "reconcile-20261207T040000Z"))
	for path, mode := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, ghJournalFile): 0o600, filepath.Join(dir, ghJournalSeqFile): 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v, %v; want mode %o", path, info, err, mode)
		}
	}
	if seq := readRecord(t, filepath.Join(dir, ghJournalSeqFile)); seq != "0\n" {
		t.Errorf("the new unit's sequence file holds %q, want 0", seq)
	}
	if code, stdout, _ := legionIn(t, t.TempDir(), env, "", "gh-journal", "path", "--unit", "reconcile-20261207T040000Z"); code != 0 || stdout != ghJournalPath(env, "reconcile-20261207T040000Z")+"\n" {
		t.Errorf("legion gh-journal path = exit %d, %q; want the journal's path", code, stdout)
	}

	ghJournalOpenUnit(t, env, "event-7520-1", "--trigger", "event", "--subject", "cybermonklabs/legion#7520")
	if event := ghJournalRead(t, env, "event-7520-1"); event[0]["subject"] != "cybermonklabs/legion#7520" || event[0]["trigger"] != "event" || event[0]["reconcile_unit"] != nil {
		t.Errorf("the event unit's registration names subject %v, trigger %v and reconcile %v", event[0]["subject"], event[0]["trigger"], event[0]["reconcile_unit"])
	}
	ghJournalOpenUnit(t, env, "event-managed-1", "--trigger", "event", "--subject", "mona-cat_octo/legion#7520")
	if managed := ghJournalRead(t, env, "event-managed-1"); len(managed) != 1 || managed[0]["kind"] != "unit_open" || managed[0]["subject"] != "mona-cat_octo/legion#7520" || managed[0]["trigger"] != "event" {
		t.Errorf("the managed owner's durable registration = %v, want one event unit_open for mona-cat_octo/legion#7520", managed)
	}
	ghJournalOpenUnit(t, env, "reconcile-20261207T040000Z-7520", "--subject", "cybermonklabs/legion#7520", "--reconcile", "reconcile-20261207T040000Z")
	if worked := ghJournalRead(t, env, "reconcile-20261207T040000Z-7520"); worked[0]["subject"] != "cybermonklabs/legion#7520" || worked[0]["reconcile_unit"] != "reconcile-20261207T040000Z" || worked[0]["trigger"] != "tick" {
		t.Errorf("the reconcile's unit of one pull request names subject %v, reconcile %v and trigger %v", worked[0]["subject"], worked[0]["reconcile_unit"], worked[0]["trigger"])
	}

	code, _, stderr := legionIn(t, t.TempDir(), env, "", "gh-journal", "open", "--unit", "reconcile-20261207T040000Z",
		"--session", "another-session", "--trigger", "startup", "--producer", "rev-2")
	if code != 1 || !strings.Contains(stderr, "already registered") {
		t.Errorf("a second open of one unit ID = exit %d, stderr %q; want exit 1, already registered", code, stderr)
	}
	if records := ghJournalRead(t, env, "reconcile-20261207T040000Z"); len(records) != 1 || records[0]["session"] != "controller-session-1" {
		t.Errorf("the second open changed the first unit's journal: %v", records)
	}

	valid := map[string]string{"--unit": "refused-unit", "--session": "s", "--trigger": "tick", "--producer": "p"}
	for _, tc := range []struct {
		name  string
		flags map[string]string
		says  string
	}{
		{"an event with no subject", map[string]string{"--trigger": "event"}, "--trigger event needs --subject"},
		{"a unit ID with a path separator", map[string]string{"--unit": "a/b"}, "no unit ID"},
		{"a unit ID that climbs", map[string]string{"--unit": ".."}, "no unit ID"},
		{"a hidden unit ID", map[string]string{"--unit": ".unit"}, "no unit ID"},
		{"a unit ID with a space", map[string]string{"--unit": "a b"}, "no unit ID"},
		{"no unit ID", map[string]string{"--unit": ""}, "no unit ID"},
		{"another trigger", map[string]string{"--trigger": "cron"}, "none of startup, tick and event"},
		{"a subject with no number", map[string]string{"--subject": "cybermonklabs/legion"}, "no pull request"},
		{"a subject numbered 0", map[string]string{"--subject": "cybermonklabs/legion#0"}, "no pull request"},
		{"a subject whose owner starts with an underscore", map[string]string{"--subject": "_octo/legion#7520"}, "no pull request"},
		{"a subject whose owner starts with a hyphen", map[string]string{"--subject": "-octo/legion#7520"}, "no pull request"},
		{"a subject whose owner exceeds 39 characters", map[string]string{"--subject": strings.Repeat("a", 40) + "/legion#7520"}, "no pull request"},
		{"no session", map[string]string{"--session": ""}, "--session needs"},
		{"a producer with a control character", map[string]string{"--producer": "rev\n2"}, "--producer needs"},
		{"a reconcile with no subject", map[string]string{"--reconcile": "reconcile-20261207T040000Z"}, "--reconcile needs --subject"},
		{"a reconcile that is no unit ID", map[string]string{"--subject": "cybermonklabs/legion#7520", "--reconcile": "../x"}, "no unit ID of another unit"},
		{"a reconcile of the unit itself", map[string]string{"--subject": "cybermonklabs/legion#7520", "--reconcile": "refused-unit"}, "no unit ID of another unit"},
	} {
		flags := []string{"gh-journal", "open"}
		for _, name := range []string{"--unit", "--session", "--trigger", "--producer", "--subject", "--reconcile"} {
			value, ok := tc.flags[name]
			if !ok {
				value, ok = valid[name]
			}
			if ok {
				flags = append(flags, name, value)
			}
		}
		code, stdout, stderr := legionIn(t, t.TempDir(), env, "", flags...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, tc.says) {
			t.Errorf("open with %s = exit %d, stdout %q, stderr %q; want exit 2 saying %q", tc.name, code, stdout, stderr, tc.says)
		}
	}
	entries, err := os.ReadDir(filepath.Join(env["XDG_STATE_HOME"], ghJournalDirName))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, []string{"event-7520-1", "event-managed-1", "reconcile-20261207T040000Z", "reconcile-20261207T040000Z-7520"}) {
		t.Errorf("the journal directory holds %q after the refusals, want the four registered units alone", names)
	}
	if code, _, stderr := legionIn(t, t.TempDir(), map[string]string{}, "", "gh-journal", "open", "--unit", "u", "--session", "s", "--trigger", "tick", "--producer", "p"); code != 1 || !strings.Contains(stderr, "no state directory") {
		t.Errorf("open with neither XDG_STATE_HOME nor HOME = exit %d, stderr %q; want exit 1 naming no state directory", code, stderr)
	}
}

// JR2: with LEGION_GH_JOURNAL_UNIT set, `legion gh` records one start and one response for its
// one upstream attempt, the response carrying the status, x-github-request-id and the five rate
// headers of the answer, here those FX5 captured from `gh api -i repos/cybermonklabs/legion`.
func TestGhJournalRecordsEachUpstreamAttemptWithItsRateHeaders(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	status, captured := ghJournalCaptured(t, "fx5-repos-cybermonklabs-legion-200.txt")
	captured.Del("Etag")
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets", ghRelayReply{Status: status, Headers: captured, Body: ghRelayBody})
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", URI: "/repos/acme/widgets"})
	ghJournalOpenUnit(t, env, "jr2")
	env[ghJournalUnitVar] = "jr2"
	run := ghRelayRun(t, env, "api", "repos/acme/widgets")
	if run.code != 0 || run.stdout != ghRelayBody {
		t.Fatalf("legion gh api = exit %d, stdout %q, stderr %q; want the answer", run.code, run.stdout, run.stderr)
	}
	if sent := proxy.relayTake(); len(sent) != 1 {
		t.Fatalf("the proxy saw %d requests, want the one attempt", len(sent))
	}
	records := ghJournalRead(t, env, "jr2")
	if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1"}) {
		t.Fatalf("the journal holds %q, want the registration, one start and one response", shape)
	}
	ghJournalCheckPair(t, "jr2", records[1], records[2], 1, "gh", "GET", "/repos/acme/widgets")
	ghJournalCheckAnswer(t, records[2], ghJournalFX5)
}

// JR3: a 304 revalidation is a request whose response records the 304 GitHub sent, though the
// relay's cache answers gh with the stored 200; an answer from gh's own --cache sends no request
// and records nothing.
func TestGhJournalRecordsA304AndNothingForGhsOwnCache(t *testing.T) {
	t.Parallel()
	t.Run("a revalidation", func(t *testing.T) {
		t.Parallel()
		env, proxy := ghRelayRig(t)
		status, first := ghJournalCaptured(t, "fx5-repos-cybermonklabs-legion-200.txt")
		_, again := ghJournalCaptured(t, "fx5-repos-cybermonklabs-legion-304.txt")
		proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets",
			ghRelayReply{Status: status, Headers: first, Body: ghRelayBody}, ghRelayReply{Status: http.StatusNotModified, Headers: again})
		ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", URI: "/repos/acme/widgets"})
		ghJournalOpenUnit(t, env, "jr3")
		env[ghJournalUnitVar] = "jr3"
		for i := range 2 {
			if run := ghRelayRun(t, env, "api", "repos/acme/widgets"); run.code != 0 || run.stdout != ghRelayBody {
				t.Fatalf("call %d = exit %d, stdout %q, stderr %q; want the stored answer", i+1, run.code, run.stdout, run.stderr)
			}
		}
		sent := proxy.relayTake()
		if len(sent) != 2 || sent[1].headers.Get("If-None-Match") != first.Get("Etag") {
			t.Fatalf("the proxy saw %d requests, the second with If-None-Match %q; want the second a revalidation", len(sent), sent[len(sent)-1].headers.Get("If-None-Match"))
		}
		records := ghJournalRead(t, env, "jr3")
		if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1", "request_start 2", "response 2"}) {
			t.Fatalf("the journal holds %q, want two requests", shape)
		}
		ghJournalCheckPair(t, "jr3", records[3], records[4], 2, "gh", "GET", "/repos/acme/widgets")
		ghJournalCheckAnswer(t, records[2], ghJournalFX5)
		ghJournalCheckAnswer(t, records[4], ghJournalFX5Again)
	})
	t.Run("gh's own cache", func(t *testing.T) {
		t.Parallel()
		candidates, _ := realGHCandidates()
		if len(candidates) == 0 {
			t.Skip("no real gh installed: only the real gh has a --cache of its own")
		}
		env, proxy := ghRelayRig(t)
		env["LEGION_GH_PATH"] = candidates[0]
		// gh keeps its --cache under its temporary directory, keyed by the URL: a directory and a
		// path of this run's own, so no earlier run's answer is in it.
		env["TMPDIR"] = t.TempDir()
		path := fmt.Sprintf("repos/acme/widgets/commits/jr3-%d", time.Now().UnixNano())
		proxy.relayReplies("api.github.com", "GET", "/"+path, ghRelayReply{Headers: http.Header{"Content-Type": {"application/json"}}, Body: ghRelayBody})
		ghJournalOpenUnit(t, env, "jr3-cache")
		env[ghJournalUnitVar] = "jr3-cache"
		for i := range 2 {
			if run := ghRelayRun(t, env, "api", "--cache", "1h", path); run.code != 0 || run.stdout != ghRelayBody {
				t.Fatalf("real gh api --cache, call %d = exit %d, stdout %q, stderr %q", i+1, run.code, run.stdout, run.stderr)
			}
		}
		if sent := proxy.relayTake(); len(sent) != 1 {
			t.Fatalf("the proxy saw %d requests, want one: gh's cache answers the second call", len(sent))
		}
		records := ghJournalRead(t, env, "jr3-cache")
		if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1"}) {
			t.Fatalf("the journal holds %q, want one request: gh's cache sent none", shape)
		}
		ghJournalCheckPair(t, "jr3-cache", records[1], records[2], 1, "gh", "GET", "/"+path)
	})
}

// JR4: a paginated call gives one start and one response for each page, each its own upstream
// request: pages the stand-in gh asks for one after the other, and the real gh's --paginate
// following GitHub's Link header. The query's values stay out of the route.
func TestGhJournalRecordsOnePairPerPage(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, records []map[string]any, unit string, routes ...string) {
		t.Helper()
		want := []string{"unit_open"}
		for i := range routes {
			want = append(want, fmt.Sprintf("request_start %d", i+1), fmt.Sprintf("response %d", i+1))
		}
		if shape := ghJournalShape(records); !slices.Equal(shape, want) {
			t.Fatalf("the journal holds %q, want %q", shape, want)
		}
		for i, route := range routes {
			ghJournalCheckPair(t, unit, records[1+2*i], records[2+2*i], i+1, "gh", "GET", route)
		}
	}
	t.Run("pages one after the other", func(t *testing.T) {
		t.Parallel()
		env, proxy := ghRelayRig(t)
		var requests []ghRelayRequest
		for page := 1; page <= 3; page++ {
			uri := fmt.Sprintf("/repos/acme/widgets/pulls?state=open&per_page=100&page=%d", page)
			proxy.relayReplies("api.github.com", "GET", uri, ghRelayReply{Body: "[]"})
			requests = append(requests, ghRelayRequest{Method: "GET", URI: uri})
		}
		ghRelaySetRequests(t, env, requests...)
		ghJournalOpenUnit(t, env, "jr4")
		env[ghJournalUnitVar] = "jr4"
		if run := ghRelayRun(t, env, "api", "repos/acme/widgets/pulls"); run.code != 0 {
			t.Fatalf("legion gh = exit %d: %s", run.code, run.stderr)
		}
		route := "/repos/acme/widgets/pulls?state&per_page&page"
		check(t, ghJournalRead(t, env, "jr4"), "jr4", route, route, route)
	})
	t.Run("the real gh's --paginate", func(t *testing.T) {
		t.Parallel()
		candidates, _ := realGHCandidates()
		if len(candidates) == 0 {
			t.Skip("no real gh installed; the stand-in's pages still run")
		}
		env, proxy := ghRelayRig(t)
		env["LEGION_GH_PATH"] = candidates[0]
		page := func(n int, next string) ghRelayReply {
			header := http.Header{"Content-Type": {"application/json"}}
			if next != "" {
				header.Set("Link", "<https://api.github.com"+next+`>; rel="next"`)
			}
			return ghRelayReply{Headers: header, Body: fmt.Sprintf(`[{"number":%d}]`, n)}
		}
		proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/pulls?per_page=1", page(1, "/repositories/9/pulls?per_page=1&page=2"))
		proxy.relayReplies("api.github.com", "GET", "/repositories/9/pulls?per_page=1&page=2", page(2, "/repositories/9/pulls?per_page=1&page=3"))
		proxy.relayReplies("api.github.com", "GET", "/repositories/9/pulls?per_page=1&page=3", page(3, ""))
		ghJournalOpenUnit(t, env, "jr4-paginate")
		env[ghJournalUnitVar] = "jr4-paginate"
		run := ghRelayRun(t, env, "api", "--paginate", "repos/acme/widgets/pulls?per_page=1")
		if run.code != 0 || !strings.Contains(run.stdout, `"number":3`) {
			t.Fatalf("real gh api --paginate = exit %d, stdout %q, stderr %q; want its three pages", run.code, run.stdout, run.stderr)
		}
		check(t, ghJournalRead(t, env, "jr4-paginate"), "jr4-paginate",
			"/repos/acme/widgets/pulls?per_page", "/repositories/9/pulls?per_page&page", "/repositories/9/pulls?per_page&page")
	})
}

// ghJournalCurlStandIn is a curl that writes the captured header file to the path its -D names,
// as curl writes the answer's headers there, records its arguments, prints an answer body and
// exits with CURL_STANDIN_EXIT.
func ghJournalCurlStandIn(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >\"$CURL_STANDIN_ARGV\"\n" +
		"while [ $# -gt 0 ]; do\n  if [ \"$1\" = -D ]; then cp \"$CURL_STANDIN_HEADERS\" \"$2\" || exit 125; fi\n  shift\ndone\n" +
		"printf 'answer-body-secret'\nexit \"$CURL_STANDIN_EXIT\"\n"
	if err := execfile.Write(filepath.Join(dir, "curl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// ghJournalCurlEnv is the environment of a `legion gh-journal curl` run with the stand-in curl
// first on PATH, answering with the captured 404 and exiting 22, as `curl --fail` does.
func ghJournalCurlEnv(t *testing.T) map[string]string {
	t.Helper()
	headers, err := filepath.Abs(filepath.Join("testdata", "gh-journal", "curl-pulls-0-404.headers"))
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"XDG_STATE_HOME": t.TempDir(), "PATH": ghJournalCurlStandIn(t) + ":" + os.Getenv("PATH"),
		"CURL_STANDIN_ARGV": filepath.Join(t.TempDir(), "argv"), "CURL_STANDIN_HEADERS": headers, "CURL_STANDIN_EXIT": "22",
	}
}

// JR5: `legion gh-journal curl` runs curl with a header file of its own and records the request's
// start before curl runs and its response from that file, a 404 included, and answers curl's own
// exit status. The real curl's run, through a proxy standing in for GitHub, records the last
// answer of its header file.
func TestGhJournalCurlRecordsItsHeaderFile(t *testing.T) {
	t.Parallel()
	t.Run("the captured header file", func(t *testing.T) {
		t.Parallel()
		env := ghJournalCurlEnv(t)
		ghJournalOpenUnit(t, env, "jr5")
		args := []string{"-sS", "--fail", "-H", "Accept: application/vnd.github+json", "https://api.github.com/repos/cybermonklabs/legion/pulls/0"}
		code, stdout, stderr := legionIn(t, t.TempDir(), env, "", append([]string{"gh-journal", "curl", "--unit", "jr5", "--"}, args...)...)
		if code != 22 || stdout != "answer-body-secret" || stderr != "" {
			t.Fatalf("legion gh-journal curl = exit %d, stdout %q, stderr %q; want curl's exit 22 and its output", code, stdout, stderr)
		}
		argv := strings.Split(strings.TrimSuffix(readRecord(t, env["CURL_STANDIN_ARGV"]), "\n"), "\n")
		if len(argv) != 4+len(args) || !slices.Equal(argv[:3], []string{"-q", "--suppress-connect-headers", "-D"}) || !slices.Equal(argv[4:], args) {
			t.Fatalf("curl ran with %q, want -q, --suppress-connect-headers, -D <file> and the caller's arguments", argv)
		}
		if dir := filepath.Dir(argv[3]); !strings.HasPrefix(dir, "/tmp/legion-gh-journal-") {
			t.Errorf("curl's header file %s is not in a private directory of /tmp", argv[3])
		} else if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("the header file's directory %s is still there after the run: %v", dir, err)
		}
		records := ghJournalRead(t, env, "jr5")
		if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1"}) {
			t.Fatalf("the journal holds %q, want one start and one response", shape)
		}
		ghJournalCheckPair(t, "jr5", records[1], records[2], 1, "curl", "GET", "/repos/cybermonklabs/legion/pulls/0")
		ghJournalCheckAnswer(t, records[2], ghJournalCurl404)
	})
	t.Run("the real curl through a proxy", func(t *testing.T) {
		t.Parallel()
		curl, err := exec.LookPath("curl")
		if err != nil {
			t.Skip("no curl on this machine; the captured header file's row still runs")
		}
		proxy := startCaptureProxy(t)
		_, captured := ghJournalCaptured(t, "fx5-repos-cybermonklabs-legion-200.txt")
		proxy.relayReplies("api.github.com", "POST", "/repos/acme/widgets/issues/1/comments", ghRelayReply{Status: http.StatusCreated, Headers: captured, Body: `{"id":1}`})
		env := map[string]string{"XDG_STATE_HOME": t.TempDir(), "PATH": filepath.Dir(curl) + ":/usr/bin:/bin", "HOME": t.TempDir()}
		ghJournalOpenUnit(t, env, "jr5-curl")
		curlToken := ghJournalToken("journal_curl_token")
		code, stdout, stderr := legionIn(t, t.TempDir(), env, "", "gh-journal", "curl", "--unit", "jr5-curl", "--",
			"-sS", "-x", proxy.url, "--cacert", proxy.caFile, "-X", "POST",
			"-H", ghJournalHeader("Authorization", "Bearer "+curlToken), "-H", "Cookie: session=journal-cookie-secret",
			"-d", `{"body":"journal-body-secret"}`, "https://api.github.com/repos/acme/widgets/issues/1/comments")
		if code != 0 || stdout != `{"id":1}` {
			t.Fatalf("legion gh-journal curl with the real curl = exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		if sent := proxy.relayTake(); len(sent) != 1 || sent[0].auth != "Bearer "+curlToken {
			t.Fatalf("the proxy saw %+v, want the one request with the caller's token", sent)
		}
		records := ghJournalRead(t, env, "jr5-curl")
		if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1"}) {
			t.Fatalf("the journal holds %q, want one start and one response", shape)
		}
		ghJournalCheckPair(t, "jr5-curl", records[1], records[2], 1, "curl", "POST", "/repos/acme/widgets/issues/1/comments")
		ghJournalCheckAnswer(t, records[2], ghJournalAnswerOf{"201", ghJournalFX5.requestID, "15000", "11119", "3881", "1796617385", "core"})
		ghJournalNoSecret(t, env, "jr5-curl", curlToken, "journal-cookie-secret", "journal-body-secret", `{"id":1}`)
	})
}

// JR6: two `legion gh` processes of one unit, run at once and making 50 requests each, number
// their 100 requests 1 to 100, each once, each with a start and a response.
func TestGhJournalSequenceHasNoGapAcrossTwoProcesses(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	env["LEGION_GH_SESSION_REST_BUDGET"] = "1000"
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/pulls/1", ghRelayReply{Body: "{}"})
	requests := make([]ghRelayRequest, 50)
	for i := range requests {
		requests[i] = ghRelayRequest{Method: "GET", URI: "/repos/acme/widgets/pulls/1"}
	}
	ghRelaySetRequests(t, env, requests...)
	ghJournalOpenUnit(t, env, "jr6")
	env[ghJournalUnitVar] = "jr6"
	_, first := ghShim(t, t.TempDir(), "", env, "", "api", "repos/acme/widgets/pulls/1")
	_, second := ghShim(t, t.TempDir(), "", env, "", "api", "repos/acme/widgets/pulls/1")
	for i, wait := range []func() ghShimRun{first, second} {
		if run := wait(); run.code != 0 {
			t.Fatalf("process %d = exit %d: %s", i+1, run.code, run.stderr)
		}
	}
	starts, responses := map[string]int{}, map[string]int{}
	for _, record := range ghJournalRead(t, env, "jr6")[1:] {
		seq, _ := record["request_seq"].(string)
		switch record["kind"] {
		case "request_start":
			starts[seq]++
		case "response":
			responses[seq]++
		default:
			t.Errorf("the journal holds a %v record", record["kind"])
		}
	}
	for seq := 1; seq <= 100; seq++ {
		if key := strconv.Itoa(seq); starts[key] != 1 || responses[key] != 1 {
			t.Errorf("request %d has %d starts and %d responses, want one of each", seq, starts[key], responses[key])
		}
	}
	if len(starts) != 100 || len(responses) != 100 {
		t.Errorf("the journal numbers %d starts and %d responses, want 100 of each", len(starts), len(responses))
	}
	if seq := readRecord(t, filepath.Join(env["XDG_STATE_HOME"], ghJournalDirName, "jr6", ghJournalSeqFile)); seq != "100\n" {
		t.Errorf("the sequence file holds %q, want 100", seq)
	}
}

// ghJournalSeedOracle makes unit jr7-oracle under state from the oracle's fixed journal: ten
// numbered requests, the fourth's start lost (listed unacknowledged, with its collection_error)
// and the tenth unanswered, and the second's response written twice, in two key orders.
func ghJournalSeedOracle(t *testing.T, env map[string]string, journal []byte, unacknowledged string) string {
	t.Helper()
	dir := filepath.Dir(ghJournalPath(env, "jr7-oracle"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{ghJournalFile: journal, ghJournalSeqFile: []byte("10\n"), ghJournalLost: []byte(unacknowledged)} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// JR7: `close` records the requests numbered, the responses, the last sequence number, the digest
// and the unacknowledged IDs. The recorder's digest of the RFC 8785 array of prior observations,
// deduplicated and in observation_id's UTF-8 byte order, is byte for byte what the independent
// oracle computed (testdata/gh-journal/README.md). A lost start stays listed, so the unit stays
// incomplete, whether the unacknowledged file names it or only the sequence's gap shows it. A
// changed record under one ID is refused, a mutated prior array no longer matches the close, and
// a unit is closed once.
func TestGhJournalCloseMatchesTheIndependentOracle(t *testing.T) {
	t.Parallel()
	journal, err := os.ReadFile(filepath.Join("testdata", "gh-journal", "oracle-journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	observations, err := ghJournalObservations("jr7-oracle", journal)
	if err != nil {
		t.Fatal(err)
	}
	if len(observations) != ghJournalOracleCount {
		t.Errorf("the fixture's %d lines read as %d observations, want the oracle's %d", strings.Count(string(journal), "\n"), len(observations), ghJournalOracleCount)
	}
	if digest := ghJournalDigest(observations); digest != ghJournalOracleDigest {
		t.Errorf("the recorder's digest = %s, want the oracle's %s", digest, ghJournalOracleDigest)
	}

	for _, listed := range []string{"jr7-oracle/4/start\n", ""} {
		env := map[string]string{"XDG_STATE_HOME": t.TempDir()}
		ghJournalSeedOracle(t, env, journal, listed)
		ghJournalClose(t, env, "jr7-oracle")
		records := ghJournalRead(t, env, "jr7-oracle")
		summary := ghJournalSummary(t, records, "jr7-oracle")
		ghJournalCheckSummary(t, summary, "10", "9", "10", "jr7-oracle/4/start")
		if summary["observation_digest"] != ghJournalOracleDigest {
			t.Errorf("with unacknowledged file %q the close's digest = %v, want the oracle's %s", listed, summary["observation_digest"], ghJournalOracleDigest)
		}
		if code, _, stderr := legionIn(t, t.TempDir(), env, "", "gh-journal", "close", "--unit", "jr7-oracle"); code != 1 || !strings.Contains(stderr, "already closed") {
			t.Errorf("a second close = exit %d, stderr %q; want exit 1, already closed", code, stderr)
		}
		closed := readRecord(t, ghJournalPath(env, "jr7-oracle"))
		mutated := strings.Replace(closed, `"rate_remaining":"11116"`, `"rate_remaining":"11000"`, 1)
		if mutated == closed {
			t.Fatal("the fixture's third response holds no rate_remaining 11116 to mutate")
		}
		prior, err := ghJournalObservations("jr7-oracle", []byte(mutated))
		if err != nil {
			t.Fatal(err)
		}
		delete(prior, "jr7-oracle/close")
		if ghJournalDigest(prior) == summary["observation_digest"] {
			t.Error("the close's digest still matches the prior array once a prior record changed")
		}
	}

	env := map[string]string{"XDG_STATE_HOME": t.TempDir()}
	var changed string
	for line := range strings.Lines(string(journal)) {
		if strings.Contains(line, `"observation_id":"jr7-oracle/2/response"`) {
			changed = strings.Replace(line, `"status":"200"`, `"status":"500"`, 1)
			break
		}
	}
	ghJournalSeedOracle(t, env, append(slices.Clone(journal), changed...), "")
	code, _, stderr := legionIn(t, t.TempDir(), env, "", "gh-journal", "close", "--unit", "jr7-oracle")
	if code != 1 || !strings.Contains(stderr, "two different records under jr7-oracle/2/response") {
		t.Errorf("close over a changed record under one ID = exit %d, stderr %q; want exit 1 naming the ID", code, stderr)
	}
	if records := ghJournalRead(t, env, "jr7-oracle"); records[len(records)-1]["kind"] == "unit_close" {
		t.Error("close over a changed record under one ID wrote a close")
	}
}

// ghJournalNoSecret fails where unit's directory holds any of secrets' bytes, in any file.
func ghJournalNoSecret(t *testing.T, env map[string]string, unit string, secrets ...string) {
	t.Helper()
	dir := filepath.Dir(ghJournalPath(env, unit))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data := readRecord(t, filepath.Join(dir, entry.Name()))
		for _, secret := range secrets {
			if strings.Contains(data, secret) {
				t.Errorf("the unit's %s holds %q", entry.Name(), secret)
			}
		}
	}
}

// JR8: a request carrying an Authorization header, a cookie and a body, answered with a body,
// leaves none of their bytes in the unit's files, through the relay and through
// `gh-journal curl` alike. TR1, the proof harness's own test, holds the independent traces.
func TestGhJournalHoldsNoAuthorizationAndNoBody(t *testing.T) {
	t.Parallel()
	t.Run("the relay", func(t *testing.T) {
		t.Parallel()
		env, proxy := ghRelayRig(t)
		uri := "/repos/acme/widgets/issues/1/comments"
		proxy.relayReplies("api.github.com", "POST", uri, ghRelayReply{Status: http.StatusCreated, Body: `{"body":"answer-body-secret"}`})
		ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: uri, Body: `{"body":"journal-body-secret"}`,
			Headers: http.Header{"Cookie": {"session=journal-cookie-secret"}}})
		ghJournalOpenUnit(t, env, "jr8")
		env[ghJournalUnitVar] = "jr8"
		if run := ghRelayRun(t, env, "api", "repos/acme/widgets"); run.code != 0 || !strings.Contains(run.stdout, "answer-body-secret") {
			t.Fatalf("legion gh = exit %d, stdout %q, stderr %q", run.code, run.stdout, run.stderr)
		}
		// gitCredentialBundle's token for acme, which the stand-in gh sends.
		bundleToken := ghJournalToken("acme_write")
		if sent := proxy.relayTake(); len(sent) != 1 || sent[0].auth != "token "+bundleToken {
			t.Fatalf("the proxy saw %+v, want the one request carrying the bundle's token", sent)
		}
		records := ghJournalRead(t, env, "jr8")
		if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1"}) {
			t.Fatalf("the journal holds %q", shape)
		}
		ghJournalCheckPair(t, "jr8", records[1], records[2], 1, "gh", "POST", uri)
		ghJournalNoSecret(t, env, "jr8", bundleToken, "journal-body-secret", "journal-cookie-secret", "answer-body-secret")
	})
	t.Run("gh-journal curl", func(t *testing.T) {
		t.Parallel()
		env := ghJournalCurlEnv(t)
		ghJournalOpenUnit(t, env, "jr8-curl")
		curlToken, userinfoToken, queryToken := ghJournalToken("journal_curl_token"), ghJournalToken("userinfo_token"), ghJournalToken("query_token")
		// A URL with a credential in its userinfo and one in its query, built at run time.
		target := url.URL{Scheme: "https", User: url.UserPassword("user", userinfoToken), Host: "api.github.com",
			Path: "/repos/acme/widgets/issues", RawQuery: url.Values{"access_token": {queryToken}, "page": {"2"}}.Encode()}
		code, stdout, _ := legionIn(t, t.TempDir(), env, "", "gh-journal", "curl", "--unit", "jr8-curl", "--",
			"-sS", "-H", ghJournalHeader("Authorization", "Bearer "+curlToken), "-b", "session=journal-cookie-secret",
			"--data-binary", "journal-body-secret", target.String())
		if code != 22 || stdout != "answer-body-secret" {
			t.Fatalf("legion gh-journal curl = exit %d, stdout %q", code, stdout)
		}
		records := ghJournalRead(t, env, "jr8-curl")
		if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1"}) {
			t.Fatalf("the journal holds %q", shape)
		}
		ghJournalCheckPair(t, "jr8-curl", records[1], records[2], 1, "curl", "POST", "/repos/acme/widgets/issues?access_token&page")
		ghJournalNoSecret(t, env, "jr8-curl", curlToken, "journal-cookie-secret", "journal-body-secret",
			"answer-body-secret", userinfoToken, queryToken)
	})
}

// JR9: with LEGION_GH_JOURNAL_UNIT unset, naming no registered unit, or naming no unit ID at all,
// `legion gh` writes no journal and makes nothing under the state directory's journals, and its
// call is the same call, with the same output and the same request, as one a unit records.
func TestGhJournalUnsetRecordsNothing(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets", ghRelayReply{Body: ghRelayBody})
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", URI: "/repos/acme/widgets"})
	journals := filepath.Join(env["XDG_STATE_HOME"], ghJournalDirName)
	type call struct {
		code           int
		stdout, stderr string
		sent           string
	}
	runOnce := func(unit string, set bool) call {
		delete(env, ghJournalUnitVar)
		if set {
			env[ghJournalUnitVar] = unit
		}
		run := ghRelayRun(t, env, "api", "repos/acme/widgets")
		var sent []string
		for _, request := range proxy.relayTake() {
			sent = append(sent, request.method+" "+request.uri)
		}
		return call{run.code, run.stdout, run.stderr, strings.Join(sent, ",")}
	}
	unset := runOnce("", false)
	if unset.code != 0 || unset.stdout != ghRelayBody || unset.sent != "GET /repos/acme/widgets" {
		t.Fatalf("legion gh with no unit = %+v, want the answer and one request", unset)
	}
	for _, unit := range []string{"unregistered-unit", "../escape", ""} {
		if got := runOnce(unit, true); got != unset {
			t.Errorf("legion gh with %s=%q = %+v, want the call with no unit, %+v", ghJournalUnitVar, unit, got, unset)
		}
	}
	if _, err := os.Lstat(journals); !os.IsNotExist(err) {
		t.Fatalf("legion gh with no registered unit made %s: %v", journals, err)
	}
	if _, err := os.Lstat(filepath.Join(env["XDG_STATE_HOME"], "escape")); !os.IsNotExist(err) {
		t.Errorf("legion gh with the unit ../escape made %s: %v", filepath.Join(env["XDG_STATE_HOME"], "escape"), err)
	}
	ghJournalOpenUnit(t, env, "jr9")
	if got := runOnce("jr9", true); got != unset {
		t.Errorf("legion gh with a registered unit = %+v, want the same call as with none, %+v", got, unset)
	}
	if shape := ghJournalShape(ghJournalRead(t, env, "jr9")); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1"}) {
		t.Errorf("the registered unit's journal holds %q", shape)
	}
}

// JR10: a request that gets no answer, its connection refused, leaves its start with no
// response; the unit, registered and not yet closed, holds no close; and the close counts the
// request numbered and unanswered.
func TestGhJournalUnansweredRequestLeavesAStartAlone(t *testing.T) {
	t.Parallel()
	env, _ := ghRelayRig(t)
	refused := "http://" + testport.Refused(t)
	env["HTTPS_PROXY"], env["https_proxy"] = refused, refused
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", URI: "/repos/acme/widgets"})
	ghJournalOpenUnit(t, env, "jr10")
	env[ghJournalUnitVar] = "jr10"
	if run := ghRelayRun(t, env, "api", "repos/acme/widgets"); run.code == 0 {
		t.Fatalf("legion gh through a refused proxy = exit 0, stdout %q", run.stdout)
	}
	records := ghJournalRead(t, env, "jr10")
	if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1"}) {
		t.Fatalf("the journal holds %q, want the registration and the start alone", shape)
	}
	if records[1]["route"] != "/repos/acme/widgets" || records[1]["response_at"] != nil || records[1]["status"] != nil {
		t.Errorf("the unanswered start is %v", records[1])
	}
	ghJournalClose(t, env, "jr10")
	ghJournalCheckSummary(t, ghJournalSummary(t, ghJournalRead(t, env, "jr10"), "jr10"), "1", "0", "1")
}

// A record the recorder cannot write changes nothing of the call: its ID is listed unacknowledged
// and a collection_error takes its place, and the close lists it. A request record longer than one
// atomic write is not written; a sequence file that is not the unit's own private file gives the
// request no number, and its collection_error's own ID is listed.
func TestGhJournalLostRecordsLeaveTheCallAsItWas(t *testing.T) {
	t.Parallel()
	t.Run("a record too long", func(t *testing.T) {
		t.Parallel()
		env, proxy := ghRelayRig(t)
		uri := "/repos/acme/widgets/contents/" + strings.Repeat("a", ghLineMax)
		proxy.relayReplies("api.github.com", "GET", uri, ghRelayReply{Body: ghRelayBody})
		ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", URI: uri})
		ghJournalOpenUnit(t, env, "lost-long")
		env[ghJournalUnitVar] = "lost-long"
		if run := ghRelayRun(t, env, "api", "repos/acme/widgets"); run.code != 0 || run.stdout != ghRelayBody {
			t.Fatalf("legion gh = exit %d, stdout %q, stderr %q; want the answer", run.code, run.stdout, run.stderr)
		}
		records := ghJournalRead(t, env, "lost-long")
		if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "collection_error 1", "collection_error 1"}) {
			t.Fatalf("the journal holds %q, want a collection_error for each record", shape)
		}
		for i, failed := range []string{"lost-long/1/start", "lost-long/1/response"} {
			if summary, _ := records[1+i]["summary"].(map[string]any); summary["failed_observation_id"] != failed || summary["reason"] != "too_long" {
				t.Errorf("collection_error %d's summary = %v, want %s too long", i+1, summary, failed)
			}
		}
		ghJournalClose(t, env, "lost-long")
		ghJournalCheckSummary(t, ghJournalSummary(t, ghJournalRead(t, env, "lost-long"), "lost-long"), "1", "0", "1", "lost-long/1/response", "lost-long/1/start")
	})
	t.Run("no sequence number", func(t *testing.T) {
		t.Parallel()
		env, proxy := ghRelayRig(t)
		proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets", ghRelayReply{Body: ghRelayBody})
		ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", URI: "/repos/acme/widgets"})
		ghJournalOpenUnit(t, env, "lost-seq")
		env[ghJournalUnitVar] = "lost-seq"
		seq := filepath.Join(filepath.Dir(ghJournalPath(env, "lost-seq")), ghJournalSeqFile)
		if err := os.Chmod(seq, 0o644); err != nil {
			t.Fatal(err)
		}
		if run := ghRelayRun(t, env, "api", "repos/acme/widgets"); run.code != 0 || run.stdout != ghRelayBody {
			t.Fatalf("legion gh = exit %d, stdout %q, stderr %q; want the answer", run.code, run.stdout, run.stderr)
		}
		records := ghJournalRead(t, env, "lost-seq")
		if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "collection_error"}) {
			t.Fatalf("the journal holds %q, want the registration and one collection_error", shape)
		}
		failure := records[1]
		if summary, _ := failure["summary"].(map[string]any); summary["failed_observation_id"] != nil || summary["reason"] != "sequence" || failure["method"] != "GET" {
			t.Errorf("the collection_error is %v, want a GET with no sequence number", failure)
		}
		if err := os.Chmod(seq, 0o600); err != nil {
			t.Fatal(err)
		}
		ghJournalClose(t, env, "lost-seq")
		ghJournalCheckSummary(t, ghJournalSummary(t, ghJournalRead(t, env, "lost-seq"), "lost-seq"), "0", "0", "0", fmt.Sprint(failure["observation_id"]))
	})
}

// gh-journal curl reads the method and the one URL its curl arguments make the request to, and
// refuses arguments that make more requests than one, or none, or whose route their URL does not
// name (JR5's runs make one request each): the last of -g and --no-globoff decides whether curl
// globs the URL, an authentication probe (--anyauth, --digest, --ntlm, --negotiate, and each
// --proxy- form) and an upload file curl globs each add a request, an upload to a URL whose path
// is empty or ends in / goes to that path with the file's name added, and options that ask for
// two kinds of request, -I and --no-head among them, make curl refuse to make any.
func TestGhJournalCurlReadsTheOneRequestItsArgumentsMake(t *testing.T) {
	t.Parallel()
	const at = "https://api.github.com/repos/acme/widgets/issues/1/comments"
	for _, tc := range []struct {
		args          []string
		method, route string
	}{
		{[]string{at}, "GET", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"-sS", "-X", "POST", "-H", ghJournalHeader("Authorization", "Bearer x"), at, "-d", "@body.json"}, "POST", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"-sSXpatch", at}, "PATCH", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"-d", "x", at}, "POST", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"-I", at}, "HEAD", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"-T", "file", at}, "PUT", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"--json", "{}", "--url", "https://api.github.com/a?" + url.Values{"access_token": {"secret"}, "page": {"2"}}.Encode()}, "POST", "/a?access_token&page"},
		{[]string{"-H", "https://a.header.value.example", "-o", "-", at}, "GET", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"-g", "https://api.github.com/a[1]"}, "GET", "/a[1]"},
		{[]string{"--", at}, "GET", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"--no-head", at}, "GET", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"-I", "--head", at}, "HEAD", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"-X", "GET", "-sSI", at}, "GET", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"-F", "a=b", "--form-string", "c=d", at}, "POST", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"--no-globoff", "-g", "https://api.github.com/a[1]"}, "GET", "/a[1]"},
		{[]string{"--basic", at}, "GET", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"--suppress-connect-headers", at}, "GET", "/repos/acme/widgets/issues/1/comments"},
		{[]string{"https://api.github.com/a.../b.c?path=/../"}, "GET", "/a.../b.c?path"},
	} {
		method, target, err := ghJournalCurlRequest(tc.args)
		if err != nil || method != tc.method || ghJournalRoute(target) != tc.route {
			t.Errorf("curl %q reads as %s %v (%v), want %s %s", tc.args, method, target, err, tc.method, tc.route)
		}
	}
	for _, args := range [][]string{
		{}, {"-sS"}, {at, at}, {"-sSL", at}, {"--location", at}, {"--retry", "3", at}, {"-D", "file", at},
		{"-K", "config", at}, {"-G", "-d", "a=b", at}, {"-:", at}, {"--next", at}, {"--expand-url", "{{u}}"},
		{"https://api.github.com/{a,b}"}, {"ftp://api.github.com/a"}, {"api.github.com/a"}, {"-X"},
		{"--request-target", "*", at}, {"--url-query", "a=b", at}, {"-V"}, {"--parallel", at, at},
		{"-g", "--no-globoff", "https://api.github.com/a[1]"}, {"--globoff", "--no-globoff", "https://api.github.com/{a,b}"},
		{"--anyauth", at}, {"--digest", at}, {"--ntlm", at}, {"--negotiate", at},
		{"--proxy-anyauth", at}, {"--proxy-digest", at}, {"--proxy-ntlm", at}, {"--proxy-negotiate", at},
		{"-T", "file", "https://api.github.com/repos/acme/widgets/contents/"},
		{"https://api.github.com/repos/acme/widgets/contents/", "--upload-file", "file"}, {"-T", "file", "https://api.github.com"},
		{"-T", "{a,b}", at}, {"--upload-file", "part[1-3]", at}, {"-gT", "a]", at},
		{"-I", "--no-head", at}, {"--no-head", "-I", at}, {"-sSI", "-d", "x", at}, {"--no-head", "--json", "{}", at},
		{"-d", "x", "-F", "a=b", at}, {"-T", "file", "-d", "x", at}, {"-F", "a=b", "-T", "file", at},
		{"--follow", at}, {"--no-suppress-connect-headers", at},
		{"https://api.github.com/./repos/acme/widgets"}, {"https://api.github.com/repos/../widgets"},
		{"https://api.github.com/repos/."}, {"https://api.github.com/repos/.."},
	} {
		if method, target, err := ghJournalCurlRequest(args); err == nil {
			t.Errorf("curl %q reads as %s %v, want a refusal", args, method, target)
		}
	}
}

// RE11, the recorder's part: a request whose context ends while another holder has the unit's
// lock gets no start. start answers the context's error once the context ends, not at the lock's
// own bound, and writes no record, takes no sequence number and lists nothing unacknowledged, so
// the unit's next request is its first, and its close counts that one alone.
func TestGhJournalStartRecordsNothingOnceItsRequestEndsInTheLockWait(t *testing.T) {
	t.Parallel()
	env := map[string]string{"XDG_STATE_HOME": t.TempDir()}
	ghJournalOpenUnit(t, env, "re11")
	j := ghJournalOf(env, "re11")
	if j == nil {
		t.Fatal("the unit re11 is not registered")
	}
	target, err := url.Parse("https://api.github.com/repos/acme/widgets/actions/runs?head_sha=" + forkRunsTestHead)
	if err != nil {
		t.Fatal(err)
	}
	var request *ghJournalRequest
	var startErr error
	var deadline, returned time.Time
	if err := ghWithDirLock(context.Background(), j.dir, j.uid, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		deadline, _ = ctx.Deadline()
		request, startErr = j.start(ctx, "gh", "GET", target)
		returned = time.Now()
		return nil
	}); err != nil {
		t.Fatalf("the test could not hold the unit's lock: %v", err)
	}
	if request != nil || !errors.Is(startErr, context.DeadlineExceeded) {
		t.Errorf("start with the lock held past its request's deadline = %+v, %v; want no request and the deadline's error", request, startErr)
	}
	// A second allows scheduling after cancellation, independently of the recorder's lock bound.
	const allowance = time.Second
	if returned.Before(deadline) || returned.Sub(deadline) > allowance {
		t.Errorf("start returned %s after its request's deadline; want no earlier and at most %s late", returned.Sub(deadline), allowance)
	}
	dir := filepath.Dir(ghJournalPath(env, "re11"))
	if shape := ghJournalShape(ghJournalRead(t, env, "re11")); !slices.Equal(shape, []string{"unit_open"}) {
		t.Errorf("the journal holds %q, want the registration alone", shape)
	}
	if seq := readRecord(t, filepath.Join(dir, ghJournalSeqFile)); seq != "0\n" {
		t.Errorf("the sequence file holds %q, want 0: the request took no number", seq)
	}
	if lost := readRecord(t, filepath.Join(dir, ghJournalLost)); lost != "" {
		t.Errorf("the unacknowledged file lists %q, want nothing", lost)
	}
	if _, err := j.start(context.Background(), "gh", "GET", target); err != nil {
		t.Fatalf("start with the lock free = %v", err)
	}
	if shape := ghJournalShape(ghJournalRead(t, env, "re11")); !slices.Equal(shape, []string{"unit_open", "request_start 1"}) {
		t.Errorf("the journal holds %q, want the registration and the next request's start as number 1", shape)
	}
	ghJournalClose(t, env, "re11")
	ghJournalCheckSummary(t, ghJournalSummary(t, ghJournalRead(t, env, "re11"), "re11"), "1", "0", "1")
}

// The response retains admission's context, but never substitutes its write time for arrival.
func TestGhJournalResponseLockWaitEndsWithItsRequest(t *testing.T) {
	t.Parallel()
	env := map[string]string{"XDG_STATE_HOME": t.TempDir()}
	ghJournalOpenUnit(t, env, "response-deadline")
	j := ghJournalOf(env, "response-deadline")
	target, err := url.Parse("https://api.github.com/repos/acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	request, err := j.start(ctx, "gh", "GET", target)
	if err != nil {
		t.Fatal(err)
	}
	deadline, _ := ctx.Deadline()
	if err := ghWithDirLock(context.Background(), j.dir, j.uid, func() error {
		request.answered(time.Date(2026, 1, 1, 12, 0, 0, 123456789, time.UTC), http.StatusOK, http.Header{})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// This allowance is independent of the ten-second recorder bound.
	if late := time.Since(deadline); late < 0 || late > time.Second {
		t.Errorf("response recording ended %s after its deadline; want between zero and one second", late)
	}
	records := ghJournalRead(t, env, j.unit)
	if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "collection_error 1"}) {
		t.Fatalf("the journal holds %q, want an admitted request and its visibly lost response", shape)
	}
	failed := j.unit + "/1/response"
	failure := records[2]
	summary, _ := failure["summary"].(map[string]any)
	if summary["failed_observation_id"] != failed || summary["reason"] != "lock" || failure["response_at"] != nil || failure["status"] != nil {
		t.Errorf("the response loss fabricated an answer or lost its reason: %v", failure)
	}
	if lost := readRecord(t, j.path(ghJournalLost)); lost != failed+"\n" {
		t.Errorf("unacknowledged = %q, want %s", lost, failed)
	}
	ghJournalClose(t, env, j.unit)
	ghJournalCheckSummary(t, ghJournalSummary(t, ghJournalRead(t, env, j.unit), j.unit), "1", "0", "1", failed)
}

func TestGhJournalResponsePreservesArrivalAfterCancellationOrLockRelease(t *testing.T) {
	t.Parallel()
	for _, background := range []bool{false, true} {
		t.Run(strconv.FormatBool(background), func(t *testing.T) {
			t.Parallel()
			env := map[string]string{"XDG_STATE_HOME": t.TempDir()}
			ghJournalOpenUnit(t, env, "response-arrival")
			j := ghJournalOf(env, "response-arrival")
			target, err := url.Parse("https://api.github.com/repos/acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			cancel := func() {}
			if !background {
				ctx, cancel = context.WithCancel(ctx)
			}
			defer cancel()
			request, err := j.start(ctx, "curl", "GET", target)
			if err != nil {
				t.Fatal(err)
			}
			at := time.Date(2026, 1, 1, 12, 0, 0, 123456789, time.FixedZone("offset", 3600))
			_, header := ghJournalCaptured(t, "fx5-repos-cybermonklabs-legion-200.txt")
			if background {
				held := ghHoldRelayLock(t, j.dir)
				ended := make(chan struct{})
				go func() { request.answered(at, http.StatusOK, header); close(ended) }()
				// The background path remains eligible while another writer holds the lock.
				select {
				case <-ended:
					t.Fatal("response finished while its background lock wait was contended")
				default:
				}
				held.release()
				testwait.Receive(t, "the background response to record after lock release", ended)
			} else {
				cancel()
				request.answered(at, http.StatusOK, header)
			}
			records := ghJournalRead(t, env, j.unit)
			if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1"}) {
				t.Fatalf("the journal holds %q, want the response", shape)
			}
			if got := records[2]["response_at"]; got != "2026-01-01T11:00:00.123456Z" {
				t.Errorf("response_at = %v, want the supplied header arrival, not the lock acquisition time", got)
			}
			ghJournalCheckAnswer(t, records[2], ghJournalFX5)
			ghJournalClose(t, env, j.unit)
			ghJournalCheckSummary(t, ghJournalSummary(t, ghJournalRead(t, env, j.unit), j.unit), "1", "1", "1")
		})
	}
}

// ghJournalRealCurl is the environment of a `legion gh-journal curl` run whose curl is this
// machine's own, behind a wrapper first on PATH that writes its arguments, one a line, to the file
// argv names and then runs the real curl with them, so argv stays absent where curl never ran. It
// skips the test where this machine has no curl.
func ghJournalRealCurl(t *testing.T) (env map[string]string, argv string) {
	t.Helper()
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("no curl on this machine")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >\"$CURL_WRAPPER_ARGV\"\nexec \"$CURL_WRAPPER_REAL\" \"$@\"\n"
	if err := execfile.Write(filepath.Join(dir, "curl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	argv = filepath.Join(t.TempDir(), "argv")
	return map[string]string{
		"XDG_STATE_HOME": t.TempDir(), "HOME": t.TempDir(), "PATH": dir + ":/usr/bin:/bin",
		"CURL_WRAPPER_ARGV": argv, "CURL_WRAPPER_REAL": curl,
	}, argv
}

// ghJournalServe serves handler on a loopback address of the test's own, as forkRunsClientOf
// does, and answers its URL.
func ghJournalServe(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	listener, err := testnats.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server.URL
}

// JR11: gh-journal curl refuses a long option written --<name>=<value>, which curl reads from 8.16
// on as the option with that value, so a method or a retry would escape the one record:
// --request=POST, --retry=1 and --data=<value> each exit 2 with a refusal that names the option
// and not its value, before curl runs, so no request reaches the server and the journal holds no
// start.
func TestGhJournalCurlRefusesALongOptionWrittenWithItsValue(t *testing.T) {
	t.Parallel()
	env, argv := ghJournalRealCurl(t)
	var requests atomic.Int32
	target := ghJournalServe(t, func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, "{}")
	}) + "/repos/acme/widgets/issues/1/comments"
	ghJournalOpenUnit(t, env, "jr11")
	for _, tc := range []struct{ arg, option string }{
		{"--request=POST", "--request"}, {"--retry=1", "--retry"}, {"--data=x", "--data"},
		{"--data=jr11-body-secret", "--data"},
	} {
		code, stdout, stderr := legionIn(t, t.TempDir(), env, "", "gh-journal", "curl", "--unit", "jr11", "--", "-sS", tc.arg, target)
		if code != 2 || stdout != "" || !strings.Contains(stderr, tc.option) || strings.Contains(stderr, tc.arg) || strings.Contains(stderr, "jr11-body-secret") {
			t.Errorf("gh-journal curl %s = exit %d, stdout %q, stderr %q; want exit 2 and a refusal naming %s without its value", tc.arg, code, stdout, stderr, tc.option)
		}
	}
	if ran := readRecord(t, argv); ran != "" {
		t.Errorf("curl ran with %q, want no run", ran)
	}
	if got := requests.Load(); got != 0 {
		t.Errorf("the server saw %d requests, want none", got)
	}
	if shape := ghJournalShape(ghJournalRead(t, env, "jr11")); !slices.Equal(shape, []string{"unit_open"}) {
		t.Errorf("the journal holds %q, want the registration alone", shape)
	}
}

func TestGhJournalCurlRefusesHeaderOverridesRedirectsAndDotSegmentsBeforeAdmission(t *testing.T) {
	t.Parallel()
	env, argv := ghJournalRealCurl(t)
	var requests atomic.Int32
	base := ghJournalServe(t, func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, "{}")
	})
	ghJournalOpenUnit(t, env, "curl-canonical")
	for _, tc := range []struct {
		args []string
		why  string
	}{
		{[]string{"--no-suppress-connect-headers", base + "/repos/acme/widgets"}, "--no-suppress-connect-headers"},
		{[]string{"--follow", base + "/repos/acme/widgets"}, "--follow"},
		{[]string{base + "/repos/acme/../widgets"}, "dot segments"},
		{[]string{base + "/./repos/acme/widgets"}, "dot segments"},
		{[]string{base + "/repos/."}, "dot segments"},
		{[]string{base + "/repos/.."}, "dot segments"},
	} {
		args := append([]string{"gh-journal", "curl", "--unit", "curl-canonical", "--", "-sS"}, tc.args...)
		code, stdout, stderr := legionIn(t, t.TempDir(), env, "", args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, tc.why) {
			t.Errorf("curl %q = exit %d, stdout %q, stderr %q; want refusal naming %q", tc.args, code, stdout, stderr, tc.why)
		}
	}
	if ran := readRecord(t, argv); ran != "" {
		t.Errorf("curl ran with %q, want no process", ran)
	}
	if got := requests.Load(); got != 0 {
		t.Errorf("server saw %d requests, want none", got)
	}
	if shape := ghJournalShape(ghJournalRead(t, env, "curl-canonical")); !slices.Equal(shape, []string{"unit_open"}) {
		t.Errorf("the journal holds %q, want no admission", shape)
	}
	dir := filepath.Dir(ghJournalPath(env, "curl-canonical"))
	if seq := readRecord(t, filepath.Join(dir, ghJournalSeqFile)); seq != "0\n" {
		t.Errorf("refused curl consumed sequence %q", seq)
	}
}

// JR12: gh-journal curl records the answer the moment its final header block arrives, while curl
// still reads the body. Against a server that sends the final header block and then withholds the
// body until the test has read the journal, the journal holds the response, its status, its rate
// headers and a response_at no earlier than the block was sent, before the body comes, and curl's
// header file is a FIFO, which keeps no header. A 100 Continue the server sends first, with headers
// of its own, is no answer. After the body, curl's exit status and output and the unit's close
// are as before, and no raw header persists: the unit's files hold none of the answer's other
// headers or its body, and the FIFO's private directory is gone. The curl is this machine's own.
func TestGhJournalCurlRecordsTheAnswerWhenItsHeadersArrive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		continueFirst bool
	}{{"the final header block", false}, {"a 100 Continue first", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, argv := ghJournalRealCurl(t)
			_, captured := ghJournalCaptured(t, "fx5-repos-cybermonklabs-legion-200.txt")
			const body = `{"number":7,"body":"jr12-answer-body"}`
			sent := make(chan time.Time, 1)
			release := make(chan struct{})
			var once sync.Once
			free := func() { once.Do(func() { close(release) }) }
			server := ghJournalServe(t, func(w http.ResponseWriter, r *http.Request) {
				header := w.Header()
				header.Set("X-Jr12-Raw", "jr12-raw-header")
				if tc.continueFirst {
					header.Set("X-Github-Request-Id", "jr12-continue")
					header.Set("X-Ratelimit-Remaining", "1")
					w.WriteHeader(http.StatusContinue)
				}
				for name, values := range captured {
					header[name] = values
				}
				header.Set("Content-Length", strconv.Itoa(len(body)))
				sent <- time.Now()
				w.WriteHeader(http.StatusOK)
				if http.NewResponseController(w).Flush() != nil {
					return
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				_, _ = io.WriteString(w, body)
			})
			// The cleanups run last first: the body goes before the server closes.
			t.Cleanup(free)
			target, err := url.Parse(server + "/repos/acme/widgets/pulls/7")
			if err != nil {
				t.Fatal(err)
			}
			ghJournalOpenUnit(t, env, "jr12")
			cmd := legionCommand(t, t.TempDir(), env, "gh-journal", "curl", "--unit", "jr12", "--", "-sS", target.String())
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan struct{})
			var waited error
			go func() { waited = cmd.Wait(); close(ended) }()
			// Release the body before canceling this exact command. SIGTERM is forwarded to
			// curl; join Wait on every assertion unwind, not only the successful path.
			t.Cleanup(func() {
				free()
				select {
				case <-ended:
				default:
					_ = cmd.Process.Signal(syscall.SIGTERM)
					<-ended
				}
			})
			sentAt := testwait.Receive(t, "the server's final header block", sent)
			records := testwait.Until(t, "the response record while the body is withheld", func() ([]map[string]any, bool) {
				select {
				case <-ended:
					t.Fatalf("legion gh-journal curl ended (%v) before the body was sent, stdout %q, stderr %q", waited, stdout.String(), stderr.String())
				default:
				}
				records := ghJournalRead(t, env, "jr12")
				return records, slices.ContainsFunc(records, func(record map[string]any) bool { return record["kind"] == "response" })
			})
			seen := time.Now()
			if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1"}) {
				t.Fatalf("the journal holds %q while the body is withheld, want one start and one response", shape)
			}
			response := records[2]
			ghJournalCheckAnswer(t, response, ghJournalFX5)
			for column, value := range map[string]any{"client": "curl", "method": "GET", "api_host": target.Host, "route": "/repos/acme/widgets/pulls/7"} {
				if response[column] != value {
					t.Errorf("the response's %s = %#v, want %#v", column, response[column], value)
				}
			}
			if answered := ghJournalParseTime(t, response["response_at"]); answered.Before(sentAt.Truncate(time.Microsecond)) || answered.After(seen) {
				t.Errorf("the response_at %s is not between the final header block's sending %s and the test's reading %s", answered, sentAt, seen)
			}
			args := strings.Split(strings.TrimSuffix(readRecord(t, argv), "\n"), "\n")
			if len(args) < 4 || args[2] != "-D" || !strings.HasPrefix(args[3], "/tmp/legion-gh-journal-") {
				t.Fatalf("curl ran with %q, want -D and a file in a private directory of /tmp", args)
			}
			if info, err := os.Lstat(args[3]); err != nil || info.Mode().Type() != os.ModeNamedPipe {
				t.Errorf("curl's header file %s is %v (%v), want a FIFO", args[3], info, err)
			}
			free()
			testwait.Receive(t, "legion gh-journal curl's end", ended)
			if waited != nil || stdout.String() != body || stderr.String() != "" {
				t.Fatalf("legion gh-journal curl = %v, stdout %q, stderr %q; want exit 0 and the body", waited, stdout.String(), stderr.String())
			}
			ghJournalClose(t, env, "jr12")
			ghJournalCheckSummary(t, ghJournalSummary(t, ghJournalRead(t, env, "jr12"), "jr12"), "1", "1", "1")
			ghJournalNoSecret(t, env, "jr12", "jr12-raw-header", "jr12-answer-body", "jr12-continue")
			if _, err := os.Lstat(filepath.Dir(args[3])); !os.IsNotExist(err) {
				t.Errorf("the header FIFO's directory %s is still there after the run: %v", filepath.Dir(args[3]), err)
			}
		})
	}
}
