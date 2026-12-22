package leakguard

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

const (
	forkDestinationSlug = "outside-author/sample-project"
	parentScratchPrefix = "legion-leak-parent-"
	parentReadAsAtMain  = "only the destination's tips count as held"
	parentReadCloneTips = "only the parent tips the clone has count as held"
	parentReadWalkAgain = "the push is read as at main"
	parentReadRemoved   = "could not be removed"
)

// parentReadProbe distinguishes the full parent read from keeping only the local tips or none.
// P1 is the tagged commit, P2 is the push's base, and P3 is a parent tip the clone lacks.
type parentReadProbe struct {
	*forkHarness
	opts       Options
	req        PushRequest
	stderr     *testlog.Buffer
	processTmp string
	// heldReadBound, where it is not 0, is the held-read bound of each guard the probe builds.
	heldReadBound time.Duration
	p3            string
	p1Report      string
	p2Report      string
}

// guard is a guard of the probe's options whose stand-in for this process's temporary directory
// is processTmp (Guard.processTempDir), which parentScratch takes only where Env names no TMPDIR:
// a directory of the test's own, and deliberately not Env's TMPDIR, so a scratch made there in
// place of Env's shows.
func (p *parentReadProbe) guard() *Guard {
	g := New(p.opts)
	g.processTempDir, g.heldReadBound = p.processTmp, p.heldReadBound
	return g
}

// newParentReadProbe branches the clean push from P2 after publishing P1's tag and P3's main.
func newParentReadProbe(t *testing.T, format string) *parentReadProbe {
	t.Helper()
	h := newForkHarnessFormat(t, format)
	p1, p1Report := parentProbeLine("p1.md", "P1, the tagged commit")
	h.commit(t, h.clone, "p1.md", p1)
	h.run(h.clone, "tag", "--annotate", "--message", "a parent release", "v1")
	h.run(h.clone, "push", "--quiet", h.parent, "refs/tags/v1")
	p2, p2Report := parentProbeLine("p2.md", "P2, the base of the push")
	h.commit(t, h.clone, "p2.md", p2)
	h.run(h.clone, "push", "--quiet", h.parent, "HEAD:refs/heads/main")
	p3, _ := parentProbeLine("p3.md", "P3, the tip the clone lacks")
	tip := h.advanceParent(t, "p3.md", p3)
	if got := h.run(h.clone, "rev-parse", "--show-object-format"); got != format {
		t.Fatalf("the fixture uses %s, want %s", got, format)
	}
	h.commit(t, h.clone, "push.md", "a clean line\n")
	opts, stderr := h.options(t), new(testlog.Buffer)
	opts.Stderr = stderr
	return &parentReadProbe{
		forkHarness: h, opts: opts, req: h.request(), stderr: stderr, processTmp: t.TempDir(),
		p3: tip, p1Report: p1Report, p2Report: p2Report,
	}
}

// parentProbeLine returns the patch line and its exact refusal report for a fixture path.
func parentProbeLine(path, label string) (line, report string) {
	line = label + " names " + leakguardtest.RulesHost
	return line + "\n", leakguardtest.ReportLine(path, leakguardtest.RulesHostClass, leakguardtest.RulesHost, 1, line)
}

// wantParentReadOutcome checks which of the two parent lines the rule pass still sees.
func (p *parentReadProbe) wantParentReadOutcome(t *testing.T, err error, consequence string, otherReports ...string) {
	t.Helper()
	var setup *SetupFailure
	if errors.As(err, &setup) {
		t.Fatalf("a read of the parent gave a setup failure: %v", setup)
	}
	switch consequence {
	case parentReadAsAtMain, parentReadWalkAgain:
		wantReport(t, err, append([]string{p.p1Report, p.p2Report}, otherReports...)...)
	case parentReadCloneTips:
		wantReport(t, err, p.p2Report)
	case parentReadRemoved:
		wantReport(t, err)
	default:
		t.Fatalf("unknown test consequence %q", consequence)
	}
}

// wantParentReadLine checks that the warning is a single line and does not look like a refusal.
func (p *parentReadProbe) wantParentReadLine(t *testing.T, consequence string, words ...string) {
	t.Helper()
	const prefix = "legion leak-check: the push to origin: "
	got := p.stderr.String()
	line := strings.TrimSuffix(got, "\n")
	if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(got, "\n") || strings.ContainsAny(line, "\r\n") || strings.Contains(line, "LEAK CHECK") {
		t.Errorf("stderr = %q, want one line beginning %q that is not a guard answer", got, prefix)
		return
	}
	start := "the fork parent of " + forkDestinationSlug + " was not read, so " + consequence + ": "
	if consequence == parentReadRemoved {
		start = "the scratch repository "
	}
	if !strings.HasPrefix(strings.TrimPrefix(line, prefix), start) {
		t.Errorf("stderr = %q, want prefix %q", got, prefix+start)
	}
	for _, word := range words {
		if !strings.Contains(line, word) {
			t.Errorf("stderr = %q, want it to name %q", got, word)
		}
	}
}

// scratchDirs reports the scratch directories still in the supplied temporary directory.
func scratchDirs(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var matches []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), parentScratchPrefix) {
			matches = append(matches, filepath.Join(dir, entry.Name()))
		}
	}
	return matches
}

// withoutForkEnv removes a fixture variable entirely so an unset value does not act like an override.
func withoutForkEnv(env []string, name string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(entry string) bool { return strings.HasPrefix(entry, name+"=") })
}

// changeForkCapture derives a malformed answer from the captured public fork, changing only the JSON.
func changeForkCapture(t *testing.T, change func(map[string]any)) []byte {
	t.Helper()
	capture := CurlResponse{Stdout: string(readForkCapture(t, publicForkCapture))}
	var body map[string]any
	if err := json.Unmarshal([]byte(capture.Body()), &body); err != nil {
		t.Fatal(err)
	}
	change(body)
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte("HTTP/2 200\r\nContent-Type: application/json\r\n\r\n"), data...)
}

// whenForkGit wraps a stand-in action in a predicate over the original argv and environment.
func whenForkGit(condition, action string) string {
	return "if " + condition + "; then\n" + action + "\nfi"
}

const parentLsRemote = `[[ $verb == ls-remote ]] && has_arg ` + forkParentURL + ` "$@"`
const parentFetch = `[[ $verb == fetch ]]`
const inParentScratch = `${GIT_ALTERNATE_OBJECT_DIRECTORIES:-} == *legion-leak-parent-*`
const forkReadSleeper = `exec sleep 20`

// TestAReadOfTheParentThatFailsRefusesNothing checks each failure against the same push. A
// failure never becomes a setup failure. The report says whether any parent tips still count.
func TestAReadOfTheParentThatFailsRefusesNothing(t *testing.T) {
	t.Parallel()
	type setupResult struct {
		extraWords   []string
		otherReports []string
		tokenRead    string
	}
	for _, row := range []struct {
		name, consequence string
		words             []string
		capture           string
		boundAt           string
		format            string
		fetches           bool
		setup             func(t *testing.T, p *parentReadProbe, result *setupResult)
	}{
		{name: "the clone of a fork with a public parent is SHA-256", consequence: parentReadAsAtMain, words: []string{"sha256"}, format: "sha256"},
		{
			name: "no token for the lookup", consequence: parentReadAsAtMain, words: []string{"token"},
			setup: func(t *testing.T, p *parentReadProbe, result *setupResult) {
				p.opts.Env = withoutForkEnv(p.opts.Env, "GH_TOKEN")
				result.tokenRead = filepath.Join(p.root, "token-read")
				writeProgram(t, p.bin, "gh", `test "$*" = 'auth git-credential get' || exit 2`+
					"\n: > "+shQuote(result.tokenRead)+"\nexit 1\n")
			},
		},
		{
			name: "curl gets no answer", consequence: parentReadAsAtMain, words: []string{"curl could not reach GitHub"},
			setup: func(t *testing.T, p *parentReadProbe, _ *setupResult) {
				p.stubCurl(t, nil, "exit 7")
			},
		},
		{name: "a rate limit", consequence: parentReadAsAtMain, words: []string{"rate limit"}, capture: "core-limit-spent.http"},
		{name: "404", consequence: parentReadAsAtMain, words: []string{"404"}, capture: "not-found.http"},
		{name: "401", consequence: parentReadAsAtMain, words: []string{"401"}, capture: "bad-credentials.http"},
		{name: "301", consequence: parentReadAsAtMain, words: []string{"301"}, capture: "moved.http"},
		{
			name: "a body that is not JSON", consequence: parentReadAsAtMain, words: []string{"JSON"},
			setup: func(t *testing.T, p *parentReadProbe, _ *setupResult) {
				p.stubCurl(t, []byte("HTTP/2 200\r\n\r\nnot json\n"), "")
			},
		},
		{name: "another repository's answer", consequence: parentReadAsAtMain, words: []string{"Outside-Org/sample-library"}, capture: "not-a-fork.http"},
		{name: "a fork with no parent", consequence: parentReadAsAtMain, words: []string{`"parent"`}, capture: "fork-with-no-parent.http"},
		{
			name: "an answer with no `fork` field", consequence: parentReadAsAtMain, words: []string{`"fork"`},
			setup: func(t *testing.T, p *parentReadProbe, _ *setupResult) {
				p.stubCurl(t, changeForkCapture(t, func(body map[string]any) { delete(body, "fork") }), "")
			},
		},
		{
			name: "a parent with no `visibility` field", consequence: parentReadAsAtMain, words: []string{"visibility"},
			setup: func(t *testing.T, p *parentReadProbe, _ *setupResult) {
				p.stubCurl(t, changeForkCapture(t, func(body map[string]any) { delete(body["parent"].(map[string]any), "visibility") }), "")
			},
		},
		{
			name: "a parent name that `ghrepo.Parse` refuses", consequence: parentReadAsAtMain, words: []string{"acme/a=b"},
			setup: func(t *testing.T, p *parentReadProbe, _ *setupResult) {
				p.stubCurl(t, changeForkCapture(t, func(body map[string]any) { body["parent"].(map[string]any)["full_name"] = "acme/a=b" }), "")
			},
		},
		{name: "the lookup reaches its bound", consequence: parentReadAsAtMain, words: []string{"curl", "stopped by its bound"}, boundAt: "curl"},
		{
			name: "the parent's ls-remote exits 128", consequence: parentReadAsAtMain, words: []string{"ls-remote", forkParentURL, "128"},
			setup: func(t *testing.T, p *parentReadProbe, _ *setupResult) {
				p.stubGit(t, whenForkGit(parentLsRemote, "exit 128"), "")
			},
		},
		{name: "the parent's ls-remote reaches its bound", consequence: parentReadAsAtMain, words: []string{"ls-remote", "stopped by its bound"}, boundAt: "ls-remote"},
		{
			name: "the cat-file before the fetch fails", consequence: parentReadAsAtMain, words: []string{"cat-file"},
			setup: func(t *testing.T, p *parentReadProbe, _ *setupResult) {
				// The destination's own batch contains the shared base, never P3.
				p.stubGit(t, whenForkGit(`[[ $verb == cat-file && $(<"$record/stdin") == *`+p.p3+`* ]]`, "exit 1"), "")
			},
		},
		{
			name: "the scratch cannot be made", consequence: parentReadCloneTips,
			setup: func(t *testing.T, p *parentReadProbe, result *setupResult) {
				path := filepath.Join(p.root, "not-a-directory")
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				p.opts.Env = append(p.opts.Env, "TMPDIR="+path)
				result.extraWords = []string{path}
			},
		},
		{
			name: "the scratch's `git init` fails", consequence: parentReadCloneTips, words: []string{"init"},
			setup: func(t *testing.T, p *parentReadProbe, _ *setupResult) {
				p.stubGit(t, whenForkGit(`[[ $verb == init ]]`, "exit 1"), "")
			},
		},
		{
			name: "the fetch exits 128", consequence: parentReadCloneTips, words: []string{"fetch", "128"}, fetches: true,
			setup: func(t *testing.T, p *parentReadProbe, _ *setupResult) {
				p.stubGit(t, whenForkGit(parentFetch, "exit 128"), "")
			},
		},
		{name: "the fetch reaches its bound", consequence: parentReadCloneTips, words: []string{"fetch", "stopped by its bound"}, boundAt: "fetch", fetches: true},
		{
			name: "the cat-file after the fetch fails", consequence: parentReadCloneTips, words: []string{"cat-file"}, fetches: true,
			setup: func(t *testing.T, p *parentReadProbe, _ *setupResult) {
				p.stubGit(t, whenForkGit(`[[ $verb == cat-file && `+inParentScratch+` ]]`, "exit 1"), "")
			},
		},
		{
			name: "the walk with the parent's tips fails", consequence: parentReadWalkAgain, words: []string{"rev-list"}, fetches: true,
			setup: func(t *testing.T, p *parentReadProbe, result *setupResult) {
				p.run(p.clone, "switch", "--quiet", "-c", "second", p.base)
				line, report := parentProbeLine("second.md", "the second update's own commit")
				second := p.commit(t, p.clone, "second.md", line)
				p.req.Updates = append(p.req.Updates, Update{
					LocalRef: "refs/heads/second", LocalSHA: second, RemoteRef: "refs/heads/second",
					RemoteSHA: p.req.Updates[0].RemoteSHA,
				})
				result.otherReports = []string{report}
				// Only the second update fails with the scratch. P1 and P2 belong to the first
				// update alone, so retrying only the second would omit both from the report.
				p.stubGit(t, whenForkGit(`[[ $verb == rev-list && `+inParentScratch+
					` && $(<"$record/stdin") == `+second+`$'\n'* ]]`, "exit 1"), "")
			},
		},
		{
			name: "the removal fails", consequence: parentReadRemoved, words: []string{parentReadRemoved}, fetches: true,
			setup: func(t *testing.T, p *parentReadProbe, _ *setupResult) {
				p.stubGit(t, "", `if [[ $status == 0 ]]; then chmod 0500 "$git_dir"; fi`)
				t.Cleanup(func() {
					for _, root := range []string{p.tmp, p.processTmp} {
						for _, dir := range scratchDirs(t, root) {
							if err := os.Chmod(dir, 0o700); err != nil {
								t.Error(err)
							}
						}
					}
				})
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.consequence == parentReadRemoved && os.Geteuid() == 0 {
				t.Skip("root can remove entries from an unwritable scratch directory")
			}
			format := row.format
			if format == "" {
				format = "sha1"
			}
			p := newParentReadProbe(t, format)
			if row.capture != "" {
				p.stubCurl(t, readForkCapture(t, row.capture), "")
			}
			var setup setupResult
			if row.setup != nil {
				row.setup(t, p, &setup)
			}
			words := slices.Concat(row.words, setup.extraWords)
			var err error
			if row.boundAt != "" {
				err = p.pushWithStalledParentRead(t, row.boundAt)
			} else {
				err = p.guard().Push(bound(t), p.req)
			}
			if format == "sha256" && (len(p.calls(t, "curl")) == 0 || len(p.parentGitCalls(t, "ls-remote")) != 0) {
				t.Error("the SHA-256 clone did not look its public parent up, or read the parent after the lookup")
			}
			if setup.tokenRead != "" {
				if _, err := os.Stat(setup.tokenRead); err != nil {
					t.Errorf("no gh token read was recorded: %v", err)
				}
				if len(p.calls(t, "curl")) != 0 {
					t.Error("curl ran without a lookup token")
				}
			}
			if !row.fetches && len(p.parentGitCalls(t, "fetch")) != 0 {
				t.Error("the parent fetch ran after a failure that prevents it")
			}
			left := scratchDirs(t, p.tmp)
			if row.consequence == parentReadRemoved {
				if len(left) != 1 {
					t.Errorf("scratch directories left = %v, want the one whose removal failed", left)
				} else {
					words = append(words, left[0])
				}
			} else if len(left) != 0 {
				t.Errorf("scratch directories left = %v, want none", left)
			}
			if wrong := scratchDirs(t, p.processTmp); len(wrong) != 0 {
				t.Errorf("scratch directories in the process's TMPDIR = %v, want none", wrong)
			}
			p.wantParentReadLine(t, row.consequence, words...)
			p.wantParentReadOutcome(t, err, row.consequence, setup.otherReports...)
		})
	}
}

// TestADestinationWithNoPublicParentReadsAsAtMain checks that a non-fork, private parent or
// internal parent adds neither an exclusion nor a warning, and never starts a parent Git read.
func TestADestinationWithNoPublicParentReadsAsAtMain(t *testing.T) {
	t.Parallel()
	for _, capture := range []string{"not-a-fork.http", "fork-of-a-private-parent.http", "fork-of-an-internal-parent.http"} {
		t.Run(capture, func(t *testing.T) {
			p := newParentReadProbe(t, "sha1")
			if capture == "not-a-fork.http" {
				p.req.URL = forkLibraryURL
			}
			p.stubCurl(t, readForkCapture(t, capture), "")
			p.wantParentReadOutcome(t, p.guard().Push(bound(t), p.req), parentReadAsAtMain)
			if p.stderr.Len() != 0 {
				t.Errorf("stderr = %q, want nothing", p.stderr.String())
			}
			for _, call := range p.calls(t, "git") {
				if slices.Contains(call.Argv, "init") || slices.Contains(call.Argv, "fetch") ||
					(slices.Contains(call.Argv, "ls-remote") && !slices.Contains(call.Argv, p.req.URL)) {
					t.Errorf("unexpected Git call with no public parent: %q", call.Argv)
				}
			}
			for _, dir := range []string{p.tmp, p.processTmp} {
				if left := scratchDirs(t, dir); len(left) != 0 {
					t.Errorf("scratch directories left = %v, want none", left)
				}
			}
		})
	}
}

// A push from a SHA-256 clone to a destination with no public parent writes no failure of a parent
// read: there is no parent to read, so the clone's object format, which only a fork's parent read
// needs to be SHA-1, is never asked, and the push reads as at main.
func TestAPushFromASHA256CloneWithNoParentWritesNoParentFailure(t *testing.T) {
	t.Parallel()
	for _, capture := range []string{"not-a-fork.http", "fork-of-a-private-parent.http", "fork-of-an-internal-parent.http"} {
		t.Run(capture, func(t *testing.T) {
			p := newParentReadProbe(t, "sha256")
			if capture == "not-a-fork.http" {
				p.req.URL = forkLibraryURL
			}
			p.stubCurl(t, readForkCapture(t, capture), "")
			p.wantParentReadOutcome(t, p.guard().Push(bound(t), p.req), parentReadAsAtMain)
			if p.stderr.Len() != 0 {
				t.Errorf("stderr = %q, want nothing", p.stderr.String())
			}
			for _, call := range p.calls(t, "git") {
				if slices.Contains(call.Argv, "init") || slices.Contains(call.Argv, "fetch") ||
					(slices.Contains(call.Argv, "ls-remote") && !slices.Contains(call.Argv, p.req.URL)) {
					t.Errorf("unexpected Git call with no public parent: %q", call.Argv)
				}
			}
		})
	}
}

// TestNoConfigurationOfTheCloneChangesWhichParentIsRead checks that settings Git follows in the
// clone change neither of the parent's Git reads. The decoy holds the shared base but not P1 or P2.
func TestNoConfigurationOfTheCloneChangesWhichParentIsRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		setup func(t *testing.T, p *parentReadProbe, key, parent string, config func(string) string)
	}{
		{
			name: "the global file GIT_CONFIG_GLOBAL names",
			setup: func(_ *testing.T, p *parentReadProbe, _, _ string, config func(string) string) {
				p.opts.Env = append(p.opts.Env, "GIT_CONFIG_GLOBAL="+config(filepath.Join(p.root, "global-config")))
			},
		},
		{
			name: "the system file GIT_CONFIG_SYSTEM names, under GIT_CONFIG_NOSYSTEM=0",
			setup: func(_ *testing.T, p *parentReadProbe, _, _ string, config func(string) string) {
				p.opts.Env = append(p.opts.Env, "GIT_CONFIG_NOSYSTEM=0", "GIT_CONFIG_SYSTEM="+config(filepath.Join(p.root, "system-config")))
			},
		},
		{
			name: "a GIT_CONFIG_COUNT block",
			setup: func(_ *testing.T, p *parentReadProbe, key, parent string, _ func(string) string) {
				p.opts.Env = append(p.opts.Env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0="+key, "GIT_CONFIG_VALUE_0="+parent)
			},
		},
		{
			name: "GIT_CONFIG_PARAMETERS",
			setup: func(_ *testing.T, p *parentReadProbe, key, parent string, _ func(string) string) {
				p.opts.Env = append(p.opts.Env, "GIT_CONFIG_PARAMETERS="+shQuote(key)+"="+shQuote(parent))
			},
		},
		{
			name: "the user's file under HOME",
			setup: func(_ *testing.T, p *parentReadProbe, _, _ string, config func(string) string) {
				config(filepath.Join(value(p.opts.Env, "HOME"), ".gitconfig"))
			},
		},
		{
			name: "the user's file under XDG_CONFIG_HOME",
			setup: func(t *testing.T, p *parentReadProbe, _, _ string, config func(string) string) {
				xdg := t.TempDir()
				config(filepath.Join(xdg, "git", "config"))
				p.opts.Env = append(p.opts.Env, "XDG_CONFIG_HOME="+xdg)
			},
		},
		{
			name: "the clone's own configuration",
			setup: func(_ *testing.T, p *parentReadProbe, key, parent string, _ func(string) string) {
				p.run(p.clone, "config", "--local", key, parent)
			},
		},
		{
			name: "a push made with GIT_DIR set",
			setup: func(_ *testing.T, p *parentReadProbe, key, parent string, _ func(string) string) {
				p.run(p.clone, "config", "--local", key, parent)
				p.opts.Env = append(p.opts.Env, "GIT_DIR="+filepath.Join(p.clone, ".git"))
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newParentReadProbe(t, "sha1")
			parent := forkFileURL(p.parent)
			key := "url." + forkFileURL(p.library) + ".insteadOf"
			home := value(p.opts.Env, "HOME")
			config := func(path string) string {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				p.run(p.root, "config", "--file", path, key, parent)
				return path
			}
			p.opts.Env = withoutForkEnv(p.opts.Env, "GIT_CONFIG_GLOBAL")
			row.setup(t, p, key, parent, config)
			p.opts.Env = append(p.opts.Env, "NETRC="+forkNetrc(t, home))
			control := fixturegit.Runner{TB: t, Env: p.opts.Env}
			if got := control.Run(p.clone, p.git, "ls-remote", parent); !slices.Contains(strings.Split(got, "\n"), p.base+"\trefs/heads/main") {
				t.Fatalf("plain Git listed %q, want the decoy's main at %s", got, p.base)
			}
			wantReport(t, p.guard().Push(bound(t), p.req))
			for _, verb := range []string{"ls-remote", "fetch"} {
				wantAnonymousParentCall(t, p.oneParentGitCall(t, verb), verb, home)
			}
		})
	}
}

// forkNetrc puts a fixture credential in both the ordinary HOME location and the NETRC setting.
func forkNetrc(t *testing.T, home string) string {
	t.Helper()
	path := filepath.Join(home, ".netrc")
	if err := os.WriteFile(path, []byte("machine github.com\nlogin invented-user\npassword invented-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// parentGitCalls picks the parent's ls-remote or the guard's explicit fetch, excluding the
// destination's own ls-remote. Inspect the original args, before the stand-in rewrites URLs.
func (p *parentReadProbe) parentGitCalls(t *testing.T, verb string) []forkCall {
	t.Helper()
	var matches []forkCall
	for _, call := range p.calls(t, "git") {
		if slices.Contains(call.Argv, verb) && (verb != "ls-remote" || slices.Contains(call.Argv, forkParentURL)) {
			matches = append(matches, call)
		}
	}
	return matches
}

// oneParentGitCall requires the given parent read to run exactly once.
func (p *parentReadProbe) oneParentGitCall(t *testing.T, verb string) forkCall {
	t.Helper()
	calls := p.parentGitCalls(t, verb)
	if len(calls) != 1 {
		t.Fatalf("got %d parent %s calls, want one", len(calls), verb)
	}
	return calls[0]
}

// wantAnonymousParentCall checks the environment and the credential resets on the actual Git call.
func wantAnonymousParentCall(t *testing.T, call forkCall, verb, callerHome string) {
	t.Helper()
	if call.Dir != "/" {
		t.Errorf("parent %s ran in %q, want /", verb, call.Dir)
	}
	home := call.Env["HOME"]
	if home == "" || home == callerHome || !call.HomeExists || len(call.HomeEntries) != 0 {
		t.Errorf("parent %s HOME = %q (exists %t, entries %q), want an empty directory of its own", verb, home, call.HomeExists, call.HomeEntries)
	} else if _, err := os.Stat(home); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("parent %s HOME %q remains after Push (stat error: %v)", verb, home, err)
	}
	if verb == "ls-remote" && (!slices.Contains(call.Argv, "--heads") || !slices.Contains(call.Argv, "--tags")) {
		t.Errorf("parent ls-remote did not ask for heads and tags: %q", call.Argv)
	}
	for key, want := range map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"} {
		if call.Env[key] != want {
			t.Errorf("parent %s ran with %s=%q, want %q", verb, key, call.Env[key], want)
		}
	}
	for key := range call.Env {
		if (strings.HasPrefix(key, "GIT_CONFIG") && key != "GIT_CONFIG_GLOBAL" && key != "GIT_CONFIG_NOSYSTEM") || key == "GIT_DIR" || key == "NETRC" {
			t.Errorf("parent %s inherited %s", verb, key)
		}
	}
	for _, reset := range []string{
		"credential.helper=", "http.extraHeader=", "http." + forkParentURL + ".extraHeader=", "http." + forkParentURL + "//.extraHeader=",
		"http.proactiveAuth=none", "http." + forkParentURL + "//.proactiveAuth=none",
	} {
		i := slices.Index(call.Argv, reset)
		if i < 1 || call.Argv[i-1] != "-c" || i >= slices.Index(call.Argv, verb) {
			t.Errorf("parent %s lacks -c %s before the subcommand", verb, reset)
		}
	}
	if verb == "fetch" && !slices.Contains(call.Argv, "remote.parent.url="+forkParentURL) {
		t.Error("fetch has no command-line parent URL")
	}
}

// TestTheParentIsReadWithNoCredential puts credentials in .netrc, the clone's config and the
// caller's Git variables. The stand-in records the anonymous read before Git sees a file URL.
func TestTheParentIsReadWithNoCredential(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"ls-remote", "fetch"} {
		t.Run("the "+verb, func(t *testing.T) {
			p := newParentReadProbe(t, "sha1")
			home := value(p.opts.Env, "HOME")
			p.run(p.clone, "config", "--local", "credential.helper", "!invented-clone-helper")
			p.run(p.clone, "config", "--local", "http.extraHeader", "Authorization: Bearer clone-header-not-a-secret")
			p.opts.Env = append(p.opts.Env,
				"GIT_DIR="+filepath.Join(p.clone, ".git"), "NETRC="+forkNetrc(t, home),
				"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=!invented-env-helper",
				"GIT_CONFIG_PARAMETERS="+shQuote("http.extraHeader")+"="+shQuote("Authorization: Bearer env-header-not-a-secret"),
			)
			err := p.guard().Push(bound(t), p.req)
			wantAnonymousParentCall(t, p.oneParentGitCall(t, verb), verb, home)
			wantReport(t, err)
		})
	}
}

// TestTheParentIsReadAtTheOriginOfTheGuardsReadsWithNoCredential checks that the parent's ls-remote
// and the fetch of the tip the clone lacks ask the parent at Options.LsRemoteOrigin, as the
// visibility read does, so a test that names an origin no network serves reaches no github.com
// through a fork's parent either. The origin here serves the parent as acme/sample-project.git, so
// the parent's history still counts as held and the push of a clean line passes.
func TestTheParentIsReadAtTheOriginOfTheGuardsReadsWithNoCredential(t *testing.T) {
	t.Parallel()
	h := newForkHarness(t)
	h.commit(t, h.clone, "parent-base.md", "the parent's push base names "+leakguardtest.RulesHost+"\n")
	h.publishParentMain(t)
	h.commit(t, h.clone, "push.md", "a clean line\n")
	origin := t.TempDir()
	if err := os.Mkdir(filepath.Join(origin, "acme"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(h.parent, filepath.Join(origin, "acme", "sample-project.git")); err != nil {
		t.Fatal(err)
	}
	opts := h.options(t)
	opts.LsRemoteOrigin = forkFileURL(origin)
	wantReport(t, New(opts).Push(bound(t), h.request()))
	parent := opts.LsRemoteOrigin + "/acme/sample-project.git"
	asked := map[string]int{}
	for _, call := range h.calls(t, "git") {
		if slices.ContainsFunc(call.Argv, func(arg string) bool { return strings.Contains(arg, forkParentURL) }) {
			t.Errorf("a git call named the parent at github.com: %q", call.Argv)
		}
		for _, verb := range []string{"ls-remote", "fetch"} {
			if slices.Contains(call.Argv, verb) && (slices.Contains(call.Argv, parent) || slices.Contains(call.Argv, "remote.parent.url="+parent)) {
				asked[verb]++
			}
		}
	}
	if asked["ls-remote"] != 1 || asked["fetch"] != 1 {
		t.Errorf("the parent was read at %s by %d ls-remote and %d fetch calls, want one of each", parent, asked["ls-remote"], asked["fetch"])
	}
}

// TestAParentTagTheCloneLacksIsNotFetched checks that missing tag-only ids neither put blobs
// in the scratch nor hide commits from the rule pass.
func TestAParentTagTheCloneLacksIsNotFetched(t *testing.T) {
	t.Parallel()
	t.Run("a blob tag beside a missing branch tip", func(t *testing.T) {
		h := newForkHarness(t)
		line, _ := parentProbeLine("parent-base.md", "the parent's push base")
		h.commit(t, h.clone, "parent-base.md", line)
		tip := h.publishParentMain(t)
		work := filepath.Join(t.TempDir(), "parent-work")
		h.run(h.root, "clone", "--quiet", "--no-local", "--no-tags", h.parent, work)
		noAutoMaintenance(h.fixture, h.git, work)
		if err := os.WriteFile(filepath.Join(work, "tagged-blob"), []byte("a blob outside the commit history\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		blob := h.run(work, "hash-object", "-w", "tagged-blob")
		h.run(work, "update-ref", "refs/tags/blob", blob)
		h.run(work, "update-ref", "refs/tags/main-tip", tip)
		h.run(work, "push", "--quiet", "origin", "refs/tags/blob", "refs/tags/main-tip")
		h.commit(t, h.clone, "push.md", "a clean line\n")

		err := New(h.options(t)).Push(bound(t), h.request())
		var fetches []forkCall
		for _, call := range h.calls(t, "git") {
			if slices.Contains(call.Argv, "fetch") {
				fetches = append(fetches, call)
			}
		}
		if len(fetches) != 1 {
			t.Fatalf("got %d fetches, want one for the parent's main tip %s; push: %v", len(fetches), tip, err)
		}
		fetch := fetches[0]
		if want := tip + ":refs/parent/1\n"; fetch.Stdin != want {
			t.Errorf("fetch stdin = %q, want only %q, not the tagged blob %s", fetch.Stdin, want, blob)
		}
		kinds := fetch.objectTypes(t)
		if len(kinds) == 0 || slices.ContainsFunc(kinds, func(kind string) bool { return kind != "commit" }) {
			t.Errorf("the scratch stores object types %q, want at least one commit and no other object types", kinds)
		}
		wantReport(t, err)
	})

	t.Run("an annotated tag whose commit alone reaches a pushed commit", func(t *testing.T) {
		h := newForkHarness(t)
		line, report := parentProbeLine("push-base.md", "a commit of the push")
		h.commit(t, h.clone, "push-base.md", line)
		work := filepath.Join(t.TempDir(), "tag-work")
		h.run(h.root, "clone", "--quiet", "--no-local", "--no-tags", h.clone, work)
		noAutoMaintenance(h.fixture, h.git, work)
		tip := h.commit(t, work, "tag-tip.md", "a clean line on the tag's commit\n")
		h.run(work, "tag", "--annotate", "--message", "a parent release", "tag-only")
		tag := h.run(work, "rev-parse", "refs/tags/tag-only")
		h.run(work, "push", "--quiet", h.parent, "refs/tags/tag-only")
		h.commit(t, h.clone, "push.md", "a clean line on the push's tip\n")

		err := New(h.options(t)).Push(bound(t), h.request())
		for _, call := range h.calls(t, "git") {
			if slices.Contains(call.Argv, "fetch") {
				t.Errorf("fetch stdin = %q, want no fetch for the tag %s or its peeled commit %s", call.Stdin, tag, tip)
			}
			if slices.Contains(call.Argv, "init") {
				t.Error("the guard made a scratch repository with no missing branch tips")
			}
		}
		wantReport(t, err, report)
	})
}

// forkCloneState records the full clone's objects, refs and configuration before or after a push.
type forkCloneState struct {
	objects map[string][sha256.Size]byte
	refs    string
	config  string
}

// cloneState reads every stored object file, including packs, and the refs and config Git sees.
func (p *parentReadProbe) cloneState(t *testing.T) forkCloneState {
	t.Helper()
	gitDir := filepath.Join(p.clone, ".git")
	objects := filepath.Join(gitDir, "objects")
	state := forkCloneState{objects: make(map[string][sha256.Size]byte)}
	if err := filepath.WalkDir(objects, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil {
			state.objects[path] = sha256.Sum256(data)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	state.refs = p.run(p.clone, "for-each-ref", "--format=%(refname) %(objectname) %(symref)")
	config, err := os.ReadFile(filepath.Join(gitDir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	state.config = string(config)
	return state
}

// forkGitDir returns the explicit --git-dir path, not any path from the caller's environment.
func forkGitDir(call forkCall) string {
	for i, arg := range call.Argv {
		if dir, ok := strings.CutPrefix(arg, "--git-dir="); ok {
			return dir
		}
		if arg == "--git-dir" && i+1 < len(call.Argv) {
			return call.Argv[i+1]
		}
	}
	return ""
}

// TestTheParentReadLeavesTheCloneAsItWas checks scratch removal on each kind of Push return.
// A full clone separates effects of the parent fetch from permissible lazy fetches of push diffs.
func TestTheParentReadLeavesTheCloneAsItWas(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		setup func(t *testing.T, p *parentReadProbe, ctx context.Context) (context.Context, func(error))
	}{
		{
			name: "cleared",
			setup: func(t *testing.T, _ *parentReadProbe, ctx context.Context) (context.Context, func(error)) {
				return ctx, func(err error) { wantReport(t, err) }
			},
		},
		{
			name: "refused",
			setup: func(t *testing.T, p *parentReadProbe, ctx context.Context) (context.Context, func(error)) {
				line, report := parentProbeLine("own.md", "the push's own commit")
				p.commit(t, p.clone, "own.md", line)
				p.req = p.request()
				return ctx, func(err error) { wantReport(t, err, report) }
			},
		},
		{
			name: "a setup failure after the fetch",
			setup: func(t *testing.T, p *parentReadProbe, ctx context.Context) (context.Context, func(error)) {
				p.stubGit(t, whenForkGit(`[[ $verb == diff-tree ]] && has_arg `+p.req.Updates[0].LocalSHA+` "$@"`, "exit 1"), "")
				return ctx, func(err error) {
					if failed := setupFailure(t, err); !strings.Contains(failed.Error(), "diff-tree") {
						t.Errorf("got %v, want the setup failure to name diff-tree", failed)
					}
				}
			},
		},
		{
			name: "the caller's cancel during the fetch",
			setup: func(t *testing.T, p *parentReadProbe, _ context.Context) (context.Context, func(error)) {
				caller, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				started := filepath.Join(p.root, "fetch-started")
				p.stubGit(t, whenForkGit(parentFetch, ": > "+shQuote(started)+"\n"+forkReadSleeper), "")
				whenWritten(caller, started, cancel)
				return caller, func(error) {
					if caller.Err() != context.Canceled {
						t.Errorf("the caller's context ended with %v, want a cancel during fetch", caller.Err())
					}
					if p.stderr.Len() != 0 {
						t.Errorf("stderr after the caller canceled = %q, want nothing", p.stderr.String())
					}
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newParentReadProbe(t, "sha1")
			ctx, check := row.setup(t, p, bound(t))
			before := p.cloneState(t)
			var err error
			answered(t, "the parent read to return before checking the clone", func() {
				err = p.guard().Push(ctx, p.req)
			})
			fetch := p.oneParentGitCall(t, "fetch")
			dir := forkGitDir(fetch)
			if filepath.Dir(dir) != p.tmp || !strings.HasPrefix(filepath.Base(dir), parentScratchPrefix) {
				t.Errorf("fetch uses --git-dir %q, want a %s directory in %q", dir, parentScratchPrefix, p.tmp)
			} else if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("scratch %q remains after Push (stat error: %v)", dir, err)
			}
			after := p.cloneState(t)
			if !maps.Equal(before.objects, after.objects) {
				t.Error("the full clone's stored objects changed during Push")
			}
			if before.refs != after.refs {
				t.Errorf("clone refs changed from %q to %q", before.refs, after.refs)
			}
			if before.config != after.config {
				t.Error("the clone's configuration changed during Push")
			}
			check(err)
		})
	}
}

// TestTheLookupCarriesTheTokenTheGuardsCurlReadCarries checks the path and the one authorization
// header, with a different GITHUB_TOKEN present to distinguish the selected credential.
func TestTheLookupCarriesTheTokenTheGuardsCurlReadCarries(t *testing.T) {
	t.Parallel()
	p := newParentReadProbe(t, "sha1")
	p.opts.Env = append(p.opts.Env, "GITHUB_TOKEN=other-token-not-a-secret")
	err := p.guard().Push(bound(t), p.req)
	calls := p.calls(t, "curl")
	if len(calls) != 1 {
		t.Fatalf("got %d curl runs for the parent lookup, want one", len(calls))
	}
	call := calls[0]
	wantURL := "https://api.github.com/repos/" + forkDestinationSlug
	if got := call.Argv[len(call.Argv)-1]; got != wantURL {
		t.Errorf("curl's last argument = %q, want %s", got, wantURL)
	}
	if call.Stdin != "Authorization: Bearer "+forkReadToken+"\n" {
		t.Error("curl's standard input does not contain only the GH_TOKEN authorization header")
	}
	for _, key := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if _, ok := call.Env[key]; ok {
			t.Errorf("curl inherited %s", key)
		}
	}
	for _, arg := range call.Argv {
		if strings.Contains(arg, forkReadToken) || strings.Contains(arg, "other-token-not-a-secret") {
			t.Error("curl carried a token in its argv")
		}
	}
	wantReport(t, err)
}

// TestEachPushReadsGitHubsAnswerAgain checks that the visibility cache does not keep a parent
// answer. GitHub reports a public parent on the first push and a private one on the second.
func TestEachPushReadsGitHubsAnswerAgain(t *testing.T) {
	t.Parallel()
	p := newParentReadProbe(t, "sha1")
	p.opts.Env = append(p.opts.Env, "XDG_STATE_HOME="+t.TempDir())
	p.opts.Visibility = func(context.Context, string) (Visibility, error) {
		t.Error("the guard ignored the kept public visibility")
		return Public, nil
	}
	g := p.guard()
	g.keepVisibility(forkDestinationSlug, Public)
	if got, ok := g.keptVisibility(forkDestinationSlug); !ok || got != Public {
		t.Fatalf("the fixture kept visibility %q, %t; want public", got, ok)
	}
	wantReport(t, g.Push(bound(t), p.req))
	p.stubCurl(t, readForkCapture(t, "fork-of-a-private-parent.http"), "")
	err := g.Push(bound(t), p.req)
	if got := len(p.calls(t, "curl")); got != 2 {
		t.Errorf("got %d curl runs after two pushes, want two", got)
	}
	p.wantParentReadOutcome(t, err, parentReadAsAtMain)
}

// pushWithStalledParentRead hangs only the named parent read. The caller has no deadline, so
// the guard's own diagnostic must say that the read stopped at its shortened bound.
func (p *parentReadProbe) pushWithStalledParentRead(t *testing.T, stage string) error {
	t.Helper()
	const limit = 3 * time.Second // CurlGet needs its 1.5 s of minimum time and margin.
	p.heldReadBound = limit
	switch stage {
	case "curl":
		p.stubCurl(t, nil, forkReadSleeper)
	case "ls-remote":
		p.stubGit(t, whenForkGit(parentLsRemote, forkReadSleeper), "")
	case "fetch":
		p.stubGit(t, whenForkGit(parentFetch, forkReadSleeper), "")
	default:
		t.Fatalf("unknown stalled stage %q", stage)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var err error
	answered(t, "the push whose parent "+stage+" never answers", func() {
		err = p.guard().Push(ctx, p.req)
	})
	line := p.stderr.String()
	if said := parentReadStop.FindStringSubmatch(line); said == nil {
		t.Errorf("stderr = %q, want it to match %q", line, parentReadStop)
	} else if bound := heard(t, said[1], said[2]); bound > asSaid(t, limit) {
		t.Errorf("parent %s was stopped by a bound of %s, want at most %s", stage, spoken(bound), limit)
	}
	calls := 0
	if stage == "curl" {
		calls = len(p.calls(t, "curl"))
	} else {
		calls = len(p.parentGitCalls(t, stage))
	}
	if calls != 1 {
		t.Errorf("got %d calls to the stalled parent %s, want one", calls, stage)
	}
	return err
}

// parentReadStop is the stop of a parent read by its bound in the guard's diagnostic: the bound in
// whole seconds or milliseconds (spoken).
var parentReadStop = regexp.MustCompile(`was stopped by its bound of ` + saidTime + `\b`)

// TestEachReadOfTheParentStopsAtItsBound checks the distinct time limits and what each stop
// leaves held. A stop during fetch must keep the tag that the clone already has.
func TestEachReadOfTheParentStopsAtItsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, stage, consequence string }{
		{"the lookup", "curl", parentReadAsAtMain},
		{"the ls-remote", "ls-remote", parentReadAsAtMain},
		{"the fetch", "fetch", parentReadCloneTips},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := newParentReadProbe(t, "sha1")
			err := p.pushWithStalledParentRead(t, row.stage)
			p.wantParentReadLine(t, row.consequence, row.stage, "stopped by its bound")
			p.wantParentReadOutcome(t, err, row.consequence)
		})
	}
}
