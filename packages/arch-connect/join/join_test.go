package join

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	dispatchP = "prog:packages/envoy/cmd/dispatch"
	legiondP  = "prog:packages/daemon/cmd/legiond"
	listenerP = "prog:packages/envoy/cmd/listener"
	shimP     = "prog:legion worker-shim"
	launcherP = "prog:legion launcher"
	seedP     = "prog:packages/envoy/cmd/dispatch-seed"
	webP      = "prog:ts:packages/web/src/main.ts"
)

func at(file string, line int, symbol string) map[string]any {
	return map[string]any{"file": file, "line": line, "col": 1, "symbol": symbol}
}

func via(medium, store, name, role string) map[string]any {
	v := map[string]any{"medium": medium, "name": name, "role": role, "how": "fixture " + role}
	if store != "" {
		v["store"] = store
	}
	return v
}

func open(why string) map[string]any { return map[string]any{"open": why} }

func to(ends ...map[string]any) []any {
	out := []any{}
	for _, e := range ends {
		out = append(out, e)
	}
	return out
}

type fixture struct {
	t         *testing.T
	commit    string
	rows      []map[string]any
	entries   []map[string]any
	reach     map[string][]string
	functions map[string]any
	name      string
}

func newFixture(t *testing.T) *fixture { return &fixture{t: t, commit: "0123456789ab"} }

func (f *fixture) row(kind string, from map[string]any, dest any, vias ...map[string]any) int {
	r := map[string]any{"kind": kind, "name": "", "from": to(from), "join": map[string]any{"by": "fixture", "detail": ""}, "via": vias}
	if dest != nil {
		r["to"] = dest
	}
	f.rows = append(f.rows, r)
	return len(f.rows) - 1
}

func (f *fixture) file() *RowFile {
	f.t.Helper()
	doc := map[string]any{"format": "legion-connections/2", "commit": f.commit, "rows": f.rows}
	if f.entries != nil {
		doc["entries"] = f.entries
		doc["reach_by_function"] = f.reach
	}
	if f.functions != nil {
		doc["functions"] = f.functions
	}
	data, err := json.Marshal(doc)
	if err != nil {
		f.t.Fatal(err)
	}
	p := filepath.Join(f.t.TempDir(), cmp.Or(f.name, "rows.json"))
	if err := os.WriteFile(p, data, 0o644); err != nil {
		f.t.Fatal(err)
	}
	rf, err := ReadRowFile(p)
	if err != nil {
		f.t.Fatal(err)
	}
	return rf
}

func placementOf(t *testing.T, prod, notProd []string, byFunction, byFile map[string][]string) *Placement {
	t.Helper()
	pl, err := placementWith(t, prod, notProd, byFunction, byFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	return pl
}

func placementWith(t *testing.T, prod, notProd []string, byFunction, byFile map[string][]string, unsettled map[string]any) (*Placement, error) {
	t.Helper()
	var programs, out []map[string]any
	for _, id := range prod {
		programs = append(programs, map[string]any{"id": id, "name": ProgramName(id), "kind": "go-main", "entry": map[string]any{"file": "main.go", "line": 1}, "production": map[string]any{"why": "fixture"}})
	}
	for _, id := range notProd {
		programs = append(programs, map[string]any{"id": id, "name": ProgramName(id), "kind": "go-main", "entry": map[string]any{"file": "main.go", "line": 1}})
		out = append(out, map[string]any{"name": id, "why": "fixture: a test harness"})
	}
	doc := map[string]any{"format": "legion-placement/1", "commit": "0123456789ab", "programs": programs, "by_function": byFunction, "by_file": byFile, "not_production": out}
	if unsettled != nil {
		doc["unsettled"] = unsettled
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "placement.json")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return ReadPlacement(p)
}

func linesNamed(j *Joined, kind, name string) []*Line {
	var out []*Line
	for _, l := range j.Lines {
		if l.Kind == kind && l.Name == name {
			out = append(out, l)
		}
	}
	return out
}

func statusOf(j *Joined, index int) *RowStatus {
	for _, s := range j.Rows {
		if s.Index == index {
			return s
		}
	}
	return nil
}

func wantHeld(t *testing.T, j *Joined, index int, category, detail string) {
	t.Helper()
	s := statusOf(j, index)
	if s == nil || len(s.Lines) > 0 || s.Category != category || !strings.Contains(s.Why, detail) {
		t.Errorf("row %d: want held %q containing %q, got %+v", index, category, detail, s)
	}
}

func wantNoFaults(t *testing.T, rep *Report, names ...string) {
	t.Helper()
	for _, n := range names {
		if len(rep.Faults[n]) > 0 {
			t.Errorf("%s: %d faults: %s", n, len(rep.Faults[n]), rep.Faults[n][0])
		}
		if rep.Read[n] == 0 {
			t.Errorf("%s read nothing, so its silence says nothing", n)
		}
	}
}

func accountingAddsUp(t *testing.T, j *Joined, rows int) {
	t.Helper()
	sum := 0
	for k, n := range j.Counts {
		if k != "rows read" {
			sum += n
		}
	}
	if j.Counts["rows read"] != rows || sum != rows || len(j.Rows) != rows {
		t.Errorf("rows %d: counted %d, placed %d, statuses %d", rows, j.Counts["rows read"], sum, len(j.Rows))
	}
	for _, s := range j.Rows {
		if (len(s.Lines) > 0) == (s.Category != "") {
			t.Errorf("row %d is in %d lines with category %q", s.Index, len(s.Lines), s.Category)
		}
	}
}

// Each end keeps its own via: a consumer is not labelled send or start with the producer's via.
func TestConsumerKeepsItsOwnVia(t *testing.T) {
	f := newFixture(t)
	start := f.row("process", at("packages/daemon/internal/worker/loop.go", 5, "worker.Loop"), to(at("packages/daemon/internal/clicmd/launcher.go", 4, "clicmd.launcherRunE")),
		via("process", "", "legion launcher", "start"))
	receive := f.row("process", at("packages/daemon/internal/clicmd/launcher.go", 4, "clicmd.launcherRunE"), to(at("packages/daemon/internal/clicmd/launcher.go", 4, "clicmd.launcherRunE")),
		via("process", "", "legion launcher", "receive"))
	sendVia := via("stream", "shimwire", "turn_end", "send")
	sendVia["waits"] = true
	send := f.row("stream", at("packages/daemon/internal/worker/launch.go", 9, "worker.Launch"), to(at("packages/daemon/internal/worker/loop.go", 30, "worker.Recv")), sendVia)
	recv := f.row("stream", at("packages/daemon/internal/worker/loop.go", 30, "worker.Recv"), nil, via("stream", "shimwire", "turn_end", "receive"))
	rf := f.file()
	pl := placementOf(t, []string{shimP, launcherP}, nil, map[string][]string{
		"worker.Loop": {shimP}, "worker.Recv": {shimP}, "worker.Launch": {launcherP}, "clicmd.launcherRunE": {launcherP},
	}, nil)
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 4)

	process := linesNamed(j, "process", "legion launcher")
	if len(process) != 1 {
		t.Fatalf("process lines: %d, want 1", len(process))
	}
	stream := linesNamed(j, "stream", "turn_end")
	if len(stream) != 1 {
		t.Fatalf("stream lines: %d, want 1", len(stream))
	}
	for _, tc := range []struct {
		l             *Line
		producer, got Via
		want          Via
	}{
		{process[0], rf.Rows[start].Via[0], process[0].Ends.To[0].Via, rf.Rows[receive].Via[0]},
		{stream[0], rf.Rows[send].Via[0], stream[0].Ends.To[0].Via, rf.Rows[recv].Via[0]},
	} {
		if tc.got != tc.want {
			t.Errorf("%s consumer via %+v, want the receive row's own via %+v", tc.l.Kind, tc.got, tc.want)
		}
		if !consumerRoles[tc.got.Role] {
			t.Errorf("%s consumer role %q is not a consumer role", tc.l.Kind, tc.got.Role)
		}
		if tc.l.Ends.From[0].Via != tc.producer {
			t.Errorf("%s producer via %+v, want %+v", tc.l.Kind, tc.l.Ends.From[0].Via, tc.producer)
		}
	}
	if stream[0].Ends.To[0].Via.Waits {
		t.Error("the receiver does not wait: waits belongs to the sender's via")
	}
	if process[0].FromProgram != shimP || process[0].ToProgram != launcherP {
		t.Errorf("process line %s -> %s", process[0].FromProgram, process[0].ToProgram)
	}
	rep := Check(pl, []*RowFile{rf}, j)
	wantNoFaults(t, rep, "V1 via", "P1 program", "A1 rows")

	process[0].Ends.To[0].Via = process[0].Ends.From[0].Via
	rep = Check(pl, []*RowFile{rf}, j)
	if len(rep.Faults["V1 via"]) == 0 {
		t.Fatal("V1 did not report a consumer that carries the producer's via")
	}
}

// A GitHub webhook line runs from the thing GitHub, which has no code end, to the handler. The row's
// own serving via is the handler end's via, so the line says GitHub waits for the handler's answer.
// A row with no via is served as the
// route it names; a via that is not the serving end's is not used, and V1 reports it.
func TestGitHubWebhookLineKeepsTheRowsServingVia(t *testing.T) {
	const github, receiver, other = "packages/envoy/internal/webhook/github.go", "packages/envoy/internal/intake/receiver/receiver.go", "packages/envoy/internal/other/other.go"
	const route = "POST /webhook/github"
	f := newFixture(t)
	serve := via("http", "", route, "serve")
	serve["waits"] = true
	withVia := f.row("github-webhook", at("packages/envoy/cmd/listener/main.go", 721, "main.main"), to(at(github, 93, "webhook.GitHubHandler$1")), serve)
	bare := f.row("github-webhook", at("packages/envoy/cmd/listener/main.go", 722, "main.main"), to(at(receiver, 148, "receiver.Handler$1")))
	wrong := f.row("github-webhook", at("packages/envoy/cmd/listener/main.go", 723, "main.main"), to(at(other, 300, "other.Handler$1")), via("github", "", route, "call"))
	for _, i := range []int{withVia, bare, wrong} {
		f.rows[i]["name"] = route
	}
	f.rows[bare]["via"] = []map[string]any{}
	rf := f.file()
	pl := placementOf(t, []string{listenerP, dispatchP, legiondP}, nil, map[string][]string{
		"main.main": {listenerP}, "webhook.GitHubHandler$1": {listenerP}, "receiver.Handler$1": {dispatchP}, "other.Handler$1": {legiondP},
	}, nil)
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 3)
	byLine := map[int]*Line{}
	for _, l := range linesNamed(j, "http", route) {
		if l.From != "thing:github" || len(l.Ends.To) != 1 {
			t.Fatalf("a webhook line runs from GitHub to one handler end: %+v", l)
		}
		byLine[l.Ends.To[0].Line] = l
	}
	if len(byLine) != 3 {
		t.Fatalf("webhook lines by handler line: %d, want 3", len(byLine))
	}
	if got := byLine[93]; got.Ends.To[0].Via != rf.Rows[withVia].Via[0] || got.Coupling != "waits" {
		t.Errorf("the handler end carries the row's serving via and the line waits: via %+v, coupling %q", got.Ends.To[0].Via, got.Coupling)
	}
	if got := byLine[148]; got.Ends.To[0].Via.Role != "serve" || got.Ends.To[0].Via.Waits || got.Coupling != "" {
		t.Errorf("a row with no via is served as its route, claiming no wait: via %+v, coupling %q", got.Ends.To[0].Via, got.Coupling)
	}
	rep := Check(pl, []*RowFile{rf}, j)
	if n := len(rep.Faults["V1 via"]); n != 1 || !strings.Contains(fmt.Sprint(rep.Faults["V1 via"][0]), other+":300") {
		t.Errorf("V1 reports only the row whose via is not the serving end's (line 300): %+v", rep.Faults["V1 via"])
	}
}

// Parts are programs, placed by the placement, never by folder or a slice part: code that only the
// pod launcher or probe-image runs is never put into the worker session program, though all three
// live in one folder.
func TestLauncherAndProbeAreTheirOwnPrograms(t *testing.T) {
	f := newFixture(t)
	probeImport := "example.com/m/agent/cmd/probe-image"
	f.entries = []map[string]any{
		{"name": "legion worker-shim", "file": "packages/daemon/internal/clicmd/shim.go", "line": 10},
		{"name": "legion launcher", "file": "packages/daemon/internal/clicmd/launcher.go", "line": 20},
		{"name": probeImport, "file": "packages/agent/cmd/probe-image/main.go", "line": 5},
		{"name": "example.com/m/daemon/cmd/legiond", "file": "packages/daemon/cmd/legiond/main.go", "line": 9},
	}
	f.reach = map[string][]string{
		"worker.Loop":   {"legion worker-shim"},
		"worker.Launch": {"legion launcher"},
		"worker.Probe":  {probeImport},
		"intake.Read$1": {"example.com/m/daemon/cmd/legiond"},
	}
	loop := f.row("nats", at("packages/daemon/internal/worker/loop.go", 5, "worker.Loop"), nil, via("nats", "", "work.loop", "publish"))
	launch := f.row("nats", at("packages/daemon/internal/worker/launch.go", 5, "worker.Launch"), nil, via("nats", "", "work.launch", "publish"))
	probe := f.row("nats", at("packages/daemon/internal/worker/probe.go", 5, "worker.Probe"), nil, via("nats", "", "work.probe", "publish"))
	f.row("nats", at("packages/daemon/internal/intake/read.go", 3, "intake.Read"), to(at("packages/daemon/internal/intake/read.go", 9, "intake.Read$1")), via("nats", "", "work.*", "subscribe"))
	rf := f.file()
	pl := ProvisionalPlacement(rf, []string{"packages/agent/cmd/probe-image", "packages/daemon/cmd/legiond"}, "fixture")
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 4)
	want := map[int]string{loop: shimP, launch: launcherP, probe: "prog:packages/agent/cmd/probe-image"}
	for index, program := range want {
		file := rf.Rows[index].From[0].File
		found := false
		for _, l := range j.Lines {
			for _, c := range l.Ends.From {
				if c.File != file {
					continue
				}
				found = true
				if c.Program != program || l.FromProgram != program {
					t.Errorf("%s is in program %s (line from %s), want %s", file, c.Program, l.FromProgram, program)
				}
			}
		}
		if !found {
			t.Errorf("%s is in no line", file)
		}
	}
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "P1 program", "V1 via", "N1 reader", "N2 subject", "A1 rows")
}

// HTTP: a call reaches the route its own server would pick.
func TestHTTPPrecedence(t *testing.T) {
	f := newFixture(t)
	serve := func(store, route string, handler any) int {
		return f.row("http", at("packages/envoy/internal/api/routes.go", 1, "api.routes"), handler, via("http", store, route, "serve"))
	}
	h := func(line int, symbol string) []any { return to(at("packages/envoy/internal/api/h.go", line, symbol)) }
	disp, list := "packages/envoy/cmd/dispatch", "packages/envoy/cmd/listener"
	serve(disp, "GET /api/v1/issues/{key}", h(10, "api.getIssue"))
	serve(disp, "GET /api/v1/issues/new", h(20, "api.newIssueForm"))
	serve(disp, "GET /api/v1/{rest...}", h(30, "api.rest"))
	serve(list, "GET /api/v1/issues/{key}", h(40, "api.listenerIssue"))
	blobs := serve(disp, "GET /api/v1/blobs/{id}", open("the handler is a variable"))
	serve(disp, "GET /", h(50, "api.notFound"))
	serve(disp, "GET /api/v2/docs/{id}", h(60, "api.doc"))
	serve(disp, "GET /api/v2/docs/{id}/raw", h(70, "api.docRaw"))
	call := func(store, route string) int {
		return f.row("http", at("packages/daemon/internal/client/client.go", len(f.rows)+1, "client.Get"), open("the client"), via("http", store, route, "call"))
	}
	named := call("dispatch", "GET /api/v1/issues/{key}")
	unnamed := call("", "GET /api/v1/issues/{key}")
	unresolved := call("dispatch", "GET /api/v1/blobs/{id}")
	catchAll := call("dispatch", "GET /api/v2/nothing")
	unnamedPrefix := call("", "GET /api/v1/other/{x}")
	slashedVia := via("http", "dispatch", "GET /api/v2/docs/{x}", "call")
	slashedVia["escaped"] = false
	slashed := f.row("http", at("packages/web/src/api.ts", 3, "getDoc"), open("the client"), slashedVia)
	rf := f.file()
	pl := placementOf(t, []string{dispatchP, legiondP, listenerP, webP}, nil,
		map[string][]string{"client.Get": {legiondP}, "api.getIssue": {dispatchP}, "api.listenerIssue": {listenerP}},
		map[string][]string{"packages/web/src/api.ts": {webP}})
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, len(f.rows))

	got := linesNamed(j, "http", "GET /api/v1/issues/{key}")
	if len(got) != 1 || got[0].FromProgram != legiondP || got[0].ToProgram != dispatchP {
		t.Fatalf("named-server call: %d lines %+v", len(got), got)
	}
	if !slices.Equal(got[0].AlsoLiteral, []string{"GET /api/v1/issues/new"}) {
		t.Errorf("literal alternatives %v", got[0].AlsoLiteral)
	}
	if s := statusOf(j, named); len(s.Lines) != 1 {
		t.Errorf("named-server call is in %d lines", len(s.Lines))
	}
	for _, l := range j.Lines {
		if l.ToProgram == listenerP || l.Name == "GET /api/v1/{rest...}" || l.Name == "GET /api/v1/issues/new" {
			t.Errorf("line %s -> %s %s: the call does not reach it", l.FromProgram, l.ToProgram, l.Name)
		}
	}
	wantHeld(t, j, unnamed, heldOpen, "several servers")
	wantHeld(t, j, unresolved, heldOpen, "no resolved handler")
	wantHeld(t, j, blobs, heldOpen, "not resolved")
	wantHeld(t, j, catchAll, heldOpen, "no route read takes the call")
	wantHeld(t, j, unnamedPrefix, heldOpen, "only prefix routes")
	docs := linesNamed(j, "http", "GET /api/v2/docs/{id}")
	if len(docs) != 1 || docs[0].FromProgram != webP || !slices.Equal(docs[0].AlsoSlashed, []string{"GET /api/v2/docs/{id}/raw"}) {
		t.Errorf("slashed call: %+v", docs)
	}
	if s := statusOf(j, slashed); len(s.Lines) != 1 {
		t.Errorf("slashed call row is in %d lines", len(s.Lines))
	}
	rep := Check(pl, []*RowFile{rf}, j)
	wantNoFaults(t, rep, "C0 takes", "C1 server", "C2 literal", "C3 winner", "C4 also", "C5 dropped", "C6 handler", "C7 name")

	l := got[0]
	l.Ends.To[0].Via.Name = "GET /api/v1/{rest...}"
	l.AlsoLiteral = nil
	rep = Check(pl, []*RowFile{rf}, j)
	for _, k := range []string{"C3 winner", "C4 also", "C6 handler"} {
		if len(rep.Faults[k]) == 0 {
			t.Errorf("%s did not report a call joined to a less specific route without its alternatives", k)
		}
	}
	l.ToProgram = listenerP
	if rep = Check(pl, []*RowFile{rf}, j); len(rep.Faults["C1 server"]) == 0 {
		t.Error("C1 did not report a call joined to a server its store does not name")
	}
}

// NATS: a name with no fixed word joins nothing; a reader must be resolved and its filter known;
// a key-value use needs its bucket; a publish whose readers are resolved still reaches only
// subscriptions whose filter its subject fits.
func TestNATSRules(t *testing.T) {
	f := newFixture(t)
	reader := at("packages/daemon/internal/intake/consume.go", 20, "intake.consume$1")
	f.row("nats", at("packages/daemon/internal/intake/consume.go", 10, "intake.consume"), to(reader), via("jetstream", "NOTES", "notes.issue.>", "subscribe"))
	noFilter := f.row("nats", at("packages/daemon/internal/intake/consume.go", 11, "intake.consume"), to(reader), func() map[string]any {
		v := via("jetstream", "", "", "subscribe")
		v["open"] = "the filter is decided at run time"
		return v
	}())
	unresolvedReader := f.row("nats", at("packages/daemon/internal/intake/other.go", 5, "intake.other"), open("the handler is a parameter"), via("nats", "", "notes.issue.>", "subscribe"))
	resolved := f.row("nats", at("packages/envoy/internal/outbox/batch.go", 9, "outbox.send"), to(reader),
		via("jetstream", "NOTES", "notes.issue.>", "publish"), via("jetstream", "NOTES", "notes.agent.>", "publish"))
	wildcard := f.row("nats", at("packages/envoy/internal/outbox/any.go", 3, "outbox.any"), nil, via("nats", "", ">", "publish"))
	kvNoBucket := f.row("nats", at("packages/envoy/internal/kv/kv.go", 3, "kv.put"), nil, via("nats-kv", "", "", "write"))
	kv := f.row("nats", at("packages/envoy/internal/kv/kv.go", 9, "kv.put"), nil, via("nats-kv", "SESSIONS", "", "write"))
	rf := f.file()
	pl := placementOf(t, []string{dispatchP, legiondP}, nil, map[string][]string{
		"intake.consume$1": {legiondP}, "intake.consume": {legiondP}, "intake.other": {legiondP}, "outbox.send": {dispatchP}, "outbox.any": {dispatchP}, "kv.put": {dispatchP},
	}, nil)
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, len(f.rows))
	var nats []*Line
	for _, l := range j.Lines {
		if l.Kind == "nats" {
			nats = append(nats, l)
		}
	}
	if len(nats) != 1 || nats[0].Name != "notes.issue.>" || nats[0].FromProgram != dispatchP || nats[0].ToProgram != legiondP {
		t.Fatalf("NATS lines: %+v", nats)
	}
	for _, c := range nats[0].Ends.From {
		if c.Via.Name != "notes.issue.>" {
			t.Errorf("publish of %s joined to the notes.issue.> reader", c.Via.Name)
		}
	}
	if s := statusOf(j, resolved); len(s.Lines) != 1 {
		t.Errorf("resolved publish row is in %d lines", len(s.Lines))
	}
	wantHeld(t, j, noFilter, heldOpen, "filter is not resolved")
	wantHeld(t, j, unresolvedReader, heldOpen, "reader is not resolved")
	wantHeld(t, j, wildcard, heldOpen, "no subscriber")
	wantHeld(t, j, kvNoBucket, heldOpen, "bucket is not resolved")
	if l := linesNamed(j, "nats-kv", "bucket SESSIONS"); len(l) != 1 || l[0].ToProgram != "thing:nats|kv:SESSIONS" || statusOf(j, kv).Lines == nil {
		t.Errorf("KV line: %+v", l)
	}
	rep := Check(pl, []*RowFile{rf}, j)
	wantNoFaults(t, rep, "N1 reader", "N2 subject", "V1 via", "A1 rows")
	nats[0].Ends.From[0].Via.Name = "notes.agent.>"
	if rep = Check(pl, []*RowFile{rf}, j); len(rep.Faults["N2 subject"]) == 0 {
		t.Error("N2 did not report a subject that fits no consumer filter")
	}
}

func TestNamesMatchNeedsAFixedWord(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"a.b", "a.*", true}, {"a.b.c", "a.>", true}, {"a.b", "a.c", false}, {">", "a.b", false}, {"*", "a", false}, {"*.*", "a.b", false}, {"a.b", "a.b.c", false},
	} {
		if got := namesMatch("nats", tc.a, tc.b); got != tc.want {
			t.Errorf("namesMatch(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// Rows: a test harness's end joins nothing and is test-only; an end no placement names is "end
// not placed"; two ends in one program are not a crossing between programs.
func TestHeldReasons(t *testing.T) {
	f := newFixture(t)
	seedCall := f.row("http", at("packages/envoy/cmd/dispatch-seed/main.go", 5, "seed.main"), open("c"), via("http", "dispatch", "GET /api/v1/issues/{key}", "call"))
	unknown := f.row("http", at("packages/x/y.go", 5, "y.call"), open("c"), via("http", "dispatch", "GET /api/v1/issues/{key}", "call"))
	self := f.row("http", at("packages/envoy/internal/self/self.go", 5, "self.call"), open("c"), via("http", "dispatch", "GET /api/v1/issues/{key}", "call"))
	f.row("http", at("packages/envoy/internal/api/routes.go", 1, "api.routes"), to(at("packages/envoy/internal/api/h.go", 10, "api.getIssue")), via("http", "packages/envoy/cmd/dispatch", "GET /api/v1/issues/{key}", "serve"))
	rf := f.file()
	pl := placementOf(t, []string{dispatchP}, []string{seedP}, map[string][]string{"seed.main": {seedP}, "self.call": {dispatchP}, "api.getIssue": {dispatchP}}, nil)
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 4)
	wantHeld(t, j, seedCall, heldTestOnly, seedP)
	wantHeld(t, j, unknown, heldUnplaced, "y.call")
	wantHeld(t, j, self, heldSame, dispatchP)
	if len(j.Lines) != 0 {
		t.Errorf("lines: %d, want none", len(j.Lines))
	}
}

func TestAccountingCheckFires(t *testing.T) {
	f := newFixture(t)
	f.row("http", at("packages/x/y.go", 5, "y.call"), open("c"), via("http", "dispatch", "GET /a", "call"))
	rf := f.file()
	pl := placementOf(t, []string{dispatchP}, nil, map[string][]string{}, nil)
	j := Join(pl, []*RowFile{rf})
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "A1 rows")
	j.Rows[0].Category = ""
	if rep := Check(pl, []*RowFile{rf}, j); len(rep.Faults["A1 rows"]) == 0 {
		t.Error("A1 did not report a row that ends nowhere")
	}
}

// The row id is the one a Python joiner computes: computed for this row with
// jq -cSj 'del(.from[].reach) | if (.to|type)=="array" then del(.to[].reach) else . end' | sha256sum
func TestRowIDMatchesPython(t *testing.T) {
	row := `{"kind":"http","name":"GET /é","from":[{"file":"a.go","line":1,"col":2,"symbol":"f","expr":"x(\"<y>\")\t","reach":["legion"]}],"join":{"by":"route","detail":"d"},"to":[{"file":"b.go","line":3,"col":4,"symbol":"g","reach":["legiond"]}],"via":[{"medium":"http","name":"GET /é","role":"call","how":"h"}]}`
	got, err := RowID(json.RawMessage(row))
	if err != nil {
		t.Fatal(err)
	}
	if want := "sha256:81458cb5ea900473515b256155fb040394088f2b7813b05b40f21e1297dafdba"; got != want {
		t.Errorf("RowID = %s, want %s", got, want)
	}
}

// These values were computed independently, by a Bun script with BigInt
// arithmetic and Bun's SHA-256, for seed 66a79e824470cc3c743e281651d9d030.
func TestDrawMatchesIndependentStream(t *testing.T) {
	seed, _ := hex.DecodeString("66a79e824470cc3c743e281651d9d030")
	for _, tc := range []struct {
		size    int
		want    []int
		counter uint64
	}{
		{107, []int{3, 106, 99, 69, 103, 21, 54, 65, 64, 0, 34, 105, 43, 97, 11, 45, 4, 20, 27, 71}, 20},
		{21, []int{3, 4, 6, 19, 13, 15, 1, 5, 7, 17, 2, 10, 12, 0, 11, 14, 16, 18, 8, 9}, 20},
		{830, []int{228, 802, 225, 404, 330, 219, 576, 621, 511, 299, 746, 105, 610, 40, 639, 767, 270, 3, 48, 337}, 20},
		{20, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19}, 0},
	} {
		got, counter := Draw(seed, tc.size, 20, 0)
		if !slices.Equal(got, tc.want) || counter != tc.counter {
			t.Errorf("Draw(%d) = %v (counter %d), want %v (counter %d)", tc.size, got, counter, tc.want, tc.counter)
		}
	}
	want := []uint64{5156701878889224683, 848506359849764578, 3401818397514403282, 5464197405137840051, 7863720291405962540, 7309719440965016316}
	var counter uint64
	for i, w := range want {
		var v uint64
		v, counter = uniform(seed, counter, 1<<63+1)
		if v != w {
			t.Fatalf("value %d = %d, want %d", i, v, w)
		}
	}
	if counter != 13 {
		t.Errorf("counter after 6 values = %d, want 13", counter)
	}
}

// With --each-program from, the draw adds one line, from the same seeded stream, for each
// from-program the n lines miss (each bundling program then appears in the http sample), and
// the gate re-draws the same extras from the review record.
func TestSampleAddsALinePerMissingFromProgram(t *testing.T) {
	seed, _ := hex.DecodeString("66a79e824470cc3c743e281651d9d030")
	var lines []FactLine
	add := func(prog string, n int) {
		for range n {
			l := FactLine{ID: fmt.Sprintf("sha256:%03d", len(lines)), Gates: []string{"http"}}
			l.Programs.From = prog
			lines = append(lines, l)
		}
	}
	add("prog:a", 30)
	add("prog:b", 1)
	add("prog:a", 30)
	add("prog:c", 3)
	add("prog:d", 2)
	pop, digest := Population(lines, "http")
	plain, none := SamplePicks(seed, pop, 5, "")
	want, _ := Draw(seed, len(pop), 5, 0)
	if !slices.Equal(plain, want) || none != 0 {
		t.Fatalf("without each-program: %v (%d extras), want Draw's %v", plain, none, want)
	}
	picks, extras := SamplePicks(seed, pop, 5, "from")
	if !slices.Equal(picks[:5], plain) {
		t.Errorf("the first n picks %v differ from Draw's %v", picks[:5], plain)
	}
	covered, all := map[string]bool{}, map[string]bool{}
	for _, i := range plain {
		covered[pop[i].Programs.From] = true
	}
	for _, l := range pop {
		all[l.Programs.From] = true
	}
	if extras != len(all)-len(covered) || len(picks) != 5+extras {
		t.Errorf("extras %d (picks %d), want one per from-program the 5 miss: %d", extras, len(picks), len(all)-len(covered))
	}
	got := map[string]bool{}
	for _, i := range picks {
		got[pop[i].Programs.From] = true
	}
	if len(got) != len(all) || len(slices.Compact(slices.Sorted(slices.Values(picks)))) != len(picks) {
		t.Errorf("picks %v cover %v, want every from-program once over distinct lines", picks, got)
	}
	if again, _ := SamplePicks(seed, pop, 5, "from"); !slices.Equal(again, picks) {
		t.Errorf("the draw is not repeatable: %v then %v", picks, again)
	}
	dir := t.TempDir()
	rec := Review{Key: "http", Seed: hex.EncodeToString(seed), N: 5, EachProgram: "from", PopulationDigest: digest}
	for _, i := range picks {
		rec.Sampled = append(rec.Sampled, pop[i].ID)
		rec.Verdicts = append(rec.Verdicts, Verdict{ID: pop[i].ID, Verdict: "right"})
	}
	for _, tc := range []struct {
		verdicts int
		passed   bool
	}{{len(rec.Verdicts), true}, {len(rec.Verdicts) - 1, false}} {
		r := rec
		r.Verdicts = rec.Verdicts[:tc.verdicts]
		data, _ := json.Marshal(r)
		if err := os.WriteFile(filepath.Join(dir, "http-r1.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		g, err := GateFor("http", lines, dir)
		if err != nil || g.Passed != tc.passed {
			t.Errorf("%d of %d verdicts: passed %v (%s), want %v", tc.verdicts, len(picks), g.Passed, g.Why, tc.passed)
		}
	}
}

func TestShortSymbolAndNodes(t *testing.T) {
	for in, want := range map[string]string{
		"(*github.com/x/y/stream.Conn).AckTurnEnd": "(*Conn).AckTurnEnd",
		"github.com/x/y/intake.consume$1$1":        "consume$1$1",
		"(github.com/x/y.T).M[github.com/x/z.Q]":   "(T).M[Q]",
		"getDoc":                                   "getDoc",
	} {
		if got := ShortSymbol(in); got != want {
			t.Errorf("ShortSymbol(%q) = %q, want %q", in, got, want)
		}
	}
	if got := FunctionNode(shimP, "packages/daemon/internal/worker/loop.go", "github.com/x/worker.Loop"); got != "prog:legion worker-shim|pkg:packages/daemon/internal/worker|fn:Loop" {
		t.Errorf("FunctionNode = %s", got)
	}
	for id, want := range map[string]string{dispatchP: "dispatch", shimP: "legion worker-shim", "prog:packages/x/cmd": "x/cmd", webP: "packages/web/src/main.ts"} {
		if got := ProgramName(id); got != want {
			t.Errorf("ProgramName(%s) = %s, want %s", id, got, want)
		}
	}
}

const cipherdP = "prog:packages/envoy/cmd/cipherd"

// The TypeScript cipher client names the secrets broker "broker": its calls reach cipherd's routes.
func TestBrokerStoreReachesCipherd(t *testing.T) {
	f := newFixture(t)
	f.row("http", at("packages/envoy/internal/cipher/api/server.go", 1, "api.Register"), to(at("packages/envoy/internal/cipher/api/h.go", 9, "api.getSecret")),
		via("http", "packages/envoy/cmd/cipherd", "GET /v1/secrets/{name}", "serve"))
	call := f.row("http", at("packages/cipher-client/src/client.ts", 4, "getSecret"), open("the client"), via("http", "broker", "GET /v1/secrets/{x}", "call"))
	rf := f.file()
	pl := placementOf(t, []string{cipherdP, webP}, nil, nil, map[string][]string{"packages/cipher-client/src/client.ts": {webP}})
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 2)
	l := linesNamed(j, "http", "GET /v1/secrets/{name}")
	if len(l) != 1 || l[0].FromProgram != webP || l[0].ToProgram != cipherdP || len(statusOf(j, call).Lines) != 1 {
		t.Fatalf("broker call: lines %+v, row %+v", l, statusOf(j, call))
	}
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "C0 takes", "C1 server", "C6 handler")
}

// A test rig that serves the same route as cipherd, with no server name and a handler only the
// rig runs, is not a second server: a production call still reaches cipherd.
func TestTestRigRouteIsNotASecondServer(t *testing.T) {
	f := newFixture(t)
	f.row("http", at("packages/envoy/internal/cipher/api/server.go", 1, "api.Register"), to(at("packages/envoy/internal/cipher/api/h.go", 9, "api.renew")),
		via("http", "packages/envoy/cmd/cipherd", "POST /v1/enrollments/{x}/renew", "serve"))
	rig := f.row("http", at("packages/envoy/internal/cipher/ciphertest/rig.go", 10, "ciphertest.answer"), to(at("packages/envoy/internal/cipher/ciphertest/rig.go", 10, "ciphertest.answer$1")),
		via("http", "", "POST /v1/enrollments/{x}/renew", "serve"))
	call := f.row("http", at("packages/daemon/internal/client/client.go", 5, "client.Renew"), open("the client"), via("http", "", "POST /v1/enrollments/{x}/renew", "call"))
	rf := f.file()
	rigP := "prog:packages/envoy/internal/cipher/ciphertest/cmd/rig"
	pl := placementOf(t, []string{cipherdP, legiondP}, []string{rigP}, map[string][]string{
		"api.renew": {cipherdP}, "ciphertest.answer$1": {rigP}, "client.Renew": {legiondP},
	}, nil)
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 3)
	if s := statusOf(j, call); len(s.Lines) != 1 {
		t.Fatalf("the call is held: %+v", s)
	}
	wantHeld(t, j, rig, heldTestOnly, rigP)
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "C1 server", "C5 dropped", "C6 handler")
}

// A benchmark command that serves the daemon's GET /legion/v1/state, and that the placement lists
// as not production, is not a second server for a production caller: the call reaches legiond.
func TestNotProductionServerIsNotASecondServer(t *testing.T) {
	const benchDir = "packages/envoy/internal/dispatch/legion/legionbench/cmd"
	f := newFixture(t)
	f.row("http", at("packages/daemon/internal/api/server.go", 1, "api.Routes"), to(at("packages/daemon/internal/api/state.go", 9, "api.state")),
		via("http", "packages/daemon/cmd/legiond", "GET /legion/v1/state", "serve"))
	bench := f.row("http", at(benchDir+"/main.go", 20, "main.serve"), to(at(benchDir+"/main.go", 30, "main.state")),
		via("http", benchDir, "GET /legion/v1/state", "serve"))
	call := f.row("http", at("packages/daemon/internal/worker/client.go", 5, "worker.State"), open("the client"), via("http", "", "GET /legion/v1/state", "call"))
	rf := f.file()
	doc := map[string]any{"format": "legion-placement/1", "commit": "0123456789ab",
		"by_function": map[string][]string{"api.state": {legiondP}, "worker.State": {shimP}, "main.state": {}},
		"programs": []map[string]any{
			{"id": legiondP, "name": "legiond", "kind": "go-main", "entry": map[string]any{"file": "packages/daemon/cmd/legiond/main.go", "line": 1}, "production": map[string]any{"why": "image"}},
			{"id": shimP, "name": "legion worker-shim", "kind": "legion-command", "entry": map[string]any{"file": "packages/daemon/cmd/legion/main.go", "line": 1}, "production": map[string]any{"why": "image"}},
		},
		"not_production": []map[string]any{{"name": benchDir, "id": "prog:" + benchDir, "why": "no release builds it"}}}
	data, _ := json.Marshal(doc)
	p := filepath.Join(t.TempDir(), "placement.json")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	pl, err := ReadPlacement(p)
	if err != nil {
		t.Fatal(err)
	}
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 3)
	l := linesNamed(j, "http", "GET /legion/v1/state")
	if s := statusOf(j, call); len(s.Lines) != 1 || len(l) != 1 || l[0].FromProgram != shimP || l[0].ToProgram != legiondP {
		t.Fatalf("the call: lines %+v, row %+v", l, s)
	}
	if s := statusOf(j, bench); len(s.Lines) != 0 {
		t.Errorf("the benchmark's route is in a line: %+v", s)
	}
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "C1 server", "C5 dropped")
}

// The 1Password store's start of `op` runs in both cipher and cipherd; held as open, the row's
// status names both programs, not only the first.
func TestHeldRowNamesEveryProgram(t *testing.T) {
	const cipherP = "prog:packages/envoy/cmd/cipher"
	f := newFixture(t)
	op := f.row("process", at("packages/envoy/internal/cipher/secretstore/onepassword/op.go", 46, "onepassword.run"), open("no main package builds op"),
		via("process", "child process", "op", "start"))
	rf := f.file()
	pl := placementOf(t, []string{cipherP, cipherdP}, nil, map[string][]string{"onepassword.run": {cipherdP, cipherP}}, nil)
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 1)
	s := statusOf(j, op)
	if s.Category != heldOpen || !slices.Equal(s.Programs, []string{cipherP, cipherdP}) || s.Side != "producer" {
		t.Errorf("held start: %+v", s)
	}
}

// A start of a program no main in the repository builds ("the daemon starts tmux") is a line from
// the starting program to the thing outside|tmux, not an open end.
func TestOutsideProgramStartIsAThingLine(t *testing.T) {
	f := newFixture(t)
	start := f.row("process", at("packages/daemon/internal/tmux/tmux.go", 7, "tmux.NewSession"), map[string]any{"thing": "outside|tmux"},
		via("process", "tmux pane", "tmux", "start"))
	openStart := f.row("process", at("packages/daemon/internal/tmux/tmux.go", 9, "tmux.Run"), open("the program is a variable"), via("process", "", "", "start"))
	rf := f.file()
	pl := placementOf(t, []string{legiondP}, nil, map[string][]string{"tmux.NewSession": {legiondP}, "tmux.Run": {legiondP}}, nil)
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 2)
	l := linesNamed(j, "process", "tmux")
	if len(l) != 1 || l[0].FromProgram != legiondP || l[0].To != "thing:outside|tmux" || statusOf(j, start).Thing != "thing:outside|tmux" {
		t.Fatalf("outside start: lines %+v, row %+v", l, statusOf(j, start))
	}
	if !slices.ContainsFunc(j.Things, func(th Thing) bool { return th.ID == "thing:outside|tmux" && th.Name == "tmux" && th.Code == nil }) {
		t.Errorf("no thing outside|tmux named tmux without code: %+v", j.Things)
	}
	wantHeld(t, j, openStart, heldOpen, "")

	for _, bad := range []string{`{"thing":"git"}`, `{"thing":"outside|"}`, `{"thing":"outside|git","open":"x"}`, `{"where":"git"}`} {
		if _, err := parseRow(json.RawMessage(`{"kind":"process","from":[],"to":` + bad + `}`)); err == nil {
			t.Errorf("to %s was read", bad)
		}
	}
}

// The routes a production program serves that no row's call reaches, by program and prefix. A
// route has a caller only when a line ends at it: a route called only from its own program has
// none, and lists that call as held with its reason. A test rig's route, a route served only with
// a setting (only_when) and a catch-all that answers not found are not served.
func TestRoutesWithoutCaller(t *testing.T) {
	f := newFixture(t)
	const api = "packages/envoy/internal/dispatch/api/"
	serve := func(name string) map[string]any { return via("http", "packages/envoy/cmd/dispatch", name, "serve") }
	f.row("http", at(api+"server.go", 1, "api.Register"), to(at(api+"issues.go", 10, "api.getIssue")), serve("GET /api/v1/issues/{id}"))
	f.row("http", at(api+"server.go", 2, "api.Register"), to(at(api+"issues.go", 20, "api.listComments")), serve("GET /api/v1/issues/{id}/comments"))
	f.row("http", at(api+"server.go", 3, "api.Register"), open("handler value comes from a table"), serve("POST /api/v1/projects"))
	f.row("http", at(api+"server.go", 4, "api.Register"), to(at(api+"admin.go", 30, "api.reindex")), serve("POST /api/v1/admin/reindex"))
	f.row("http", at("packages/envoy/internal/dispatch/dispatchtest/rig.go", 5, "dispatchtest.serve"), to(at("packages/envoy/internal/dispatch/dispatchtest/rig.go", 6, "dispatchtest.health")),
		via("http", "", "GET /healthz", "serve"))
	f.row("http", at("packages/daemon/internal/dispatch/client.go", 7, "dispatch.GetIssue"), open("the client"), via("http", "dispatch", "GET /api/v1/issues/{x}", "call"))
	self := f.row("http", at(api+"jobs.go", 8, "api.reindexLater"), open("the client"), via("http", "dispatch", "POST /api/v1/admin/reindex", "call"))
	hookVia := serve("POST /api/v1/test/reset")
	hookVia["only_when"] = "deps.TestHooksEnabled is set"
	hook := f.row("http", at(api+"server.go", 5, "api.Register"), to(at(api+"hooks.go", 40, "api.reset")), hookVia)
	hookCall := f.row("http", at("packages/daemon/internal/dispatch/client.go", 9, "dispatch.Reset"), open("the client"), via("http", "dispatch", "POST /api/v1/test/reset", "call"))
	catchVia := serve("* /")
	catchVia["answers"] = "not found"
	f.row("http", at(api+"server.go", 6, "api.Register"), to(at(api+"server.go", 50, "api.notFound")), catchVia)
	lost := f.row("http", at("packages/daemon/internal/dispatch/client.go", 11, "dispatch.Page"), open("the client"), via("http", "dispatch", "GET /{page}", "call"))
	rf := f.file()
	rigP := "prog:packages/envoy/internal/dispatch/dispatchtest/cmd/rig"
	pl := placementOf(t, []string{dispatchP, legiondP}, []string{rigP}, map[string][]string{
		"api.getIssue": {dispatchP}, "api.listComments": {dispatchP}, "api.reindex": {dispatchP}, "api.reindexLater": {dispatchP}, "api.reset": {dispatchP},
		"api.notFound": {dispatchP}, "dispatchtest.health": {rigP}, "dispatch.GetIssue": {legiondP}, "dispatch.Reset": {legiondP}, "dispatch.Page": {legiondP},
	}, map[string][]string{api + "server.go": {dispatchP}})
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 11)
	wantHeld(t, j, hook, heldTestOnly, "only when deps.TestHooksEnabled is set")
	wantHeld(t, j, hookCall, heldTestOnly, "POST /api/v1/test/reset (only when deps.TestHooksEnabled is set)")
	wantHeld(t, j, lost, heldOpen, "only its catch-all * / takes the call")
	u := j.Uncalled
	if u.Counts.Served != 4 || u.Counts.WithCaller != 1 || u.Counts.WithoutCaller != 3 || u.Counts.WithHeldCalls != 1 || u.Counts.CatchAlls != 1 {
		t.Fatalf("counts %+v", u.Counts)
	}
	var got, held []string
	for _, g := range u.Groups {
		for _, r := range g.Routes {
			h := "null"
			if r.Handler != nil {
				h = *r.Handler
			}
			got = append(got, fmt.Sprintf("%s %s %s %s %s %s:%d", g.ProgramName, g.Prefix, r.Method, r.Route, h, r.File, r.Line))
			for _, c := range r.HeldCalls {
				held = append(held, fmt.Sprintf("%s %s:%d %s: %s", r.Route, c.File, c.Line, c.Category, c.Why))
			}
		}
	}
	want := []string{
		"dispatch /api/v1/admin POST /api/v1/admin/reindex api.reindex " + api + "admin.go:30",
		"dispatch /api/v1/issues GET /api/v1/issues/{id}/comments api.listComments " + api + "issues.go:20",
		"dispatch /api/v1/projects POST /api/v1/projects null " + api + "server.go:3",
	}
	if !slices.Equal(got, want) {
		t.Errorf("routes without a caller:\n got %q\nwant %q", got, want)
	}
	if s := statusOf(j, self); len(held) != 1 || !strings.HasPrefix(held[0], "/api/v1/admin/reindex "+api+"jobs.go:8 "+heldSame+": ") || s.Category != heldSame {
		t.Errorf("held calls %q (the call from the route's own program is held: %s)", held, s.Category)
	}
	for in, want := range map[string]string{"/v1/enrollments/{x}/renew": "/v1/enrollments", "/healthz": "/healthz", "/a/b/c/d": "/a/b/c", "/": "/", "": "(no pattern)"} {
		if got := routePrefix(in); got != want {
			t.Errorf("routePrefix(%s) = %s, want %s", in, got, want)
		}
	}
	for in, want := range map[string][2]string{"* /debug/pprof/": {"*", "/debug/pprof/"}, "GET /x": {"GET", "/x"}, "/y": {"*", "/y"}, "x.example /z": {"*", "x.example /z"}} {
		if m, r := splitRoute(in); m != want[0] || r != want[1] {
			t.Errorf("splitRoute(%q) = %q %q, want %q", in, m, r, want)
		}
	}
}

// The daemon starts legion/codex-role-server.js, the bundle of a TypeScript entry: a process line
// to that entry, which is then started by code (the Go site), with the release's evidence under also.
func TestBundleStartReachesTheTypeScriptEntry(t *testing.T) {
	f := newFixture(t)
	const codex = "packages/daemon/internal/runtime/codex.go"
	start := f.row("process", at(codex, 37, "runtime.roleServerArgv"), to(map[string]any{"file": "legion/codex-role-server.js", "line": 0, "col": 0, "symbol": ""}),
		via("process", "child process", "legion/codex-role-server.js", "start"))
	stray := f.row("process", at(codex, 40, "runtime.roleServerArgv"), to(map[string]any{"file": "legion/gone.js", "line": 0, "col": 0, "symbol": ""}),
		via("process", "child process", "legion/gone.js", "start"))
	rf := f.file()
	dir := t.TempDir()
	goPl := map[string]any{"format": "legion-placement/1", "commit": "0123456789ab", "by_function": map[string][]string{"runtime.roleServerArgv": {legiondP}},
		"programs": []map[string]any{{"id": legiondP, "name": "legiond", "kind": "go-main", "entry": map[string]any{"file": "packages/daemon/cmd/legiond/main.go", "line": 1},
			"production": map[string]any{"started_by": "image", "why": "the daemon image", "file": "packages/daemon/Dockerfile", "line": 3}}}}
	const roleP = "prog:ts:packages/daemon/src/codex-role-server.ts"
	tsPl := map[string]any{"format": "legion-placement/1", "commit": "0123456789ab",
		"programs": []map[string]any{{"id": roleP, "name": "packages/daemon/src/codex-role-server.ts", "kind": "ts-entry",
			"entry": map[string]any{"file": "packages/daemon/src/codex-role-server.ts", "line": 1}, "outputs": []string{"legion/codex-role-server.js"},
			"production": map[string]any{"started_by": "release", "why": "build.ts bundles it into the release", "file": "packages/daemon/build.ts", "line": 477}}}}
	var paths []string
	for name, doc := range map[string]any{"go.json": goPl, "ts.json": tsPl} {
		data, _ := json.Marshal(doc)
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	slices.Sort(paths)
	pl, err := ReadPlacement(paths...)
	if err != nil {
		t.Fatal(err)
	}
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 2)
	l := linesNamed(j, "process", "legion/codex-role-server.js")
	if len(l) != 1 || l[0].FromProgram != legiondP || l[0].ToProgram != roleP || l[0].To != roleP || len(statusOf(j, start).Lines) != 1 {
		t.Fatalf("bundle start: lines %+v, row %+v", l, statusOf(j, start))
	}
	wantHeld(t, j, stray, heldOpen, "no TypeScript entry lists legion/gone.js in its outputs")
	var prod *Production
	for _, p := range j.Programs {
		if p.ID == roleP {
			prod = p.Production
		}
	}
	if prod == nil || prod.StartedBy != "code" || prod.File != codex || prod.Line != 37 ||
		len(prod.Also) != 1 || prod.Also[0].File != "packages/daemon/build.ts" || prod.Also[0].Line != 477 || !strings.HasPrefix(prod.Also[0].Why, "release: ") {
		t.Errorf("the entry's production: %+v", prod)
	}
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "V1 via", "P1 program", "A1 rows")
	l[0].Ends.To[0].Line = 2
	if rep := Check(pl, []*RowFile{rf}, j); len(rep.Faults["P1 program"]) != 1 {
		t.Errorf("an entry end moved to line 2: P1 faults %d, want 1", len(rep.Faults["P1 program"]))
	}
	l[0].Ends.To[0].Line = 1

	tsPl["programs"] = append(tsPl["programs"].([]map[string]any), map[string]any{"id": "prog:ts:x.ts", "name": "x.ts", "kind": "ts-entry",
		"entry": map[string]any{"file": "x.ts", "line": 1}, "outputs": []string{"legion/codex-role-server.js"}})
	data, _ := json.Marshal(tsPl)
	if err := os.WriteFile(paths[1], data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPlacement(paths...); err == nil || !strings.Contains(err.Error(), "is the output of both") {
		t.Errorf("two entries with one output: err %v", err)
	}
}

// A TypeScript row is placed in the programs whose entry reaches its function when the placement
// names the function ("<file>#<symbol>"); by its file (every program that bundles the file) only
// when it does not, and the join counts the rows that used that fallback.
func TestTypeScriptEndIsPlacedByFunction(t *testing.T) {
	const workerP = "prog:ts:packages/web/src/worker.ts"
	const client = "packages/web/src/client.ts"
	f := newFixture(t)
	byFn := f.row("http", at(client, 3, "send"), open("the path is a run-time value"), via("http", "dispatch", "GET /x", "call"))
	byFile := f.row("http", at(client, 5, "publish"), open("the path is a run-time value"), via("http", "dispatch", "GET /y", "call"))
	goRow := f.row("http", at("packages/daemon/internal/client/client.go", 7, "client.Get"), open("x"), via("http", "dispatch", "GET /z", "call"))
	rf := f.file()
	pl := placementOf(t, []string{webP, workerP, legiondP}, nil,
		map[string][]string{TSFunctionKey(client, "send"): {webP}, "client.Get": {legiondP}},
		map[string][]string{client: {webP, workerP}})
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 3)
	if s := statusOf(j, byFn); !slices.Equal(s.Programs, []string{webP}) {
		t.Errorf("by function: programs %v, want only %s, whose entry reaches send", s.Programs, webP)
	}
	if s := statusOf(j, byFile); !slices.Equal(s.Programs, []string{webP, workerP}) {
		t.Errorf("by file: programs %v", s.Programs)
	}
	if s := statusOf(j, goRow); !slices.Equal(s.Programs, []string{legiondP}) {
		t.Errorf("Go row: programs %v", s.Programs)
	}
	if j.TSRows != 2 || j.TSByFile != 1 {
		t.Errorf("TypeScript rows %d, placed by file %d; want 2 and 1", j.TSRows, j.TSByFile)
	}
}

// A row whose resolved end is a thing outside the programs gives a line between the program and
// that thing, whatever its medium, under its own gate key. The role says which way: the thing
// sends when the program's end receives, serves, subscribes or replies; else the program sends.
// A from end's caller or starter field names the node that does the call or start itself.
func TestThingEndIsALineForEveryKind(t *testing.T) {
	const (
		sp    = "packages/daemon/internal/sessionproxy/sessionproxy.go"
		omps  = "packages/daemon/internal/ompsessions"
		sock  = "the session database's socket (.s.PGSQL.5432)"
		hooks = "packages/pi-legion/src/hooks.ts"
	)
	f := newFixture(t)
	sdk := f.row("http", at("packages/envoy/internal/blob/s3.go", 10, "blob.Put"), map[string]any{"thing": "outside|Amazon S3"},
		via("http", "", "s3.Client.PutObject", "call"))
	plugin := f.row("plugin", at(hooks, 5, "onToolCall"), map[string]any{"thing": "outside|omp"}, via("plugin", "", "tool_call", "receive"))
	cloudSQL := f.row("sql", at(sp, 327, "sessionproxy.connectorDialer.Dial"), map[string]any{"thing": "outside|cloud-sql"},
		via("postgres", "", "Cloud SQL instance", "call"))
	serve := f.row("sql", at(sp, 115, "sessionproxy.Start"), open("the socket's clients are the rows that call it"), via("postgres", omps, sock, "serve"))
	same := f.row("sql", at("packages/daemon/internal/launcher/claude.go", 85, "launcher.sessionDial.connect"), open("the socket's server is the row that serves it"),
		via("postgres", omps, sock, "call"))
	byOmp := at("packages/daemon/internal/launcher/launcher.go", 1456, "launcher.manager.startSession")
	byOmp["caller"] = "thing:outside|omp"
	ompCall := f.row("sql", byOmp, open("the socket's server is the row that serves it"), via("postgres", omps, sock, "call"))
	byJob := map[string]any{"file": ".github/workflows/release.yml", "line": 12, "col": 9, "symbol": "", "starter": "thing:outside|github-actions"}
	jobStart := f.row("process", byJob, map[string]any{"thing": "outside|git"}, via("process", "", "git", "start"))
	rf := f.file()
	pl := placementOf(t, []string{legiondP, launcherP, webP}, nil, map[string][]string{
		"blob.Put": {legiondP}, "sessionproxy.connectorDialer.Dial": {launcherP}, "sessionproxy.Start": {launcherP}, "launcher.sessionDial.connect": {launcherP},
		"launcher.manager.startSession": {launcherP},
	}, map[string][]string{hooks: {webP}})
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 7)
	for _, tc := range []struct {
		row            int
		kind, name     string
		from, to, cite string
	}{
		{sdk, "http", "s3.Client.PutObject", legiondP, "thing:outside|Amazon S3", "packages/envoy/internal/blob/s3.go:10"},
		{plugin, "plugin", "tool_call", "thing:outside|omp", webP, hooks + ":5"},
		{cloudSQL, "postgres", "Cloud SQL instance", launcherP, "thing:outside|cloud-sql", sp + ":327"},
		{ompCall, "postgres", sock, "thing:outside|omp", launcherP, "packages/daemon/internal/launcher/launcher.go:1456"},
		{jobStart, "process", "git", "thing:outside|github-actions", "thing:outside|git", ".github/workflows/release.yml:12"},
	} {
		ls := linesNamed(j, tc.kind, tc.name)
		if len(ls) != 1 || ls[0].FromProgram != tc.from || ls[0].ToProgram != tc.to || !slices.Contains(ls[0].Gates, GateKey(tc.kind, tc.from)) {
			t.Errorf("row %d: lines %+v, want one %s line %s -> %s", tc.row, ls, tc.kind, tc.from, tc.to)
			continue
		}
		var cites []string
		for _, c := range append(slices.Clone(ls[0].Ends.From), ls[0].Ends.To...) {
			cites = append(cites, fmt.Sprintf("%s:%d", c.File, c.Line))
		}
		if !slices.Contains(cites, tc.cite) {
			t.Errorf("row %d: the line cites %v, want %s", tc.row, cites, tc.cite)
		}
	}
	if s := statusOf(j, serve); len(s.Lines) != 1 {
		t.Errorf("the socket's serve row: %+v", s)
	}
	wantHeld(t, j, same, heldSame, launcherP)
	for _, id := range []string{"thing:outside|Amazon S3", "thing:outside|omp", "thing:outside|cloud-sql", "thing:outside|github-actions", "thing:outside|git"} {
		if !slices.ContainsFunc(j.Things, func(th Thing) bool { return th.ID == id && th.Name == strings.TrimPrefix(id, "thing:outside|") }) {
			t.Errorf("no thing %s", id)
		}
	}
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "V1 via", "P1 program", "A1 rows")

	for _, bad := range []string{
		`{"kind":"sql","from":[{"file":"a.go","line":1,"col":1,"symbol":"f","caller":"thing:outside|omp"}],"via":[{"medium":"postgres","name":"x","role":"serve"}]}`,
		`{"kind":"sql","from":[{"file":"a.go","line":1,"col":1,"symbol":"f","caller":"omp"}],"via":[{"medium":"postgres","name":"x","role":"call"}]}`,
		`{"kind":"process","from":[{"file":"a.go","line":1,"col":1,"symbol":"f","starter":"thing:outside|git","caller":"prog:x"}],"via":[{"medium":"process","name":"x","role":"start"}]}`,
		`{"kind":"sql","from":[{"file":"a.go","line":1,"col":1,"symbol":"f"}],"to":[{"file":"b.go","line":1,"col":1,"symbol":"g","caller":"prog:x"}],"via":[{"medium":"postgres","name":"x","role":"call"}]}`,
	} {
		if _, err := parseRow(json.RawMessage(bad)); err == nil {
			t.Errorf("row %s was read", bad)
		}
	}
}

// A NATS publish whose generator resolved its readers reaches only those readers among the readers
// in its own rows file. A reader in another file is one that generator could not see (the Go
// generator does not read TypeScript), so it joins by subject and stream: before this rule the
// TypeScript subscribers to notifications.envoy.deliver.* joined nothing.
func TestResolvedReadersBindOnlyInTheirOwnFile(t *testing.T) {
	const (
		subject = "notifications.envoy.deliver.*"
		tsFile  = "packages/claude-envoy/src/envoy-channel-server.ts"
		tsP     = "prog:ts:packages/claude-envoy/src/envoy-channel-server.ts"
	)
	goRows := newFixture(t)
	goRows.name = "go.generated.json"
	reader := at("packages/daemon/internal/probe/probe.go", 254, "probe.run$1")
	goRows.row("nats", at("packages/daemon/internal/probe/probe.go", 250, "probe.run"), to(reader), via("nats", "", subject, "subscribe"))
	other := at("packages/daemon/internal/relay/relay.go", 40, "relay.pump")
	goRows.row("nats", at("packages/daemon/internal/relay/relay.go", 30, "relay.start"), to(other), via("nats", "", subject, "subscribe"))
	pub := goRows.row("nats", at("packages/envoy/internal/bus/session_consumers.go", 265, "bus.deliver"), to(reader), via("nats", "", subject, "publish"))
	tsRows := newFixture(t)
	tsRows.name = "ts.generated.json"
	tsRows.row("nats", at(tsFile, 2905, "subscribeRelay"), to(at(tsFile, 2913, "pumpRelay")), via("nats", "", subject, "subscribe"))
	pl := placementOf(t, []string{dispatchP, legiondP, shimP, tsP}, nil, map[string][]string{
		"bus.deliver": {dispatchP}, "probe.run$1": {legiondP}, "probe.run": {legiondP}, "relay.pump": {shimP}, "relay.start": {shimP},
	}, map[string][]string{tsFile: {tsP}})
	files := []*RowFile{goRows.file(), tsRows.file()}
	j := Join(pl, files)
	accountingAddsUp(t, j, 4)
	var got []string
	for _, l := range linesNamed(j, "nats", subject) {
		got = append(got, l.FromProgram+" -> "+l.ToProgram)
	}
	slices.Sort(got)
	want := []string{dispatchP + " -> " + legiondP, dispatchP + " -> " + tsP}
	if !slices.Equal(got, want) {
		t.Errorf("publish %d: lines %v, want %v (the Go reader its row does not name stays out)", pub, got, want)
	}
	wantNoFaults(t, Check(pl, files, j), "V1 via", "P1 program", "A1 rows")
	again := newFixture(t)
	again.name = "go.generated.json"
	again.row("nats", at(tsFile, 2905, "subscribeRelay"), to(at(tsFile, 2913, "pumpRelay")), via("nats", "", subject, "subscribe"))
	err := mainJoin([]string{"--out", filepath.Join(t.TempDir(), "joined.json"), "--placement", filepath.Join(t.TempDir(), "placement.json"), files[0].Path, again.file().Path})
	if err == nil || !strings.Contains(err.Error(), "have one name, go.generated.json") {
		t.Errorf("two rows files named go.generated.json: %v", err)
	}
}

// A Kubernetes via's name gives one node per name, and the node keeps the group/version: a kind
// ("apps/v1 Deployment"), a resource the code names without its kind ("apiextensions.k8s.io/v1
// resource:customresourcedefinitions") and a subresource ("v1 subresource:pods/exec"). Before,
// the last word alone was the kind, so "resource:customresourcedefinitions" became a kind.
func TestKubernetesThingKeepsGroupVersion(t *testing.T) {
	const op = "packages/daemon/internal/k8s/operator.go"
	f := newFixture(t)
	for i, name := range []string{"apps/v1 Deployment", "apps/v1 Deployment", "apiextensions.k8s.io/v1 resource:customresourcedefinitions",
		"apiextensions.k8s.io/v1 CustomResourceDefinition", "v1 subresource:pods/exec", "Pod", "v1 pods/log extra", "v1 resource:pods/log"} {
		f.row("kubernetes", at(op, 10+i, "k8s.apply"), nil, via("kubernetes", "", name, "create"))
	}
	pl := placementOf(t, []string{launcherP}, nil, map[string][]string{"k8s.apply": {launcherP}}, nil)
	rf := f.file()
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 8)
	var got []string
	for _, l := range j.Lines {
		th := ""
		for _, x := range j.Things {
			if x.ID == l.ToProgram {
				th = x.Name
			}
		}
		got = append(got, fmt.Sprintf("%s %s (%s) rows %d", l.Name, l.ToProgram, th, len(l.Rows)))
	}
	slices.Sort(got)
	want := []string{
		"Pod thing:kubernetes|kind:Pod (Kubernetes Pod) rows 1",
		"apiextensions.k8s.io/v1 CustomResourceDefinition thing:kubernetes|apiextensions.k8s.io/v1|kind:CustomResourceDefinition (Kubernetes CustomResourceDefinition (apiextensions.k8s.io/v1)) rows 1",
		"apiextensions.k8s.io/v1 resource:customresourcedefinitions thing:kubernetes|apiextensions.k8s.io/v1|resource:customresourcedefinitions (the customresourcedefinitions resource (apiextensions.k8s.io/v1)) rows 1",
		"apps/v1 Deployment thing:kubernetes|apps/v1|kind:Deployment (Kubernetes Deployment (apps/v1)) rows 2",
		"v1 subresource:pods/exec thing:kubernetes|v1|subresource:pods/exec (the pods/exec subresource (v1)) rows 1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("lines:\n got %q\nwant %q", got, want)
	}
	wantHeld(t, j, 6, heldOpen, `not resolved ("v1 pods/log extra")`)
	wantHeld(t, j, 7, heldOpen, `not resolved ("v1 resource:pods/log")`)
	for id, want := range map[string]bool{"thing:kubernetes|apps/v1|kind:Deployment": true, "thing:kubernetes|kind:Pod": true, "thing:kubernetes|v1|subresource:pods/exec": true,
		"thing:kubernetes|apps/v1|Deployment": false, "thing:kubernetes|kind:": false, "thing:kubernetes|v1|resource:pods/log": false} {
		if actorNode(id) != want {
			t.Errorf("actorNode(%s) = %v", id, !want)
		}
	}
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "V1 via", "P1 program", "A1 rows")
}

// The placement lane's start rows (a release job's step, an image's ENTRYPOINT, a shipped script)
// name their starter; a start resolved to a command's run function reaches that command's own
// receive row, so the line runs from the starter to the command's program.
func TestStarterRowReachesTheCommandItStarts(t *testing.T) {
	const run = "packages/daemon/internal/clicmd/launcher.go"
	f := newFixture(t)
	f.row("process", at(run, 4, "clicmd.launcherRunE"), to(at(run, 4, "clicmd.launcherRunE")), via("process", "", "legion launcher", "receive"))
	step := map[string]any{"file": "packages/daemon/docker/worker.Dockerfile", "line": 30, "col": 1, "symbol": "", "starter": "thing:outside|container runtime"}
	image := f.row("process", step, to(at(run, 4, "clicmd.launcherRunE")), via("process", "child process", "legion launcher", "start"))
	script := map[string]any{"file": "packages/daemon/docker/probe.sh", "line": 2, "col": 1, "symbol": "", "starter": shimP}
	byShim := f.row("process", script, to(at(run, 4, "clicmd.launcherRunE")), via("process", "child process", "legion launcher", "start"))
	pl := placementOf(t, []string{launcherP, shimP}, nil, map[string][]string{"clicmd.launcherRunE": {launcherP}}, nil)
	rf := f.file()
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 3)
	var got []string
	for _, l := range linesNamed(j, "process", "legion launcher") {
		got = append(got, l.FromProgram+" -> "+l.ToProgram+" by "+l.Ends.From[0].PlacedBy)
	}
	slices.Sort(got)
	want := []string{shimP + " -> " + launcherP + " by starter", "thing:outside|container runtime -> " + launcherP + " by starter"}
	if !slices.Equal(got, want) {
		t.Errorf("rows %d and %d: lines %q, want %q", image, byShim, got, want)
	}
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "V1 via", "P1 program", "A1 rows")
}

// The JetStream server answers for a stream: a request to its API subject is a line from the
// program to thing:nats|stream:<S>, and a subscription to its advisories a line from the stream to
// the program (a row's to {"thing": "nats|stream:<S>"}). A wildcard is not a stream.
func TestJetStreamAPIIsALineToTheStream(t *testing.T) {
	const ci = "packages/envoy/cmd/listener/"
	f := newFixture(t)
	info := f.row("nats", at(ci+"ci_stream.go", 38, "main.streamInfo"), map[string]any{"thing": "nats|stream:ENVOY_CI_COPIES"},
		via("nats", "", "$JS.API.STREAM.INFO.ENVOY_CI_COPIES", "request"))
	adv := f.row("nats", at(ci+"ci_copy_epoch.go", 52, "main.watchCopies"), map[string]any{"thing": "nats|stream:ENVOY_CI_COPIES"},
		via("nats", "", "$JS.EVENT.ADVISORY.STREAM.CREATED.ENVOY_CI_COPIES", "subscribe"))
	pl := placementOf(t, []string{listenerP}, nil, map[string][]string{"main.streamInfo": {listenerP}, "main.watchCopies": {listenerP}}, nil)
	rf := f.file()
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 2)
	const stream = "thing:nats|stream:ENVOY_CI_COPIES"
	for _, tc := range []struct {
		row            int
		name, from, to string
	}{{info, "$JS.API.STREAM.INFO.ENVOY_CI_COPIES", listenerP, stream}, {adv, "$JS.EVENT.ADVISORY.STREAM.CREATED.ENVOY_CI_COPIES", stream, listenerP}} {
		if ls := linesNamed(j, "nats", tc.name); len(ls) != 1 || ls[0].FromProgram != tc.from || ls[0].ToProgram != tc.to {
			t.Errorf("row %d: lines %+v, want one nats line %s -> %s", tc.row, ls, tc.from, tc.to)
		}
	}
	if !slices.ContainsFunc(j.Things, func(th Thing) bool {
		return th.ID == stream && th.Name == "stream ENVOY_CI_COPIES" && th.Parent == "thing:nats"
	}) {
		t.Errorf("things %+v: no %s under thing:nats", j.Things, stream)
	}
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "V1 via", "P1 program", "A1 rows")
	for _, bad := range []string{`{"thing":"nats|stream:*"}`, `{"thing":"nats|stream:"}`, `{"thing":"nats|kv:SESSIONS"}`} {
		if _, err := parseRow(json.RawMessage(`{"kind":"nats","from":[],"to":` + bad + `}`)); err == nil {
			t.Errorf("to %s was read", bad)
		}
	}
}

// A subscription to a subject only the NATS server sends (the auth callout) is a line from the
// server, thing:nats, to the program. A program's connection to the server (a call, named "NATS
// connection") is a line from each program that runs the connect, a shared helper too, to the
// server. No other role may name the server.
func TestNATSServerSendsItsOwnSubjects(t *testing.T) {
	f := newFixture(t)
	callout := f.row("nats", at("packages/envoy/internal/cipher/natscallout/level_hub.go", 211, "natscallout.(*Service).deliver"), map[string]any{"thing": "nats"},
		via("nats", "", "$SYS.REQ.USER.AUTH", "subscribe"))
	connVia := via("nats", "", "NATS connection", "call")
	connVia["waits"] = true
	connect := f.row("nats", at("packages/envoy/internal/natsconn/connect.go", 31, "natsconn.Connect"), map[string]any{"thing": "nats"}, connVia)
	pl := placementOf(t, []string{listenerP, legiondP, dispatchP}, nil, map[string][]string{
		"natscallout.(*Service).deliver": {listenerP}, "natsconn.Connect": {dispatchP, legiondP, listenerP},
	}, nil)
	rf := f.file()
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 2)
	var conns []string
	for _, l := range linesNamed(j, "nats", "NATS connection") {
		conns = append(conns, l.FromProgram+" -> "+l.ToProgram)
	}
	slices.Sort(conns)
	if want := []string{legiondP + " -> thing:nats", dispatchP + " -> thing:nats", listenerP + " -> thing:nats"}; !slices.Equal(conns, want) {
		t.Errorf("row %d: connection lines %q, want %q", connect, conns, want)
	}
	if ls := linesNamed(j, "nats", "$SYS.REQ.USER.AUTH"); len(ls) != 1 || ls[0].FromProgram != "thing:nats" || ls[0].ToProgram != listenerP {
		t.Errorf("row %d: lines %+v, want one nats line thing:nats -> %s", callout, ls, listenerP)
	}
	if !slices.ContainsFunc(j.Things, func(th Thing) bool { return th.ID == "thing:nats" && th.Name == "NATS" && th.Parent == "" }) {
		t.Errorf("things %+v: no thing:nats named NATS", j.Things)
	}
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "V1 via", "P1 program", "A1 rows")
	bad := `{"kind":"nats","from":[{"file":"a.go","line":1,"col":1,"symbol":"x"}],"via":[{"medium":"nats","name":"x","role":"publish"}],"to":{"thing":"nats"}}`
	if _, err := parseRow(json.RawMessage(bad)); err == nil {
		t.Error("a publish to the NATS server was read")
	}
}

// A from end's subscriber field names the node that reads the subscription: Redpanda Connect runs
// the config whose nats_jetstream input is the end. The consumer is that node, cited at the end,
// and a publish whose subject fits the filter reaches it through the stream. A YAML end is not a
// TypeScript end.
func TestSubscriberFieldNamesTheReader(t *testing.T) {
	const yaml = "packages/envoy/internal/dispatch/telemetry/reader/redpanda-connect.yaml"
	f := newFixture(t)
	input := map[string]any{"file": yaml, "line": 27, "col": 9, "symbol": "input.broker.inputs[0].nats_jetstream", "subscriber": "thing:outside|redpanda-connect"}
	sub := f.row("nats", input, open("Redpanda Connect reads the messages; its code is outside the repository"),
		via("jetstream", "ENVOY_NOTIFICATIONS", "notifications.dispatch.>", "subscribe"))
	pub := f.row("nats", at("packages/envoy/internal/dispatch/notify.go", 40, "dispatch.notify"), to(map[string]any{"file": yaml, "line": 27, "col": 9, "symbol": "input.broker.inputs[0].nats_jetstream"}),
		via("jetstream", "ENVOY_NOTIFICATIONS", "notifications.dispatch.issue", "publish"))
	pl := placementOf(t, []string{dispatchP}, nil, map[string][]string{"dispatch.notify": {dispatchP}}, nil)
	rf := f.file()
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 2)
	ls := linesNamed(j, "nats", "notifications.dispatch.>")
	if len(ls) != 1 || ls[0].FromProgram != dispatchP || ls[0].ToProgram != "thing:outside|redpanda-connect" || ls[0].Through != "thing:nats|stream:ENVOY_NOTIFICATIONS" ||
		len(ls[0].Ends.To) != 1 || ls[0].Ends.To[0].PlacedBy != "subscriber" || ls[0].Ends.To[0].File != yaml {
		t.Errorf("rows %d and %d: lines %+v, want one line dispatch -> redpanda-connect through the stream, cited at the input", sub, pub, ls)
	}
	if j.TSRows != 0 {
		t.Errorf("TypeScript rows %d: a YAML end is not a TypeScript end", j.TSRows)
	}
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "N1 reader", "N2 subject", "V1 via", "P1 program", "A1 rows")
	for _, bad := range []string{
		`{"kind":"nats","from":[{"file":"a.yaml","line":1,"col":1,"symbol":"x","subscriber":"thing:outside|redpanda-connect"}],"via":[{"medium":"jetstream","name":"x","role":"publish"}]}`,
		`{"kind":"nats","from":[{"file":"a.yaml","line":1,"col":1,"symbol":"x","subscriber":"thing:outside|r","caller":"prog:x"}],"via":[{"medium":"jetstream","name":"x","role":"subscribe"},{"medium":"http","name":"x","role":"call"}]}`,
	} {
		if _, err := parseRow(json.RawMessage(bad)); err == nil {
			t.Errorf("row %s was read", bad)
		}
	}
}

// A key-value via's end is often a shared helper (bus.KeyValue.Get) that every program reaches; the
// via's opened site names the code that opens the bucket, and the line goes only to the programs
// that run both. Without an opener, an end in more than one program is held. So there are no
// lines dispatch -> envoy_dpop_proofs and listener -> envoy_webhook_redelivery.
func TestKeyValueLineGoesToTheBucketsOpener(t *testing.T) {
	const kv = "packages/envoy/internal/bus/kv.go"
	f := newFixture(t)
	withOpener := func(bucket, file string, line int, symbol string) map[string]any {
		v := via("nats-kv", bucket, "", "read")
		v["opened"] = map[string]any{"file": file, "line": line, "col": 5, "symbol": symbol}
		return v
	}
	proofs := f.row("nats", at(kv, 376, "bus.KeyValue.Get$1"), nil, withOpener("envoy_dpop_proofs", "packages/envoy/cmd/listener/brokerauth.go", 212, "main.ensureSpentProofBucket"))
	untraced := f.row("nats", at(kv, 858, "bus.KeyValue.Put$1"), nil, via("nats-kv", "envoy_sessions", "", "write"))
	nobody := f.row("nats", at(kv, 874, "bus.KeyValue.Create$1"), nil, withOpener("envoy_shim", "packages/daemon/internal/shim/kv.go", 9, "shim.openState"))
	single := f.row("nats", at("packages/envoy/internal/dispatch/redeliver/sweep.go", 60, "redeliver.sweep"), nil, via("nats-kv", "envoy_webhook_redelivery", "", "write"))
	pl := placementOf(t, []string{dispatchP, listenerP, shimP}, nil, map[string][]string{
		"bus.KeyValue.Get$1": {dispatchP, listenerP}, "bus.KeyValue.Put$1": {dispatchP, listenerP}, "bus.KeyValue.Create$1": {dispatchP, listenerP},
		"main.ensureSpentProofBucket": {listenerP}, "shim.openState": {shimP}, "redeliver.sweep": {dispatchP},
	}, nil)
	rf := f.file()
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 4)
	var got []string
	for _, l := range j.Lines {
		got = append(got, l.FromProgram+" -> "+l.ToProgram)
	}
	slices.Sort(got)
	want := []string{dispatchP + " -> thing:nats|kv:envoy_webhook_redelivery", listenerP + " -> thing:nats|kv:envoy_dpop_proofs"}
	if !slices.Equal(got, want) {
		t.Errorf("row %d: lines %q, want %q", proofs, got, want)
	}
	wantHeld(t, j, untraced, heldOpen, "the bucket's opener is not traced, and bus.KeyValue.Put$1 runs in 2 programs")
	wantHeld(t, j, nobody, heldOpen, "no program runs both bus.KeyValue.Create$1 and the bucket's opener shim.openState")
	if s := statusOf(j, single); len(s.Lines) != 1 {
		t.Errorf("an end in one program, no opener: %+v", s)
	}
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "V1 via", "P1 program", "A1 rows")
}

// A shared helper that each caller points at its own database (pgmigrate.Migrate: cipherd runs it
// on the login database, dispatch on its store) gives one row per store, and each row's from end
// names in store_from the functions whose calls give it that store. The line then goes only from
// the programs that run both the helper and one of those functions, and the P1 check places the
// end the same way. Without the rule every program that links the helper drew a line to every
// store: dispatch -> cipher/store, dispatch -> logindb, cipherd -> dispatch/store.
func TestStoreFromPlacesASharedHelperPerStore(t *testing.T) {
	const helper = "packages/envoy/internal/pgmigrate/migrate.go"
	const login, store = "packages/envoy/internal/cipher/logindb", "packages/envoy/internal/store"
	f := newFixture(t)
	end := func(line int, givers ...string) map[string]any {
		e := at(helper, line, "pgmigrate.Migrate")
		e["store_from"] = givers
		return e
	}
	byLogin := f.row("sql", end(40, "(*logindb.Database).Migrate"), nil, via("postgres", login, "sessions", "write"))
	byStore := f.row("sql", end(40, "store.Migrate", "store.Reset"), nil, via("postgres", store, "issues", "write"))
	unknown := f.row("sql", end(41, "gone.Migrate"), nil, via("postgres", store, "comments", "write"))
	nobody := f.row("sql", end(42, "loadtest.Migrate"), nil, via("postgres", "packages/envoy/internal/loadtest", "runs", "write"))
	plain := f.row("sql", at(helper, 50, "pgmigrate.Version"), nil, via("postgres", store, "versions", "read"))
	pl := placementOf(t, []string{dispatchP, cipherdP, listenerP}, nil, map[string][]string{
		"pgmigrate.Migrate": {cipherdP, dispatchP}, "pgmigrate.Version": {cipherdP, dispatchP},
		"(*logindb.Database).Migrate": {cipherdP}, "store.Migrate": {dispatchP}, "store.Reset": {dispatchP, listenerP}, "loadtest.Migrate": {listenerP},
	}, nil)
	rf := f.file()
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 5)
	var got []string
	for _, l := range j.Lines {
		got = append(got, l.FromProgram+" -> "+l.ToProgram)
	}
	slices.Sort(got)
	want := []string{
		cipherdP + " -> thing:postgres:" + login + "|table:sessions",
		cipherdP + " -> thing:postgres:" + store + "|table:versions",
		dispatchP + " -> thing:postgres:" + store + "|table:issues",
		dispatchP + " -> thing:postgres:" + store + "|table:versions",
	}
	if !slices.Equal(got, want) {
		t.Errorf("rows %d and %d (store_from) and %d (none): lines %q, want %q", byLogin, byStore, plain, got, want)
	}
	wantHeld(t, j, unknown, heldUnplaced, "the placement names none of the functions that give pgmigrate.Migrate its store: gone.Migrate")
	wantHeld(t, j, nobody, heldOpen, "no program runs both pgmigrate.Migrate and a function that gives it its store (loadtest.Migrate)")
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "V1 via", "P1 program", "A1 rows")
	for _, l := range j.Lines {
		if strings.HasSuffix(l.ToProgram, "|table:sessions") {
			l.FromProgram, l.Ends.From[0].Program = dispatchP, dispatchP
		}
	}
	if rep := Check(pl, []*RowFile{rf}, j); len(rep.Faults["P1 program"]) != 1 {
		t.Errorf("the login line from dispatch: P1 faults %d, want 1", len(rep.Faults["P1 program"]))
	}
	for _, bad := range []string{
		`{"kind":"sql","from":[{"file":"a.go","line":1,"col":1,"symbol":"x"}],"to":[{"file":"b.go","line":1,"col":1,"symbol":"y","store_from":["z"]}],"via":[{"medium":"postgres","name":"t","role":"write"}]}`,
		`{"kind":"sql","from":[{"file":"a.go","line":1,"col":1,"symbol":"x","store_from":[""]}],"via":[{"medium":"postgres","name":"t","role":"write"}]}`,
		`{"kind":"sql","from":[{"file":"a.go","line":1,"col":1,"symbol":"x","caller":"prog:y","store_from":["z"]}],"via":[{"medium":"postgres","name":"t","role":"call"}]}`,
	} {
		if _, err := parseRow(json.RawMessage(bad)); err == nil {
			t.Errorf("row %s was read", bad)
		}
	}
}

// One call site can send two routes: a factory's closure (claimRequest$1$1) sends the path that
// its factory call passes, "stop" for the stop command and "close" for the close command. The
// placement places the closure by its function, so in both commands. Each row's from end names in
// made_at the call that passes its value, and the placement names in each legion command's
// built_by the calls that built its runner. The stop route is then drawn only from the stop
// command and the close route only from the close command. Without the rule each command drew both.
func TestMadeAtPlacesAFactoryClosurePerCommand(t *testing.T) {
	const claims = "packages/daemon/cmd/legion/claims.go"
	const stopP, closeP = "prog:legion claims stop", "prog:legion claims close"
	const stopRoute, closeRoute = "POST /api/v1/claims/{x}/stop", "POST /api/v1/claims/{x}/close"
	f := newFixture(t)
	for i, route := range []string{stopRoute, closeRoute} {
		f.row("http", at("packages/envoy/internal/api/routes.go", 1, "api.routes"), to(at("packages/envoy/internal/api/h.go", 10*(i+1), "api.claim")),
			via("http", "packages/envoy/cmd/dispatch", route, "serve"))
	}
	call := func(route string, line int, symbol string) int {
		e := at(claims, 327, "legion.claimRequest$1$1")
		e["made_at"] = []map[string]any{{"file": claims, "line": line, "symbol": symbol}}
		return f.row("http", e, open("the client"), via("http", "dispatch", route, "call"))
	}
	stop := call(stopRoute, 29, "legion.newClaimsCommand")
	closeRow := call(closeRoute, 33, "legion.newClaimsCommand")
	unknown := call(stopRoute, 40, "legion.gone")
	nobody := call(closeRoute, 50, "legion.newClaimsCommand")
	rf := f.file()
	pl := placementOf(t, []string{dispatchP, stopP, closeP}, nil, map[string][]string{
		"legion.claimRequest$1$1": {closeP, stopP}, "legion.newClaimsCommand": {closeP, stopP}, "api.claim": {dispatchP},
	}, nil)
	for id, built := range map[string][]string{stopP: {claims + ":29", claims + ":41"}, closeP: {claims + ":33", claims + ":41"}} {
		p := pl.Program(id)
		p.Kind, p.BuiltBy = "legion-command", built
	}
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, len(f.rows))
	var got []string
	for _, l := range j.Lines {
		got = append(got, l.FromProgram+" "+l.Name)
	}
	slices.Sort(got)
	if want := []string{closeP + " " + closeRoute, stopP + " " + stopRoute}; !slices.Equal(got, want) {
		t.Errorf("rows %d (stop) and %d (close): lines %q, want %q", stop, closeRow, got, want)
	}
	wantHeld(t, j, unknown, heldUnplaced, "the placement names none of the functions that hold the calls that give legion.claimRequest$1$1 this row's value: "+claims+":40 in legion.gone")
	wantHeld(t, j, nobody, heldOpen, "no program runs both legion.claimRequest$1$1 and a call that gives it this row's value ("+claims+":50 in legion.newClaimsCommand)")
	wantNoFaults(t, Check(pl, []*RowFile{rf}, j), "V1 via", "P1 program", "A1 rows")
	for _, l := range j.Lines {
		if l.Name == stopRoute {
			l.FromProgram, l.Ends.From[0].Program = closeP, closeP
		}
	}
	if rep := Check(pl, []*RowFile{rf}, j); len(rep.Faults["P1 program"]) != 1 {
		t.Errorf("the stop route from the close command: P1 faults %d, want 1", len(rep.Faults["P1 program"]))
	}
	for _, bad := range []string{
		`{"kind":"http","from":[{"file":"a.go","line":1,"col":1,"symbol":"x"}],"to":[{"file":"b.go","line":1,"col":1,"symbol":"y","made_at":[{"file":"c.go","line":1,"symbol":"z"}]}],"via":[{"medium":"http","name":"GET /","role":"call"}]}`,
		`{"kind":"http","from":[{"file":"a.go","line":1,"col":1,"symbol":"x","made_at":[{"file":"c.go","line":1}]}],"via":[{"medium":"http","name":"GET /","role":"call"}]}`,
		`{"kind":"http","from":[{"file":"a.go","line":1,"col":1,"symbol":"x","caller":"prog:y","made_at":[{"file":"c.go","line":1,"symbol":"z"}]}],"via":[{"medium":"http","name":"GET /","role":"call"}]}`,
	} {
		if _, err := parseRow(json.RawMessage(bad)); err == nil {
			t.Errorf("row %s was read", bad)
		}
	}
}

// A line's coupling follows its rows. A websocket dial row whose via says waits false (the dial
// returns after the upgrade) gives a line with no coupling: the field is not
// claimed. An http call row that claims waits true still gives "waits".
func TestCouplingFollowsTheRowsWaits(t *testing.T) {
	const live = "packages/web/src/api/live-socket.ts"
	f := newFixture(t)
	f.row("http", at("packages/envoy/internal/dispatch/api/server.go", 1, "api.Routes"), to(at("packages/envoy/internal/dispatch/api/live.go", 9, "api.serveLiveSocket")),
		via("websocket", "packages/envoy/cmd/dispatch", "GET /ws/live", "serve"))
	dialVia := via("websocket", "", "GET /ws/live", "call")
	dialVia["waits"] = false
	dial := f.row("websocket", at(live, 509, "open"), open("server end is in the Go generator"), dialVia)
	f.row("http", at("packages/daemon/internal/api/server.go", 1, "api.Routes"), to(at("packages/daemon/internal/api/state.go", 9, "api.state")),
		via("http", "packages/daemon/cmd/legiond", "GET /legion/v1/state", "serve"))
	getVia := via("http", "", "GET /legion/v1/state", "call")
	getVia["waits"] = true
	get := f.row("http", at("packages/daemon/internal/worker/client.go", 5, "worker.State"), open("the client"), getVia)
	rf := f.file()
	pl := placementOf(t, []string{dispatchP, legiondP, shimP, webP}, nil, map[string][]string{
		"api.serveLiveSocket": {dispatchP}, "api.state": {legiondP}, "worker.State": {shimP},
	}, map[string][]string{live: {webP}})
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 4)
	for _, tc := range []struct {
		row        int
		kind, name string
		want       string
	}{
		{dial, "websocket", "GET /ws/live", ""},
		{get, "http", "GET /legion/v1/state", "waits"},
	} {
		var ls []*Line
		for _, l := range j.Lines {
			if l.Name == tc.name {
				ls = append(ls, l)
			}
		}
		if len(ls) != 1 || ls[0].Kind != tc.kind || len(statusOf(j, tc.row).Lines) != 1 {
			t.Fatalf("%s: lines %+v, row %+v", tc.name, ls, statusOf(j, tc.row))
		}
		if ls[0].Coupling != tc.want {
			t.Errorf("%s (%s line): coupling %q, want %q", tc.name, ls[0].Kind, ls[0].Coupling, tc.want)
		}
	}
}

// A route mounted without a method ("* /v1/interests/") does not say which request crosses, so
// its line takes the caller's method and the path the caller sends, fitted to the route: the
// route's variable where it has one. A call whose
// method is not known keeps "*", and a route with a method keeps its own name. C7 reads the name
// of every line again.
func TestMethodlessRouteLineTakesTheCallersRequest(t *testing.T) {
	const (
		api    = "packages/envoy/cmd/listener/api.go"
		notify = "packages/daemon/internal/notify/notify.go"
		client = "packages/envoy/internal/dispatch/envoy/client.go"
	)
	f := newFixture(t)
	for i, r := range []struct {
		name, handler string
		line          int
	}{
		{"* /v1/messages/publish", "listener.publishHandler", 1037},
		{"* /v1/interests/", "listener.interestHandler", 1735},
		{"* /v1/sessions/{x}/successors", "listener.successors", 2100},
		{"GET /v1/status", "listener.status", 2200},
	} {
		f.row("http", at(api, 3790+i, "listener.routes"), to(at(api, r.line, r.handler)), via("http", "packages/envoy/cmd/listener", r.name, "serve"))
	}
	call := func(file string, line int, symbol, name string) int {
		return f.row("http", at(file, line, symbol), open("the client"), via("http", "listener", name, "call"))
	}
	rows := map[string]int{
		"POST /v1/messages/publish":       call(notify, 234, "notify.HTTPPublisher.publish", "POST /v1/messages/publish"),
		"* /v1/messages/publish":          call(notify, 300, "notify.raw", "* /v1/messages/publish"),
		"GET /v1/status":                  call(notify, 310, "notify.status", "GET /v1/status"),
		"GET /v1/interests/{x}":           call(client, 700, "envoy.Client.Interest", "GET /v1/interests/{x}"),
		"DELETE /v1/interests/{x}":        call(client, 710, "envoy.Client.DropInterest", "DELETE /v1/interests/{x}"),
		"GET /v1/sessions/{x}/successors": call(client, 901, "envoy.Client.Successors", "GET /v1/sessions/me/successors"),
	}
	rf := f.file()
	pl := placementOf(t, []string{legiondP, dispatchP, listenerP}, nil, map[string][]string{
		"listener.publishHandler": {listenerP}, "listener.interestHandler": {listenerP}, "listener.successors": {listenerP}, "listener.status": {listenerP},
		"notify.HTTPPublisher.publish": {legiondP}, "notify.raw": {legiondP}, "notify.status": {legiondP},
		"envoy.Client.Interest": {dispatchP}, "envoy.Client.DropInterest": {dispatchP}, "envoy.Client.Successors": {dispatchP},
	}, nil)
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 10)
	var names []string
	for _, l := range j.Lines {
		if l.Kind == "http" {
			names = append(names, l.Name)
		}
	}
	slices.Sort(names)
	want := []string{"* /v1/messages/publish", "DELETE /v1/interests/{x}", "GET /v1/interests/{x}", "GET /v1/sessions/{x}/successors", "GET /v1/status", "POST /v1/messages/publish"}
	if !slices.Equal(names, want) {
		t.Fatalf("line names %q, want %q", names, want)
	}
	for name, row := range rows {
		ls := linesNamed(j, "http", name)
		if len(ls) != 1 || ls[0].ToProgram != listenerP || len(statusOf(j, row).Lines) != 1 || statusOf(j, row).Lines[0] != ls[0].ID {
			t.Errorf("%s: lines %+v, row %+v", name, ls, statusOf(j, row))
		}
	}
	rep := Check(pl, []*RowFile{rf}, j)
	wantNoFaults(t, rep, "C0 takes", "C1 server", "C2 literal", "C3 winner", "C4 also", "C5 dropped", "C6 handler", "C7 name")

	for name, bad := range map[string]string{"POST /v1/messages/publish": "* /v1/messages/publish", "GET /v1/interests/{x}": "GET /v1/interests/"} {
		l := linesNamed(j, "http", name)[0]
		l.Name = bad
		if rep := Check(pl, []*RowFile{rf}, j); len(rep.Faults["C7 name"]) != 1 {
			t.Errorf("C7 did not report the line %s named %q: %v", name, bad, rep.Faults["C7 name"])
		}
		l.Name = name
	}
}

// A stream's node takes its code only from production code that defines the stream (a via with
// defines "stream"): not from a test fixture's create, nor from a consumer's definition, even when
// they come first. Each operation on the stream is its own line, named by it, so each keeps its own
// role, and no one line "stream X" holds creates, updates and a publish. A defines
// value on any other via, or any other value, is refused.
func TestStreamCodeIsAProductionStreamDefinition(t *testing.T) {
	const (
		fixture = "packages/envoy/internal/bus/bustest/fixture.go"
		tuning  = "packages/envoy/internal/dispatch/delivery/intake_tuning.go"
		streams = "packages/envoy/internal/bus/streams.go"
		startup = "packages/envoy/cmd/dispatch/startup_message_bus.go"
		stream  = "thing:nats|stream:ENVOY_NOTIFICATIONS"
	)
	js := func(role, defines string) map[string]any {
		v := via("jetstream", "ENVOY_NOTIFICATIONS", "", role)
		if defines != "" {
			v["defines"] = defines
		}
		return v
	}
	f := newFixture(t)
	test := f.row("nats", at(fixture, 46, "bustest.ProvisionPrivateProjects"), nil, js("create", "stream"))
	consumer := f.row("nats", at(tuning, 67, "delivery.tuneIntake"), nil, js("create", "consumer"))
	define := f.row("nats", at(streams, 30, "bus.EnsureNotifications"), nil, js("update", "stream"))
	publish := f.row("nats", at(startup, 118, "main.startBus"), map[string]any{"thing": "nats|stream:ENVOY_NOTIFICATIONS"}, js("publish", ""))
	rf := f.file()
	pl := placementOf(t, []string{dispatchP}, nil, map[string][]string{
		"bustest.ProvisionPrivateProjects": {}, "delivery.tuneIntake": {dispatchP}, "bus.EnsureNotifications": {dispatchP}, "main.startBus": {dispatchP},
	}, nil)
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 4)
	i := slices.IndexFunc(j.Things, func(th Thing) bool { return th.ID == stream })
	if i < 0 || j.Things[i].Code == nil || j.Things[i].Code.File != streams || j.Things[i].Code.Line != 30 {
		t.Fatalf("the stream's code: %+v, want %s:30", j.Things, streams)
	}
	if s := statusOf(j, test); len(s.Lines) != 0 {
		t.Errorf("the test fixture's create is in a line: %+v", s)
	}
	for name, tc := range map[string]struct {
		row  int
		role string
	}{
		"stream ENVOY_NOTIFICATIONS: defines stream":   {define, "update"},
		"stream ENVOY_NOTIFICATIONS: defines consumer": {consumer, "create"},
		"stream ENVOY_NOTIFICATIONS: publish":          {publish, "publish"},
	} {
		ls := linesNamed(j, "nats", name)
		if len(ls) != 1 || ls[0].FromProgram != dispatchP || ls[0].To != stream || len(statusOf(j, tc.row).Lines) != 1 {
			t.Errorf("%s: lines %+v, row %+v", name, ls, statusOf(j, tc.row))
			continue
		}
		for _, c := range ls[0].Ends.From {
			if c.Via.Role != tc.role {
				t.Errorf("%s: a from end with role %q, want only %q", name, c.Via.Role, tc.role)
			}
		}
		if len(ls[0].Ends.To) != 1 || ls[0].Ends.To[0].File != streams || ls[0].Ends.To[0].Via.Role != "defines" {
			t.Errorf("%s: the stream's end %+v, want the definition at %s:30", name, ls[0].Ends.To, streams)
		}
	}
	for _, bad := range []string{
		`{"kind":"nats","from":[{"file":"a.go","line":1,"col":1,"symbol":"f"}],"via":[{"medium":"jetstream","store":"S","name":"","role":"publish","defines":"stream"}]}`,
		`{"kind":"nats","from":[{"file":"a.go","line":1,"col":1,"symbol":"f"}],"via":[{"medium":"nats","name":"x.y","role":"create","defines":"stream"}]}`,
		`{"kind":"nats","from":[{"file":"a.go","line":1,"col":1,"symbol":"f"}],"via":[{"medium":"jetstream","store":"S","name":"","role":"create","defines":"queue"}]}`,
	} {
		if _, err := parseRow(json.RawMessage(bad)); err == nil {
			t.Errorf("row %s was read", bad)
		}
	}
}

// A table whose rows name its owner (via.owner: Oh My Pi's session store owns its tables in the
// session database) sits under the owner's node inside its database; the table's id, and so its
// lines, do not change. A table with no owner stays directly in the database. A table whose rows
// name two owners, or an owner on some rows only, is refused, with the table and its rows named.
// An owner on a via that names no table is refused.
func TestTableOwnerPlacesTheTableUnderItsOwner(t *testing.T) {
	const (
		omps  = "packages/daemon/internal/ompsessions"
		owner = "Oh My Pi's session store"
		db    = "thing:postgres:" + omps
		under = db + "|owner:" + owner
	)
	table := func(f *fixture, line int, name, owner string) int {
		v := via("postgres", omps, name, "read")
		if owner != "" {
			v["owner"] = owner
		}
		return f.row("sql", at(omps+"/ompsessions.go", line, "ompsessions.read"), nil, v)
	}
	pl := placementOf(t, []string{launcherP}, nil, map[string][]string{"ompsessions.read": {launcherP}}, nil)
	f := newFixture(t)
	table(f, 43, "omp_session_files", owner)
	table(f, 45, "omp_session_files", owner)
	table(f, 60, "legion_session_evidence", "")
	j := Join(pl, []*RowFile{f.file()})
	accountingAddsUp(t, j, 3)
	if len(j.Refused) != 0 {
		t.Fatalf("refused: %q", j.Refused)
	}
	parents := map[string]string{}
	for _, th := range j.Things {
		parents[th.ID] = th.Parent
	}
	for id, want := range map[string]string{
		under: db, tableID(omps, "omp_session_files"): under, tableID(omps, "legion_session_evidence"): db,
	} {
		if got, ok := parents[id]; !ok || got != want {
			t.Errorf("thing %s: parent %q (listed %v), want %q", id, got, ok, want)
		}
	}
	if ls := linesNamed(j, "postgres", "table omp_session_files"); len(ls) != 1 || ls[0].To != tableID(omps, "omp_session_files") {
		t.Errorf("the table's line: %+v", ls)
	}

	f = newFixture(t)
	table(f, 43, "omp_session_files_parts", owner)
	table(f, 45, "omp_session_files_parts", "")
	table(f, 50, "omp_session_files_blobs", owner)
	table(f, 52, "omp_session_files_blobs", "Legion")
	table(f, 60, "legion_session_evidence", "")
	j = Join(pl, []*RowFile{f.file()})
	want := []string{
		"table " + tableID(omps, "omp_session_files_parts") + ": its rows name two owners, or an owner on some rows only (no owner: rows.json#1; " + owner + ": rows.json#0)",
		"table " + tableID(omps, "omp_session_files_blobs") + ": its rows name two owners, or an owner on some rows only (Legion: rows.json#3; " + owner + ": rows.json#2)",
	}
	if !slices.Equal(j.Refused, want) {
		t.Errorf("refused %q, want %q", j.Refused, want)
	}
	for _, bad := range []string{
		`{"kind":"sql","from":[{"file":"a.go","line":1,"col":1,"symbol":"f"}],"via":[{"medium":"postgres","store":"s","name":"the socket","role":"call","owner":"x"}]}`,
		`{"kind":"nats","from":[{"file":"a.go","line":1,"col":1,"symbol":"f"}],"via":[{"medium":"nats","name":"a.b","role":"publish","owner":"x"}]}`,
	} {
		if _, err := parseRow(json.RawMessage(bad)); err == nil {
			t.Errorf("row %s was read", bad)
		}
	}
}

// The placement marks a program it lists for a function as not settled (unsettled: the function
// runs there only through a branch a caller's argument decides). An end placed in that program is
// no evidence that its code runs there: a line keeps only its settled ends, and a line with none
// on a side is held with "program not settled: <settled_why>", not drawn. The same line from a
// settled program stays drawn. The mark reaches an end through the functions that give it its
// store (store_from), its value (made_at) and its bucket (opened); a stream takes its code only
// from a definition settled in some program. A mark that names no by_function entry is refused.
func TestUnsettledProgramHoldsItsLine(t *testing.T) {
	const (
		bus = "packages/envoy/internal/bus/stream.go"
		cli = "packages/daemon/internal/notify/client.go"
		api = "packages/envoy/cmd/listener/api.go"
		st  = "packages/envoy/internal/store"
		why = "reached here only when startClient's ownsStream is true; Connect passes false (nats.go:590)"
	)
	mark := map[string]any{"program_settled": false, "settled_why": why, "branch": map[string]any{"file": "packages/envoy/internal/bus/nats.go", "line": 773},
		"set_at": map[string]any{"file": "packages/envoy/internal/bus/nats.go", "line": 590}}
	words := "program not settled: " + why + " (packages/envoy/internal/bus/nats.go:773)"
	prod := []string{dispatchP, listenerP, legiondP}
	byFunction := map[string][]string{
		"bus.ensureStream": {dispatchP, listenerP}, "bus.markStream": {dispatchP}, "bus.defineStream": {dispatchP},
		"notify.Send": {dispatchP, legiondP}, "notify.Post": {legiondP}, "notify.Retry": {legiondP},
		"notify.Call$1": {dispatchP, legiondP}, "notify.newCaller": {dispatchP, legiondP}, "api.x": {listenerP}, "api.y": {listenerP},
		"pg.Migrate": {dispatchP, listenerP}, "store.Open": {dispatchP, listenerP}, "kv.Get": {dispatchP, listenerP}, "kv.openBucket": {dispatchP, listenerP},
		"bus.report": {dispatchP}, "notify.Call2$1": {dispatchP, legiondP}, "notify.newCaller2": {dispatchP, legiondP}, "api.z": {listenerP},
	}
	unsettled := map[string]any{}
	for fn, prog := range map[string]string{"bus.ensureStream": dispatchP, "bus.markStream": dispatchP, "bus.defineStream": dispatchP, "notify.Send": legiondP,
		"notify.Retry": legiondP, "notify.newCaller": legiondP, "store.Open": dispatchP, "kv.openBucket": dispatchP} {
		unsettled[fn] = map[string]any{prog: mark}
	}
	narrow := func(line int) map[string]any {
		m := maps.Clone(mark)
		m["lines"] = []int{line}
		return m
	}
	unsettled["bus.report"] = map[string]any{dispatchP: narrow(60)}
	unsettled["notify.newCaller2"] = map[string]any{legiondP: narrow(47)}
	f := newFixture(t)
	streams := f.row("sql", at(bus, 10, "bus.ensureStream"), nil, via("postgres", st, "streams", "read"))
	marks := f.row("sql", at(bus, 20, "bus.markStream"), nil, via("postgres", st, "marks", "read"))
	f.row("http", at(api, 1, "api.routes"), to(at(api, 5, "api.x")), via("http", "packages/envoy/cmd/listener", "POST /v1/x", "serve"))
	f.row("http", at(api, 1, "api.routes"), to(at(api, 9, "api.y")), via("http", "packages/envoy/cmd/listener", "POST /v1/y", "serve"))
	sendX := f.row("http", at(cli, 5, "notify.Send"), open("the client"), via("http", "listener", "POST /v1/x", "call"))
	postY := f.row("http", at(cli, 15, "notify.Post"), open("the client"), via("http", "listener", "POST /v1/y", "call"))
	retryY := f.row("http", at(cli, 25, "notify.Retry"), open("the client"), via("http", "listener", "POST /v1/y", "call"))
	made := at(cli, 35, "notify.Call$1")
	made["made_at"] = []map[string]any{{"file": cli, "line": 40, "symbol": "notify.newCaller"}}
	f.row("http", made, open("the client"), via("http", "listener", "POST /v1/x", "call"))
	helper := at("packages/envoy/internal/pgmigrate/migrate.go", 40, "pg.Migrate")
	helper["store_from"] = []string{"store.Open"}
	f.row("sql", helper, nil, via("postgres", st, "versions", "write"))
	kv := via("nats-kv", "sessions", "", "read")
	kv["opened"] = map[string]any{"file": "packages/envoy/internal/bus/kv.go", "line": 3, "col": 5, "symbol": "kv.openBucket"}
	f.row("nats", at("packages/envoy/internal/bus/kv.go", 9, "kv.Get"), nil, kv)
	def := via("jetstream", "EVENTS", "", "create")
	def["defines"] = "stream"
	f.row("nats", at(bus, 30, "bus.defineStream"), nil, def)
	f.row("sql", at(bus, 60, "bus.report"), nil, via("postgres", st, "reports", "read"))
	f.row("sql", at(bus, 65, "bus.report"), nil, via("postgres", st, "audits", "read"))
	f.row("http", at(api, 1, "api.routes"), to(at(api, 13, "api.z")), via("http", "packages/envoy/cmd/listener", "POST /v1/z", "serve"))
	made2 := at(cli, 50, "notify.Call2$1")
	made2["made_at"] = []map[string]any{{"file": cli, "line": 45, "symbol": "notify.newCaller2"}}
	f.row("http", made2, open("the client"), via("http", "listener", "POST /v1/z", "call"))
	rf := f.file()
	pl, err := placementWith(t, prod, nil, byFunction, nil, unsettled)
	if err != nil {
		t.Fatal(err)
	}
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 15)
	ends := func(ls []*Line) []string {
		var out []string
		for _, l := range ls {
			out = append(out, l.Name+" | "+l.FromProgram)
		}
		slices.Sort(out)
		return out
	}
	wantHeldLines := []string{"POST /v1/x | " + legiondP, "bucket sessions | " + dispatchP, "stream EVENTS: defines stream | " + dispatchP,
		"table marks | " + dispatchP, "table reports | " + dispatchP, "table streams | " + dispatchP, "table versions | " + dispatchP}
	slices.Sort(wantHeldLines)
	if got := ends(j.HeldLines); !slices.Equal(got, wantHeldLines) {
		t.Errorf("held lines %q, want %q", got, wantHeldLines)
	}
	for _, l := range j.HeldLines {
		if l.Held != words || l.NotSettled == nil || l.NotSettled.SetAt == nil || l.NotSettled.SetAt.Line != 590 {
			t.Errorf("held line %s: held %q, mark %+v", l.Name, l.Held, l.NotSettled)
		}
	}
	wantDrawn := []string{"POST /v1/x | " + dispatchP, "POST /v1/y | " + legiondP, "POST /v1/z | " + dispatchP, "POST /v1/z | " + legiondP,
		"bucket sessions | " + listenerP, "table audits | " + dispatchP, "table streams | " + listenerP, "table versions | " + listenerP}
	slices.Sort(wantDrawn)
	if got := ends(j.Lines); !slices.Equal(got, wantDrawn) {
		t.Errorf("drawn lines %q, want %q", got, wantDrawn)
	}
	if ls := linesNamed(j, "http", "POST /v1/y"); len(ls) != 1 || len(ls[0].Ends.From) != 1 || ls[0].Ends.From[0].Symbol != "notify.Post" ||
		slices.Contains(ls[0].Rows, statusOf(j, retryY).ID) {
		t.Errorf("POST /v1/y: %+v", ls)
	}
	wantHeld(t, j, marks, heldUnsettled, why)
	wantHeld(t, j, retryY, heldUnsettled, why)
	for _, row := range []int{streams, sendX, postY} {
		if s := statusOf(j, row); len(s.Lines) != 1 {
			t.Errorf("row %d: %+v, want in one drawn line", row, s)
		}
	}
	if s := statusOf(j, sendX); len(s.HeldLines) != 1 {
		t.Errorf("row %d: held lines %q, want the one from legiond", sendX, s.HeldLines)
	}
	for _, th := range j.Things {
		if th.ID == "thing:nats|stream:EVENTS" && th.Code != nil {
			t.Errorf("stream EVENTS has code %+v from a definition settled in no program", th.Code)
		}
	}
	rep := Check(pl, []*RowFile{rf}, j)
	wantNoFaults(t, rep, "C5 dropped", "V1 via", "P1 program", "A1 rows")
	codeEnds := 0
	for _, l := range append(slices.Clone(j.Lines), j.HeldLines...) {
		for _, c := range append(slices.Clone(l.Ends.From), l.Ends.To...) {
			if c.Side != "thing" {
				codeEnds++
			}
		}
	}
	if rep.Read["P1 program"] != codeEnds {
		t.Errorf("P1 read %d code ends, want %d (drawn and held lines)", rep.Read["P1 program"], codeEnds)
	}

	for name, bad := range map[string]map[string]any{
		"no such function":   {"gone.F": map[string]any{dispatchP: mark}},
		"program not listed": {"bus.markStream": map[string]any{listenerP: mark}},
		"settled true":       {"bus.markStream": map[string]any{dispatchP: map[string]any{"program_settled": true, "settled_why": why, "branch": mark["branch"]}}},
		"no reason":          {"bus.markStream": map[string]any{dispatchP: map[string]any{"program_settled": false, "branch": mark["branch"]}}},
		"no branch":          {"bus.markStream": map[string]any{dispatchP: map[string]any{"program_settled": false, "settled_why": why}}},
		"empty lines":        {"bus.markStream": map[string]any{dispatchP: map[string]any{"program_settled": false, "settled_why": why, "branch": mark["branch"], "lines": []int{}}}},
		"line zero":          {"bus.markStream": map[string]any{dispatchP: map[string]any{"program_settled": false, "settled_why": why, "branch": mark["branch"], "lines": []int{0}}}},
	} {
		if _, err := placementWith(t, prod, nil, byFunction, nil, bad); err == nil {
			t.Errorf("%s: the placement was read", name)
		}
	}
}

// A process line that a thing outside the repository's programs starts (a release job's step) is
// gated under its own key, "process [outside starter]", and not under "process"; a process line
// that a program starts keeps "process". The key is a gate key, with its words.
func TestOutsideStarterProcessLinesHaveTheirOwnGateKey(t *testing.T) {
	f := newFixture(t)
	byJob := map[string]any{"file": ".github/workflows/release.yml", "line": 12, "col": 9, "symbol": "", "starter": "thing:outside|github-actions"}
	f.row("process", byJob, map[string]any{"thing": "outside|git"}, via("process", "", "git", "start"))
	f.row("process", at("packages/daemon/internal/tmux/tmux.go", 7, "tmux.NewSession"), map[string]any{"thing": "outside|tmux"}, via("process", "tmux pane", "tmux", "start"))
	rf := f.file()
	pl := placementOf(t, []string{legiondP}, nil, map[string][]string{"tmux.NewSession": {legiondP}}, nil)
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 2)
	for name, want := range map[string]string{"git": KeyOutsideStarter, "tmux": "process"} {
		ls := linesNamed(j, "process", name)
		if len(ls) != 1 || ls[0].Gates[0] != want {
			t.Errorf("%s: lines %+v, want one with gate key %q", name, ls, want)
			continue
		}
		if name == "git" && slices.Contains(ls[0].Gates, "process") {
			t.Errorf("git: the outside starter's line names the process key too: %q", ls[0].Gates)
		}
	}
	if !slices.Contains(GateKeys, KeyOutsideStarter) || keyWords[KeyOutsideStarter] == "" {
		t.Errorf("%q is not a gate key with words", KeyOutsideStarter)
	}
}
