package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"
)

const recordedTestCommit = "0123456789abcdef0123456789abcdef01234567"

func recordedTestTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func recordedWriteFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func recordedFakeBuild(t *testing.T, mainPath, module, revision, modified string) {
	t.Helper()
	old := recordedBuildInfo
	recordedBuildInfo = func(string) (*debug.BuildInfo, error) {
		return &debug.BuildInfo{Path: mainPath, Main: debug.Module{Path: module}, Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: revision}, {Key: "vcs.modified", Value: modified},
		}}, nil
	}
	t.Cleanup(func() { recordedBuildInfo = old })
}

var recordedTestKinds = []recordedKind{
	{Key: "lost", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"envoy nats disconnected"}, Fields: []string{"name:first"}, Code: "msg"},
	{Key: "refused", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"listener publish"}, Where: map[string]string{"status": "503"}, Fields: []string{"route"}, Code: "msg"},
	{Key: "reconnected", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"envoy nats reconnected"}, Code: "msg"},
	{Key: "health-503", Phases: []string{recordedStop}, Source: "driver", Program: "packages/envoy/cmd/listener", Probes: []string{"listener /healthz"}, Where: map[string]string{"kind": "health", "status": "503"}, Code: "answer:error",
		Name: "answered 503", Words: "503 {times} ({tally:body.error})"},
	{Key: "health-back", Phases: []string{recordedBack}, Source: "driver", Program: "packages/envoy/cmd/listener", Probes: []string{"listener /healthz"}, Where: map[string]string{"kind": "health"}, Code: "answer:status",
		Name: "answered again", Words: "{tally:status}"},
	{Key: "left", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"kv watcher's consumer was left"}, Fields: []string{"bucket"}, Code: "const: watcher's consumer was left"},
	{Key: "published", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"github published"}, Code: "msg"},
	{Key: "wake", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"legion wake report published"}, Code: "msg"},
}

var recordedTestGaps = []recordedGap{
	{What: "the broker", Find: "started", Contains: "fake-broker.ts", Why: "stand-in"},
	{What: "webhooks", Find: "driver", Field: "what", Contains: "webhook", Why: "driver"},
	{What: "clean stop", Find: "nats", Contains: "Initiating Shutdown...", Why: "clean"},
	{What: "store kept", Find: "nats", Contains: "Restored ", Why: "store"},
	{What: "not run", Find: "record", Field: "g_x", Why: "Not run."},
}

type recordedFixture struct {
	root string
	run  string
	opts recordedOptions
}

func recordedNewFixture(t *testing.T) recordedFixture {
	t.Helper()
	root, run := t.TempDir(), t.TempDir()
	ext := t.TempDir()
	recordedWriteFiles(t, ext, map[string]string{
		"go.mod": "module example.org/ext\n\ngo 1.27.3\n",
		"say.go": "package ext\n\nfunc Say() { println(\"envoy nats disconnected\") }\n",
	})
	recordedWriteFiles(t, root, map[string]string{
		"packages/envoy/go.mod": "module example.org/rec\n\ngo 1.27.3\n\nrequire example.org/ext v0.0.0\n\nreplace example.org/ext => " + filepath.ToSlash(ext) + "\n",
		"packages/envoy/cmd/listener/ext.go": `package main

import "example.org/ext"

func init() { ext.Say() }
`,
		"packages/envoy/cmd/listener/main.go": `package main

import (
	"log"
	"log/slog"

	"example.org/rec/internal/bus"
)

func main() {
	slog.Info("listener publish", "status", 503)
	slog.Info(bus.ReadyLine)
	log.Printf("github published delivery=%q", "d1")
	bus.Lost()
	bus.Left("kv")
	bus.Wake()
	_ = bus.Gate
}
`,
		"packages/envoy/internal/bus/bus.go": `package bus

func hand(level, msg string) { println(level, msg) }

// Lost reports a lost connection through a wrapper.
func Lost() { hand("INFO", "envoy nats disconnected") }

var Gate = map[string]int{"nats unavailable": 503}

// ReadyLine is logged through a variable.
var ReadyLine = "envoy nats reconnected"

// Left joins its message from a name and a constant.
func Left(name string) { println(name + " watcher's consumer was left") }

// Wake assigns its message before it logs it.
func Wake() {
	msg := "legion wake report published"
	println(msg)
}
`,
		"packages/envoy/internal/bus/bus_test.go": `package bus

import "testing"

func TestHand(t *testing.T) { hand("INFO", "listener publish") }
`,
		"packages/envoy/internal/unlinked/unlinked.go": `package unlinked

func Say() { println("envoy nats disconnected") }
`,
		"packages/envoy/cmd/listener/health.go": `package main

type healthBody struct {
	Status string ` + "`json:\"status\"`" + `
	Error  string ` + "`json:\"error,omitempty\"`" + `
}

func answers() []any {
	return []any{
		healthBody{Status: "serving"},
		map[string]string{"error": "nats unavailable"},
	}
}

// An unexported field is never written to JSON, whatever its name.
func decoy() any {
	type inner struct{ status string }
	return inner{status: "serving"}
}
`,
		"packages/envoy/internal/bus/duties.go": `package bus

var duties = []struct{ name string }{{name: "envoy nats disconnected"}}

var dutyName = "envoy nats disconnected"
`,
	})
	recordedWriteFiles(t, run, map[string]string{
		"logs/nats.log": `[100] 2026/12/31 04:30:00.000000 [INF] Starting nats-server
[100] 2026/12/31 04:30:00.100000 [INF] Server is ready
[100] 2026/12/31 04:37:55.668372 [INF] Initiating Shutdown...
[100] 2026/12/31 04:37:55.670000 [TRC] 127.0.0.1:5 - cid:9 - <<- [PING]
[200] 2026/12/31 04:49:58.696634 [INF] Starting nats-server
[200] 2026/12/31 04:49:58.700000 [INF]   Restored 1 messages for stream '$G > S'
[200] 2026/12/31 04:49:58.735567 [INF] Server is ready
[200] 2026/12/31 04:59:10.000000 [INF] Initiating Shutdown...
`,
		"logs/listener.log": `{"time":"2026-12-31T04:33:23.1Z","level":"INFO","msg":"starting","revision":"` + recordedTestCommit + `"}
{"time":"2026-12-31T04:35:00Z","level":"INFO","msg":"listener publish","status":200}
2026/12/31 04:37:55 INFO envoy nats disconnected name="envoy-listener host-a legion@x" error=EOF
{"time":"2026-12-31T04:38:00Z","level":"WARN","msg":"listener publish","status":503,"route":"/v1/messages/publish"}
{"time":"2026-12-31T04:38:01Z","level":"INFO","msg":"listener publish","status":200}
{"time":"2026-12-31T04:38:40Z","level":"WARN","msg":"kv watcher's consumer was left","bucket":"b1"}
{"time":"2026-12-31T04:50:00Z","level":"INFO","msg":"envoy nats reconnected","name":"envoy-listener host-a"}
2026/12/31 04:50:05 github published delivery="d1" event=workflow_run
{"time":"2026-12-31T04:50:20Z","level":"INFO","msg":"legion wake report published","kind":"listener_ready"}
{"time":"2026-12-31T04:59:07.2Z","level":"INFO","msg":"received signal, shutting down"}
{"time":"2026-12-31T04:59:08Z","level":"INFO","msg":"envoy nats disconnected","name":"envoy-listener host-a"}
`,
		"logs/driver.jsonl": `{"t":"2026-12-31T04:38:10.000Z","kind":"health","probe":"listener /healthz","status":503,"body":"{\"error\":\"nats unavailable\",\"status\":\"unhealthy\"}\n"}
{"t":"2026-12-31T04:38:20.000Z","kind":"inject","what":"webhook","status":202}
{"t":"2026-12-31T04:50:10.000Z","kind":"health","probe":"listener /healthz","status":200,"body":"{\"status\":\"serving\",\"consumers\":{\"a\":1,\"b"}
`,
		"logs/ws_live.jsonl": "{}\n",
		"run/started.txt": "111 2026-12-31T04:33:23Z " + filepath.Join(run, "bin", "listener") + "\n" +
			"222 2026-12-31T04:33:12Z bun --no-install packages/x/fake-broker.ts\n",
		"record.json": `{"pin":"0123456789ab","T0":{"utc":"2026-12-31T04:37:55.668372Z"},"nats_back":{"utc":"2026-12-31T04:49:58.735567Z"},"g_x":"not run (time)"}`,
	})
	recordedFakeBuild(t, "example.org/rec/cmd/listener", "example.org/rec", recordedTestCommit, "false")
	return recordedFixture{root: root, run: run, opts: recordedOptions{
		Run: run, Processes: []string{"logs/listener.log=bin/listener"}, NATS: "logs/nats.log", Driver: "logs/driver.jsonl",
		Started: "run/started.txt", Record: "record.json", By: "a test", Out: "recorded.lines.json", Version: "test",
		Kinds: recordedTestKinds, Gaps: recordedTestGaps, EndMsgs: []string{"received signal, shutting down"},
	}}
}

func recordedLineByKey(t *testing.T, doc recordedDoc, key string) recordedLine {
	t.Helper()
	for _, l := range doc.Lines {
		if l.Recorded.Event == key {
			return l
		}
	}
	t.Fatalf("no line of kind %s in %+v", key, doc.Lines)
	return recordedLine{}
}

func TestRecordedEnd(t *testing.T) {
	back := recordedTestTime(t, "2026-12-31T04:49:58.735567Z")
	at := func(file string, line int, d time.Duration, msg string) recordedEntry {
		return recordedEntry{File: file, Line: line, Time: back.Add(d), Msg: msg}
	}
	msgs := []string{"received signal, shutting down"}
	procs := []recordedProc{
		{Entries: []recordedEntry{at("a", 1, -2*time.Minute, msgs[0]), at("a", 2, 9*time.Minute, msgs[0])}},
		{Entries: []recordedEntry{at("b", 1, time.Minute, "other"), at("b", 2, 8*time.Minute, msgs[0]), at("b", 3, 10*time.Minute, msgs[0])}},
	}
	end, err := recordedEnd(procs, back, msgs)
	if err != nil || recordedEvidence(end) != "b:2" {
		t.Fatalf("end = %s, %v", recordedEvidence(end), err)
	}
	if _, err := recordedEnd(procs[:1], back.Add(10*time.Minute), msgs); err == nil {
		t.Fatal("a run with no end after NATS came back was accepted")
	}
}

func TestRecordedEndToEnd(t *testing.T) {
	f := recordedNewFixture(t)
	doc, err := recordedBuild(f.opts, f.root, recordedTestCommit)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range doc.Lines {
		ids = append(ids, l.ID)
	}
	want := []string{
		"recorded:nats-stop|prog:packages/envoy/cmd/listener|listener.log|stop|lost",
		"recorded:nats-stop|prog:packages/envoy/cmd/listener|listener.log|stop|refused",
		"recorded:nats-stop|prog:packages/envoy/cmd/listener|listener.log|stop|health-503",
		"recorded:nats-stop|prog:packages/envoy/cmd/listener|listener.log|stop|left",
		"recorded:nats-stop|prog:packages/envoy/cmd/listener|listener.log|back|reconnected",
		"recorded:nats-stop|prog:packages/envoy/cmd/listener|listener.log|back|health-back",
		"recorded:nats-stop|prog:packages/envoy/cmd/listener|listener.log|back|published",
		"recorded:nats-stop|prog:packages/envoy/cmd/listener|listener.log|back|wake",
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("line ids:\n%s\nwant\n%s", strings.Join(ids, "\n"), strings.Join(want, "\n"))
	}

	lost := recordedLineByKey(t, doc, "lost")
	if lost.Words != `logged 1 line "envoy nats disconnected" (error "EOF"; name (first word) "envoy-listener"), between T-0.7 s and T+0.3 s. The log gives these times to the whole second.` || lost.Recorded.Count != 1 || !slices.Equal(lost.Recorded.Evidence, []string{"logs/listener.log:3"}) {
		t.Fatalf("lost line: %q %+v", lost.Words, lost.Recorded)
	}
	if lost.From != "thing:nats" || lost.StandIn != nil || lost.To != "prog:packages/envoy/cmd/listener" || lost.Name != `NATS stopped: "envoy nats disconnected"` || lost.Group.Key != "recorded:nats-stop|stop" {
		t.Fatalf("lost line ends: %+v", lost)
	}
	if len(lost.Ends.From) != 1 || lost.Ends.From[0].Artifact != "logs/nats.log" || lost.Ends.From[0].Line != 3 {
		t.Fatalf("lost line's NATS end: %+v", lost.Ends.From)
	}
	if len(lost.Ends.To) != 1 || lost.Ends.To[0].File != "packages/envoy/internal/bus/bus.go" || lost.Ends.To[0].Line != 6 || lost.Ends.To[0].Symbol != "bus.Lost: argument of bus.hand" {
		t.Fatalf("lost line's code end: %+v", lost.Ends.To)
	}
	if len(lost.Sources) != 1 || lost.Sources[0].Evidence != "logs/listener.log:3" || lost.Sources[0].Run != "nats-stop@2026-12-31T04:37:55.668372Z" || lost.Sources[0].Kind != "recorded" {
		t.Fatalf("lost line's sources: %+v", lost.Sources)
	}

	refused := recordedLineByKey(t, doc, "refused")
	if refused.Words != `logged 1 line "listener publish" (status 503; route "/v1/messages/publish"), at T+4.3 s` {
		t.Fatalf("refused words: %q", refused.Words)
	}
	if len(refused.Ends.To) != 1 || refused.Ends.To[0].File != "packages/envoy/cmd/listener/main.go" || refused.Ends.To[0].Line != 11 {
		t.Fatalf("refused code end: %+v", refused.Ends.To)
	}
	for _, c := range []struct{ key, file, symbol string }{
		{"left", "packages/envoy/internal/bus/bus.go:14", "bus.Left: argument of println (joined from parts)"},
		{"wake", "packages/envoy/internal/bus/bus.go:19", "bus.Wake: argument of println: msg, set to the message at packages/envoy/internal/bus/bus.go:18"},
		{"reconnected", "packages/envoy/cmd/listener/main.go:12", "main.main: argument of slog.Info: bus.ReadyLine, set to the message at packages/envoy/internal/bus/bus.go:11"},
		{"published", "packages/envoy/cmd/listener/main.go:13", "main.main: argument of log.Printf"},
	} {
		l := recordedLineByKey(t, doc, c.key)
		if len(l.Ends.To) != 1 || fmt.Sprintf("%s:%d", l.Ends.To[0].File, l.Ends.To[0].Line) != c.file || l.Ends.To[0].Symbol != c.symbol {
			t.Fatalf("%s code end: %+v", c.key, l.Ends.To)
		}
	}
	if l := recordedLineByKey(t, doc, "published"); l.Words != `logged 1 line "github published", between T+729.3 s and T+730.3 s. The log gives these times to the whole second.` {
		t.Fatalf("published words: %q", l.Words)
	}

	h := recordedLineByKey(t, doc, "health-503")
	if h.Words != "503 once (nats unavailable ×1)" || !slices.Equal(h.Recorded.Evidence, []string{"logs/driver.jsonl:1"}) || len(h.Sources) != 1 || h.Sources[0].Evidence != "logs/driver.jsonl:1" {
		t.Fatalf("health-503: %q %+v %+v", h.Words, h.Recorded, h.Sources)
	}
	if h.From != "thing:nats" || h.StandIn != nil || !slices.Equal(h.Ends.From, lost.Ends.From) {
		t.Fatalf("health-503 from end: %s %v %+v", h.From, h.StandIn, h.Ends.From)
	}
	if len(h.Ends.To) != 1 || h.Ends.To[0].File != "packages/envoy/cmd/listener/health.go" || h.Ends.To[0].Line != 11 || !strings.Contains(h.Ends.To[0].Symbol, `writes the answer's "error" member`) {
		t.Fatalf("health-503 code end: %+v", h.Ends.To)
	}
	back := recordedLineByKey(t, doc, "health-back")
	reconnected := recordedLineByKey(t, doc, "reconnected")
	if back.Words != "200 ×1" || len(back.Ends.To) != 1 || back.Ends.To[0].File != "packages/envoy/cmd/listener/health.go" || back.Ends.To[0].Line != 10 || back.From != "thing:nats" || back.StandIn != nil || !slices.Equal(back.Ends.From, reconnected.Ends.From) {
		t.Fatalf("health-back: %q %s %+v %+v", back.Words, back.From, back.Ends.From, back.Ends.To)
	}

	p := doc.Run.Processes[0]
	if p.Program != "prog:packages/envoy/cmd/listener" || p.Started != "run/started.txt:1 (pid 111, T-272.7 s)" || p.CommitIn != "logs/listener.log:1" {
		t.Fatalf("process: %+v", p)
	}
	if !slices.Equal(p.NotDrawn, []recordedTally{{Phase: recordedStop, Message: "listener publish", Count: 1, First: "logs/listener.log:5"}}) {
		t.Fatalf("not drawn: %+v", p.NotDrawn)
	}
	if !slices.Equal(doc.Run.Driver, []recordedTally{{Phase: recordedStop, Message: "driver line of kind inject, webhook", Count: 1, First: "logs/driver.jsonl:2"}}) {
		t.Fatalf("driver not drawn: %+v", doc.Run.Driver)
	}
	if doc.Run.Back.S != 723.067 || doc.Run.End.Evidence != "logs/listener.log:10" {
		t.Fatalf("marks: %+v %+v", doc.Run.Back, doc.Run.End)
	}
	var ev []string
	for _, u := range doc.Unresolved {
		ev = append(ev, u.What+"="+u.Evidence)
	}
	wantEv := []string{"the broker=run/started.txt:2", "webhooks=logs/driver.jsonl:2", "clean stop=logs/nats.log:3", "store kept=logs/nats.log:6", "not run=record.json, key g_x"}
	if !slices.Equal(ev, wantEv) {
		t.Fatalf("unresolved: %v", ev)
	}

	out := filepath.Join(t.TempDir(), "recorded.lines.json")
	if err := recordedWrite(out, doc, []string{f.run, f.root, "host-a"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var back2 map[string]any
	if err := json.Unmarshal(data, &back2); err != nil || back2["format"] != "legion-recorded/1" {
		t.Fatalf("written document: %v %v", err, back2["format"])
	}
}

func TestRecordedParseLineForms(t *testing.T) {
	for _, c := range []struct {
		text, msg string
		fields    map[string]string
		precision time.Duration
	}{
		{`{"time":"2026-12-31T04:37:55.5Z","msg":"a b","n":3}`, "a b", map[string]string{"n": "3"}, 0},
		{`{"time":"2026-12-31T04:37:55.5Z","message":"from message"}`, "from message", nil, 0},
		{`time=2026-12-31T04:37:55.500Z level=INFO msg="envoy nats connected" name="dispatch legion@x" server="1 of 1"`, "envoy nats connected", map[string]string{"name": "dispatch legion@x", "server": "1 of 1", "level": "INFO"}, 0},
		{`2026/12/31 04:37:55 INFO envoy nats disconnected name="a b" error=EOF`, "envoy nats disconnected", map[string]string{"name": "a b", "error": "EOF", "level": "INFO"}, time.Second},
		{`2026/12/31 04:37:55 github publish failed: post: x=1 is not y`, "github publish failed: post: x=1 is not y", nil, time.Second},
		{`2026/12/31 04:37:55 WARN done a=1`, "done", map[string]string{"a": "1"}, time.Second},
	} {
		e, err := recordedParseLine(c.text)
		if err != nil {
			t.Fatalf("%s: %v", c.text, err)
		}
		if e.Msg != c.msg || e.Precision != c.precision {
			t.Fatalf("%s: msg %q precision %s", c.text, e.Msg, e.Precision)
		}
		for k, v := range c.fields {
			if got, _ := e.field(k); got != v {
				t.Fatalf("%s: field %s = %q, want %q", c.text, k, got, v)
			}
		}
	}
	if _, err := recordedParseLine("not a log line"); err == nil {
		t.Fatal("an unreadable line was accepted")
	}
}

func TestRecordedReadLogRefusesLocalTimes(t *testing.T) {
	dir := t.TempDir()
	recordedWriteFiles(t, dir, map[string]string{"a.log": `{"time":"2026-12-31T04:37:56.5Z","msg":"x"}
2026/12/31 03:37:57 INFO local time
`})
	if _, err := recordedReadLog(filepath.Join(dir, "a.log"), "a.log"); err == nil || !strings.Contains(err.Error(), "zone is not UTC") {
		t.Fatalf("err = %v", err)
	}
}

func TestRecordedDriverReadsCutBodies(t *testing.T) {
	dir := t.TempDir()
	recordedWriteFiles(t, dir, map[string]string{"d.jsonl": `{"t":"2026-12-31T04:38:10Z","body":"{\"ok\":true,\"nats\":false,\"github\":{\"a\":\"b"}` + "\n"})
	es, err := recordedReadDriver(filepath.Join(dir, "d.jsonl"), "d.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := es[0].field("body.nats"); v != "false" {
		t.Fatalf("body.nats = %q", v)
	}
	if v, _ := es[0].field("body.cut"); v != "true" {
		t.Fatalf("body.cut = %q", v)
	}
	if _, ok := es[0].Fields["body.github"]; ok {
		t.Fatal("a member cut short was read")
	}
}

func TestRecordedNATSMarks(t *testing.T) {
	parse := func(text string) []recordedNATSLine {
		var out []recordedNATSLine
		for i, l := range strings.Split(strings.TrimSpace(text), "\n") {
			n, ok, err := recordedParseNATSLine(l)
			if err != nil || !ok {
				t.Fatalf("%q: %v", l, err)
			}
			n.Line = i + 1
			out = append(out, n)
		}
		return out
	}
	t0, back, err := recordedNATSMarks(parse(`[1] 2026/12/31 04:00:00.000000 [INF] Server is ready
[1] 2026/12/31 04:37:55.668372 [INF] Initiating Shutdown...
[2] 2026/12/31 04:49:58.000000 [INF] Starting nats-server
[1] 2026/12/31 04:49:58.100000 [INF] Server is ready
[2] 2026/12/31 04:49:58.735567 [INF] Server is ready
[2] 2026/12/31 04:59:00.000000 [INF] Initiating Shutdown...`))
	if err != nil || t0.Line != 2 || back.Line != 5 {
		t.Fatalf("t0 %d back %d err %v", t0.Line, back.Line, err)
	}
	if _, _, err := recordedNATSMarks(parse(`[1] 2026/12/31 04:59:00.000000 [INF] Initiating Shutdown...`)); err == nil {
		t.Fatal("a shutdown with no restart was taken as the stop")
	}
}

func TestRecordedPhaseOf(t *testing.T) {
	t0 := recordedTestTime(t, "2026-12-31T04:37:55.668372Z")
	back := recordedTestTime(t, "2026-12-31T04:49:58.735567Z")
	end := recordedTestTime(t, "2026-12-31T04:59:07.2Z")
	for _, c := range []struct {
		at        string
		precision time.Duration
		want      string
		bad       bool
	}{
		{"2026-12-31T04:37:55.617Z", 0, recordedStop, false},
		{"2026-12-31T04:37:54.1Z", 0, "", false},
		{"2026-12-31T04:37:54Z", time.Second, recordedStop, false},
		{"2026-12-31T04:49:58Z", time.Second, "", true},
		{"2026-12-31T04:49:58.735567Z", 0, recordedBack, false},
		{"2026-12-31T04:59:07.2Z", 0, "", false},
	} {
		got, err := recordedPhaseOf(recordedTestTime(t, c.at), c.precision, t0, back, end)
		if (err != nil) != c.bad || got != c.want {
			t.Fatalf("%s: %q %v", c.at, got, err)
		}
	}
}

func TestRecordedCheckRecord(t *testing.T) {
	t0 := recordedTestTime(t, "2026-12-31T04:37:55.668372Z")
	back := recordedTestTime(t, "2026-12-31T04:49:58.735567Z")
	good := map[string]any{"pin": "0123456789ab", "T0": map[string]any{"utc": "2026-12-31T04:37:55.668372Z"}, "nats_back": map[string]any{"utc": "2026-12-31T04:49:58.735567Z"}}
	if err := recordedCheckRecord(good, t0, back, recordedTestCommit); err != nil {
		t.Fatal(err)
	}
	if err := recordedCheckRecord(good, t0.Add(time.Millisecond), back, recordedTestCommit); err == nil {
		t.Fatal("a T0 the record does not give was accepted")
	}
	good["pin"] = "fedcba987654"
	if err := recordedCheckRecord(good, t0, back, recordedTestCommit); err == nil {
		t.Fatal("a pin that is not the commit was accepted")
	}
}

func TestRecordedCheckProcess(t *testing.T) {
	f := recordedNewFixture(t)
	mods, err := recordedModules(f.root)
	if err != nil {
		t.Fatal(err)
	}
	starts, err := recordedReadStarts(filepath.Join(f.run, "run", "started.txt"))
	if err != nil {
		t.Fatal(err)
	}
	spec := "logs/listener.log=bin/listener"
	if _, err := recordedCheckProcess(spec, f.run, mods, starts, recordedTestCommit); err != nil {
		t.Fatal(err)
	}
	recordedFakeBuild(t, "example.org/rec/cmd/listener", "example.org/rec", "ffff", "false")
	if _, err := recordedCheckProcess(spec, f.run, mods, starts, recordedTestCommit); err == nil {
		t.Fatal("a binary of another commit was accepted")
	}
	recordedFakeBuild(t, "example.org/rec/cmd/listener", "example.org/rec", recordedTestCommit, "true")
	if _, err := recordedCheckProcess(spec, f.run, mods, starts, recordedTestCommit); err == nil {
		t.Fatal("a binary of a modified tree was accepted")
	}
	recordedFakeBuild(t, "example.org/rec/cmd/listener", "example.org/rec", recordedTestCommit, "false")
	bin := filepath.Join(f.run, "bin", "listener")
	late := []recordedStart{{Line: 1, PID: "1", Time: recordedTestTime(t, "2026-12-31T04:33:10Z"), Command: []string{bin}}}
	if _, err := recordedCheckProcess(spec, f.run, mods, late, recordedTestCommit); err == nil {
		t.Fatal("a start 13 s before the log's first line was accepted")
	}
	twice := append(slices.Clone(starts), recordedStart{Line: 9, PID: "9", Time: recordedTestTime(t, "2026-12-31T04:40:00Z"), Command: []string{bin}})
	if _, err := recordedCheckProcess(spec, f.run, mods, twice, recordedTestCommit); err == nil {
		t.Fatal("a second start of the binary inside the log was accepted")
	}
	recordedWriteFiles(t, f.run, map[string]string{"logs/other.log": `{"time":"2026-12-31T04:33:23.5Z","msg":"starting"}` + "\n"})
	if _, err := recordedCheckProcess("logs/other.log=bin/listener", f.run, mods, starts, recordedTestCommit); err == nil {
		t.Fatal("a log that names no commit was accepted")
	}
}

func TestRecordedMatchAll(t *testing.T) {
	t0 := recordedTestTime(t, "2026-12-31T04:37:55.668372Z")
	back := recordedTestTime(t, "2026-12-31T04:49:58.735567Z")
	end := recordedTestTime(t, "2026-12-31T04:59:07.2Z")
	entry := func(file string, line int, at, msg string, fields map[string]any) recordedEntry {
		return recordedEntry{File: file, Line: line, Time: recordedTestTime(t, at), Msg: msg, Fields: fields}
	}
	proc := func(log, start string, entries ...recordedEntry) recordedProc {
		return recordedProc{Log: log, Program: "prog:p", Start: recordedStart{Time: recordedTestTime(t, start)}, Entries: entries}
	}
	kinds := []recordedKind{
		{Key: "prefixed", Phases: []string{recordedStop}, Source: "log", Prefix: "publish failed:"},
		{Key: "probe", Phases: []string{recordedStop}, Source: "driver", Program: "p", Probes: []string{"p /healthz"}, Where: map[string]string{"status": "503"}},
	}
	one := proc("one.log", "2026-12-31T04:30:00Z",
		entry("one.log", 1, "2026-12-31T04:38:00Z", "publish failed: dial tcp", nil),
		entry("one.log", 2, "2026-12-31T04:40:00Z", "bye", nil))
	two := proc("two.log", "2026-12-31T04:45:00Z", entry("two.log", 1, "2026-12-31T04:45:01Z", "hello", nil), entry("two.log", 2, "2026-12-31T04:47:00Z", "still here", nil))
	driver := []recordedEntry{
		entry("d", 1, "2026-12-31T04:39:00Z", "", map[string]any{"probe": "p /healthz", "status": json.Number("503")}),
		entry("d", 2, "2026-12-31T04:42:00Z", "", map[string]any{"probe": "p /healthz", "status": json.Number("503")}),
		entry("d", 3, "2026-12-31T04:46:00Z", "", map[string]any{"probe": "p /healthz", "status": json.Number("503")}),
	}
	accs, notDrawn, driverNot, err := recordedMatchAll(kinds, []recordedProc{one, two}, driver, t0, back, end)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range accs {
		var ev []string
		for _, e := range a.Entries {
			ev = append(ev, recordedEvidence(e))
		}
		got = append(got, kinds[a.Kind].Key+"@"+[]string{"one", "two"}[a.Proc]+"="+strings.Join(ev, ","))
	}
	if !slices.Equal(got, []string{"prefixed@one=one.log:1", "probe@one=d:1", "probe@two=d:3"}) {
		t.Fatalf("groups: %v", got)
	}
	if len(driverNot) != 1 || driverNot[0].First != "d:2" || !strings.Contains(driverNot[0].Message, "no process of prog:p") {
		t.Fatalf("driver not drawn: %+v", driverNot)
	}
	if len(notDrawn[0]) != 1 || notDrawn[0][0].Message != "bye" || len(notDrawn[1]) != 2 {
		t.Fatalf("not drawn: %+v", notDrawn)
	}
	twice := append(slices.Clone(kinds), recordedKind{Key: "again", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"publish failed: dial tcp"}})
	if _, _, _, err := recordedMatchAll(twice, []recordedProc{one}, nil, t0, back, end); err == nil {
		t.Fatal("a line matching two kinds was accepted")
	}
}

func TestRecordedRender(t *testing.T) {
	t0 := recordedTestTime(t, "2026-12-31T04:37:55.668372Z")
	entries := []recordedEntry{
		{File: "a", Line: 1, Time: t0.Add(2 * time.Second), Fields: map[string]any{"n": json.Number("1"), "s": "x y", "st": json.Number("503")}},
		{File: "a", Line: 2, Time: t0.Add(5 * time.Second), Fields: map[string]any{"n": json.Number("3"), "s": "z", "st": json.Number("503")}},
		{File: "a", Line: 3, Time: t0.Add(9 * time.Second), Fields: map[string]any{"n": json.Number("2"), "s": "x y"}},
	}
	ctx := recordedCtx{T0: t0, Start: recordedStart{Line: 4, PID: "7", Time: t0.Add(-time.Minute)}, Before: 2}
	got, err := recordedRender("{count} line{s}, {times}, {span}; {field:s}; {firstword:s}; {firstv:n}; max {max:n}; {over:n:1} over; {tally:st|none}; {answers:st}; {n:delivery|deliveries}; {started}; {before}; {t0}", entries, ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := "3 lines, 3 times, from T+2.0 s to T+9.0 s; x y, z; x, z; 1; max 3; 2 over; 503 ×2, none ×1; answered with HTTP status 503 ×2; 1 got no answer; 3 deliveries; at T-60.0 s (pid 7, start list line 4); 2; 2026-12-31T04:37:55.668372Z"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if one, _ := recordedRender("{times} {span}; {n:delivery|deliveries}", entries[:1], ctx); one != "once at T+2.0 s; 1 delivery" {
		t.Fatalf("one line: %q", one)
	}
	if all, _ := recordedRender("{answers:st}", entries[:2], ctx); all != "answered with HTTP status 503 ×2" {
		t.Fatalf("all answered: %q", all)
	}
	if none, _ := recordedRender("{answers:st}", entries[2:], ctx); none != "it got no answer" {
		t.Fatalf("one without an answer: %q", none)
	}
	unanswered := []recordedEntry{entries[2], entries[2]}
	if none, _ := recordedRender("{answers:st}", unanswered, ctx); none != "none got an answer" {
		t.Fatalf("none answered: %q", none)
	}
	same := []recordedEntry{entries[0], {File: "a", Line: 4, Time: entries[0].Time.Add(20 * time.Millisecond)}}
	if at, _ := recordedRender("{span}", same, ctx); at != "at T+2.0 s" {
		t.Fatalf("same time: %q", at)
	}
	whole := []recordedEntry{
		{File: "a", Line: 1, Time: t0.Add(-668372 * time.Microsecond), Precision: time.Second},
		{File: "a", Line: 2, Time: t0.Add(9*time.Second + 331628*time.Microsecond), Precision: time.Second},
	}
	if got, _ := recordedRender("{first}; {span} (x)", whole, ctx); got != "between T-0.7 s and T+0.3 s; from T-0.7 s to T+10.3 s (x). The log gives these times to the whole second." {
		t.Fatalf("whole seconds: %q", got)
	}
	if got, _ := recordedRender("{count}", whole, ctx); got != "2" {
		t.Fatalf("no time shown: %q", got)
	}
	if got := recordedSentences("a.", "b."); got != "a. b." {
		t.Fatalf("sentences: %q", got)
	}
	for _, bad := range []string{"{nope}", "{field:missing}", "{tally:st}", "{firstv:missing}", "{unclosed", "{n:delivery}"} {
		if _, err := recordedRender(bad, entries, ctx); err == nil {
			t.Fatalf("%s was accepted", bad)
		}
	}
	if v, _ := recordedRender("{field:missing|none}", entries, ctx); v != "none" {
		t.Fatalf("default: %q", v)
	}
	if v := recordedJoin([]string{"1", "2", "3", "4", "5", "6", "7", "8"}); v != "1, 2, 3, 4, 5, 6 and 2 more" {
		t.Fatalf("join: %q", v)
	}
}

func TestRecordedStopKindSeenBeforeIsRefused(t *testing.T) {
	f := recordedNewFixture(t)
	kinds := slices.Clone(recordedTestKinds)
	kinds[1] = recordedKind{Key: "refused", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"listener publish"}, Where: map[string]string{"status": "200"}, Code: "msg"}
	f.opts.Kinds = kinds
	if _, err := recordedBuild(f.opts, f.root, recordedTestCommit); err == nil || !strings.Contains(err.Error(), "came before NATS stopped") {
		t.Fatalf("err = %v", err)
	}
	kinds[1].AlsoBefore = "It logged {before} before."
	doc, err := recordedBuild(f.opts, f.root, recordedTestCommit)
	if err != nil {
		t.Fatal(err)
	}
	if l := recordedLineByKey(t, doc, "refused"); !strings.HasPrefix(l.Words, `logged 1 line "listener publish" (status 200`) || !strings.HasSuffix(l.Words, ". It logged 1 before.") || l.Recorded.BeforeT0 != 1 {
		t.Fatalf("words %q before %d", l.Words, l.Recorded.BeforeT0)
	}
}

func TestRecordedGapsNeedEvidence(t *testing.T) {
	for _, g := range []recordedGap{
		{What: "x", Find: "started", Contains: "missing.ts"},
		{What: "x", Find: "driver", Field: "what", Contains: "nothing"},
		{What: "x", Find: "nats", Contains: "Never logged"},
		{What: "x", Find: "record", Field: "no_key"},
		{What: "x", Find: "file", File: "absent.jsonl"},
		{What: "x", Find: "restart", Contains: "packages/envoy/cmd/listener"},
		{What: "x", Find: "log", File: "listener.log", Msg: "listener publish", Before: true, Field: "status", Contains: "503"},
		{What: "x", Find: "unknown"},
	} {
		f := recordedNewFixture(t)
		f.opts.Gaps = []recordedGap{g}
		if _, err := recordedBuild(f.opts, f.root, recordedTestCommit); err == nil {
			t.Fatalf("gap %+v was listed without evidence", g)
		}
	}
	f := recordedNewFixture(t)
	f.opts.Gaps = []recordedGap{{What: "f", Find: "file", File: "ws_live.jsonl"}, {What: "l", Find: "log", File: "listener.log", Msg: "listener publish", Before: true, Field: "status", Contains: "200"}}
	doc, err := recordedBuild(f.opts, f.root, recordedTestCommit)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Unresolved[0].Evidence != "logs/ws_live.jsonl" || doc.Unresolved[1].Evidence != "logs/listener.log:2" {
		t.Fatalf("evidence: %+v", doc.Unresolved)
	}
}

// A log line's name is its message and its words are the log's own: the message quoted, the
// count of log lines, the fields with their values, and the times. No production log kind can add
// a word of its own, so no line counts lines as attempts or reads or names a class the fields
// contradict.
func TestRecordedLogWordsAreTheLogs(t *testing.T) {
	for _, k := range recordedKinds {
		if k.Source == "log" && (k.Name != "" || k.Words != "") {
			t.Fatalf("log kind %s gives words of its own: %q %q", k.Key, k.Name, k.Words)
		}
		if k.Source == "driver" && !strings.Contains(k.Words, "(from the test driver's poll records") {
			t.Fatalf("poll kind %s does not say its records are the test driver's: %q", k.Key, k.Words)
		}
	}
	t0 := recordedTestTime(t, "2026-12-31T04:37:55.668372Z")
	back, end := t0.Add(723*time.Second), t0.Add(1271*time.Second)
	n := 0
	at := func(d time.Duration, msg string, fields map[string]any) recordedEntry {
		n++
		return recordedEntry{File: "x.log", Line: n, Time: t0.Add(d), Msg: msg, Fields: fields}
	}
	warn := func(kv ...any) map[string]any {
		m := map[string]any{"level": "WARN"}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	entries := []recordedEntry{
		at(time.Second, "NATS connection lost", warn("error", "EOF")),
		at(2*time.Second, "envoy nats reconnect attempt failed", warn("name", "a legion@x", "error", "connection refused")),
		at(62*time.Second, "envoy nats reconnect attempt failed", warn("name", "a legion@x", "error", "connection refused")),
		at(63*time.Second, "envoy nats reconnect attempt failed", warn("name", "b legion@x", "error", "connection refused")),
		at(70*time.Second, "listener could not read the private projects", warn("bucket", "pp")),
		at(80*time.Second, "listener holds no list of private projects it may act on", warn()),
		at(90*time.Second, "listener holds no list of private projects it may act on", warn()),
		at(100*time.Second, "legion wake report not published; retrying until the bus takes it", warn("dedupe_key", "k1", "kind", "listener_ready")),
		at(110*time.Second, "legion wake report not published; retrying until the bus takes it", warn("dedupe_key", "k1", "kind", "listener_ready")),
		at(120*time.Second, "legion wake report not published; retrying until the bus takes it", warn("dedupe_key", "k2", "kind", "listener_ready")),
		at(800*time.Second, "envoy.durable_ack", map[string]any{"delivery_count": json.Number("1"), "outcome": "ack", "durable": "d"}),
		at(801*time.Second, "envoy.durable_ack", map[string]any{"delivery_count": json.Number("1"), "outcome": "ack", "durable": "d"}),
		at(802*time.Second, "envoy.durable_ack", map[string]any{"delivery_count": json.Number("3"), "outcome": "nak", "durable": "d"}),
		at(900*time.Second, "legion wake report published", map[string]any{"level": "INFO", "attempts": json.Number("1"), "dedupe_key": "k3", "kind": "listener_ready"}),
		at(901*time.Second, "legion wake report published", map[string]any{"level": "INFO", "attempts": json.Number("1"), "dedupe_key": "k4", "kind": "agent_message"}),
	}
	proc := recordedProc{Log: "x.log", Program: "prog:p", Entries: entries, Start: recordedStart{Time: t0.Add(-time.Hour)}}
	accs, _, _, err := recordedMatchAll(recordedKinds, []recordedProc{proc}, nil, t0, back, end)
	if err != nil {
		t.Fatal(err)
	}
	type out struct{ name, words string }
	got := map[string]out{}
	for _, a := range accs {
		k := recordedKinds[a.Kind]
		name, words := recordedLogWords(k, a.Entries, recordedCtx{T0: t0})
		got[k.Key] = out{name, words}
	}
	want := map[string]out{
		"lost-connection":         {`"NATS connection lost"`, `logged 1 line "NATS connection lost" (error "EOF"), at T+1.0 s`},
		"reconnect-failed":        {`"envoy nats reconnect attempt failed"`, `logged 3 lines "envoy nats reconnect attempt failed" (error "connection refused"; 2 name values (first word): "a" ×2, "b" ×1), from T+2.0 s to T+63.0 s`},
		"private-projects-unread": {`"listener could not read the private projects" / "listener holds no list of private projects it may act on"`, `logged 3 lines: 1 "listener could not read the private projects", 2 "listener holds no list of private projects it may act on" (bucket "pp", not in 2 lines), from T+70.0 s to T+90.0 s`},
		"wake-retried":            {`"legion wake report not published; retrying until the bus takes it"`, `logged 3 lines "legion wake report not published; retrying until the bus takes it" (2 dedupe_key values: "k1" ×2, "k2" ×1; kind "listener_ready"), from T+100.0 s to T+120.0 s`},
		"durable-acks":            {`"envoy.durable_ack"`, `logged 3 lines "envoy.durable_ack" (2 delivery_count values: 1 ×2, 3 ×1; 2 outcome values: "ack" ×2, "nak" ×1; durable "d"), from T+800.0 s to T+802.0 s`},
		"wake-published":          {`"legion wake report published"`, `logged 2 lines "legion wake report published" (attempts 1; 2 dedupe_key values: "k3" ×1, "k4" ×1; 2 kind values: "listener_ready" ×1, "agent_message" ×1), from T+900.0 s to T+901.0 s`},
	}
	if len(got) != len(want) {
		t.Fatalf("kinds: got %v", got)
	}
	for key, w := range want {
		if got[key] != w {
			t.Fatalf("%s:\n got  %+v\n want %+v", key, got[key], w)
		}
	}
}

// A log kind that gives words of its own is refused.
func TestRecordedLogKindWithWordsIsRefused(t *testing.T) {
	f := recordedNewFixture(t)
	kinds := slices.Clone(recordedTestKinds)
	kinds[0].Words = "redelivered {count}"
	f.opts.Kinds = kinds
	if _, err := recordedBuild(f.opts, f.root, recordedTestCommit); err == nil || !strings.Contains(err.Error(), "a log kind gives no Name or Words") {
		t.Fatalf("err: %v", err)
	}
}

// A poll line whose answer member no literal writes, or that no answer carries, is held, not drawn.
func TestRecordedPollLineWithoutHandlerIsHeld(t *testing.T) {
	f := recordedNewFixture(t)
	kinds := slices.Clone(recordedTestKinds)
	for i := range kinds {
		switch kinds[i].Key {
		case "health-503":
			kinds[i].Code = "answer:status"
		case "health-back":
			kinds[i].Code = "answer:absent"
		}
	}
	f.opts.Kinds = kinds
	doc, err := recordedBuild(f.opts, f.root, recordedTestCommit)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range doc.Lines {
		if l.Recorded.Event == "health-503" || l.Recorded.Event == "health-back" {
			t.Fatalf("a poll line without a handler was drawn: %+v", l)
		}
	}
	var held []string
	for _, u := range doc.Unresolved {
		if strings.HasPrefix(u.Why, "Held, not drawn: ") {
			held = append(held, u.Evidence+" "+u.Why)
		}
	}
	if len(held) != 2 || !strings.Contains(held[0], `status:"unhealthy"`) || !strings.Contains(held[1], `member "absent"`) {
		t.Fatalf("held: %q", held)
	}
}

func TestRecordedPlacements(t *testing.T) {
	f := recordedNewFixture(t)
	recordedWriteFiles(t, f.run, map[string]string{
		"placement.json": `{"format":"legion-placement/1","programs":[{"id":"prog:packages/envoy/cmd/listener","name":"packages/envoy/cmd/listener"},{"id":"prog:packages/daemon/cmd/legiond","name":"packages/daemon/cmd/legiond"},{"id":"prog:legion claims close","name":"legion claims close"},{"id":"prog:packages/x/cmd/odd","name":"odd"}]}`,
		"missing.json":   `{"programs":[{"id":"prog:packages/daemon/cmd/legiond"}]}`,
		"harness.json":   `{"programs":[{"id":"prog:packages/envoy/cmd/listener"},{"id":"prog:bun --no-install","name":"bun --no-install"}]}`,
	})
	f.opts.Placement = []string{filepath.Join(f.run, "placement.json")}
	doc, err := recordedBuild(f.opts, f.root, recordedTestCommit)
	if err != nil {
		t.Fatal(err)
	}
	var whats []string
	for _, u := range doc.Unresolved {
		if strings.HasSuffix(u.Evidence, "run/started.txt (no line starts it)") {
			whats = append(whats, u.What)
			if !strings.HasPrefix(u.Evidence, "placement.json; ") || !strings.Contains(u.Why, "did not start") {
				t.Fatalf("not run: %+v", u)
			}
		}
	}
	if !slices.Equal(whats, []string{"legion claims close", "odd (prog:packages/x/cmd/odd)", "packages/daemon/cmd/legiond"}) {
		t.Fatalf("programs that did not run: %q", whats)
	}
	if names, _ := doc.Generator.Flags["placement"].([]string); len(names) != 1 || !strings.HasPrefix(names[0], "placement.json (sha256 ") || len(names[0]) != len("placement.json (sha256 )")+64 {
		t.Fatalf("placement flag: %v", doc.Generator.Flags["placement"])
	}
	f.opts.Placement = []string{filepath.Join(f.run, "missing.json")}
	if _, err := recordedBuild(f.opts, f.root, recordedTestCommit); err == nil {
		t.Fatal("a program that ran but is not placed was accepted")
	}
	if _, ok := recordedStartOf("prog:fake-broker.ts", []recordedStart{{Command: []string{"bun", "x/fake-broker.ts"}}}); ok {
		t.Fatal("a command's argument was taken for its binary")
	}
	f.opts.Placement = []string{filepath.Join(f.run, "harness.json")}
	if _, err := recordedBuild(f.opts, f.root, recordedTestCommit); err == nil || !strings.Contains(err.Error(), "the harness started prog:bun --no-install (run/started.txt:2)") {
		t.Fatalf("a program the harness started was listed as not run: %v", err)
	}
	if _, ok := recordedStartOf("prog:legion claims close", []recordedStart{{Command: []string{"/x/bin/legion", "claims", "list"}}}); ok {
		t.Fatal("another subcommand was taken for this one")
	}
	if s, ok := recordedStartOf("prog:packages/envoy/cmd/listener", []recordedStart{{Line: 3, Command: []string{"/x/bin/listener"}}}); !ok || s.Line != 3 {
		t.Fatal("a Go main's start was not found")
	}
}

func TestRecordedCheckText(t *testing.T) {
	for _, bad := range []string{"at /mnt/x", "in /home/u", "github.com/sjawhar/envoy", "see INFRA-123", "host-a"} {
		if err := recordedCheckText(bad, []string{"host-a"}); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
	if err := recordedCheckText("INFRA-x and prog:packages/envoy/cmd/listener", []string{"host-a"}); err != nil {
		t.Fatal(err)
	}
}

func TestRecordedConstCodeMustBeInTheMessage(t *testing.T) {
	f := recordedNewFixture(t)
	kinds := slices.Clone(recordedTestKinds)
	for i := range kinds {
		if kinds[i].Key == "left" {
			kinds[i].Code = "const: not in the message"
		}
	}
	f.opts.Kinds = kinds
	if _, err := recordedBuild(f.opts, f.root, recordedTestCommit); err == nil || !strings.Contains(err.Error(), "does not contain the constant") {
		t.Fatalf("err = %v", err)
	}
}

const recordedSitesSource = `package main

import (
	"context"
	"log/slog"
	"time"
)

type request struct{ line string }

func writeJSON(code int, v any) { _, _ = code, v }

func disconnected(name string, err error) {
	if err != nil {
		slog.Info("envoy nats disconnected", slog.String("name", name), slog.String("error", err.Error())) // branch error
	} else {
		slog.Info("envoy nats disconnected", slog.String("name", name)) // branch nil
	}
}

func receipt(log *slog.Logger, at time.Time) {
	record := slog.NewRecord(at, slog.LevelInfo, "github checkpoint kept", 0) // constructor
	_ = log.Handler().Handle(context.Background(), record) // handle
}

func (r *request) start(send bool) {
	if send {
		r.line = "listener send" // set send
	} else {
		r.line = "listener publish" // set publish
	}
}

func (r *request) emit() { slog.Info(r.line) } // emit

func readyz(starting bool) {
	if starting {
		writeJSON(503, map[string]string{"status": "starting"}) // readyz starting
		return
	}
	writeJSON(200, map[string]string{"status": "serving"}) // readyz serving
}

func healthz() { writeJSON(200, map[string]string{"status": "starting"}) } // healthz starting

type Lag struct{ N int }

type Named struct{ N int }

type health struct {
	Lag
	Named ` + "`json:\"named\"`" + `
}

func embedded() any { return health{Lag: Lag{N: 1}, Named: Named{N: 2}} }

func main() {
	disconnected("a", nil)
	receipt(slog.Default(), time.Now())
	r := &request{}
	r.start(true)
	r.emit()
	readyz(true)
	healthz()
}
`

// A line whose lookups find one site in the code cites it. A line whose lookups find two or more
// sites (two calls, or one call reached from two places that set its message) has an open code
// end: the records prove the line, not which site wrote them.
func TestRecordedCodeEndWithManySitesIsOpen(t *testing.T) {
	root := t.TempDir()
	const file = "packages/x/cmd/svc/main.go"
	recordedWriteFiles(t, root, map[string]string{"packages/x/go.mod": "module example.org/sites\n\ngo 1.27.3\n", file: recordedSitesSource})
	lineOf := func(mark string) int {
		t.Helper()
		for i, l := range strings.Split(recordedSitesSource, "\n") {
			if strings.HasSuffix(l, "// "+mark) {
				return i + 1
			}
		}
		t.Fatalf("no line marked %q", mark)
		return 0
	}
	wanted := recordedWanted{Exact: map[string]bool{"envoy nats disconnected": true, "github checkpoint kept": true, "listener send": true, "listener publish": true}, Members: map[string]bool{"status": true, "Lag": true, "named": true}}
	sites, err := recordedCodeSites(root, recordedModule{Path: "example.org/sites", Dir: "packages/x"}, "example.org/sites/cmd/svc", wanted)
	if err != nil {
		t.Fatal(err)
	}
	if n, m := len(sites[recordedAnswerKey("Lag", "")]), len(sites[recordedAnswerKey("named", "")]); n != 0 || m != 1 {
		t.Fatalf("sites for the embedded fields: Lag %d, named %d; want 0 and 1", n, m)
	}
	logged := func(msgs ...string) []recordedEntry {
		var out []recordedEntry
		for i, m := range msgs {
			out = append(out, recordedEntry{File: "a.log", Line: i + 1, Msg: m, Fields: map[string]any{}})
		}
		return out
	}
	polled := func(status string) []recordedEntry {
		return []recordedEntry{{File: "driver.jsonl", Line: 1, Fields: map[string]any{"status": json.Number("200"), "body.status": status}}}
	}
	msg := recordedKind{Key: "k", Source: "log", Code: "msg"}
	answer := recordedKind{Key: "k", Source: "driver", Code: "answer:status"}
	open := func(n int) []recordedCite {
		return []recordedCite{{Name: "open: the log shows this; the code line is not resolved", Open: "several candidates", Candidates: n}}
	}
	for _, c := range []struct {
		what    string
		kind    recordedKind
		entries []recordedEntry
		want    []recordedCite
		at      []string
		via     string
	}{
		{what: "one message logged by two calls", kind: msg, entries: logged("envoy nats disconnected", "envoy nats disconnected"), want: open(2)},
		{what: "a record built with slog.NewRecord", kind: msg, entries: logged("github checkpoint kept"), at: []string{"handle"}, via: fmt.Sprintf("set to the message at %s:%d", file, lineOf("constructor"))},
		{what: "two messages one call logs, each set at its own place", kind: msg, entries: logged("listener send", "listener publish", "listener send"), want: open(2)},
		{what: "one message one call logs, set at one place", kind: msg, entries: logged("listener send", "listener send"), at: []string{"emit"}, via: fmt.Sprintf("set to the message at %s:%d", file, lineOf("set send"))},
		{what: "an answer written at one place", kind: answer, entries: polled("serving"), at: []string{"readyz serving"}},
		{what: "an answer written at two places", kind: answer, entries: polled("starting"), want: open(2)},
		{what: "an answer written at one place, and a body cut before it", kind: answer, entries: append(polled("serving"), recordedEntry{File: "driver.jsonl", Line: 2, Fields: map[string]any{"status": json.Number("200"), "body.cut": true}}), want: open(3)},
	} {
		got, held := recordedCodeEnd(c.kind, c.entries, sites)
		if held != "" {
			t.Fatalf("%s: held: %s", c.what, held)
		}
		if c.want != nil {
			if !slices.Equal(got, c.want) {
				t.Fatalf("%s: code end %+v, want %+v", c.what, got, c.want)
			}
			continue
		}
		var lines []int
		for _, ci := range got {
			if ci.File != file || !strings.Contains(ci.Symbol, c.via) {
				t.Fatalf("%s: cite %+v, want one in %s that names %q", c.what, ci, file, c.via)
			}
			lines = append(lines, ci.Line)
		}
		var want []int
		for _, m := range c.at {
			want = append(want, lineOf(m))
		}
		if !slices.Equal(lines, want) {
			t.Fatalf("%s: cites lines %v, want %v", c.what, lines, want)
		}
	}
	got, _ := recordedCodeEnd(msg, logged("listener send", "nothing logs this"), sites)
	if len(got) != 2 || got[0].Line != lineOf("emit") || !strings.HasPrefix(got[1].Name, "open: no call") {
		t.Fatalf("one site and one message without a call: %+v", got)
	}
}

// A body the driver cut before a member is counted as cut, not given the default.
func TestRecordedTallyCountsCutBodies(t *testing.T) {
	entries := []recordedEntry{
		{File: "d", Line: 1, Fields: map[string]any{"body.status": "starting"}},
		{File: "d", Line: 2, Fields: map[string]any{"body.note": "all good", "body.cut": true}},
		{File: "d", Line: 3, Fields: map[string]any{"body.cut": true}},
		{File: "d", Line: 4, Fields: map[string]any{}},
	}
	got, err := recordedRender("{tally:body.status|none}", entries, recordedCtx{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "starting ×1, none ×1, 2 bodies cut before the field"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got, _ := recordedRender("{tally:body.status|none}", entries[1:2], recordedCtx{}); got != "1 body cut before the field" {
		t.Fatalf("one cut body: %q", got)
	}
}

// A field value that holds an id (a session's or agent's UUID) is counted, never shown, and the
// output check refuses one.
func TestRecordedIDsAreNotShown(t *testing.T) {
	const id = "019b7a11-0b55-7000-8000-0000000000c1"
	entries := []recordedEntry{
		{File: "a", Line: 1, Fields: map[string]any{"dedupe_key": "wake:" + id}},
		{File: "a", Line: 2, Fields: map[string]any{"dedupe_key": "wake:019b7a11-0b55-7000-8000-0000000000c2"}},
		{File: "a", Line: 3, Fields: map[string]any{}},
	}
	for _, c := range []struct{ got, want string }{
		{recordedFieldWords("dedupe_key", entries), "2 dedupe_key values, not shown: a value holds an id, not in 1 line"},
		{recordedFieldWords("dedupe_key", entries[:1]), "1 dedupe_key value, not shown: a value holds an id"},
		{recordedFieldWords("error", []recordedEntry{{Fields: map[string]any{"error": "session " + id + " refused"}}}), "1 error value, not shown: a value holds an id"},
	} {
		if c.got != c.want {
			t.Fatalf("got %q, want %q", c.got, c.want)
		}
	}
	for _, tmpl := range []string{"{field:dedupe_key}", "{tally:dedupe_key|none}"} {
		got, err := recordedRender(tmpl, entries, recordedCtx{})
		if err != nil || strings.Contains(got, "019b7a11") {
			t.Fatalf("%s: %q, %v", tmpl, got, err)
		}
	}
	if err := recordedCheckText("published dedupe_key="+id, nil); err == nil || strings.Contains(err.Error(), id) {
		t.Fatalf("an id was accepted, or the refusal shows it: %v", err)
	}
}
