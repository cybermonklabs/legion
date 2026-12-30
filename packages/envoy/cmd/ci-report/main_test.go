package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/testexec"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const quickReadCheck = `---
type: check
id: a-read-of-one-claim-ends-in-time-here
serves: a-read-of-the-claims-ends-in-time
subject: code
procedure: program
test:
  runner: go
  selector: example.com/acme/probe/slow TestTheQuickReadEnds
  job: go-checks
claim: A read of one claim ends in 1 second or less.
procedure_text:
  - The program writes one claim and reads it.
  - The read must end in 1 second or less.
failing_example:
  - A read that waits for a lock that nobody holds.
`

// If this test fails because it is brittle, delete it.
func TestEachTestThatRanWritesOneResult(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	p := newProbe(t)

	t.Run("each test that ran writes one result, at the commit git names, and no other check is called", func(t *testing.T) {
		t.Parallel()
		dir, commit := checkout(t, probeSpec)
		stub := newStub(t)
		got := runReporter(t, binary, dir, stub.env("store"), p.args(stub.path)...)
		if got.code != 0 {
			t.Fatalf("exit %d, want 0; stderr:\n%s", got.code, got.stderr)
		}
		expectLines(t, got.stdout, p.stored())
		expectCalls(t, stub, p.wantCalls(t, commit))
		if want := fmt.Sprintf("ci-report: the commit is %s, which git rev-parse HEAD names; GITHUB_SHA is %s\n", commit, otherSHA); !strings.Contains(got.stderr, want) {
			t.Errorf("stderr holds no line %q:\n%s", want, got.stderr)
		}
		if want := fmt.Sprintf("ci-report: 8 checks of %s at %s name job %s; 3 results written, 0 calls failed\n", filepath.Join(dir, ".dispatch", "spec"), commit, job); !strings.HasSuffix(got.stderr, want) {
			t.Errorf("stderr does not end with %q:\n%s", want, got.stderr)
		}
	})

	for _, row := range []struct {
		name   string
		change func(t *testing.T, spec string)
	}{
		{"a spec file that the working tree deleted after the commit is read as the commit holds it", func(t *testing.T, spec string) {
			if err := os.Remove(filepath.Join(spec, "probe.yaml")); err != nil {
				t.Fatal(err)
			}
		}},
		{"a check's test that the working tree changed after the commit is read as the commit names it", func(t *testing.T, spec string) {
			replaceIn(t, filepath.Join(spec, "probe.yaml"), "selector: example.com/acme/probe/claims TestTheOwnerStaysAfterARestart\n",
				"selector: example.com/acme/probe/claims TestTheClaimStaysAfterARestart\n")
		}},
		{"a check's job that the working tree changed after the commit is read as the commit names it", func(t *testing.T, spec string) {
			replaceIn(t, filepath.Join(spec, "probe.yaml"), "selector: example.com/acme/probe/claims TestTheOwnerStaysAfterARestart\n  job: go-checks\n",
				"selector: example.com/acme/probe/claims TestTheOwnerStaysAfterARestart\n  job: lint\n")
		}},
		{"a spec file that the working tree added and the commit does not hold is not read", func(t *testing.T, spec string) {
			writeFile(t, filepath.Join(spec, "added.yaml"), quickReadCheck)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir, commit := checkout(t, probeSpec)
			row.change(t, filepath.Join(dir, ".dispatch", "spec"))
			stub := newStub(t)
			got := runReporter(t, binary, dir, stub.env("store"), p.args(stub.path)...)
			if got.code != 0 {
				t.Fatalf("exit %d, want 0; stderr:\n%s", got.code, got.stderr)
			}
			expectLines(t, got.stdout, p.stored())
			expectCalls(t, stub, p.wantCalls(t, commit))
		})
	}

	t.Run("each entry of the directory at the commit that is not a spec file is a warning, a submodule included", func(t *testing.T) {
		t.Parallel()
		spec := copyOf(t, probeSpec)
		writeFile(t, filepath.Join(spec, "notes.txt"), "Not a spec file.\n")
		writeFile(t, filepath.Join(spec, "added.md"), `:::check{#a-read-of-one-claim-ends-in-time-here serves="a-read-of-the-claims-ends-in-time" subject="code" procedure="program" runner="go" selector="example.com/acme/probe/slow TestTheQuickReadEnds" job="go-checks"}
Claim: A read of one claim ends in 1 second or less.
Procedure: The program writes one claim and reads it.
The read must end in 1 second or less.
Failing example: A read that waits for a lock that nobody holds.
:::
`)
		writeFile(t, filepath.Join(spec, "added.yml"), quickReadCheck)
		if err := os.Mkdir(filepath.Join(spec, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(spec, "sub", "inner.yaml"), quickReadCheck)
		if err := os.Symlink("probe.yaml", filepath.Join(spec, "link.yaml")); err != nil {
			t.Fatal(err)
		}
		dir, first := checkout(t, spec)
		git(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+first+",.dispatch/spec/module")
		git(t, dir, "commit", "-q", "-m", "a submodule")
		commit := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD"))
		stub := newStub(t)
		got := runReporter(t, binary, dir, stub.env("store"), p.args(stub.path)...)
		if got.code != 0 {
			t.Fatalf("exit %d, want 0; stderr:\n%s", got.code, got.stderr)
		}
		specDir := filepath.Join(dir, ".dispatch", "spec")
		var warnings []string
		for _, text := range strings.Split(got.stderr, "\n") {
			if strings.HasPrefix(text, "ci-report: warning: ") {
				warnings = append(warnings, text)
			}
		}
		var want []string
		for _, entry := range []string{"added.md (file)", "added.yml (file)", "link.yaml (symbolic link)", "module (submodule)", "notes.txt (file)", "sub (directory)"} {
			name, kind, _ := strings.Cut(entry, " ")
			want = append(want, "ci-report: warning: "+filepath.Join(specDir, name)+": not a spec file "+kind+"; the importer passes over it")
		}
		if !slices.Equal(warnings, want) {
			t.Errorf("the warnings are\n%s\nwant\n%s", strings.Join(warnings, "\n"), strings.Join(want, "\n"))
		}
		expectLines(t, got.stdout, p.stored())
		expectCalls(t, stub, p.wantCalls(t, commit))
	})

	t.Run("the spec directory is read from the working directory, a directory of the checkout below its root", func(t *testing.T) {
		t.Parallel()
		dir, commit := checkout(t, probeSpec)
		stub := newStub(t)
		args := p.args(stub.path)
		args[slices.Index(args, ".dispatch/spec")] = "spec"
		got := runReporter(t, binary, filepath.Join(dir, ".dispatch"), stub.env("store"), args...)
		if got.code != 0 {
			t.Fatalf("exit %d, want 0; stderr:\n%s", got.code, got.stderr)
		}
		expectLines(t, got.stdout, p.stored())
		expectCalls(t, stub, p.wantCalls(t, commit))
	})

	t.Run("a line holds the id of the stored row and no other part of it", func(t *testing.T) {
		t.Parallel()
		dir, commit := checkout(t, probeSpec)
		stub := newStub(t)
		got := runReporter(t, binary, dir, stub.env("store"), p.args(stub.path)...)
		expectCalls(t, stub, p.wantCalls(t, commit))
		for name, stream := range map[string]string{"stdout": got.stdout, "stderr": got.stderr} {
			for _, text := range strings.SplitAfter(stream, "\n") {
				if strings.Contains(text, recorderSession) {
					t.Errorf("a line of %s holds the row's recorder %s: %q", name, recorderSession, text)
				}
			}
		}
		expectLines(t, got.stdout, p.stored())
	})

	t.Run("a test of a package that go test replayed from its cache gets the one call of the outcome go test replayed", func(t *testing.T) {
		t.Parallel()
		dir, commit := checkout(t, probeSpec)
		cached, err := filepath.Abs(filepath.Join(probeData, "cached.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		ran := readReport(t, "cached.jsonl")
		if len(ran) != 1 {
			t.Fatalf("the probe's cached.jsonl holds %d runs, want the one run of TestTheQuickReadEnds", len(ran))
		}
		stub := newStub(t)
		got := runReporter(t, binary, dir, stub.env("store"),
			"--dir", ".dispatch/spec", "--job", "web-checks", "--report", cached, "--project", "ACME", "--dispatch-cli", stub.path)
		if got.code != 0 {
			t.Errorf("exit %d, want 0; stderr:\n%s", got.code, got.stderr)
		}
		const check = "a-read-of-one-claim-ends-in-time"
		expectLines(t, got.stdout, []line{{
			Check: check, Test: "example.com/acme/probe/slow TestTheQuickReadEnds", Outcome: "pass",
			Exit: new(0), ResultID: "row-" + check,
		}})
		expectCalls(t, stub, []call{{
			args:  []string{"result", "--project", "ACME", "--check", check, "--verdict", "pass", "--commit", commit, "--observed-file", "-"},
			stdin: ran[0].Output,
		}})
	})
}

func TestEachAnswerOfTheDispatchCommand(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	p := newProbe(t)
	for _, row := range []struct {
		name, mode string
		code       int
		lines      []line
		counted    string
		grantEnds  int
		unknown    string
	}{
		{"a legacy KEY_COMMITTED child is unconfirmed",
			"landed", 1, nil, "0 results written, 3 calls failed", 0, contracts.IdempotencyKeyCommitted},
		{"a legacy ANSWER_LOST child is unconfirmed",
			"answer-lost", 1, nil, "0 results written, 3 calls failed", 0, answerLost},
		{"a nonzero child with unknown outcome gives read-back",
			"unknown", 1, nil, "0 results written, 3 calls failed", 0, "ECONNRESET"},
		{"a zero-exit child with unknown outcome gives read-back",
			"unknown-exit-0", 1, nil, "0 results written, 3 calls failed", 0, "ECONNRESET"},
		{"a zero-exit child without a receipt gives read-back",
			"no-id", 1, nil, "0 results written, 3 calls failed", 0, ""},
		{"a write the airlock refused prints its words on each recorded check and exits 1",
			"refuse", 1, p.answered(1, noPlaceholderLine), "0 results written, 3 calls failed", 0, ""},
		{"a write refused 407 at the CONNECT names the grant's end and GRANT_NOT_LIVE on its line",
			"grant-ended", 1, p.answered(1, tunnelRefused407Line), "0 results written, 3 calls failed", 3, ""},
		{"a write the airlock refused GRANT_NOT_LIVE inside an open tunnel names the grant's end on its line",
			"grant-refused", 1, p.answered(1, grantRefusedLine), "0 results written, 3 calls failed", 3, ""},
		{"an unknown result after GRANT_NOT_LIVE gives read-back",
			"grant-ended-unknown", 1, nil, "0 results written, 3 calls failed", 0, grantNotLive},
		{"an unknown result after a refused tunnel gives read-back",
			"tunnel-unknown", 1, nil, "0 results written, 3 calls failed", 0, "AIRLOCK_TUNNEL_REFUSED"},
		{"a 503 of the tunnel is no end of the grant, and its line holds the command's words alone",
			"tunnel-503", 1, p.answered(1, tunnelRefused503Line), "0 results written, 3 calls failed", 0, ""},
		{"a 407 of the tunnel whose code is not GRANT_NOT_LIVE is no end of the grant, and its line holds the command's words alone",
			"tunnel-407-other", 1, p.answered(1, tunnelRefused407Line), "0 results written, 3 calls failed", 0, ""},
		{"a grant that ends after the first call keeps that call's result and names the end on each later line",
			"ends-after-first", 1, p.endsAfterFirst(), "1 results written, 2 calls failed", 2, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir, commit := checkout(t, probeSpec)
			stub := newStub(t)
			got := runReporter(t, binary, dir, stub.env(row.mode), p.args(stub.path)...)
			if got.code != row.code {
				t.Errorf("exit %d, want %d; stderr:\n%s", got.code, row.code, got.stderr)
			}
			rows := parseLines(t, got.stdout)
			wantLines := row.lines
			if wantLines == nil {
				wantLines = p.answered(1, "")
			}
			if !slices.EqualFunc(rows, wantLines, func(actual, expected line) bool {
				actual.Why, expected.Why = "", ""
				return equalLine(actual, expected)
			}) {
				t.Fatalf("stdout:\n%s\nwant the lines of %s", got.stdout, describe(wantLines))
			}
			ends := 0
			for i, actual := range rows {
				if strings.HasPrefix(actual.Why, "GRANT_NOT_LIVE: ") {
					ends++
				}
				if actual.Exit == nil || *actual.Exit == 0 {
					if (actual.Why == "") != (wantLines[i].Why == "") {
						t.Errorf("check %q reported an unexpected presence or absence of a diagnostic: %q", actual.Check, actual.Why)
					}
					continue
				}
				readBack := fmt.Sprintf(`dispatch api --path "/api/v1/projects/ACME/results?commit=%s&check=%s"`, commit, actual.Check)
				if row.lines == nil {
					if !strings.Contains(actual.Why, readBack) || (row.unknown != "" && !strings.Contains(actual.Why, row.unknown)) {
						t.Errorf("check %q needs read-back %q and diagnostic %q, got %q", actual.Check, readBack, row.unknown, actual.Why)
					}
					continue
				}
				printed := wantLines[i].Why
				if !strings.Contains(actual.Why, printed) || strings.Contains(actual.Why, readBack) {
					t.Errorf("check %q needs the command's diagnostic %q without an uncertain-write read-back, got %q", actual.Check, printed, actual.Why)
				}
			}
			expectCalls(t, stub, p.wantCalls(t, commit))
			if want := "; " + row.counted + "\n"; !strings.HasSuffix(got.stderr, want) {
				t.Errorf("stderr does not end with %q:\n%s", want, got.stderr)
			}
			if ends != row.grantEnds {
				t.Errorf("%d printed lines name the grant's end with GRANT_NOT_LIVE, want %d:\n%s", ends, row.grantEnds, got.stdout)
			}
		})
	}

	t.Run("a dispatch command that cannot start fails each recorded check and exits 1", func(t *testing.T) {
		t.Parallel()
		dir, _ := checkout(t, probeSpec)
		missing := filepath.Join(t.TempDir(), "no-dispatch")
		got := runReporter(t, binary, dir, nil, p.args(missing)...)
		if got.code != 1 {
			t.Errorf("exit %d, want 1; stderr:\n%s", got.code, got.stderr)
		}
		lines := parseLines(t, got.stdout)
		const named = "an error that names the command"
		for i, l := range lines {
			if slices.Contains(recordedChecks, l.Check) && strings.Contains(l.Why, missing) {
				lines[i].Why = named
			}
		}
		if want := p.answered(-1, named); !slices.EqualFunc(lines, want, equalLine) {
			t.Errorf("stdout:\n%s\nwant the lines of %s, each recorded check's why naming %s", got.stdout, describe(want), missing)
		}
		if want := "; 0 results written, 3 calls failed\n"; !strings.HasSuffix(got.stderr, want) {
			t.Errorf("stderr does not end with %q:\n%s", want, got.stderr)
		}
	})
}

func TestUnconfirmedResultChildAlwaysGivesReadBack(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	p := newProbe(t)
	const token = "envoy-placeholder-result-detail"
	for _, mode := range []string{"landed", "answer-lost", "unknown", "unknown-exit-0", "unknown-status", "unknown-detail", "grant-ended-unknown", "tunnel-unknown", "interrupted"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			dir, commit := checkout(t, probeSpec)
			stub := newStub(t)
			got := runReporter(t, binary, dir, append(stub.env(mode), envVar(resultsToken, token)), p.args(stub.path)...)
			expectCalls(t, stub, p.wantCalls(t, commit))
			if got.code != 1 || !strings.HasSuffix(got.stderr, "; 0 results written, 3 calls failed\n") {
				t.Errorf("%s wrote or counted an unconfirmed result: exit=%d stderr=%s", mode, got.code, got.stderr)
			}
			for _, row := range parseLines(t, got.stdout) {
				if !slices.Contains(recordedChecks, row.Check) {
					continue
				}
				want := fmt.Sprintf(`dispatch api --path "/api/v1/projects/ACME/results?commit=%s&check=%s"`, commit, row.Check)
				if row.ResultID != "" || !strings.Contains(row.Why, want) || strings.Contains(row.Why, "the result was stored") {
					t.Errorf("%s: want an empty result ID and read-back %q for %s: %+v", mode, want, row.Check, row)
				}
				if mode == "unknown-status" && (!strings.Contains(row.Why, "FIRST_QUOTA") || !strings.Contains(row.Why, "429")) {
					t.Errorf("the child's safe status and code were dropped: %s", row.Why)
				}
				if mode == "unknown-detail" && (!strings.Contains(row.Why, "The first spec problem was reported for credential [redacted].") ||
					!strings.Contains(row.Why, "HTTP 409. SPEC_FILES_REFUSED.") || strings.Contains(row.Why, token)) {
					t.Errorf("want safe status, code and redacted child detail: %s", row.Why)
				}
			}
		})
	}
}

func TestAWhyHoldsNoResultsToken(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	p := newProbe(t)
	for _, row := range []struct {
		name, token, quoted string
	}{
		{"each copy of the token in a why is [redacted]", "envoy-placeholder-results-why-91c2", redacted},
		{"an empty token replaces nothing", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir, commit := checkout(t, probeSpec)
			stub := newStub(t)
			got := runReporter(t, binary, dir, append(stub.env("quote-token"), envVar(resultsToken, row.token)), p.args(stub.path)...)
			if got.code != 1 {
				t.Errorf("exit %d, want 1; stderr:\n%s", got.code, got.stderr)
			}
			expectLines(t, got.stdout, p.answered(1, quotedTokenBefore+row.quoted+quotedTokenAfter+"\n"+quotedTokenRefusal))
			calls := stub.calls(t)
			if !slices.EqualFunc(calls, p.wantCalls(t, commit), equalCall) {
				t.Errorf("the stub got %+v\nwant the probe's calls", calls)
			}
			for _, c := range calls {
				if c.token != row.token {
					t.Errorf("a call held DISPATCH_RESULTS_TOKEN %q, want %q", c.token, row.token)
				}
			}
			if row.token != "" && strings.Contains(got.stdout, row.token) {
				t.Errorf("a line holds the token %q:\n%s", row.token, got.stdout)
			}
		})
	}
}

func TestALineItCannotWriteExits1(t *testing.T) {
	p := newProbe(t)
	dir, commit := checkout(t, probeSpec)
	stub := newStub(t)
	for _, variable := range stub.env("store") {
		name, value, _ := strings.Cut(variable, "=")
		t.Setenv(name, value)
	}
	t.Chdir(dir)
	out := &failingWriter{err: errors.New("the injected write failure")}
	var stderr strings.Builder
	if code := run(p.args(stub.path), out, &stderr); code != 1 {
		t.Errorf("exit %d, want 1; stderr:\n%s", code, stderr.String())
	}
	if out.writes != 1 {
		t.Errorf("run wrote %d lines, want it to stop at the first that failed", out.writes)
	}
	expectCalls(t, stub, p.wantCalls(t, commit)[:1])
	said := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	if last := said[len(said)-1]; !strings.Contains(last, recordedChecks[0]) || !strings.Contains(last, out.err.Error()) {
		t.Errorf("the last line on stderr is %q; want it to name %s and the failed write", last, recordedChecks[0])
	}
}

type failingWriter struct {
	err    error
	writes int
}

func (w *failingWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, w.err
}

func TestAnInputItCannotReadWritesNoResult(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	p := newProbe(t)
	refused := func(t *testing.T, got result, stub stub, want string) {
		t.Helper()
		if got.code != 2 || got.stdout != "" || !strings.HasSuffix(got.stderr, want) {
			t.Errorf("exit %d, stdout %q, stderr %q; want exit 2, no line and stderr ending %q", got.code, got.stdout, got.stderr, want)
		}
		expectCalls(t, stub, nil)
	}

	t.Run("outside a git checkout the step refuses with one line and makes no call", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		copyFS(t, filepath.Join(dir, ".dispatch", "spec"), probeSpec)
		stub := newStub(t)
		got := runReporter(t, binary, dir, append(stub.env("store"), "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir)), p.args(stub.path)...)
		if got.code != 2 || got.stdout != "" || strings.Count(got.stderr, "\n") != 1 || !strings.HasPrefix(got.stderr, "ci-report: git rev-parse HEAD: ") {
			t.Errorf("exit %d, stdout %q, stderr %q; want exit 2, no line on stdout and one line naming git rev-parse HEAD", got.code, got.stdout, got.stderr)
		}
		expectCalls(t, stub, nil)
	})

	t.Run("a spec directory outside the checkout is refused, and no result is written", func(t *testing.T) {
		t.Parallel()
		dir, _ := checkout(t, probeSpec)
		outside := copyOf(t, probeSpec)
		stub := newStub(t)
		args := p.args(stub.path)
		args[slices.Index(args, ".dispatch/spec")] = outside
		got := runReporter(t, binary, dir, stub.env("store"), args...)
		refused(t, got, stub, "ci-report: "+outside+": is outside the checkout, so its files at the commit cannot be read\n")
	})

	t.Run("a spec directory that the commit holds as a file is refused, and no result is written", func(t *testing.T) {
		t.Parallel()
		dir, _ := checkout(t, "")
		if err := os.Mkdir(filepath.Join(dir, ".dispatch"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, ".dispatch", "spec"), "A file where the directory goes.\n")
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "-q", "-m", "a file")
		commit := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD"))
		stub := newStub(t)
		got := runReporter(t, binary, dir, stub.env("store"), p.args(stub.path)...)
		refused(t, got, stub, "ci-report: "+filepath.Join(dir, ".dispatch", "spec")+": is a file at "+commit+", not a directory\n")
	})

	t.Run("a spec directory that the commit holds as a submodule is refused in the reporter's words, and no result is written", func(t *testing.T) {
		t.Parallel()
		dir, _ := checkout(t, "")
		git(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+otherSHA+",.dispatch/spec")
		git(t, dir, "commit", "-q", "-m", "a submodule where the spec directory goes")
		commit := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD"))
		stub := newStub(t)
		got := runReporter(t, binary, dir, stub.env("store"), p.args(stub.path)...)
		refused(t, got, stub, "ci-report: "+filepath.Join(dir, ".dispatch", "spec")+": is a submodule at "+commit+", not a directory\n")
	})

	t.Run("a refused tree writes no result, names each problem of Parse and of Validate in specgraph.Judge's order, and exits 2", func(t *testing.T) {
		t.Parallel()
		spec := copyOf(t, probeSpec)
		writeFile(t, filepath.Join(spec, "lonely.yaml"), "---\ntype: requirement\nid: a-lonely-statement\nkind: behavior\ntext:\n  - The daemon keeps one claim.\n")
		writeFile(t, filepath.Join(spec, "loose.yaml"), "A line outside any document.\n")
		dir, _ := checkout(t, spec)
		stub := newStub(t)
		got := runReporter(t, binary, dir, stub.env("store"), p.args(stub.path)...)
		specDir := filepath.Join(dir, ".dispatch", "spec")
		refused(t, got, stub, "ci-report: "+specDir+": the tree is refused, so no result is written\n")
		problem := "ci-report: " + filepath.Join(specDir, "lonely.yaml") + ":1: a-lonely-statement: leaf-without-check: no statement is under it and no check serves it\n"
		if !strings.Contains(got.stderr, problem) {
			t.Errorf("stderr holds no line %q:\n%s", problem, got.stderr)
		}
		_, problems := specgraph.Judge(filesOf(t, spec), specgraph.Options{})
		var want, rules []string
		for _, p := range problems {
			want = append(want, fmt.Sprintf("ci-report: %s:%d: %s: %s", filepath.Join(specDir, p.Pos.File), p.Pos.Line, p.Node, p.Detail))
			rules = append(rules, p.Rule)
		}
		if !slices.Equal(rules, []string{"leaf-without-check", "schema"}) {
			t.Fatalf("Judge finds %q in the files, want the problem of Validate, then the one of Parse", rules)
		}
		var printed []string
		for _, text := range strings.Split(got.stderr, "\n") {
			if strings.HasPrefix(text, "ci-report: "+specDir+string(filepath.Separator)) {
				printed = append(printed, text)
			}
		}
		if !slices.Equal(printed, want) {
			t.Errorf("the problems on stderr are\n%s\nwant\n%s", strings.Join(printed, "\n"), strings.Join(want, "\n"))
		}
	})

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, want string
		files      int
		size       int
	}{
		{"more files than the set holds", fmt.Sprintf("holds %d files (limit %d)", notes.MaxFiles+1, notes.MaxFiles), notes.MaxFiles + 1, 1},
		{"more bytes in sum than the set holds", fmt.Sprintf("holds %d bytes in its files (limit %d)", (notes.MaxSetSize/notes.MaxFileSize+1)*notes.MaxFileSize, notes.MaxSetSize), notes.MaxSetSize/notes.MaxFileSize + 1, notes.MaxFileSize},
	} {
		t.Run("a spec directory with "+row.name+" is refused by notes.CheckSet, and no result is written", func(t *testing.T) {
			t.Parallel()
			dir, _ := checkout(t, "")
			blob := filepath.Join(t.TempDir(), "blob")
			writeFile(t, blob, strings.Repeat("x", row.size))
			sha := strings.TrimSpace(git(t, dir, "hash-object", "-w", blob))
			var index strings.Builder
			for i := range row.files {
				fmt.Fprintf(&index, "100644 %s\t.dispatch/spec/f%04d.yaml\n", sha, i)
			}
			cmd := exec.Command("git", "update-index", "--index-info")
			cmd.Dir, cmd.Stdin = dir, strings.NewReader(index.String())
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git update-index: %v: %s", err, out)
			}
			git(t, dir, "commit", "-q", "-m", "a large set")
			stub := newStub(t)
			bin, gitLog := t.TempDir(), filepath.Join(t.TempDir(), "git.log")
			fakeGit := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + gitLog + "'\nexec '" + realGit + "' \"$@\"\n"
			if err := testexec.WriteFile(filepath.Join(bin, "git"), []byte(fakeGit), 0o755); err != nil {
				t.Fatal(err)
			}
			env := append(stub.env("store"), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			got := runReporter(t, binary, dir, env, p.args(stub.path)...)
			specDir := filepath.Join(dir, ".dispatch", "spec")
			refused(t, got, stub, "ci-report: "+notes.ErrSetTooLarge.Error()+": "+specDir+" "+row.want+"\nci-report: "+specDir+": the tree is refused, so no result is written\n")
			commands, err := os.ReadFile(gitLog)
			if err != nil || !strings.Contains(string(commands), "ls-tree") {
				t.Fatalf("the git of the test logged no ls-tree, so it saw none of the reporter's commands: %v\n%s", err, commands)
			}
			if strings.Contains(string(commands), "cat-file --batch") {
				t.Errorf("the reporter read the files of a set over a bound: its git commands are\n%s", commands)
			}
		})
	}

	t.Run("a spec file over the size bound refuses the tree before specgraph.Judge reads it, and no result is written", func(t *testing.T) {
		t.Parallel()
		spec := copyOf(t, probeSpec)
		writeFile(t, filepath.Join(spec, "big.yaml"), strings.Repeat("\n", notes.MaxFileSize+1))
		dir, _ := checkout(t, spec)
		stub := newStub(t)
		got := runReporter(t, binary, dir, stub.env("store"), p.args(stub.path)...)
		specDir := filepath.Join(dir, ".dispatch", "spec")
		refused(t, got, stub, fmt.Sprintf("ci-report: file too large: %s is %d bytes (limit %d)\n", filepath.Join(specDir, "big.yaml"), notes.MaxFileSize+1, notes.MaxFileSize)+
			"ci-report: "+specDir+": the tree is refused, so no result is written\n")
	})

	t.Run("a report that holds no event writes no result and exits 2", func(t *testing.T) {
		t.Parallel()
		dir, _ := checkout(t, probeSpec)
		broken := filepath.Join(t.TempDir(), "report.jsonl")
		writeFile(t, broken, "ok  \texample.com/acme/probe/claims\t0.01s\n")
		stub := newStub(t)
		args := p.args(stub.path)
		args[slices.Index(args, p.report)] = broken
		got := runReporter(t, binary, dir, stub.env("store"), args...)
		refused(t, got, stub, "")
		if !strings.Contains(got.stderr, "ci-report: "+broken+": specgraph: the go test report holds no event at byte") {
			t.Errorf("stderr names no unreadable report:\n%s", got.stderr)
		}
	})

	t.Run("a checkout with no spec directory has no check, and says so", func(t *testing.T) {
		t.Parallel()
		dir, commit := checkout(t, "")
		stub := newStub(t)
		got := runReporter(t, binary, dir, stub.env("store"), p.args(stub.path)...)
		spec := filepath.Join(dir, ".dispatch", "spec")
		if got.code != 0 || got.stdout != "" {
			t.Errorf("exit %d, stdout %q; want exit 0 and no line", got.code, got.stdout)
		}
		for _, want := range []string{
			"ci-report: " + spec + ": does not exist at " + commit + ", so it is read as the empty tree\n",
			fmt.Sprintf("ci-report: 0 checks of %s at %s name job %s; 0 results written, 0 calls failed\n", spec, commit, job),
		} {
			if !strings.Contains(got.stderr, want) {
				t.Errorf("stderr holds no line %q:\n%s", want, got.stderr)
			}
		}
		expectCalls(t, stub, nil)
	})
}

func TestTheArguments(t *testing.T) {
	t.Parallel()
	p := newProbe(t)
	runWith := func(args ...string) (code int, stdout, stderr string) {
		var out, errs strings.Builder
		code = run(args, &out, &errs)
		return code, out.String(), errs.String()
	}

	t.Run("-h writes usage to stderr and exits 0", func(t *testing.T) {
		t.Parallel()
		code, stdout, stderr := runWith("-h")
		if code != 0 || stdout != "" || !strings.Contains(stderr, "--dispatch-cli") {
			t.Fatalf("exit %d, stdout %q, stderr %q; want exit 0 and the flags on stderr", code, stdout, stderr)
		}
	})

	t.Run("each required flag left out or given empty exits 2 naming it", func(t *testing.T) {
		t.Parallel()
		all := p.args("dispatch")[:8]
		for i := 0; i < len(all); i += 2 {
			for form, args := range map[string][]string{
				"without": slices.Concat(all[:i], all[i+2:]),
				"empty":   slices.Concat(all[:i+1], []string{""}, all[i+2:]),
			} {
				code, stdout, stderr := runWith(args...)
				if first, _, _ := strings.Cut(stderr, "\n"); code != 2 || stdout != "" || !strings.Contains(first, all[i]) {
					t.Errorf("%s %s: exit %d, stdout %q, stderr %q; want exit 2 and a first line naming %s", form, all[i], code, stdout, stderr, all[i])
				}
			}
		}
	})

	t.Run("a dispatch command of no word exits 2 naming --dispatch-cli", func(t *testing.T) {
		t.Parallel()
		code, stdout, stderr := runWith(p.args(" ")...)
		if first, _, _ := strings.Cut(stderr, "\n"); code != 2 || stdout != "" || !strings.Contains(first, "--dispatch-cli") {
			t.Errorf("exit %d, stdout %q, stderr %q; want exit 2 and a first line naming --dispatch-cli", code, stdout, stderr)
		}
	})
}

func replaceIn(t *testing.T, path, from, to string) {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(text), from) != 1 {
		t.Fatalf("%s does not hold %q once", path, from)
	}
	writeFile(t, path, strings.Replace(string(text), from, to, 1))
}
