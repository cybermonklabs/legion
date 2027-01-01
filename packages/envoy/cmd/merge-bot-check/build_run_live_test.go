package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const stubObjects = "gs://build-objects/out/legion/"

var stubBaseFiles = map[string]string{"go.mod": "module legion\n", "MODULE.bazel": "module(name = \"legion\")\n"}

type bepShape struct {
	exit      int
	runs      map[string]int
	workspace string
	partial   bool
	extra     []string
}

var bazelExitNames = map[int]string{0: "SUCCESS", 1: "BUILD_FAILURE", 2: "COMMAND_LINE_ERROR", 3: "TESTS_FAILED", 4: "NO_TESTS_FOUND", 8: "INTERRUPTED"}

func bepLines(t *testing.T, bep *bepRead) []byte {
	t.Helper()
	return bepLinesWith(t, bep, bepShape{})
}

func bepLinesWith(t *testing.T, bep *bepRead, shape bepShape) []byte {
	t.Helper()
	var lines []any
	add := func(event string) {
		var v any
		if err := json.Unmarshal([]byte(event), &v); err != nil {
			t.Fatalf("%v: %s", err, event)
		}
		lines = append(lines, v)
	}
	started := map[string]any{"uuid": "invocation-1", "command": "test"}
	if shape.workspace != "" {
		started["workspaceDirectory"] = shape.workspace
	}
	lines = append(lines, map[string]any{"id": map[string]any{"started": map[string]any{}}, "started": started})
	metadata := map[string]any{"COMMIT_SHA": bep.Commit}
	var options []string
	if bep.BaseMetadata {
		metadata["BASE_SHA"] = bep.Base
	} else {
		options = append(options, fmt.Sprintf(`{"optionName":"repo_env","optionValue":"LEGION_BASE_SHA=%s"}`, bep.Base))
	}
	lines = append(lines, map[string]any{"id": map[string]any{"buildMetadata": map[string]any{}}, "buildMetadata": map[string]any{"metadata": metadata}})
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
		runs := shape.runs[label]
		if runs == 0 {
			runs = 1
		}
		add(fmt.Sprintf(`{"id":{"testSummary":{"label":%q,"configuration":{"id":"k8"}}},"testSummary":{"overallStatus":%q,"totalRunCount":%d}}`, label, test.Status, runs))
	}
	for _, event := range shape.extra {
		add(event)
	}
	name, ok := bazelExitNames[shape.exit]
	if !ok {
		name = "OTHER"
	}
	add(fmt.Sprintf(`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":%q,"code":%d}}}`, name, shape.exit))
	if !shape.partial {
		add(`{"id":{"buildToolLogs":{}},"lastMessage":true}`)
	}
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
	stall   string
	blobs   map[string]map[string]string
}

func (s *stubRunner) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	s.mu.Lock()
	s.calls = append(s.calls, call)
	s.mu.Unlock()
	if s.failOn != "" && strings.Contains(call, s.failOn) {
		return nil, errors.New("exit status 1")
	}
	if s.stall != "" && strings.Contains(call, s.stall) {
		<-ctx.Done()
		return nil, ctx.Err()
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
		if commit, _, _ := strings.Cut(args[len(args)-1], "^"); s.blobs != nil && s.blobs[commit] == nil {
			return nil, errors.New("exit status 128")
		}
		return nil, nil
	case name == "git" && slices.Contains(args, "ls-tree"):
		path, files := args[len(args)-1], stubBaseFiles
		if s.blobs != nil {
			files = s.blobs[args[len(args)-3]]
		}
		if _, ok := files[path]; ok {
			return []byte("100644 blob " + strings.Repeat("e", 40) + "\t" + path + "\x00"), nil
		}
		return nil, nil
	case name == "git" && slices.Contains(args, "blob"):
		commit, path, _ := strings.Cut(args[len(args)-1], ":")
		files := stubBaseFiles
		if s.blobs != nil {
			files = s.blobs[commit]
		}
		if text, ok := files[path]; ok {
			return []byte(text), nil
		}
	}
	return nil, fmt.Errorf("no answer for %s", call)
}

func (s *stubRunner) addParts(t *testing.T, build *buildService, parts []buildPartRead, commit, base string) {
	t.Helper()
	for _, part := range parts {
		i := slices.IndexFunc(build.Jobs, func(j buildJob) bool { return j.Name == part.Job })
		if i < 0 {
			t.Fatalf("no Job %s in the run", part.Job)
		}
		job := build.Jobs[i]
		files := map[string][]byte{"bep.json": {}}
		if part.BEP == nil || !part.BEP.Empty {
			files["bep.json"] = bepLines(t, part.BEP)
		}
		if part.Exit != nil {
			files["group.exit"] = fmt.Appendf(nil, "%d 0\n", *part.Exit)
		}
		if part.BaseFiles != nil {
			fields := map[string]any{"commit": commit, "base": base, "base_files": part.BaseFiles}
			if part.Share != nil {
				fields["share"] = part.Share
			}
			spec, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			files["part.json"] = spec
		}
		for label, cases := range part.TestXML {
			files[testLogDir(label)+"test.xml"] = junitXML(cases)
		}
		for i, o := range job.Objects {
			if b, ok := files[o.Name]; ok {
				job.Objects[i].Size = int64(len(b))
				job.Objects[i].SHA256 = fmt.Sprintf("%x", sha256.Sum256(b))
				s.objects[stubObjects+job.Run+"/"+o.Name+"#"+strconv.FormatInt(o.Generation, 10)] = b
			}
		}
	}
}

// addPlan serves the plan.json of the run's plan Job, holding the plan's dropped targets.
func (s *stubRunner) addPlan(t *testing.T, build *buildService, plan *buildPlanRead) {
	t.Helper()
	i := slices.IndexFunc(build.Jobs, func(j buildJob) bool { return j.Role == "plan" })
	if i < 0 || plan == nil {
		t.Fatalf("the run lists no plan Job or the fixture holds no plan")
	}
	job := build.Jobs[i]
	b, err := json.Marshal(map[string]any{"targets_sha256": strings.Repeat("0", 64), "dropped": plan.Dropped})
	if err != nil {
		t.Fatal(err)
	}
	for i, o := range job.Objects {
		if o.Name == "plan.json" {
			job.Objects[i].Size = int64(len(b))
			job.Objects[i].SHA256 = fmt.Sprintf("%x", sha256.Sum256(b))
			s.objects[objectURL(stubObjects, job.Run, o)] = b
		}
	}
}

func auditEntries(rows ...[]buildAuditCreate) []map[string]any {
	entries := []map[string]any{}
	for _, list := range rows {
		for _, row := range list {
			entries = append(entries, map[string]any{
				"timestamp": row.Timestamp, "insertId": row.UID,
				"protoPayload": map[string]any{
					"methodName":         "io.k8s.batch.v1.jobs.create",
					"resourceName":       "batch/v1/namespaces/builds-ns/jobs/" + row.Job,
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
		attributes := []any{map[string]any{"name": "tags", "type": "STRING_LIST", "stringListValue": target.Tags}}
		if target.Size != "" {
			attributes = append(attributes, map[string]any{"name": "size", "type": "STRING", "stringValue": target.Size})
		}
		if target.Tests != nil {
			attributes = append(attributes, map[string]any{"name": "tests", "type": "LABEL_LIST", "stringListValue": target.Tests})
		}
		b, err := json.Marshal(map[string]any{"type": "RULE", "rule": map[string]any{
			"name": target.Label, "ruleClass": target.Class, "attribute": attributes,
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

func writeQueryRun(t *testing.T, dir string, run *queryRun) string {
	t.Helper()
	b, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "query-run.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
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
		if r.URL.Path != "/api/v2/merge-bot/staging" || r.URL.Query().Get("repo") != "acme/widgets" {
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
	staging.Pushes = []buildPush{{N: 2, Ref: "checks/staged-build/other/2"}, *fixture.Push}
	for _, run := range fixture.MainRuns {
		staging.MainRuns = append(staging.MainRuns, buildMainRead{Commit: run.Commit, IntendedAt: run.IntendedAt, Build: run.Build})
	}
	stub := &stubRunner{objects: map[string][]byte{}, audit: auditEntries(fixture.Group.Audit, fixture.MainRuns[0].Audit)}
	stub.addParts(t, fixture.Push.Build, fixture.Group.Parts, staging.SHA, staging.BaseSHA)
	stub.addParts(t, fixture.MainRuns[0].Build, fixture.MainRuns[0].Parts, fixture.Landed.Commit, staging.BaseSHA)
	stub.addPlan(t, fixture.Push.Build, fixture.Group.Plan)
	stub.addPlan(t, fixture.MainRuns[0].Build, fixture.MainRuns[0].Plan)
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
		case "/repos/acme/widgets/git/commits/" + fixture.Landed.Commit:
			_ = json.NewEncoder(w).Encode(map[string]any{"tree": map[string]any{"sha": fixture.Landed.Tree}})
		case "/repos/acme/widgets/actions/runs":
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
		repo: "acme/widgets", refPrefix: "checks/staged-build/", buildRun: fixture.Run, principal: fixture.Principal, objects: stubObjects,
		queryFile: writeQueryFile(t, dir, fixture.Query), queryRun: writeQueryRun(t, dir, fixture.QueryRun),
		cacheFirst: first, cacheSecond: second, cacheTarget: fixture.Cache.Target,
		cluster: "build-cluster", project: "build-project", namespace: "builds-ns", command: stub.run,
	}
	c := &apiClient{http: server.Client(), github: server.URL, dispatch: server.URL}
	var got buildRunRecord
	if err := collectBuildRun(t.Context(), c, o, &got); err != nil {
		t.Fatalf("collect: %v\ncalls: %q", err, stub.calls)
	}
	fixture.Objects = stubObjects
	if want, have := recordJSON(t, fixture), recordJSON(t, got); want != have {
		t.Fatalf("the live read differs from the recorded fixture:\nwant %s\nhave %s", want, have)
	}
	checkBuildObjectsReplay(t, "build-run", got)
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
	for _, want := range []string{`resource.labels.cluster_name="build-cluster"`, `protoPayload.methodName="io.k8s.batch.v1.jobs.create"`,
		`"batch/v1/namespaces/builds-ns/jobs/mbb-01a2a77e-1-k3x9q2-p2"`, `timestamp>="2026-12-24T10:00:00Z"`, "--project=build-project", "--format=json"} {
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
	for _, failOn := range []string{"logging read", "p2/bep.json", "cat-file -e", "cat-file blob"} {
		t.Run(failOn, func(t *testing.T) {
			stub := &stubRunner{objects: map[string][]byte{}, audit: auditEntries(fixture.Group.Audit), failOn: failOn}
			stub.addParts(t, fixture.Push.Build, fixture.Group.Parts, staging.SHA, staging.BaseSHA)
			stub.addPlan(t, fixture.Push.Build, fixture.Group.Plan)
			server := buildRunServer(t, staging, nil)
			defer server.Close()
			o := options{repo: "acme/widgets", refPrefix: "checks/staged-build/", buildRun: fixture.Run, principal: fixture.Principal, objects: stubObjects, namespace: "builds-ns", command: stub.run}
			c := &apiClient{http: server.Client(), github: server.URL, dispatch: server.URL}
			var got buildRunRecord
			if err := collectBuildRun(t.Context(), c, o, &got); err == nil {
				t.Fatalf("a failed %s read gave no error", failOn)
			}
		})
	}
}

func TestBuildRunBaseFileMissingAtBaseFails(t *testing.T) {
	got, o, err := collectBuildRunLive(t, func(r *buildRunRecord, _ *buildStaging) {
		r.Group.Parts[1].BaseFiles = map[string]string{"go.mod": r.Group.Parts[1].BaseFiles["go.mod"], "absent.txt": strings.Repeat("ab", 32)}
	}, nil)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	want := "part mbb-01a2a77e-1-k3x9q2-p2 staged absent.txt, which the base commit " + got.Staging.BaseSHA + " does not hold"
	if out := checkBuildRun(got, o); !slices.Contains(out.failures, want) {
		t.Errorf("failures %q lack %q", out.failures, want)
	}
}

func TestBuildRunStalledCommandIsUnknown(t *testing.T) {
	fixture := readFixture[buildRunRecord](t, "build-run", "pass")
	staging := *fixture.Staging
	staging.Pushes = []buildPush{*fixture.Push}
	timeout := requestTimeout
	requestTimeout = 200 * time.Millisecond
	t.Cleanup(func() { requestTimeout = timeout })
	answer := func(t *testing.T, what string, call func() error) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- call() }()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "gave no answer within") {
				t.Fatalf("a stalled %s gave %v, want an error naming the deadline", what, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("a stalled %s still holds the check", what)
		}
	}
	for _, stall := range []string{"logging read", "storage cat", "cat-file blob"} {
		t.Run(stall, func(t *testing.T) {
			stub := &stubRunner{objects: map[string][]byte{}, audit: auditEntries(fixture.Group.Audit), stall: stall}
			stub.addParts(t, fixture.Push.Build, fixture.Group.Parts, staging.SHA, staging.BaseSHA)
			stub.addPlan(t, fixture.Push.Build, fixture.Group.Plan)
			server := buildRunServer(t, staging, nil)
			defer server.Close()
			o := options{repo: "acme/widgets", refPrefix: "checks/staged-build/", buildRun: fixture.Run, principal: fixture.Principal, objects: stubObjects, namespace: "builds-ns", command: stub.run}
			c := &apiClient{http: server.Client(), github: server.URL, dispatch: server.URL}
			answer(t, stall, func() error {
				var got buildRunRecord
				return collectBuildRun(t.Context(), c, o, &got)
			})
		})
	}
	t.Run("process", func(t *testing.T) {
		answer(t, "process", func() error {
			_, err := options{}.runner()(t.Context(), "sh", "-c", "sleep 60 & wait")
			return err
		})
	})
}

func collectBuildRunLive(t *testing.T, edit func(*buildRunRecord, *buildStaging), answer func(w http.ResponseWriter, r *http.Request) bool) (*buildRunRecord, options, error) {
	t.Helper()
	fixture := readFixture[buildRunRecord](t, "build-run", "pass")
	staging := *fixture.Staging
	staging.Pushes = []buildPush{*fixture.Push}
	for _, run := range fixture.MainRuns {
		staging.MainRuns = append(staging.MainRuns, buildMainRead{Commit: run.Commit, IntendedAt: run.IntendedAt, Build: run.Build})
	}
	if edit != nil {
		edit(&fixture, &staging)
	}
	stub := &stubRunner{objects: map[string][]byte{}, audit: auditEntries(fixture.Group.Audit, fixture.MainRuns[0].Audit)}
	stub.addParts(t, fixture.Push.Build, fixture.Group.Parts, staging.SHA, staging.BaseSHA)
	stub.addParts(t, fixture.MainRuns[0].Build, fixture.MainRuns[0].Parts, fixture.Landed.Commit, staging.BaseSHA)
	stub.addPlan(t, fixture.Push.Build, fixture.Group.Plan)
	stub.addPlan(t, fixture.MainRuns[0].Build, fixture.MainRuns[0].Plan)
	server := buildRunServer(t, staging, func(w http.ResponseWriter, r *http.Request) bool {
		if answer != nil && answer(w, r) {
			return true
		}
		switch r.URL.Path {
		case "/api/v2/merge-bot/journal":
			rows := []goalJournalRow{}
			if r.URL.Query().Get("day") == "2026-12-24" {
				rows = append(rows, goalJournalRow{Staging: staging.ID, Action: "success_posted", ConfirmedAt: atp("2026-12-24T10:22:00Z"), Layers: []goalJournalLayer{{Number: 102, Commit: fixture.Landed.Commit}}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"entries": rows})
		case "/repos/acme/widgets/git/commits/" + fixture.Landed.Commit:
			_ = json.NewEncoder(w).Encode(map[string]any{"tree": map[string]any{"sha": fixture.Landed.Tree}})
		case "/repos/acme/widgets/actions/runs":
			_, _ = fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)
		default:
			return false
		}
		return true
	})
	t.Cleanup(server.Close)
	o := options{repo: "acme/widgets", refPrefix: "checks/staged-build/", buildRun: fixture.Run, principal: fixture.Principal, objects: stubObjects, cluster: "build-cluster", project: "build-project", namespace: "builds-ns", command: stub.run}
	c := &apiClient{http: server.Client(), github: server.URL, dispatch: server.URL}
	var got buildRunRecord
	err := collectBuildRun(t.Context(), c, o, &got)
	return &got, o, err
}

func TestBuildRunPartialLiveListsAreUnknown(t *testing.T) {
	t.Run("actions total above its runs", func(t *testing.T) {
		_, _, err := collectBuildRunLive(t, nil, func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/repos/acme/widgets/actions/runs" {
				return false
			}
			_, _ = fmt.Fprint(w, `{"total_count":1,"workflow_runs":[]}`)
			return true
		})
		if err == nil || !strings.Contains(err.Error(), "says 1 where the read enumerated 0") {
			t.Fatalf("a partial list of Actions runs gave %v", err)
		}
	})
	t.Run("journal day without entries", func(t *testing.T) {
		_, _, err := collectBuildRunLive(t, nil, func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/api/v2/merge-bot/journal" || r.URL.Query().Get("day") != "2026-12-25" {
				return false
			}
			_, _ = fmt.Fprint(w, `{}`)
			return true
		})
		if err == nil || !strings.Contains(err.Error(), "the merge journal of 2026-12-25 lists no entries") {
			t.Fatalf("a journal day with no entries field gave %v", err)
		}
	})
	t.Run("main_runs omitted", func(t *testing.T) {
		got, o, err := collectBuildRunLive(t, func(_ *buildRunRecord, s *buildStaging) { s.MainRuns = nil }, nil)
		if err != nil {
			t.Fatalf("collect: %v", err)
		}
		out := checkBuildRun(got, o)
		want := "the full runs of main at " + sha("c0c0") + " were not read"
		if len(out.failures) != 0 || !slices.Contains(out.unknown, want) {
			t.Fatalf("an omitted main_runs gave failures %q and unknowns %q, want no failure and the UNKNOWN %q", out.failures, out.unknown, want)
		}
	})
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
		if q := r.URL.Query(); q.Get("repo") != "acme/widgets" || q.Get("commit") != staging.SHA {
			t.Errorf("target reports read as %s", r.URL.RawQuery)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"batches": fixture.Batches})
		return true
	})
	defer server.Close()
	dir := t.TempDir()
	o := options{repo: "acme/widgets", refPrefix: "checks/staged-build/", buildRun: fixture.Run, objects: stubObjects, queryFile: writeQueryFile(t, dir, fixture.Query), queryRun: writeQueryRun(t, dir, fixture.QueryRun), command: stub.run}
	c := &apiClient{http: server.Client(), github: server.URL, dispatch: server.URL}
	var got groupTargetsRecord
	if err := collectGroupTargets(t.Context(), c, o, &got); err != nil {
		t.Fatalf("collect: %v\ncalls: %q", err, stub.calls)
	}
	fixture.Objects = stubObjects
	if want, have := recordJSON(t, fixture), recordJSON(t, got); want != have {
		t.Fatalf("the live read differs from the recorded fixture:\nwant %s\nhave %s", want, have)
	}
	checkBuildObjectsReplay(t, "group-targets", got)
	if out := checkGroupTargets(&got, o); len(out.failures)+len(out.unknown) != 0 {
		t.Fatalf("live read does not pass: %q %q", out.failures, out.unknown)
	}
	const wantCall = "gcloud storage cat gs://build-objects/out/legion/mbb-01a2a77e-1-k3x9q2-p1/testlogs/a/a_test/test.xml#1004"
	if !slices.Contains(stub.calls, wantCall) {
		t.Errorf("test.xml not read at its generation (%s): %q", wantCall, stub.calls)
	}
	if slices.ContainsFunc(stub.calls, func(call string) bool { return strings.HasPrefix(call, "gcloud logging") }) {
		t.Errorf("group-targets read the audit log: %q", stub.calls)
	}
}

func checkBuildObjectsReplay(t *testing.T, command string, liveRecord any) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(recordJSON(t, liveRecord)), &fields); err != nil {
		t.Fatal(err)
	}
	if got := string(fields["objects"]); got != `"gs://build-objects/out/legion/"` {
		t.Errorf(`live record's "objects" value = %q, want "gs://build-objects/out/legion/"`, got)
	}
	record := readFixture[map[string]any](t, command, "pass")
	record["objects"] = "gs://build-objects/out/legion/"
	for _, tc := range []struct {
		name, objects string
		code          int
		want          string
	}{
		{"matching source", "gs://build-objects/out/legion/", 0, "PASS: " + command},
		{"matching source without trailing slash", "gs://build-objects/out/legion", 0, "PASS: " + command},
		{"empty source", "", 2, "--objects must be the gs:// prefix of the Jobs' objects"},
		{"non-storage URL", "https://build-objects/out/legion/", 2, "--objects must be the gs:// prefix of the Jobs' objects"},
		{"extra slash in the object key", "gs://build-objects/out/legion//", 3, `UNKNOWN: --objects "gs://build-objects/out/legion//" differs from the recorded objects "gs://build-objects/out/legion/"`},
		{"another bucket", "gs://other-bucket/out/legion/", 3, `UNKNOWN: --objects "gs://other-bucket/out/legion/" differs from the recorded objects "gs://build-objects/out/legion/"`},
		{"another prefix", "gs://build-objects/other/legion/", 3, `UNKNOWN: --objects "gs://build-objects/other/legion/" differs from the recorded objects "gs://build-objects/out/legion/"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, text := replayRecord(t, command, record, "--objects", tc.objects)
			if code != tc.code || !strings.Contains(text, tc.want) {
				t.Errorf("exit = %d with %q, want %d with %q", code, text, tc.code, tc.want)
			} else {
				t.Logf("exit = %d: %s", code, tc.want)
			}
		})
	}
}

// collectGroupTargetsLive reads group-targets' pass.json, after edit, from stand-ins. It returns
// the edited fixture as the record a live read should give, the live read and its error.
func collectGroupTargetsLive(t *testing.T, edit func(*groupTargetsRecord), objects map[string][]byte) (want, got groupTargetsRecord, err error) {
	t.Helper()
	fixture := readFixture[groupTargetsRecord](t, "group-targets", "pass")
	if edit != nil {
		edit(&fixture)
	}
	staging := *fixture.Staging
	staging.Pushes = []buildPush{*fixture.Push}
	stub := &stubRunner{objects: map[string][]byte{}}
	stub.addParts(t, fixture.Push.Build, fixture.Group.Parts, staging.SHA, staging.BaseSHA)
	maps.Copy(stub.objects, objects)
	server := buildRunServer(t, staging, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/v2/merge-bot/target-reports" {
			return false
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"batches": fixture.Batches})
		return true
	})
	t.Cleanup(server.Close)
	dir := t.TempDir()
	o := options{repo: "acme/widgets", refPrefix: "checks/staged-build/", buildRun: fixture.Run, objects: stubObjects, queryFile: writeQueryFile(t, dir, fixture.Query),
		queryRun: writeQueryRun(t, dir, fixture.QueryRun), command: stub.run}
	c := &apiClient{http: server.Client(), github: server.URL, dispatch: server.URL}
	fixture.Objects = stubObjects
	err = collectGroupTargets(t.Context(), c, o, &got)
	return fixture, got, err
}

func TestGroupTargetsReadsOnlyBEPAndTestXML(t *testing.T) {
	_, _, err := collectGroupTargetsLive(t, func(r *groupTargetsRecord) {
		for i, job := range r.Push.Build.Jobs {
			r.Push.Build.Jobs[i].Objects = slices.DeleteFunc(slices.Clone(job.Objects), func(o buildObject) bool {
				return o.Name == "group.exit" || o.Name == "part.json"
			})
		}
	}, nil)
	if err != nil {
		t.Fatalf("a run whose parts list no group.exit or part.json gave %v", err)
	}
}

// A part the bot gave no target runs no Bazel: it stores part.json with an empty share, exit 4
// and a bep.json of 0 bytes. group-targets reads that share and exit, so the part is read whole
// and the run passes. The same part with a share is not read whole.
func TestGroupTargetsReadsAPartThatTestedNothing(t *testing.T) {
	const name = "mbb-01a2a77e-1-k3x9q2-p3"
	for _, tc := range []struct {
		name    string
		share   []string
		unknown string
	}{
		{"empty share", []string{}, ""},
		{"share", []string{"//a:a_test"}, "part " + name + "'s BEP and test.xml files were not read whole"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, got, err := collectGroupTargetsLive(t, func(r *groupTargetsRecord) {
				job := r.Push.Build.Jobs[2]
				job.Name, job.Run, job.Part, job.ManagerUID, job.GroupExit = name, name, 3, "uid-"+name, "4"
				job.Objects = slices.Clone(job.Objects[:3])
				r.Push.Build.Jobs = append(r.Push.Build.Jobs, job)
				exit := 4
				r.Group.Parts = append(r.Group.Parts, buildPartRead{Job: name, Exit: &exit, Commit: r.Staging.SHA, Base: r.Staging.BaseSHA,
					BaseFiles: map[string]string{}, Share: tc.share,
					BEP: &bepRead{Empty: true, Options: map[string]string{}, Built: []string{}, Failed: map[string]string{}, Tests: map[string]bepTest{}}})
			}, nil)
			if err != nil {
				t.Fatalf("collect: %v", err)
			}
			if w, h := recordJSON(t, want), recordJSON(t, got); w != h {
				t.Fatalf("the live read differs from the record:\nwant %s\nhave %s", w, h)
			}
			out := checkGroupTargets(&got, options{})
			if len(out.failures) != 0 || strings.Join(out.unknown, "\n") != tc.unknown {
				t.Fatalf("check gave failures %q and unknown %q, want no failure and unknown %q", out.failures, out.unknown, tc.unknown)
			}
		})
	}
}

func TestGroupTargetsUnreadableTestXMLIsUnknown(t *testing.T) {
	url := objectURL(stubObjects, "mbb-01a2a77e-1-k3x9q2-p2", buildObject{Name: "testlogs/b/b_test/test.xml", Generation: 2004})
	for name, body := range map[string]string{"zero bytes": "", "not XML": "not xml"} {
		t.Run(name, func(t *testing.T) {
			_, _, err := collectGroupTargetsLive(t, func(r *groupTargetsRecord) { r.Batches[0].Reports[1].Cases = []testCase{} }, map[string][]byte{url: []byte(body)})
			if err == nil || !strings.Contains(err.Error(), "test.xml") {
				t.Fatalf("a test.xml of %s gave %v, want an error naming it", name, err)
			}
		})
	}
}

func TestJunitCasesRejectEmptyAndNonXML(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"", " \n", "not xml"} {
		if cases, err := readJUnit([]byte(body)); err == nil {
			t.Errorf("test.xml %q gave %d cases and no error", body, len(cases))
		}
	}
	if cases, err := readJUnit([]byte(`<testsuites><testsuite name="t"></testsuite></testsuites>`)); err != nil || len(cases) != 0 {
		t.Errorf("a suite with no case gave %v, %v", cases, err)
	}
}

func TestAuditRowsNameTheCreatedJob(t *testing.T) {
	t.Parallel()
	// The method name and the label keys are Kubernetes' and the build service's own wire
	// spellings, written out here so a change to the reader's constants fails this test.
	const (
		jobs      = "batch/v1/namespaces/builds-ns/jobs"
		create    = "io.k8s.batch.v1.jobs.create"
		truncated = "audit.k8s.io/truncated"
		jobName   = "build-jobs/job-name"
		jobUID    = "build-jobs/job-uid"
	)
	entry := func(resource string, labels map[string]string, name, uid string) map[string]any {
		row := map[string]any{"timestamp": "2026-12-24T10:00:05Z", "insertId": resource + uid, "protoPayload": map[string]any{
			"methodName": create, "resourceName": resource, "authenticationInfo": map[string]any{"principalEmail": "p"},
			"response": map[string]any{"metadata": map[string]any{"name": name, "uid": uid}},
		}}
		if labels != nil {
			row["labels"] = labels
		}
		return row
	}
	answer, err := json.Marshal([]any{
		entry(jobs, nil, "mbb-01a2a77e-1-k3x9q2-p1-x7f2q", "u1"),
		entry(jobs+"/mbb-01a2a77e-1-k3x9q2-p2", nil, "", "u2"),
		entry(jobs, map[string]string{truncated: "true", jobName: "mbb-01a2a77e-1-k3x9q2-plan", jobUID: "u0"}, "", ""),
		entry(jobs, map[string]string{truncated: "true"}, "", ""),
		entry("batch/v1/namespaces/other/jobs/mbb-01a2a77e-1-k3x9q2-p2", nil, "", "u9"),
	})
	if err != nil {
		t.Fatal(err)
	}
	var filter string
	cmd := func(_ context.Context, _ string, args ...string) ([]byte, error) {
		filter = args[2]
		return answer, nil
	}
	o := options{cluster: "build-cluster", project: "build-project", namespace: "builds-ns"}
	rows, err := collectBuildAuditCreates(t.Context(), cmd, o, []string{"mbb-01a2a77e-1-k3x9q2-p1"}, at("2026-12-24T10:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(rows))
	for i, row := range rows {
		got[i] = fmt.Sprintf("%s %s %t", row.Job, row.UID, row.Truncated)
	}
	want := []string{"mbb-01a2a77e-1-k3x9q2-p1-x7f2q u1 false", "mbb-01a2a77e-1-k3x9q2-p2 u2 false", "mbb-01a2a77e-1-k3x9q2-plan u0 true", "  true"}
	if !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
	for _, term := range []string{`protoPayload.resourceName:"` + jobs + `"`, `protoPayload.response.metadata.name:"mbb-01a2a77e-1-k3x9q2-p1"`,
		`labels."build-jobs/job-name":"mbb-01a2a77e-1-k3x9q2-p1"`, `labels."audit.k8s.io/truncated"="true"`} {
		if !strings.Contains(filter, term) {
			t.Errorf("filter %q lacks %s", filter, term)
		}
	}
}

func TestBuildRunReadsTheFirstFieldOfGroupExit(t *testing.T) {
	t.Parallel()
	job := buildJob{Name: "mbb-01a2a77e-1-k3x9q2-p1", Run: "mbb-01a2a77e-1-k3x9q2-p1", Role: "part", End: "complete", Objects: []buildObject{
		{Name: "group.exit", Generation: 1}, {Name: "part.json", Generation: 2}, {Name: "bep.json", Generation: 3}}}
	for body, want := range map[string]string{"3 0\n": "3", "0": "0", "": "error", "x 0": "error"} {
		stub := &stubRunner{objects: map[string][]byte{
			objectURL(stubObjects, job.Name, job.Objects[0]): []byte(body),
			objectURL(stubObjects, job.Name, job.Objects[1]): []byte(`{"base_files":{}}`),
			objectURL(stubObjects, job.Name, job.Objects[2]): bepLines(t, &bepRead{}),
		}}
		for i, object := range job.Objects {
			b := stub.objects[objectURL(stubObjects, job.Run, object)]
			job.Objects[i].Size = int64(len(b))
			job.Objects[i].SHA256 = fmt.Sprintf("%x", sha256.Sum256(b))
		}
		var read buildPartRead
		got := "error"
		if err := readPart(t.Context(), stub.run, stubObjects, job, evidenceReads{exitAndBase: true}, &read); err == nil {
			got = strconv.Itoa(*read.Exit)
		}
		if got != want {
			t.Errorf("group.exit %q gave %s, want %s", body, got, want)
		}
	}
}

func TestBuildRunUsesRunKeyAndVerifiesObjectBytes(t *testing.T) {
	t.Parallel()
	const key = "mbb-01a2a77e-1-k3x9q2-p1"
	body := bepLines(t, &bepRead{Commit: strings.Repeat("a", 40)})
	object := buildObject{Name: "bep.json", Generation: 1002, Size: int64(len(body)), SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
	job := buildJob{Name: key + "-x7f2q", Run: key, Role: "part", End: "complete", Objects: []buildObject{object}}
	const url = "gs://build-objects/out/legion/mbb-01a2a77e-1-k3x9q2-p1/bep.json#1002"
	stub := &stubRunner{objects: map[string][]byte{url: body}}
	var read buildPartRead
	if err := readPart(t.Context(), stub.run, stubObjects, job, evidenceReads{}, &read); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stub.calls, []string{"gcloud storage cat " + url}) {
		t.Fatalf("storage calls = %q, want the run key and exact generation", stub.calls)
	}
	stub.objects[url] = bytes.ReplaceAll(body, []byte(strings.Repeat("a", 40)), []byte(strings.Repeat("b", 40)))
	if err := readPart(t.Context(), stub.run, stubObjects, job, evidenceReads{}, &read); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("changed bytes at the recorded generation gave %v", err)
	}
}

func TestGroupTargetsRequiresAllTestPositions(t *testing.T) {
	t.Parallel()
	const target = "//a:a_test"
	const root = "testlogs/a/a_test/"
	first, second := root+"shard_1_of_2/test.xml", root+"shard_2_of_2/test.xml"
	positions := map[string][]testPosition{target: {{Target: target, Run: 1, Shard: 1}, {Target: target, Run: 1, Shard: 2}}}
	objects := map[string]buildObject{first: {Name: first}, second: {Name: second}}
	fetch := func(o buildObject) ([]byte, error) {
		return junitXML([]testCase{{Name: "pkg.case", Status: "PASSED"}}), nil
	}
	whole, err := readBuildTestXML(positions, objects, fetch)
	if err != nil || len(whole[target]) != 2 {
		t.Fatalf("two XML objects gave %v, %v", whole, err)
	}
	delete(objects, second)
	partial, err := readBuildTestXML(positions, objects, fetch)
	if _, complete := partial[target]; err != nil || complete {
		t.Fatalf("a missing shard gave %v, %v", partial, err)
	}
}

func TestUsageNamesBuildRunCommands(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), nil, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "build-run") || !strings.Contains(stderr.String(), "group-targets") {
		t.Errorf("exit %d, usage %q: want 2 naming build-run and group-targets", code, &stderr)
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
		{[]string{"build-run", "--run", runName, "--objects", stubObjects, "--principal", "p"}, "build-run requires --cluster, --project and --namespace"},
		{[]string{"group-targets", "--build-run", runName + "x", "--objects", stubObjects}, "a build-service run is"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), append(tc.args, "--repo", "acme/widgets"), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%q: exit %d, %s; want 2 naming %q", tc.args, code, &stderr, tc.want)
		}
	}
}
