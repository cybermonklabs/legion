package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const stubObjects = "gs://builds-bucket/out/legion/"

var stubBaseFiles = map[string]string{"go.mod": "module legion\n", "MODULE.bazel": "module(name = \"legion\")\n"}

func bepLines(t *testing.T, bep *bepRead) []byte {
	t.Helper()
	var lines []any
	add := func(event string) {
		var v any
		if err := json.Unmarshal([]byte(event), &v); err != nil {
			t.Fatalf("%v: %s", err, event)
		}
		lines = append(lines, v)
	}
	add(`{"id":{"started":{}},"started":{"uuid":"invocation-1","command":"test"}}`)
	add(fmt.Sprintf(`{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":%q}}}`, bep.Commit))
	options := []string{fmt.Sprintf(`{"optionName":"repo_env","optionValue":"LEGION_BASE_SHA=%s"}`, bep.Base)}
	for name, value := range bep.Options {
		options = append(options, fmt.Sprintf(`{"optionName":%q,"optionValue":%q}`, name, value))
	}
	for _, filter := range bep.SizeFilters {
		options = append(options, fmt.Sprintf(`{"optionName":"test_size_filters","optionValue":%q}`, filter))
	}
	add(`{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[` + strings.Join(options, ",") + `]}}]}}`)
	for _, label := range bep.Built {
		add(fmt.Sprintf(`{"id":{"targetCompleted":{"label":%q,"configuration":{"id":"k8"}}},"completed":{"success":true}}`, label))
	}
	for label, failure := range bep.Failed {
		reason, description, _ := strings.Cut(failure, ": ")
		add(fmt.Sprintf(`{"id":{"targetCompleted":{"label":%q,"configuration":{"id":"k8"}}},"aborted":{"reason":%q,"description":%q}}`, label, reason, description))
	}
	for label, test := range bep.Tests {
		add(fmt.Sprintf(`{"id":{"testResult":{"label":%q,"run":1,"shard":1,"attempt":1,"configuration":{"id":"k8"}}},"testResult":{"status":%q,"cachedLocally":%t,"executionInfo":{"cachedRemotely":%t}}}`,
			label, test.Status, test.Cached && !test.Remote, test.Remote))
		add(fmt.Sprintf(`{"id":{"testSummary":{"label":%q,"configuration":{"id":"k8"}}},"testSummary":{"overallStatus":%q}}`, label, test.Status))
	}
	add(`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}}}`)
	add(`{"id":{"buildToolLogs":{}},"lastMessage":true}`)
	var out []byte
	for _, line := range lines {
		b, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		out = append(append(out, b...), '\n')
	}
	return out
}

func junitXML(cases []testCase) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><testsuites><testsuite name="t">`)
	for _, c := range cases {
		class, name, _ := strings.Cut(c.Name, ".")
		if name == "" {
			class, name = "", class
		}
		fmt.Fprintf(&b, `<testcase classname=%q name=%q>`, class, name)
		switch c.Status {
		case "FAILED":
			b.WriteString(`<failure message="boom"/>`)
		case "SKIPPED":
			b.WriteString(`<skipped/>`)
		}
		b.WriteString(`</testcase>`)
	}
	b.WriteString(`</testsuite></testsuites>`)
	return []byte(b.String())
}

type stubRunner struct {
	mu      sync.Mutex
	calls   []string
	objects map[string][]byte
	audit   []map[string]any
	failOn  string
}

func (s *stubRunner) run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	s.mu.Lock()
	s.calls = append(s.calls, call)
	s.mu.Unlock()
	if s.failOn != "" && strings.Contains(call, s.failOn) {
		return nil, errors.New("exit status 1")
	}
	switch {
	case name == "gcloud" && len(args) > 2 && args[0] == "logging" && args[1] == "read":
		named := slices.DeleteFunc(slices.Clone(s.audit), func(e map[string]any) bool {
			resource := e["protoPayload"].(map[string]any)["resourceName"].(string)
			return !strings.Contains(args[2], `"`+resource+`"`)
		})
		return json.Marshal(named)
	case name == "gcloud" && len(args) == 3 && args[0] == "storage" && args[1] == "cat":
		if b, ok := s.objects[args[2]]; ok {
			return b, nil
		}
	case name == "git" && slices.Contains(args, "-e"):
		return nil, nil
	case name == "git" && slices.Contains(args, "blob"):
		_, path, _ := strings.Cut(args[len(args)-1], ":")
		if text, ok := stubBaseFiles[path]; ok {
			return []byte(text), nil
		}
	}
	return nil, fmt.Errorf("no answer for %s", call)
}

func (s *stubRunner) addParts(t *testing.T, build *buildService, parts []buildPartRead, commit, base string) {
	t.Helper()
	for i, part := range parts {
		result := build.Result.Parts[i]
		files := map[string][]byte{
			"group.exit": fmt.Appendf(nil, "%d 0\n", *part.Exit),
			"bep.json":   bepLines(t, part.BEP),
		}
		spec, err := json.Marshal(map[string]any{"commit": commit, "base": base, "base_files": part.BaseFiles})
		if err != nil {
			t.Fatal(err)
		}
		files["part.json"] = spec
		for label, cases := range part.TestXML {
			files[testLogDir(label)+"test.xml"] = junitXML(cases)
		}
		for _, o := range result.Objects {
			if b, ok := files[o.Name]; ok {
				s.objects[objectURL(stubObjects, result.Job, o)] = b
			}
		}
	}
}

func auditEntries(rows ...[]auditCreate) []map[string]any {
	entries := []map[string]any{}
	for _, list := range rows {
		for _, row := range list {
			entries = append(entries, map[string]any{
				"timestamp": row.Timestamp,
				"protoPayload": map[string]any{
					"methodName":         "io.k8s.batch.v1.jobs.create",
					"resourceName":       "batch/v1/namespaces/builds/jobs/" + row.Job,
					"authenticationInfo": map[string]any{"principalEmail": row.Principal},
					"response":           map[string]any{"metadata": map[string]any{"uid": row.UID}},
				},
			})
		}
	}
	return entries
}

func writeQueryFile(t *testing.T, dir string, query []queryTarget) string {
	t.Helper()
	var lines []string
	for _, target := range query {
		b, err := json.Marshal(map[string]any{"type": "RULE", "rule": map[string]any{
			"name": target.Label, "ruleClass": target.Class,
			"attribute": []any{map[string]any{"name": "tags", "type": "STRING_LIST", "stringListValue": target.Tags}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b))
	}
	path := filepath.Join(dir, "query.json")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func buildRunServer(t *testing.T, staging buildStaging, extra func(w http.ResponseWriter, r *http.Request) bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if extra != nil && extra(w, r) {
			return
		}
		if r.URL.Path != "/api/v2/merge-bot/staging" || r.URL.Query().Get("repo") != "cybermonklabs/legion" {
			t.Errorf("unexpected read %s", r.URL)
			http.NotFound(w, r)
			return
		}
		stagings := []buildStaging{}
		if r.URL.Query().Get("day") == "2026-12-24" {
			stagings = append(stagings, staging)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"stagings": stagings})
	}))
}

func recordJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The live collector reads Dispatch, GitHub, the audit log, the objects and git through their
// stand-ins, and gives back the recorded fixture that the from-file cases plant faults in.
func TestBuildRunCollectsLiveEvidence(t *testing.T) {
	fixture := readFixture[buildRunRecord](t, "build-run", "pass")
	staging := *fixture.Staging
	staging.Pushes = []buildPush{{N: 2, Ref: "automation/merge-bot-build/other/2"}, *fixture.Push}
	for _, run := range fixture.MainRuns {
		staging.MainRuns = append(staging.MainRuns, buildMainRead{Commit: run.Commit, Build: run.Build})
	}
	stub := &stubRunner{objects: map[string][]byte{}, audit: auditEntries(fixture.Group.Audit, fixture.MainRuns[0].Audit)}
	stub.addParts(t, fixture.Push.Build, fixture.Group.Parts, staging.SHA, staging.BaseSHA)
	stub.addParts(t, fixture.MainRuns[0].Build, fixture.MainRuns[0].Parts, fixture.Landed.Commit, staging.BaseSHA)
	var branches []string
	server := buildRunServer(t, staging, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/api/v2/merge-bot/journal":
			rows := []goalJournalRow{}
			if r.URL.Query().Get("day") == "2026-12-24" {
				rows = append(rows,
					goalJournalRow{Staging: staging.ID, Action: "success_posted", ConfirmedAt: atp("2026-12-24T10:21:00Z"), Layers: []goalJournalLayer{{Number: 101, Commit: sha("c1c1")}}},
					goalJournalRow{Staging: staging.ID, Action: "success_posted", ConfirmedAt: atp("2026-12-24T10:22:00Z"), Layers: []goalJournalLayer{{Number: 102, Commit: fixture.Landed.Commit}}},
					goalJournalRow{Staging: staging.ID, Action: "success_posted", Layers: []goalJournalLayer{{Number: 103, Commit: sha("dead")}}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"entries": rows})
		case "/repos/cybermonklabs/legion/git/commits/" + fixture.Landed.Commit:
			_ = json.NewEncoder(w).Encode(map[string]any{"tree": map[string]any{"sha": fixture.Landed.Tree}})
		case "/repos/cybermonklabs/legion/actions/runs":
			branches = append(branches, r.URL.Query().Get("branch"))
			_, _ = fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)
		default:
			return false
		}
		return true
	})
	defer server.Close()
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first.json"), filepath.Join(dir, "second.json")
	for path, bep := range map[string]*bepRead{first: fixture.Cache.First, second: fixture.Cache.Second} {
		if err := os.WriteFile(path, bepLines(t, bep), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o := options{
		repo: "cybermonklabs/legion", buildRun: fixture.Run, principal: fixture.Principal, objects: stubObjects,
		queryFile: writeQueryFile(t, dir, fixture.Query), cacheFirst: first, cacheSecond: second, cacheTarget: fixture.Cache.Target,
		command: stub.run,
	}
	c := &apiClient{http: server.Client(), github: server.URL, dispatch: server.URL}
	var got buildRunRecord
	if err := collectBuildRun(t.Context(), c, o, &got); err != nil {
		t.Fatalf("collect: %v\ncalls: %q", err, stub.calls)
	}
	if want, have := recordJSON(t, fixture), recordJSON(t, got); want != have {
		t.Fatalf("the live read differs from the recorded fixture:\nwant %s\nhave %s", want, have)
	}
	if out := checkBuildRun(&got, o); len(out.failures)+len(out.unknown) != 0 {
		t.Fatalf("live read does not pass: %q %q", out.failures, out.unknown)
	}
	if !slices.Equal(branches, []string{fixture.Push.Ref}) {
		t.Errorf("Actions runs read on %q, want the run's ref alone", branches)
	}
	i := slices.IndexFunc(stub.calls, func(call string) bool { return strings.HasPrefix(call, "gcloud logging read") })
	if i < 0 {
		t.Fatalf("no audit read: %q", stub.calls)
	}
	for _, want := range []string{`resource.labels.cluster_name="theorem-multikueue"`, `protoPayload.methodName="io.k8s.batch.v1.jobs.create"`,
		`"batch/v1/namespaces/builds/jobs/mbb-01a2a77e-1-k3x9q2-p2"`, `timestamp>="2026-12-24T10:00:00Z"`, "--project=theorem-agent-infra", "--format=json"} {
		if !strings.Contains(stub.calls[i], want) {
			t.Errorf("audit read %q lacks %s", stub.calls[i], want)
		}
	}
	if want := "gcloud storage cat " + stubObjects + "mbb-01a2a77e-1-k3x9q2-p1/bep.json#1002"; !slices.Contains(stub.calls, want) {
		t.Errorf("bep.json not read at its generation (%s): %q", want, stub.calls)
	}
}

// A live read that cannot reach the audit log, an object or the base commit is UNKNOWN, never PASS.
func TestBuildRunLiveReadFailuresAreUnknown(t *testing.T) {
	fixture := readFixture[buildRunRecord](t, "build-run", "pass")
	staging := *fixture.Staging
	staging.Pushes = []buildPush{*fixture.Push}
	for _, failOn := range []string{"logging read", "p2/bep.json", "cat-file -e"} {
		t.Run(failOn, func(t *testing.T) {
			stub := &stubRunner{objects: map[string][]byte{}, audit: auditEntries(fixture.Group.Audit), failOn: failOn}
			stub.addParts(t, fixture.Push.Build, fixture.Group.Parts, staging.SHA, staging.BaseSHA)
			server := buildRunServer(t, staging, nil)
			defer server.Close()
			o := options{repo: "cybermonklabs/legion", buildRun: fixture.Run, principal: fixture.Principal, objects: stubObjects, command: stub.run}
			c := &apiClient{http: server.Client(), github: server.URL, dispatch: server.URL}
			var got buildRunRecord
			if err := collectBuildRun(t.Context(), c, o, &got); err == nil {
				t.Fatalf("a failed %s read gave no error", failOn)
			}
		})
	}
}

func TestGroupTargetsCollectsLiveEvidence(t *testing.T) {
	fixture := readFixture[groupTargetsRecord](t, "group-targets", "pass")
	staging := *fixture.Staging
	staging.Pushes = []buildPush{*fixture.Push}
	stub := &stubRunner{objects: map[string][]byte{}}
	stub.addParts(t, fixture.Push.Build, fixture.Group.Parts, staging.SHA, staging.BaseSHA)
	server := buildRunServer(t, staging, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/v2/merge-bot/target-reports" {
			return false
		}
		if q := r.URL.Query(); q.Get("repo") != "cybermonklabs/legion" || q.Get("commit") != staging.SHA {
			t.Errorf("target reports read as %s", r.URL.RawQuery)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"batches": fixture.Batches})
		return true
	})
	defer server.Close()
	o := options{repo: "cybermonklabs/legion", buildRun: fixture.Run, objects: stubObjects, queryFile: writeQueryFile(t, t.TempDir(), fixture.Query), command: stub.run}
	c := &apiClient{http: server.Client(), github: server.URL, dispatch: server.URL}
	var got groupTargetsRecord
	if err := collectGroupTargets(t.Context(), c, o, &got); err != nil {
		t.Fatalf("collect: %v\ncalls: %q", err, stub.calls)
	}
	if want, have := recordJSON(t, fixture), recordJSON(t, got); want != have {
		t.Fatalf("the live read differs from the recorded fixture:\nwant %s\nhave %s", want, have)
	}
	if out := checkGroupTargets(&got, o); len(out.failures)+len(out.unknown) != 0 {
		t.Fatalf("live read does not pass: %q %q", out.failures, out.unknown)
	}
	if slices.ContainsFunc(stub.calls, func(call string) bool { return strings.HasPrefix(call, "gcloud logging") }) {
		t.Errorf("group-targets read the audit log: %q", stub.calls)
	}
}

func TestBuildRunArgumentsAreChecked(t *testing.T) {
	t.Parallel()
	const runName = "01a2a77e-4500-7000-8000-000000000001/1"
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"build-run", "--objects", stubObjects, "--principal", "p"}, "a build-service run is <staging id>/<push n>"},
		{[]string{"build-run", "--run", "6ba7b810-9dad-11d1-80b4-00c04fd430c8/1", "--objects", stubObjects, "--principal", "p"}, "UUIDv7"},
		{[]string{"build-run", "--run", runName, "--objects", "/tmp/out", "--principal", "p"}, "--objects must be the gs:// prefix"},
		{[]string{"build-run", "--run", runName, "--objects", stubObjects}, "build-run requires --principal"},
		{[]string{"build-run", "--run", runName, "--objects", stubObjects, "--principal", "p", "--cache-first", "a.json"}, "go together"},
		{[]string{"group-targets", "--build-run", runName + "x", "--objects", stubObjects}, "a build-service run is"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), tc.args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%q: exit %d, %s; want 2 naming %q", tc.args, code, &stderr, tc.want)
		}
	}
}
