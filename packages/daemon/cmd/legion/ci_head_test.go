package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// ciHeadAsked is the head every case asks for, and ciHeadRepo its repository.
const (
	ciHeadAsked = "0123456789abcdef0123456789abcdef01234567"
	ciHeadRepo  = "acme/widgets"
)

// ciHeadHeld is a held head's answer, as `dispatch ci-head --json` prints Dispatch's ciHeadV2,
// with settled, complete and the checks given: every member of the schema present.
func ciHeadHeld(settled, complete string, checks ...string) string {
	return `{"repo":"` + ciHeadRepo + `","sha":"` + ciHeadAsked + `","held":true,"unread":null,"revision":7,` +
		`"settled":` + settled + `,"complete":` + complete + `,"checks":[` + strings.Join(checks, ",") + `]}`
}

// ciHeadCheckJSON is one check run of a held head's answer, every member of Dispatch's
// ciHeadCheckV2.
func ciHeadCheckJSON(name string, id int64, conclusion string, unresolved bool) string {
	return `{"name":"` + name + `","app_id":15368,"app_slug":"github-actions","check_run_id":` + strconv.FormatInt(id, 10) +
		`,"check_suite_id":900,"workflow_event":"pull_request","status":"completed","conclusion":"` + conclusion +
		`","started_at":"2026-12-15T05:00:00Z","completed_at":"2026-12-15T05:10:00Z","url":"https://github.com/acme/widgets/runs/` +
		strconv.FormatInt(id, 10) + `","unresolved":` + strconv.FormatBool(unresolved) + `,"revision":7}`
}

// ciHeadListed is one check line of an answered head read back from the line's form: its name,
// its word, its check-run id and its App.
type ciHeadListed struct {
	name, word string
	run, app   int64
}

// runCIHead runs `legion ci-head` on args with a stand-in `dispatch` first on PATH that records
// its arguments and prints answer, or exits 1 where answer is "". It answers the exit status, the
// first word of the output's first line, the check lines after it read back, and the arguments
// dispatch was run with (nil where it never ran).
func runCIHead(t *testing.T, binary, answer string, args ...string) (int, string, []ciHeadListed, []string) {
	t.Helper()
	dir := t.TempDir()
	// PATH holds the stand-in alone, so it uses shell builtins only.
	stub := "#!/bin/sh\nprintf '%s\\n' \"$@\" > argv\n"
	if answer == "" {
		stub += "exit 1\n"
	} else {
		stub += "printf '%s\\n' '" + answer + "'\n"
	}
	if err := testexec.WriteFile(filepath.Join(dir, "dispatch"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, append([]string{"ci-head"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + dir, "HOME=" + dir}
	out, err := cmd.Output()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("legion ci-head: %v", err)
	}
	var argv []string
	if recorded, err := os.ReadFile(filepath.Join(dir, "argv")); err == nil {
		argv = strings.Fields(string(recorded))
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	word, _, _ := strings.Cut(lines[0], ":")
	var listed []ciHeadListed
	for _, line := range lines[1:] {
		quoted, err := strconv.QuotedPrefix(line)
		if err != nil {
			t.Fatalf("the check line %q holds no quoted name", line)
		}
		name, _ := strconv.Unquote(quoted)
		check := ciHeadListed{name: name}
		rest := strings.TrimPrefix(line[len(quoted):], " ")
		about := ""
		check.word, about, _ = strings.Cut(rest, " (")
		for part := range strings.SplitSeq(strings.TrimSuffix(about, ")"), ", ") {
			var err error
			switch {
			case strings.HasPrefix(part, ciHeadRun):
				check.run, err = strconv.ParseInt(strings.TrimPrefix(part, ciHeadRun), 10, 64)
			case strings.HasPrefix(part, ciHeadApp):
				check.app, err = strconv.ParseInt(strings.TrimPrefix(part, ciHeadApp), 10, 64)
			default:
				t.Fatalf("the check line %q has the part %q", line, part)
			}
			if err != nil {
				t.Fatalf("the check line %q has the part %q: %v", line, part, err)
			}
		}
		listed = append(listed, check)
	}
	return code, word, listed, argv
}

// `legion ci-head` reads `dispatch ci-head --json` once for the exact head asked and answers one of
// three ways, each its own exit status and first word: a held head with settled, complete evidence
// and no unresolved run is answered, with each check run it holds; a held head not settled yet
// proves no pass, and its settlement brings the next CI wake, so the role waits for it; and every
// other head is read from GitHub once: one the copy does not hold, and a settled head whose
// evidence is not complete or holds an unresolved run, or whose settlement the copy does not
// know, since no further wake may come for it. A dispatch that fails is read from GitHub once,
// never answered.
func TestCIHeadAnswersWhatTheCopyProves(t *testing.T) {
	t.Parallel()
	binary := buildLegion(t)
	head := []string{"--repo", ciHeadRepo, "--sha", ciHeadAsked}
	for _, tc := range []struct {
		name   string
		answer string
		code   int
		word   string
		listed []ciHeadListed
	}{
		{"held, settled and complete: answered", ciHeadHeld("true", "true", ciHeadCheckJSON("ci-ok", 11, "success", false), ciHeadCheckJSON("build", 12, "failure", false)),
			ciHeadAnswered, ciHeadAnsweredWord, []ciHeadListed{{"build", "failure", 12, 15368}, {"ci-ok", "success", 11, 15368}}},
		{"not held: GitHub once", `{"repo":"` + ciHeadRepo + `","sha":"` + ciHeadAsked + `","held":false,"unread":"absent","revision":null,"settled":null,"complete":null,"checks":null}`,
			ciHeadReadGitHub, ciHeadReadGitHubWord, nil},
		{"settled, not complete: GitHub once", ciHeadHeld("true", "false", ciHeadCheckJSON("ci-ok", 11, "success", false)), ciHeadReadGitHub, ciHeadReadGitHubWord, nil},
		{"settled, an unresolved run: GitHub once", ciHeadHeld("true", "true", ciHeadCheckJSON("ci-ok", 11, "success", true)), ciHeadReadGitHub, ciHeadReadGitHubWord, nil},
		{"unsettled: wait", ciHeadHeld("false", "true", ciHeadCheckJSON("ci-ok", 11, "success", false)), ciHeadWait, ciHeadWaitWord, nil},
		{"unsettled, not complete: wait", ciHeadHeld("false", "false", ciHeadCheckJSON("ci-ok", 11, "success", false)), ciHeadWait, ciHeadWaitWord, nil},
		{"settled unknown: GitHub once", ciHeadHeld("null", "true", ciHeadCheckJSON("ci-ok", 11, "success", false)), ciHeadReadGitHub, ciHeadReadGitHubWord, nil},
		{"dispatch fails: GitHub once", "", ciHeadReadGitHub, ciHeadReadGitHubWord, nil},
		{"another head's answer: GitHub once", strings.Replace(ciHeadHeld("true", "true"), ciHeadAsked, strings.Repeat("f", 40), 1),
			ciHeadReadGitHub, ciHeadReadGitHubWord, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, word, listed, argv := runCIHead(t, binary, tc.answer, head...)
			if code != tc.code || word != tc.word || !slices.Equal(listed, tc.listed) {
				t.Fatalf("legion ci-head = exit %d, %q, checks %+v; want exit %d, %q, checks %+v", code, word, listed, tc.code, tc.word, tc.listed)
			}
			if want := []string{"ci-head", "--repo", ciHeadRepo, "--sha", ciHeadAsked, "--json"}; !slices.Equal(argv, want) {
				t.Fatalf("dispatch ran with %q, want %q", argv, want)
			}
		})
	}
}

// A head named by anything but a repository as owner/name and a whole lowercase commit SHA is a
// usage error, and dispatch is not run.
func TestCIHeadRefusesAHeadItCannotName(t *testing.T) {
	t.Parallel()
	binary := buildLegion(t)
	for _, args := range [][]string{
		{"--repo", ciHeadRepo, "--sha", ciHeadAsked[:12]},
		{"--repo", ciHeadRepo, "--sha", strings.ToUpper(ciHeadAsked)},
		{"--repo", "widgets", "--sha", ciHeadAsked},
		{"--sha", ciHeadAsked},
	} {
		if code, _, _, argv := runCIHead(t, binary, ciHeadHeld("true", "true"), args...); code != 2 || argv != nil {
			t.Errorf("legion ci-head %q = exit %d with dispatch run as %q; want exit 2 and no run", args, code, argv)
		}
	}
}
