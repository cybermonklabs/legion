package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
)

const (
	citedCheck     = "the-answer-is-forty-two"
	citedStatement = "the-answer-is-known"
)

var citedSpecTop = mustPrint(specgraph.Statement{ID: citedStatement, Kind: specgraph.KindBehavior,
	Text: "The service answers each question with the known answer."})

var citedCheckLine = strings.Count(citedSpecTop, "\n") + 1

func citedSpec(test *specgraph.Test) string {
	return citedSpecTop + mustPrint(specgraph.Check{ID: citedCheck, Serves: citedStatement,
		Subject: specgraph.SubjectCode, Procedure: specgraph.ProcedureProgram, Test: test,
		Claim:          "The service answers forty-two.",
		ProcedureText:  "The program asks the service and reads the answer.\nIt must find forty-two.",
		FailingExample: "A service that answers zero."})
}

func mustPrint(node specgraph.Node) string {
	document, err := node.Print()
	if err != nil {
		panic(err)
	}
	return document
}

func testPart(selector, job string) *specgraph.Test {
	return &specgraph.Test{Runner: "go", Selector: selector, Job: job}
}

func cited(dir string) result {
	return result{stdout: "spec-check: " + dir + ": 1 program check; each is cited\n"}
}

func refused(dir, detail string) result {
	return result{code: 1, stdout: "spec-check: " + dir + ": 1 program check; 1 refused\n",
		stderr: "spec-check: " + filepath.Join(dir, "spec.yaml") + ":" + strconv.Itoa(citedCheckLine) + ": " + citedCheck + ": " + detail + "\n"}
}

func goReport(outcome string) string {
	const pkg = `"Package":"example.com/citations/a","Test":"TestA"`
	report := `{"Action":"run",` + pkg + `}` + "\n" +
		`{"Action":"output",` + pkg + `,"Output":"=== RUN   TestA\n","OutputType":"frame"}` + "\n"
	end := outcome
	if outcome == "cached" {
		end = "pass"
	}
	if outcome != "" {
		report += `{"Action":"output",` + pkg + `,"Output":"--- ` + strings.ToUpper(end) + `: TestA (0.01s)\n","OutputType":"frame"}` + "\n" +
			`{"Action":"` + end + `",` + pkg + `,"Elapsed":0.01}` + "\n"
	}
	if outcome == "cached" {
		report += `{"Action":"output","Package":"example.com/citations/a","Output":"ok  \texample.com/citations/a\t(cached)\n"}` + "\n"
	}
	if end == "fail" || end == "" {
		return report + packageEnd("fail")
	}
	return report + packageEnd("pass")
}

func packageEnd(action string) string {
	return `{"Action":"` + action + `","Package":"example.com/citations/a","Elapsed":0.01}` + "\n"
}

func needsOf(result string) string {
	return `{"changes":{"result":"success","outputs":{}},"go-checks":{"result":"` + result + `","outputs":{}}}`
}

type citationRun struct {
	spec    string
	reports map[string]string
	needs   string
	extra   []string
}

func newCitationRun() citationRun {
	return citationRun{
		spec:    citedSpec(testPart("example.com/citations/a TestA", "go-checks")),
		reports: map[string]string{"spec-report--go-checks": goReport("pass")},
		needs:   needsOf("success"),
	}
}

type citationFiles struct {
	root, repo, dir, reports, needs, json string
}

func (r citationRun) write(t *testing.T) citationFiles {
	t.Helper()
	root := t.TempDir()
	return r.writeFlags(t, root, r.writeRepo(t, filepath.Join(root, "repo")))
}

func (r citationRun) writeRepo(t *testing.T, repo string) citationFiles {
	t.Helper()
	f := citationFiles{repo: repo, dir: filepath.Join(repo, ".dispatch", "spec")}
	copyCitationsRepo(t, f.repo, r.spec)
	commitAll(t, f.repo, "head")
	return f
}

func (r citationRun) writeFlags(t *testing.T, root string, f citationFiles) citationFiles {
	t.Helper()
	f.root, f.reports = root, filepath.Join(root, "reports")
	f.needs, f.json = filepath.Join(root, "needs.json"), filepath.Join(root, "out", "faults.json")
	if r.reports != nil {
		if err := os.Mkdir(f.reports, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, report := range r.reports {
		if err := os.Mkdir(filepath.Join(f.reports, name), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(f.reports, name, "report.jsonl"), []byte(report))
	}
	writeFile(t, f.needs, []byte(r.needs))
	return f
}

func (r citationRun) args(f citationFiles, workflow string) []string {
	args := []string{"citations", "--dir", f.dir, "--repo", f.repo, "--workflow", workflow,
		"--reports", f.reports, "--needs", f.needs, "--json", f.json}
	return append(args, r.extra...)
}

func copyCitationsRepo(t *testing.T, repo, spec string) {
	t.Helper()
	if err := os.CopyFS(repo, os.DirFS(fixture(t, "citations", "repo"))); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(repo, ".dispatch", "spec")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if spec != "" {
		writeFile(t, filepath.Join(dir, "spec.yaml"), []byte(spec))
	}
	gitIn(t, repo, "init", "-q")
}

var gitEnv = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
	"GIT_AUTHOR_NAME=ACME", "GIT_AUTHOR_EMAIL=ci@example.com", "GIT_COMMITTER_NAME=ACME", "GIT_COMMITTER_EMAIL=ci@example.com"}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(cmd.Environ(), gitEnv...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %q in %s: %v\n%s%s", args, dir, err, out, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func commitAll(t *testing.T, dir, message string) string {
	t.Helper()
	gitIn(t, dir, "add", "-A")
	commit := gitIn(t, dir, "commit-tree", gitIn(t, dir, "write-tree"), "-m", message)
	gitIn(t, dir, "update-ref", "HEAD", commit)
	return commit
}

// TestCitationsCommand runs the built binary over each citations fixture (v-citations, each run
// alone), through files on disk: a copy of testdata/citations/repo outside the root go.work, so
// its go commands need no GOWORK setting, with a reports/ tree and a needs.json. Each row asserts
// the exit status, both streams and the --json file byte for byte.
// If this test fails because it is brittle, delete it.
func TestCitationsCommand(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "spec-check")
	workflow := fixture(t, "citations", "workflow.yaml")
	const notRun = "test-not-run"
	for _, row := range []struct {
		name   string
		change func(r *citationRun)
		rule   string
		detail string
	}{
		{name: "v-citations 1: the check names a test that someone renamed", change: func(r *citationRun) {
			r.spec = citedSpec(testPart("example.com/citations/a TestRenamed", "go-checks"))
		}, rule: "test-not-in-code", detail: "example.com/citations/a TestRenamed is not in the code at this commit"},
		{name: "v-citations 2 and 5: the job skipped the test", change: func(r *citationRun) {
			r.reports["spec-report--go-checks"] = goReport("skip")
		}, rule: notRun, detail: "go-checks did not run example.com/citations/a TestA (its report shows it skipped)"},
		{name: "v-citations 6: the selector picks two tests", change: func(r *citationRun) {
			r.spec = citedSpec(testPart("example.com/citations/b TestB", "go-checks"))
		}, rule: "two-tests", detail: "example.com/citations/b TestB picks 2 tests"},
		{name: "the job did not run", change: func(r *citationRun) {
			r.needs = needsOf("skipped")
			r.reports = map[string]string{}
		}, rule: notRun, detail: "go-checks did not run example.com/citations/a TestA (the job did not run)"},
		{name: "the job ran and uploaded no report", change: func(r *citationRun) {
			r.reports = map[string]string{}
		}, rule: notRun, detail: "go-checks did not run example.com/citations/a TestA (the job left no report)"},
		{name: "a missing reports directory is no report", change: func(r *citationRun) {
			r.reports = nil
		}, rule: notRun, detail: "go-checks did not run example.com/citations/a TestA (the job left no report)"},
		{name: "the report does not hold the test", change: func(r *citationRun) {
			r.reports["spec-report--go-checks"] = ""
		}, rule: notRun, detail: "go-checks did not run example.com/citations/a TestA (its report does not hold it)"},
		{name: "the check names a job that the citations job does not wait for", change: func(r *citationRun) {
			r.spec = citedSpec(testPart("example.com/citations/a TestA", "envoy-go"))
		}, rule: "job-not-awaited", detail: `the citations job does not wait for "envoy-go", so it cannot read its report`},
		{name: "the check names a job that the workflow does not have", change: func(r *citationRun) {
			r.spec = citedSpec(testPart("example.com/citations/a TestA", "gone-job"))
		}, rule: "job-not-in-workflow", detail: `no job "gone-job"`},
		{name: "the test could not run", change: func(r *citationRun) {
			r.reports["spec-report--go-checks"] = goReport("")
		}, rule: notRun, detail: "go-checks did not run example.com/citations/a TestA (it could not run)"},
		{name: "one leg of the job skipped the test", change: func(r *citationRun) {
			r.reports = map[string]string{"spec-report--go-checks--amd64": goReport("pass"), "spec-report--go-checks--arm64": goReport("skip")}
		}, rule: notRun, detail: "go-checks (leg arm64) did not run example.com/citations/a TestA (its report shows it skipped)"},
		{name: "control: go test replayed the test from its cache", change: func(r *citationRun) {
			r.reports["spec-report--go-checks"] = goReport("cached")
		}},
		{name: "the report ends before its package's end", change: func(r *citationRun) {
			r.reports["spec-report--go-checks"] = strings.TrimSuffix(goReport("pass"), packageEnd("pass"))
		}, rule: notRun, detail: "go-checks did not run example.com/citations/a TestA (it could not run)"},
		{name: "control: the test ran and passed", change: func(*citationRun) {}},
		{name: "control: the test ran and failed", change: func(r *citationRun) {
			r.reports["spec-report--go-checks"] = goReport("fail")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCitationRun()
			row.change(&r)
			f := r.write(t)
			got := runBinary(t, binary, "", r.args(f, workflow)...)
			want := cited(f.dir)
			wantJSON := "[]\n"
			if row.rule != "" {
				detail := row.rule + ": " + row.detail
				want = refused(f.dir, detail)
				wantJSON = `[{"check":"` + citedCheck + `","rule":"` + row.rule + `","detail":"` + strings.ReplaceAll(detail, `"`, `\"`) + `"}]` + "\n"
			}
			expect(t, got, want)
			if content, err := os.ReadFile(f.json); err != nil || string(content) != wantJSON {
				t.Errorf("--json file %q, %v; want %q", content, err, wantJSON)
			}
		})
	}

	t.Run("no program check: each of none is cited", func(t *testing.T) {
		t.Parallel()
		r := newCitationRun()
		r.spec = citedSpecTop + mustPrint(specgraph.Check{ID: "the-answer-is-in-the-records", Serves: citedStatement,
			Subject: specgraph.SubjectProduction, Procedure: specgraph.ProcedureQuery,
			Claim:          "The records hold the answer.",
			ProcedureText:  "The query reads the records.\nIt returns each record with no answer.",
			FailingExample: "A copy of the records with one record with no answer."})
		r.reports = nil
		f := r.write(t)
		expect(t, runBinary(t, binary, "", r.args(f, workflow)...), result{stdout: "spec-check: " + f.dir + ": 0 program checks; each is cited\n"})
	})

	t.Run("a test that the code cannot be searched for is refused, naming go's answer", func(t *testing.T) {
		t.Parallel()
		r := newCitationRun()
		r.spec = citedSpec(testPart("example.com/citations/gone TestA", "go-checks"))
		f := r.write(t)
		got := runBinary(t, binary, "", r.args(f, workflow)...)
		prefix := "spec-check: " + filepath.Join(f.dir, "spec.yaml") + ":" + strconv.Itoa(citedCheckLine) + ": " + citedCheck +
			": test-lookup-failed: example.com/citations/gone TestA could not be looked up in the code at this commit (specgraph: go list example.com/citations/gone in " + f.repo + ": "
		if got.code != 1 || got.stdout != "spec-check: "+f.dir+": 1 program check; 1 refused\n" || !strings.HasPrefix(got.stderr, prefix) ||
			strings.Count(got.stderr, "\n") != 1 {
			t.Errorf("exit %d, stdout %q, stderr %q; want exit 1, the count line, and one line starting %q", got.code, got.stdout, got.stderr, prefix)
		}
		if content, err := os.ReadFile(f.json); err != nil || !strings.HasPrefix(string(content), `[{"check":"`+citedCheck+`","rule":"test-lookup-failed","detail":"test-lookup-failed: `) {
			t.Errorf("--json file %q, %v; want the test-lookup-failed fault", content, err)
		}
	})

	t.Run("a test that a build constraint leaves out is refused, naming its file", func(t *testing.T) {
		t.Parallel()
		r := newCitationRun()
		r.spec = citedSpec(testPart("example.com/citations/a TestEndToEnd", "go-checks"))
		f := r.write(t)
		tagged := filepath.Join(f.repo, "a", "e2e_test.go")
		writeFile(t, tagged, []byte("//go:build e2e\n\npackage a\n\nimport \"testing\"\n\nfunc TestEndToEnd(t *testing.T) {}\n"))
		expect(t, runBinary(t, binary, "", r.args(f, workflow)...), refused(f.dir, "test-not-in-code: example.com/citations/a TestEndToEnd "+
			"is not in the code that go test builds at this commit: a build constraint leaves out "+tagged+", which declares it"))
	})

	t.Run("a report of a job that the citations job does not wait for is passed over with a warning", func(t *testing.T) {
		t.Parallel()
		r := newCitationRun()
		r.reports["spec-report--envoy-go"] = goReport("skip")
		f := r.write(t)
		want := cited(f.dir)
		want.stderr = "spec-check: warning: " + filepath.Join(f.reports, "spec-report--envoy-go") + ": names no job that spec-citations waits for; passed over\n"
		expect(t, runBinary(t, binary, "", r.args(f, workflow)...), want)
	})

	t.Run("the --json file writes the [ of a ##[ as checks writes its JSON", func(t *testing.T) {
		t.Parallel()
		r := newCitationRun()
		r.spec = citedSpec(testPart("example.com/citations/a TestA", "##[error]forged"))
		f := r.write(t)
		got := runBinary(t, binary, "", r.args(f, workflow)...)
		if got.code != 1 || got.stdout != "spec-check: "+f.dir+": 1 program check; 1 refused\n" || strings.Contains(got.stderr, "##[") {
			t.Errorf("exit %d, stdout %q, stderr %q; want exit 1, the count line, and no \"##[\"", got.code, got.stdout, got.stderr)
		}
		content, err := os.ReadFile(f.json)
		want := `[{"check":"` + citedCheck + `","rule":"job-not-in-workflow","detail":"job-not-in-workflow: no job \"##\u005berror]forged\""}]` + "\n"
		if err != nil || string(content) != want {
			t.Fatalf("--json file %q, %v; want %q", content, err, want)
		}
		var faults []struct{ Check, Rule, Detail string }
		if err := json.Unmarshal(content, &faults); err != nil || len(faults) != 1 || faults[0].Detail != `job-not-in-workflow: no job "##[error]forged"` {
			t.Errorf("the --json file reads as %+v, %v; want the job as written", faults, err)
		}
	})

	t.Run("a directory with no spec file", func(t *testing.T) {
		t.Parallel()
		r := newCitationRun()
		r.spec = ""
		f := r.write(t)
		expect(t, runBinary(t, binary, "", r.args(f, workflow)...), result{code: 2,
			stderr: "spec-check: " + f.dir + ": holds no spec file, and citations reads it as no check to cite only with --allow-empty\n"})
		r.extra = []string{"--allow-empty"}
		expect(t, runBinary(t, binary, "", r.args(f, workflow)...), result{stdout: "spec-check: " + f.dir + ": holds no spec file; no check to cite\n"})
		if content, err := os.ReadFile(f.json); err != nil || string(content) != "[]\n" {
			t.Errorf("--json file %q, %v; want []", content, err)
		}
		removeAll(t, f.dir)
		expect(t, runBinary(t, binary, "", r.args(f, workflow)...), result{stdout: "spec-check: " + f.dir + ": does not exist; no check to cite\n"})
		r.extra = nil
		expect(t, runBinary(t, binary, "", r.args(f, workflow)...), result{code: 2,
			stderr: "spec-check: " + f.dir + ": does not exist, and citations reads it as no check to cite only with --allow-empty\n"})
	})

	t.Run("a spec file that does not parse exits 2 with its problem", func(t *testing.T) {
		t.Parallel()
		r := newCitationRun()
		r.spec = "A line that is no node.\n"
		f := r.write(t)
		expect(t, runBinary(t, binary, "", r.args(f, workflow)...), result{code: 2,
			stderr: "spec-check: " + filepath.Join(f.dir, "spec.yaml") + ":1: -: schema: node: got string, want object\n"})
	})

	t.Run("v-citations 3: a program check names no test", func(t *testing.T) {
		t.Parallel()
		r := newCitationRun()
		r.spec = citedSpec(nil)
		f := r.write(t)
		expect(t, runBinary(t, binary, "", r.args(f, workflow)...), result{code: 2,
			stderr: "spec-check: " + filepath.Join(f.dir, "spec.yaml") + ":" + strconv.Itoa(citedCheckLine) + ": " + citedCheck + ": schema: node: missing property 'test'\n"})
	})

	for _, row := range []struct {
		name   string
		change func(t *testing.T, f citationFiles)
		line   func(f citationFiles) string
		more   bool
	}{
		{"needs.json that is no JSON", func(t *testing.T, f citationFiles) { writeFile(t, f.needs, []byte("x")) },
			func(f citationFiles) string { return f.needs + ": cannot be read: " }, true},
		{"needs.json with no result of an awaited job", func(t *testing.T, f citationFiles) {
			writeFile(t, f.needs, []byte(`{"changes":{"result":"success","outputs":{}}}`))
		}, func(f citationFiles) string {
			return f.needs + `: holds no result of job "go-checks", which spec-citations waits for`
		}, false},
		{"needs.json with a job that spec-citations does not wait for", func(t *testing.T, f citationFiles) {
			writeFile(t, f.needs, []byte(`{"changes":{"result":"success"},"go-checks":{"result":"success"},"envoy-go":{"result":"success"}}`))
		}, func(f citationFiles) string {
			return f.needs + `: holds job "envoy-go", which spec-citations does not wait for`
		}, false},
		{"needs.json with a job of no result", func(t *testing.T, f citationFiles) {
			writeFile(t, f.needs, []byte(`{"changes":{"result":"success"},"go-checks":{"outputs":{}}}`))
		}, func(f citationFiles) string {
			return f.needs + `: job "go-checks" has no result`
		}, false},
		{"a report that is no go test report", func(t *testing.T, f citationFiles) {
			writeFile(t, filepath.Join(f.reports, "spec-report--go-checks", "report.jsonl"), []byte("ok  \texample.com/citations/a\n"))
		}, func(f citationFiles) string {
			return filepath.Join(f.reports, "spec-report--go-checks", "report.jsonl") +
				": cannot be read: specgraph: the go test report holds no event at byte 0: "
		}, true},
		{"a report directory with no report.jsonl", func(t *testing.T, f citationFiles) {
			removeAll(t, filepath.Join(f.reports, "spec-report--go-checks", "report.jsonl"))
		}, func(f citationFiles) string {
			return filepath.Join(f.reports, "spec-report--go-checks", "report.jsonl") + ": cannot be read: "
		}, true},
		{"an entry of reports that is no report artifact", func(t *testing.T, f citationFiles) {
			writeFile(t, filepath.Join(f.reports, "notes.txt"), []byte("A note.\n"))
		}, func(f citationFiles) string {
			return filepath.Join(f.reports, "notes.txt") + ": is no directory named spec-report--<job> or spec-report--<job>--<leg>"
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCitationRun()
			f := r.write(t)
			row.change(t, f)
			got := runBinary(t, binary, "", r.args(f, workflow)...)
			if line := "spec-check: " + row.line(f); row.more {
				if got.code != 2 || got.stdout != "" || !strings.HasPrefix(got.stderr, line) || strings.Count(got.stderr, "\n") != 1 {
					t.Errorf("exit %d, stdout %q, stderr %q; want exit 2 and one line that starts %q", got.code, got.stdout, got.stderr, line)
				}
			} else {
				expect(t, got, result{code: 2, stderr: line + "\n"})
			}
			if _, err := os.Stat(f.json); err == nil {
				t.Errorf("an input it could not read, and a --json file at %s", f.json)
			}
		})
	}
	t.Run("a workflow with no spec-citations job", func(t *testing.T) {
		t.Parallel()
		r := newCitationRun()
		f := r.write(t)
		other := filepath.Join(f.root, "other.yaml")
		writeFile(t, other, []byte("jobs:\n  go-checks:\n    runs-on: ubuntu-24.04\n"))
		expect(t, runBinary(t, binary, "", r.args(f, other)...), result{code: 2,
			stderr: "spec-check: " + other + `: specgraph: the workflow has no job "spec-citations"` + "\n"})
	})

	t.Run("a --repo that is not the top of its clone is refused before a read", func(t *testing.T) {
		t.Parallel()
		r := newCitationRun()
		f := r.write(t)
		top := gitIn(t, f.repo, "rev-parse", "--show-toplevel")
		withRepo := func(repo, workflow string) []string {
			args := r.args(f, workflow)
			args[slices.Index(args, "--repo")+1] = repo
			return args
		}
		missing := filepath.Join(f.root, "missing.yaml")
		below := filepath.Join(f.repo, "a")
		expect(t, runBinary(t, binary, "", withRepo(below, missing)...), result{code: 2,
			stderr: "spec-check: " + below + ": is not the top of its git clone; pass the top, --repo " + top + "\n"})
		gitDir := filepath.Join(f.repo, ".git")
		if got, line := runBinary(t, binary, "", withRepo(gitDir, missing)...), "spec-check: "+gitDir+": git finds no work tree there: "; got.code != 2 ||
			got.stdout != "" || !strings.HasPrefix(got.stderr, line) || strings.Count(got.stderr, "\n") != 1 {
			t.Errorf("citations --repo %s: exit %d, stdout %q, stderr %q; want exit 2 and one line that starts %q", gitDir, got.code, got.stdout, got.stderr, line)
		}
		if _, err := os.Stat(f.json); err == nil {
			t.Errorf("a refused --repo, and a --json file at %s", f.json)
		}
		link := filepath.Join(f.root, "link")
		if err := os.Symlink(f.repo, link); err != nil {
			t.Fatal(err)
		}
		expect(t, runBinary(t, binary, "", withRepo(link, workflow)...), cited(f.dir))
		expect(t, runBinary(t, binary, "", r.args(f, workflow)...), cited(f.dir))
	})

	t.Run("a bad argument exits 2 with the line that names it and the usage", func(t *testing.T) {
		t.Parallel()
		r := newCitationRun()
		f := r.write(t)
		base := []string{"citations", "--dir", f.dir, "--repo", f.repo, "--workflow", workflow, "--reports", f.reports, "--needs", f.needs}
		for _, row := range []struct {
			args []string
			line string
		}{
			{[]string{"citations"}, "citations: --dir is required"},
			{append(slices.Clone(base), "extra"), `citations: takes no argument but its flags, got "extra"`},
		} {
			expect(t, runBinary(t, binary, "", row.args...), result{code: 2, stderr: "spec-check: " + row.line + "\n" + usage + "\n"})
		}
	})
}
