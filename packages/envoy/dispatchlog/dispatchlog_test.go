package dispatchlog_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
)

func capture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func lines(t *testing.T, name string) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(capture(t, name), "\n"), "\n")
}

type cloudEntry struct {
	Severity    string          `json:"severity"`
	JSONPayload json.RawMessage `json:"jsonPayload"`
}

func cloudEntries(t *testing.T) []cloudEntry {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "dispatch-cloud-lines.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries []cloudEntry
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) == 0 {
		t.Fatalf("read the captured entries: %v (%d entries)", err, len(entries))
	}
	return entries
}

type nearMiss struct {
	what, old, new, fault string
	message               string
	read, unread          []string
}

func refuses(t *testing.T, read func(string) (dispatchlog.Line, error), line string, rows []nearMiss) {
	t.Helper()
	for _, row := range rows {
		changed := strings.Replace(line, row.old, row.new, 1)
		if changed == line {
			t.Fatalf("%s: the captured line holds no %s: %s", row.what, row.old, line)
		}
		got, err := read(changed)
		if err == nil || !strings.Contains(err.Error(), row.fault) {
			t.Errorf("%s: read %+v with the refusal %v, want one that holds %q: %s", row.what, got, err, row.fault, changed)
			continue
		}
		if got.Message != row.message {
			t.Errorf("%s: answered the message %q beside the refusal, want %q", row.what, got.Message, row.message)
		}
		for _, name := range row.read {
			if _, found := got.Field(name); !found {
				t.Errorf("%s: answered no %s beside the refusal: %v", row.what, name, got.Attrs)
			}
		}
		for _, name := range row.unread {
			if value, found := got.Field(name); found {
				t.Errorf("%s: answered %s=%q beside the refusal, which it should not have read", row.what, name, value)
			}
		}
	}
}

func TestCloudLineReadsTheLinesLoggingNewCloudHandlerWrote(t *testing.T) {
	t.Parallel()
	cloud := lines(t, "json.stderr")
	for _, raw := range cloud {
		line, err := dispatchlog.CloudLine(raw)
		if err != nil || !slices.Contains([]string{"DEBUG", "INFO", "WARNING", "ERROR"}, line.Level) || line.Message == "" || line.Raw != raw {
			t.Errorf("the Cloud form's line reads as %+v, %v: %s", line, err, raw)
		}
	}
	for _, raw := range lines(t, "text.stderr") {
		if line, err := dispatchlog.CloudLine(raw); err == nil {
			t.Errorf("a line of slog's forms reads as %+v: %s", line, raw)
		}
	}

	listening := cloud[3]
	line, err := dispatchlog.CloudLine(listening)
	if err != nil {
		t.Fatalf("the captured listening line is refused: %v\n%s", err, listening)
	}
	for name, want := range map[string]string{"time": "2026-12-18T23:34:38.789902917Z", "addr": "127.0.0.1:17491", "since_start_ms": "10740"} {
		if got, _ := line.Field(name); got != want {
			t.Errorf("the listening line's %s reads %q, want %q", name, got, want)
		}
	}
	if line.Level != "INFO" || line.Message != "dispatch: listening" {
		t.Errorf("the listening line reads as %s %q, want INFO %q", line.Level, line.Message, "dispatch: listening")
	}
	if number, isNumber := line.Attrs["since_start_ms"].(json.Number); !isNumber || number != "10740" {
		t.Errorf("since_start_ms reads as %#v, want the json.Number 10740", line.Attrs["since_start_ms"])
	}
	members, err := dispatchlog.CloudMembers(listening)
	if err != nil || members["since_start_ms"].Kind() != '0' || dispatchlog.MemberText(members["severity"]) != "INFO" ||
		dispatchlog.MemberText(members["message"]) != "dispatch: listening" || dispatchlog.MemberText(members["absent"]) != "" {
		t.Errorf("the listening line's members read as %v, %v", members, err)
	}

	whole := []string{"addr", "since_start_ms"}
	refuses(t, dispatchlog.CloudLine, listening, []nearMiss{
		{"its message written twice", `"addr":`, `"message":"127.0.0.1:17491","addr":`, "names each member once", "", nil, whole},
		{"its addr written twice", `"since_start_ms":`, `"addr":"127.0.0.2:17491","since_start_ms":`, "names each member once", "", nil, whole},
		{"a time not in UTC", `38.789902917Z"`, `38.789902917+01:00"`, "not RFC 3339 in UTC", "dispatch: listening", whole, nil},
		{"a time not in RFC 3339", `"2026-12-18T23:34:38.789902917Z"`, `"2026-12-18 23:34:38"`, "not RFC 3339 in UTC", "dispatch: listening", whole, nil},
		{"slog's own name of a level", `"severity":"INFO"`, `"severity":"WARN"`, `severity "WARN" is none of`, "dispatch: listening", whole, nil},
		{"no severity", `"severity":"INFO",`, ``, "no string severity", "dispatch: listening", whole, nil},
		{"a message that is no string", `"message":"dispatch: listening"`, `"message":1`, "no string message", "", whole, nil},
		{"msg beside message", `"addr":`, `"msg":"dispatch: listening","addr":`, "it has msg", "dispatch: listening", whole, nil},
		{"level beside severity", `"addr":`, `"level":"INFO","addr":`, "it has level", "dispatch: listening", whole, nil},
		{"text after its object", `10740}`, `10740} {}`, "text after its object", "", nil, whole},
		{"no object", listening, `[` + listening + `]`, "no JSON object", "", nil, whole},
	})
	if _, err := dispatchlog.CloudMembers(strings.Replace(listening, `"severity":"INFO",`, ``, 1)); err == nil {
		t.Error("CloudMembers reads the listening line without its severity")
	}
}

func TestCloudLineOrPayloadReadsTheEntriesCloudLoggingKept(t *testing.T) {
	t.Parallel()
	entries := cloudEntries(t)
	for _, entry := range entries {
		payload, err := dispatchlog.CloudLineOrPayload(string(entry.JSONPayload))
		if err != nil || payload.Level != "" || !strings.HasPrefix(payload.Message, "dispatch: ") {
			t.Errorf("the entry's payload reads as %+v, %v: %s", payload, err, entry.JSONPayload)
		}
		if _, err := dispatchlog.CloudLine(string(entry.JSONPayload)); err == nil || !strings.Contains(err.Error(), "no string severity") {
			t.Errorf("CloudLine reads the payload, which has no severity, with the refusal %v: %s", err, entry.JSONPayload)
		}
	}
	cloud := lines(t, "json.stderr")
	warning, err := dispatchlog.CloudLine(cloud[9])
	if err != nil {
		t.Fatal(err)
	}
	payload, err := dispatchlog.CloudLineOrPayload(string(entries[2].JSONPayload))
	if err != nil || entries[2].Severity != warning.Level || payload.Message != warning.Message || !reflect.DeepEqual(payload.Attrs, warning.Attrs) {
		t.Errorf("the captured warning's entry reads as %s %+v (%v), want the line %+v", entries[2].Severity, payload, err, warning)
	}
	compact, err := json.Marshal(entries[2].JSONPayload)
	if err != nil {
		t.Fatal(err)
	}
	refuses(t, dispatchlog.CloudLineOrPayload, string(compact), []nearMiss{
		{"a time not in UTC", `91594808Z"`, `91594808+01:00"`, "not RFC 3339 in UTC", warning.Message, []string{"entry", "path"}, nil},
		{"msg beside message", `"entry":`, `"msg":"x","entry":`, "it has msg", warning.Message, []string{"entry", "path"}, nil},
		{"its message written twice", `"entry":`, `"message":"x","entry":`, "names each member once", "", nil, []string{"entry"}},
	})
	combined, err := dispatchlog.CloudLineOrPayload(cloud[9])
	if err != nil || combined.Level != warning.Level || !reflect.DeepEqual(combined.Attrs, warning.Attrs) {
		t.Errorf("the mixed-source reader refused or changed the stderr line: %+v, %v", combined, err)
	}
	if _, err := dispatchlog.CloudLineOrPayload(strings.Replace(cloud[9], `"severity":"WARNING"`, `"severity":"WARN"`, 1)); err == nil {
		t.Error("the mixed-source reader accepted a present severity outside the Cloud names")
	}
}

func TestTextLineReadsTheLinesOfSlogsTextHandler(t *testing.T) {
	t.Parallel()
	text := lines(t, "text.stderr")
	for i, raw := range text {
		line, err := dispatchlog.TextLine(raw)
		if i == 1 {
			if err == nil {
				t.Errorf("the line in slog's JSON form reads as text: %+v", line)
			}
			continue
		}
		if err != nil || line.Level == "" || line.Message == "" || line.Raw != raw {
			t.Errorf("the text line reads as %+v, %v: %s", line, err, raw)
		}
	}
	for _, raw := range lines(t, "json.stderr") {
		if line, err := dispatchlog.TextLine(raw); err == nil {
			t.Errorf("the Cloud form's line reads as text: %+v", line)
		}
	}
	if warning, err := dispatchlog.TextLine(text[0]); err != nil || warning.Level != "WARNING" {
		t.Errorf("slog's WARN line reads at level %q (%v), want Cloud Logging's WARNING: %s", warning.Level, err, text[0])
	}

	request := text[6]
	line, err := dispatchlog.TextLine(request)
	if err != nil || line.Level != "INFO" || line.Message != "dispatch: request" {
		t.Fatalf("the captured request line reads as %+v, %v", line, err)
	}
	for name, want := range map[string]string{"time": "2026-12-18T17:50:21.603Z", "route": "/api/v1/whoami", "caller": "", "status": "200", "roster_wait_ms": "0"} {
		if got, found := line.Field(name); !found || got != want {
			t.Errorf("the request line's %s reads %q (found %t), want %q", name, got, found, want)
		}
	}
	refuses(t, dispatchlog.TextLine, request, []nearMiss{
		{"a quoted value with no end", `caller=""`, `caller="`, "field caller has an unterminated quoted value", "dispatch: request", []string{"method"}, []string{"status"}},
		{"a quoted value that runs into the next field", `msg="dispatch: request"`, `msg="dispatch: request"x`, "field msg runs into the next one", "", []string{"time"}, []string{"method"}},
		{"a word with no value", `roster_wait_ms=0`, `roster_wait_ms=0 stray`, `"stray" is no key=value field`, "dispatch: request", []string{"roster_wait_ms"}, nil},
		{"its message written twice", ` method=`, ` msg="dispatch: requested" method=`, "field msg comes twice", "dispatch: request", nil, []string{"method"}},
		{"repeated field separators", ` level=`, `  level=`, `"" is no key=value field`, "", []string{"time"}, []string{"method"}},
		{"a tab after a quoted value", `msg="dispatch: request" `, "msg=\"dispatch: request\"\t", "field msg runs into the next one", "", []string{"time"}, []string{"method"}},
		{"a quote in a key", ` method=`, ` meth"od=`, `"meth\"od=GET" is no key=value field`, "dispatch: request", []string{"time"}, []string{"route"}},
		{"a duplicate before a malformed value", ` method=`, ` msg="unfinished method=`, "field msg comes twice", "dispatch: request", []string{"time"}, []string{"method"}},
		{"an out-of-order key before a malformed value", `time=2026-12-18T17:50:21.603Z level=INFO`, `level="unfinished time=2026-12-18T17:50:21.603Z`, "it has level= where slog's text form has time=", "", nil, []string{"time"}},
		{"its level and time swapped", `time=2026-12-18T17:50:21.603Z level=INFO`, `level=INFO time=2026-12-18T17:50:21.603Z`, "it has level= where slog's text form has time=", "", nil, []string{"time"}},
		{"no message", ` msg="dispatch: request" method=GET route=/api/v1/whoami path=/api/v1/whoami caller_kind=shared-token caller="" host=127.0.0.1:17431 address=127.0.0.1 peer=127.0.0.1 user_agent=curl/8.14.1 status=200 elapsed_ms=0 bytes=123 db_ms=0 db_calls=0 db_wait_ms=0 roster_wait_ms=0`, ``, "it ends before its msg=", "", []string{"time"}, nil},
	})
}

func TestSlogJSONLineReadsTheLineOfSlogsJSONHandler(t *testing.T) {
	t.Parallel()
	text := lines(t, "text.stderr")
	receipt := text[1]
	line, err := dispatchlog.SlogJSONLine(receipt)
	if err != nil || line.Level != "INFO" || line.Message != "github_native_cost_receipt" {
		t.Fatalf("the captured receipt line reads as %+v, %v", line, err)
	}
	for name, want := range map[string]string{"time": "2026-12-18T17:50:18.451218418Z", "kind": "open", "sequence": "1", "open": "0"} {
		if got, found := line.Field(name); !found || got != want {
			t.Errorf("the receipt line's %s reads %q (found %t), want %q", name, got, found, want)
		}
	}
	for i, raw := range text {
		if line, err := dispatchlog.SlogJSONLine(raw); i != 1 && err == nil {
			t.Errorf("a text line reads in slog's JSON form: %+v", line)
		}
	}
	for _, raw := range lines(t, "json.stderr") {
		if line, err := dispatchlog.SlogJSONLine(raw); err == nil {
			t.Errorf("the Cloud form's line reads in slog's JSON form: %+v", line)
		}
	}
	for _, raw := range lines(t, "slog-json.stderr") {
		if line, err := dispatchlog.SlogJSONLine(raw); err != nil || line.Message == "" || line.Raw != raw {
			t.Errorf("the line of slog's JSON handler reads as %+v, %v: %s", line, err, raw)
		}
	}
	slogWarning := lines(t, "slog-json.stderr")[1]
	if warning, err := dispatchlog.SlogJSONLine(slogWarning); err != nil || warning.Level != "WARNING" {
		t.Errorf("slog's WARN line reads at level %q (%v), want Cloud Logging's WARNING: %s", warning.Level, err, slogWarning)
	}
	whole := []string{"kind", "sequence"}
	refuses(t, dispatchlog.SlogJSONLine, receipt, []nearMiss{
		{"message beside msg", `"schema":`, `"message":"x","schema":`, "it has message", "github_native_cost_receipt", whole, nil},
		{"severity beside level", `"schema":`, `"severity":"INFO","schema":`, "it has severity", "github_native_cost_receipt", whole, nil},
		{"no time", `"time":"2026-12-18T17:50:18.451218418Z",`, ``, "no string time", "github_native_cost_receipt", whole, nil},
		{"a level that is no string", `"level":"INFO"`, `"level":4`, "no string level", "github_native_cost_receipt", whole, nil},
		{"its msg written twice", `"schema":`, `"msg":"x","schema":`, "names each member once", "", nil, whole},
	})
	for _, raw := range []string{receipt, lines(t, "json.stderr")[1]} {
		message, members, err := dispatchlog.JSONRecord(raw)
		if err != nil || message != "github_native_cost_receipt" || dispatchlog.MemberText(members["kind"]) != "open" {
			t.Errorf("the receipt envelope read as %q, %v, %v", message, members, err)
		}
		for _, key := range []string{"time", "level", "msg", "severity", "message"} {
			if _, found := members[key]; found {
				t.Errorf("the receipt attributes retain envelope member %s", key)
			}
		}
	}
}

type wantLine struct {
	level, message string
	fields         map[string]string
}

func TestServerLinesReadsTheFormItsReaderTakes(t *testing.T) {
	t.Parallel()
	text, slogJSON, cloud := capture(t, "text.stderr"), capture(t, "slog-json.stderr"), capture(t, "json.stderr")
	authenticated := map[string]string{"entry": "2", "address": "127.0.0.1", "user_agent": "curl/8.14.1", "path": "/api/v1/whoami"}
	textLines := []wantLine{
		{"WARNING", "dispatch: meaning search unavailable", map[string]string{
			"error": "embed: needs an AWS region: set AWS_REGION, or a region in the shared AWS config",
		}},
		{"INFO", "github_native_cost_receipt", map[string]string{
			"program": "dispatch", "kind": "open", "sequence": "1", "revision": "cce63f5f161438d541dcc055745477313dd96551",
		}},
		{"INFO", "dispatch: HNSW freeze inventory", map[string]string{
			"threshold": "150000000", "tables": `[{"table":"public.embeddings","age":861}]`,
		}},
		{"INFO", "dispatch: listening", map[string]string{
			"time": "2026-12-18T17:50:20.860Z", "addr": "127.0.0.1:17431", "since_start_ms": "40795",
		}},
		{"INFO", "dispatch: the keyword fill took its hold; this process fills the keyword table", map[string]string{
			"holder": "683a4878-57ce-4522-872a-8d3aa79cafa4",
		}},
		{"INFO", "dispatch: every live server process serves one build; announced it", map[string]string{
			"commit": "cce63f5f161438d541dcc055745477313dd96551", "processes": "1",
		}},
		{"INFO", "dispatch: request", map[string]string{
			"method": "GET", "path": "/api/v1/whoami", "caller": "", "host": "127.0.0.1:17431",
			"user_agent": "curl/8.14.1", "status": "200", "elapsed_ms": "0", "bytes": "123",
		}},
		{"WARNING", "dispatch: request authenticated with a previous shared agent token", authenticated},
	}
	slogLines := textLines[len(textLines)-2:]
	cloudLines := []wantLine{
		{"WARNING", "dispatch: meaning search unavailable", map[string]string{
			"error": "embed: needs an AWS region: set AWS_REGION, or a region in the shared AWS config",
		}},
		{"INFO", "github_native_cost_receipt", map[string]string{
			"program": "dispatch", "kind": "open", "sequence": "1", "revision": "89e20bed7009ba9b139d09096bce8d11ad9ab475",
		}},
		{"INFO", "dispatch: HNSW freeze inventory", map[string]string{
			"threshold": "150000000", "tables": `[{"table":"public.embeddings","age":868}]`,
		}},
		{"INFO", "dispatch: listening", map[string]string{
			"time": "2026-12-18T23:34:38.789902917Z", "addr": "127.0.0.1:17491", "since_start_ms": "10740",
		}},
		{"INFO", "dispatch embedqueue: coverage counts fill started", map[string]string{"timeout": "2m40s"}},
		{"INFO", "dispatch: the keyword fill took its hold; this process fills the keyword table", map[string]string{
			"holder": "c74d7443-3bb2-452c-b6bf-0d52b5bfee84",
		}},
		{"INFO", "dispatch: every live server process serves one build; announced it", map[string]string{
			"commit": "89e20bed7009ba9b139d09096bce8d11ad9ab475", "processes": "1",
		}},
		{"INFO", "dispatch embedqueue: coverage counts filled", map[string]string{"elapsed_ms": "22"}},
		{"INFO", "dispatch: request", map[string]string{
			"method": "GET", "path": "/api/v1/whoami", "caller": "", "host": "127.0.0.1:17491",
			"user_agent": "curl/8.14.1", "status": "200", "elapsed_ms": "0", "bytes": "123",
		}},
		{"WARNING", "dispatch: request authenticated with a previous shared agent token", authenticated},
	}
	cut := func(output string) string {
		body := strings.TrimSuffix(output, "\n")
		last := strings.LastIndexByte(body, '\n') + 1
		return body[:last+(len(body)-last)/2]
	}
	timed := func(stamp string) (string, []wantLine) {
		want := slices.Clone(cloudLines)
		want[3].fields = maps.Clone(want[3].fields)
		want[3].fields["time"] = stamp
		return strings.Replace(cloud, `"time":"2026-12-18T23:34:38.789902917Z"`, `"time":"`+stamp+`"`, 1), want
	}
	elsewhere, elsewhereLines := timed("2026-12-19T00:34:38.789902917+01:00")
	cloudUntimed, cloudUntimedLines := timed("2026-12-18 23:34:38")
	untimed := strings.Replace(slogJSON, `"time":"2026-12-18T17:50:21.814Z"`, `"time":"2026-12-18 17:50:21.814"`, 1)
	if untimed == slogJSON {
		t.Fatal("the captured slog JSON lines hold no time to write outside RFC 3339")
	}
	for _, row := range []struct {
		name   string
		read   func(string) []dispatchlog.Line
		output string
		want   []wantLine
	}{
		{"the entry reads no line of slog's text handler, nor the line in slog's JSON keys beside them", dispatchlog.ServerLines, text, nil},
		{"the entry reads no line of slog's JSON handler", dispatchlog.ServerLines, slogJSON, nil},
		{"the entry reads each line of logging.NewCloudHandler", dispatchlog.ServerLines, cloud, cloudLines},
		{"the entry reads a line in the Cloud form's keys whose time is in another zone", dispatchlog.ServerLines, elsewhere, elsewhereLines},
		{"the entry reads a line in the Cloud form's keys whose time is no RFC 3339 time", dispatchlog.ServerLines, cloudUntimed, cloudUntimedLines},
		{"the entry skips a last Cloud JSON line with no newline", dispatchlog.ServerLines, cut(cloud), cloudLines[:len(cloudLines)-1]},
		{"the either-form entry reads each line of slog's text handler and the line in slog's JSON keys", dispatchlog.ServerLinesEitherForm, text, textLines},
		{"the either-form entry reads each line of slog's JSON handler", dispatchlog.ServerLinesEitherForm, slogJSON, slogLines},
		{"the either-form entry reads each line of logging.NewCloudHandler", dispatchlog.ServerLinesEitherForm, cloud, cloudLines},
		{"the either-form entry reads a line in slog's JSON keys whose time is no RFC 3339 time", dispatchlog.ServerLinesEitherForm, untimed, slogLines},
		{"the either-form entry skips a last text line with no newline", dispatchlog.ServerLinesEitherForm, cut(text), textLines[:len(textLines)-1]},
		{"the either-form entry skips a last slog JSON line with no newline", dispatchlog.ServerLinesEitherForm, cut(slogJSON), slogLines[:len(slogLines)-1]},
		{"the either-form entry skips a last Cloud JSON line with no newline", dispatchlog.ServerLinesEitherForm, cut(cloud), cloudLines[:len(cloudLines)-1]},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := row.read(row.output)
			if len(got) != len(row.want) {
				t.Fatalf("read %d lines, want %d: %q", len(got), len(row.want), messages(got))
			}
			for i, want := range row.want {
				line := got[i]
				if line.Level != want.level || line.Message != want.message {
					t.Errorf("line %d is %s %q, want %s %q", i, line.Level, line.Message, want.level, want.message)
				}
				if !strings.Contains(row.output, line.Raw+"\n") {
					t.Errorf("line %d's Raw %q is no whole line of the output", i, line.Raw)
				}
				for name, value := range want.fields {
					if got, found := line.Field(name); !found || got != value {
						t.Errorf("line %d (%q) has %s %q (found %t), want %q", i, line.Message, name, got, found, value)
					}
				}
			}
		})
	}
}

func TestServerLinesPassesOverALineThatNamesAMemberTwice(t *testing.T) {
	t.Parallel()
	cloud, cloudWarning := lines(t, "json.stderr")[3], lines(t, "json.stderr")[9]
	text, slogJSON := lines(t, "text.stderr")[3], lines(t, "slog-json.stderr")[1]
	type reader = func(string) []dispatchlog.Line
	either := []reader{dispatchlog.ServerLinesEitherForm}
	both := []reader{dispatchlog.ServerLines, dispatchlog.ServerLinesEitherForm}
	for _, row := range []struct {
		name, line, old, new string
		readers              []reader
	}{
		{"message", cloud, `"addr":`, `"message":"127.0.0.1:17491","addr":`, both},
		{"addr", cloud, `"since_start_ms":`, `"addr":"127.0.0.2:17491","since_start_ms":`, both},
		{"entry", cloudWarning, `"path":`, `"entry":3,"path":`, both},
		{"msg", text, ` addr=`, ` msg=127.0.0.1:17431 addr=`, either},
		{"text addr", text, ` since_start_ms=`, ` addr=127.0.0.2:17431 since_start_ms=`, either},
		{"slog msg", slogJSON, `"entry":`, `"msg":"127.0.0.1","entry":`, either},
		{"slog entry", slogJSON, `"path":`, `"entry":3,"path":`, either},
	} {
		twice := strings.Replace(row.line, row.old, row.new, 1)
		if twice == row.line {
			t.Fatalf("the captured line holds no member to write twice for %s", row.name)
		}
		for _, read := range row.readers {
			if got := read(row.line + "\n"); len(got) != 1 {
				t.Errorf("the captured line, which names %s once, reads as %+v: %s", row.name, got, row.line)
			}
			if got := read(twice + "\n"); len(got) != 0 {
				t.Errorf("the line that names %s twice reads as %+v: %s", row.name, got, twice)
			}
		}
	}
}

func TestWithoutServerLinesAndEmbeddedServerLinesFindEachFormInAnotherWritersLine(t *testing.T) {
	t.Parallel()
	text, slogJSON, cloud := lines(t, "text.stderr")[3], lines(t, "slog-json.stderr")[1], lines(t, "json.stderr")[3]
	trace := "gc 52 @0.554s 28%: 0.18+6.1+0.004 ms clock, 0.56+0/9.1/0+0.013 ms cpu, 10->10->%s9 MB, 10 MB goal, 0 MB stacks, 0 MB globals, 3 P\n"
	inside := func(logged string) string { return strings.Replace(trace, "%s", logged, 1) }
	whole := inside("")
	for _, row := range []struct {
		what, text, want string
		embedded         []string
	}{
		{"slog's text line inside a collection's line", inside(text + "\n"), whole, []string{text}},
		{"slog's JSON line inside a collection's line", inside(slogJSON + "\n"), whole, []string{slogJSON}},
		{"the Cloud form's line inside a collection's line", inside(cloud + "\n"), whole, []string{cloud}},
		{"a line of each form between two lines", whole + text + "\n" + slogJSON + "\n" + cloud + "\n" + whole, whole + whole, []string{text, slogJSON, cloud}},
		{"slog's text line with a word that is no field after it", inside(text + " x\n"), inside(text + " x\n"), nil},
		{"slog's JSON line with text after its object", inside(slogJSON + " x\n"), inside(slogJSON + " x\n"), nil},
		{"the Cloud form's line with text after its object", inside(cloud + " x\n"), inside(cloud + " x\n"), nil},
		{"a last text line with no newline", whole + text, whole + text, nil},
		{"a last Cloud line with no newline", whole + cloud, whole + cloud, nil},
	} {
		if got := dispatchlog.WithoutServerLines(row.text); got != row.want {
			t.Errorf("%s: WithoutServerLines gives\n%q, want\n%q", row.what, got, row.want)
		}
		var raws []string
		for _, line := range dispatchlog.EmbeddedServerLines(row.text) {
			raws = append(raws, line.Raw)
		}
		if !slices.Equal(raws, row.embedded) {
			t.Errorf("%s: EmbeddedServerLines reads\n%q, want\n%q", row.what, raws, row.embedded)
		}
	}
}

func TestTheRawReadersFindAValueInADamagedLine(t *testing.T) {
	t.Parallel()
	text := `time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} status=101`
	cloud := `{"time":"2026-12-18T23:34:38.894189908Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"/ws/doc/{room}","status":101}`
	slogJSON := `{"time":"2026-12-18T17:50:21.603Z","level":"INFO","msg":"dispatch: request","method":"GET","route":"/ws/doc/{room}","status":101}`
	const partial = "gc 52 @0.554s 28%: 0.18+6.1"
	frontLost := func(line string) string { return line[strings.Index(line, "INFO")+2:] }
	note := `{"time":"2026-12-18T23:34:38Z","severity":"INFO","message":"dispatch: note",`

	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"text cut before level", strings.TrimPrefix(text, "time=2026-12-18T17:50:21.603Z "), true},
		{"text cut before msg", strings.TrimPrefix(text, "time=2026-12-18T17:50:21.603Z level=INFO "), true},
		{"text unterminated quote before msg", strings.Replace(text, "level=INFO", `level="INFO`, 1), true},
		{"text msg runs into next field", strings.Replace(text, `request" `, `request"x `, 1), true},
		{"cloud JSON cut at end", cloud[:strings.Index(cloud, `,"status"`)], true},
		{"cloud JSON duplicate message", strings.Replace(cloud, `"method":`, `"message":"dispatch: request","method":`, 1), true},
		{"slog JSON cut at end", slogJSON[:strings.Index(slogJSON, `,"status"`)], true},
		{"slog JSON spaced colon", strings.Replace(slogJSON, `"msg":"dispatch: request"`, `"msg": "dispatch: request"`, 1), true},
		{"cloud JSON that lost its front", frontLost(cloud), true},
		{"cloud JSON behind another writer's partial line", partial + cloud, true},
		{"text behind another writer's partial JSON line", note[:40] + text, true},
		{"another writer's line that mentions the message", `curl: (22) "dispatch: request" failed`, false},
		{"cloud JSON that lost its front, prefix-sharing message", frontLost(strings.Replace(cloud, `dispatch: request"`, `dispatch: request authenticated with a previous shared agent token"`, 1)), false},
		{"cloud JSON that lost its front, escaped message inside string", frontLost(note + `"detail":"\"message\":\"dispatch: request\""}`), false},
		{"text prefix-sharing message", `level=WARN msg="dispatch: request authenticated with a previous shared agent token" entry=2`, false},
		{"cloud JSON prefix-sharing message", `{"time":"2026-12-18T23:34:38Z","severity":"WARNING","message":"dispatch: request authenticated with a previous shared agent token"`, false},
		{"slog JSON prefix-sharing message", `{"time":"2026-12-18T23:34:38Z","level":"WARN","msg":"dispatch: request authenticated with a previous shared agent token"`, false},
		{"text mention in another field", `time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: note" detail="dispatch: request"`, false},
		{"JSON escaped message inside string", `{"time":"2026-12-18T23:34:38Z","severity":"INFO","message":"dispatch: note","detail":"\"message\":\"dispatch: request\""}`, false},
	} {
		if got := dispatchlog.HasRawMessage(tc.raw, "dispatch: request"); got != tc.want {
			t.Errorf("%s: HasRawMessage = %t, want %t: %s", tc.name, got, tc.want, tc.raw)
		}
	}

	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"text bare route cut at start", strings.TrimPrefix(text, "time=2026-12-18T17:50:21.603Z "), true},
		{"text quoted route", strings.Replace(text, `route=/ws/doc/{room}`, `route="/ws/doc/{room}"`, 1), true},
		{"text field behind a value that ends in a colon", `time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: note:" route=/ws/doc/{room}`, true},
		{"text field behind a value that ends in an equals sign", `time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: note=" route=/ws/doc/{room}`, true},
		{"text field behind a value that ends in a brace", `time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: note {" route=/ws/doc/{room}`, true},
		{"text field behind a value that ends in a quoted name and a colon", `time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: \"note\":" route=/ws/doc/{room}`, true},
		{"text field inside a value that ends in a colon", `time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: note" detail="about route=/ws/doc/{room} :"`, false},
		{"text field inside a value behind one that ends in a colon", `time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: note:" detail="about route=/ws/doc/{room} today"`, false},
		{"text unterminated quote before route", strings.Replace(text, "level=INFO", `level="INFO`, 1), true},
		{"cloud JSON damage before route", strings.Replace(cloud, `"method":"GET",`, `"method":"GET" `, 1), true},
		{"cloud JSON unterminated string before route", strings.Replace(cloud, `"method":"GET",`, `"method":"GET,`, 1), true},
		{"cloud JSON cut at end", cloud[:strings.Index(cloud, `,"status"`)], true},
		{"slog JSON cut at end", slogJSON[:strings.Index(slogJSON, `,"status"`)], true},
		{"cloud JSON that lost its front", frontLost(cloud), true},
		{"cloud JSON behind another writer's partial line", partial + cloud, true},
		{"text cut at end with a Cloud line behind it", strings.TrimSuffix(text, "tus=101") + note + `"detail":""}`, true},
		{"text field inside a JSON string", note + `"detail":"about route=/ws/doc/{room} today"}`, false},
		{"text field inside a JSON string that the cut left open", note + `"detail":"about route=/ws/doc/{room} to`, false},
		{"text field inside another text value", `time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: note" detail="about route=/ws/doc/{room} today" status=101`, false},
		{"text different key suffix", strings.Replace(text, `route=/ws/doc/{room}`, `other_route=/ws/doc/{room}`, 1), false},
		{"text longer route", strings.Replace(text, `route=/ws/doc/{room}`, `route=/ws/doc/{room}/extra`, 1), false},
		{"text mention in detail", `time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: note" detail="about /ws/doc/{room}"`, false},
		{"JSON mention in detail", `{"time":"2026-12-18T23:34:38Z","severity":"INFO","message":"dispatch: note","detail":"about /ws/doc/{room}"}`, false},
		{"JSON escaped route inside string", `{"time":"2026-12-18T23:34:38Z","severity":"INFO","message":"dispatch: note","detail":"\"route\":\"/ws/doc/{room}\""}`, false},
	} {
		if got, found := dispatchlog.RawField(tc.raw, "route"); (found && got == "/ws/doc/{room}") != tc.want {
			t.Errorf("%s: RawField = %q, %t, want the route %t: %s", tc.name, got, found, tc.want, tc.raw)
		}
	}

	const absent = "no value"
	for _, tc := range []struct {
		name, raw, key, want string
	}{
		{"cloud JSON cut at end", cloud[:strings.Index(cloud, `,"status"`)], "time", "2026-12-18T23:34:38.894189908Z"},
		{"cloud JSON that lost its front, a number", frontLost(cloud), "status", "101"},
		{"cloud JSON that lost its front, a truth value", frontLost(strings.Replace(cloud, `"status":101`, `"aborted":true`, 1)), "aborted", "true"},
		{"cloud JSON behind another writer's partial line", partial + cloud, "time", "2026-12-18T23:34:38.894189908Z"},
		{"cloud JSON with a text field inside a string before it", frontLost(strings.Replace(cloud, `"method":"GET"`, `"method":"a status=5 b"`, 1)), "status", "101"},
		{"text bare value", strings.Replace(text, "level=INFO", `level="INFO`, 1), "status", "101"},
		{"text quoted value", strings.TrimPrefix(text, "time="), "msg", "dispatch: request"},
		{"cloud JSON that lost the member", frontLost(cloud), "time", absent},
		{"cloud JSON behind another writer's line, each with the member", note + `"roles":` + cloud, "time", absent},
		{"cloud JSON cut inside the string", cloud[:len(`{"time":"2026-12-18T23:34`)], "time", absent},
		{"cloud JSON cut inside the number", strings.TrimSuffix(cloud, "1}"), "status", absent},
		{"text field inside a JSON string", frontLost(note + `"detail":"at time=2026-12-18T17:50:21.603Z today"}`), "time", absent},
		{"JSON escaped member inside string", frontLost(note + `"detail":"\"time\":\"2026-12-18T17:50:21.603Z\""}`), "time", absent},
	} {
		got, found := dispatchlog.RawField(tc.raw, tc.key)
		if !found {
			got = absent
		}
		if got != tc.want {
			t.Errorf("%s: RawField reads %s as %q, want %q: %s", tc.name, tc.key, got, tc.want, tc.raw)
		}
	}
}

func messages(lines []dispatchlog.Line) []string {
	var messages []string
	for _, line := range lines {
		messages = append(messages, line.Message)
	}
	return messages
}
