package leakguard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const capturedRepo = "cybermonklabs/legion"

func capturedRead(t *testing.T, name, stream string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("testdata", "gh-rest-read", name+"."+stream))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	return path
}

func printsCaptured(t *testing.T, name string, exit int) string {
	t.Helper()
	return "cat " + shQuote(capturedRead(t, name, "stdout")) + "\n" +
		"cat " + shQuote(capturedRead(t, name, "stderr")) + " >&2\n" +
		fmt.Sprintf("exit %d\n", exit)
}

func capturedLine(t *testing.T, name, stream string) string {
	t.Helper()
	printed, err := os.ReadFile(capturedRead(t, name, stream))
	if err != nil {
		t.Fatal(err)
	}
	line, found := strings.CutSuffix(string(printed), "\n")
	if !found || strings.Contains(line, "\n") {
		t.Fatalf("%s.%s holds %q, want one line", name, stream, printed)
	}
	return line
}

func TestTheGhReadAnswersTheVisibilityWhateverGhWritesOnStandardError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, rest string }{
		{name: "nothing on standard error", rest: "cat " + shQuote(capturedRead(t, "debug", "stdout")) + "\nexit 0\n"},
		{name: "gh's debug lines on standard error", rest: printsCaptured(t, "debug", 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTransportRig(t, tc.rest, noGraphQL, curlAnswers("private"), answersTheRefs)
			visibility, err := rig.guard.Visibility(bound(t), capturedRepo)
			if err != nil || visibility != Public {
				t.Fatalf("read %q, %v; want gh's public", visibility, err)
			}
			if want := []VisibilitySource{VisibilityFromGitHub}; !slices.Equal(rig.sources, want) {
				t.Errorf("the guard reported the sources %q, want %q", rig.sources, want)
			}
			if rest, graphql, curl, git := rig.runs(t); rest != 1 || graphql != 0 || curl != 0 || git != 0 {
				t.Errorf("gh's REST read ran %d times, GraphQL %d, curl %d and git %d; want 1, 0, 0 and 0", rest, graphql, curl, git)
			}
		})
	}
}

func TestTheGhReadNamesATransportFailureFromStandardError(t *testing.T) {
	t.Parallel()
	tlsLine := `Get "https://api.github.com/repos/` + theRepo + `": net/http: TLS handshake timeout`
	for _, tc := range []struct {
		name, slug, rest string
		line             string
	}{
		{name: "a proxy that refuses the connection", slug: capturedRepo, rest: printsCaptured(t, "transport", 1), line: capturedLine(t, "transport", "stderr")},
		{name: "a TLS handshake timeout", slug: theRepo, rest: printsToStderr(tlsLine) + "exit 1\n", line: tlsLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTransportRig(t, tc.rest, noGraphQL, curlTimesOut, asksForACredential,
				CheckVar+"="+leakguardtest.Write(t, t.TempDir(), passes), RulesFileVar+"="+leakguardtest.WriteRules(t, t.TempDir()))
			_, err := rig.guard.GhCall(bound(t), GhRequest{Args: []string{"api", "-X", "PATCH", "repos/" + tc.slug + "/pulls/1", "-f", "title=x"}, Repo: tc.slug})
			says(t, setupFailure(t, err), "the visibility of "+tc.slug+" could not be read: gh could not reach GitHub: "+tc.line+", curl could not reach GitHub")
			if rest, graphql, curl, git := rig.runs(t); rest != 1 || graphql != 0 || curl != 1 || git != 1 {
				t.Errorf("gh's REST read ran %d times, GraphQL %d, curl %d and git %d; want 1, 0, 1 and 1", rest, graphql, curl, git)
			}
		})
	}
}

func TestTheGhReadReadsLegionGhsRefusalFromStandardError(t *testing.T) {
	t.Parallel()
	const owners = "/var/run/legion/gh"
	for _, tc := range []struct {
		name, rest string
		public     bool
	}{
		{name: "the refusal", rest: printsCaptured(t, "unserved-owner", 2), public: true},
		{name: "the refusal beside an answer on standard output", rest: "echo public\n" + printsCaptured(t, "unserved-owner", 2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTransportRig(t, tc.rest, noGraphQL, curlAnswers("private"), answersTheRefs, "LEGION_GH_OWNERS_DIR="+owners)
			visibility, err := rig.guard.Visibility(bound(t), theRepo)
			rest, graphql, curl, git := rig.runs(t)
			if !tc.public {
				if want := "gh api repos/" + theRepo + " exited 2: " + ownerNotServedLine("invented-org", owners); err == nil || err.Error() != want {
					t.Errorf("read %q, %v; want the read refused saying %q", visibility, err, want)
				}
				if rest != 1 || graphql != 0 || curl != 0 || git != 0 {
					t.Errorf("gh's REST read ran %d times, GraphQL %d, curl %d and git %d; want 1, 0, 0 and 0", rest, graphql, curl, git)
				}
				return
			}
			if err != nil || visibility != Public {
				t.Fatalf("read %q, %v; want public from ls-remote", visibility, err)
			}
			if want := []VisibilitySource{VisibilityFromLsRemote}; !slices.Equal(rig.sources, want) {
				t.Errorf("the guard reported the sources %q, want %q", rig.sources, want)
			}
			if rest != 1 || graphql != 0 || curl != 0 || git != 1 {
				t.Errorf("gh's REST read ran %d times, GraphQL %d, curl %d and git %d; want 1, 0, 0 and 1", rest, graphql, curl, git)
			}
			if calls := readCalls(t, rig.git); !strings.Contains(calls[0]["argv"], " ls-remote "+theURL+" HEAD") {
				t.Errorf("git ran as %q, want an ls-remote of %s", calls[0]["argv"], theURL)
			}
		})
	}
}

func TestTheGhReadReadsANotFoundFromStandardOutput(t *testing.T) {
	t.Parallel()
	if line := capturedLine(t, "not-found", "stderr"); line != "gh: Not Found (HTTP 404)" {
		t.Fatalf("gh's words on standard error are %q, want gh: Not Found (HTTP 404)", line)
	}
	rig := newTransportRig(t, printsCaptured(t, "not-found", 1), noGraphQL, curlAnswers("private"), answersTheRefs)
	visibility, err := rig.guard.Visibility(bound(t), theRepo)
	var notFound *notFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("read %q, %v; want GitHub's 404", visibility, err)
	}
	if want := notFoundText(shownText(theRepo)); err.Error() != want {
		t.Errorf("the read says %q, want %q", err, want)
	}
	if rest, graphql, curl, git := rig.runs(t); rest != 1 || graphql != 0 || curl != 0 || git != 0 {
		t.Errorf("gh's REST read ran %d times, GraphQL %d, curl %d and git %d; want 1, 0, 0 and 0", rest, graphql, curl, git)
	}
}

func TestAPushUnderGitTraceIsJudgedAsWithoutIt(t *testing.T) {
	t.Parallel()
	home, root := t.TempDir(), t.TempDir()
	remote, repo := filepath.Join(root, "remote.git"), filepath.Join(root, "repo")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitBare(remote, "main")...)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(fixture, "git", remote, repo)
	commit := func(t *testing.T, branch, from, content, message string) string {
		t.Helper()
		if from != "" {
			fixture.Run(repo, "git", "checkout", "--quiet", "-B", branch, from)
		}
		return commitFiles(t, fixture, repo, map[string]string{"README.md": content}, message)
	}
	base := commit(t, "main", "", "one\n", "the commit the destination holds")
	fixture.Run(repo, "git", "push", "--quiet", remote, "main")
	refused := commit(t, "refused", base, "one\nthe runner answers at "+leakguardtest.RulesHost+"\n", "moved the run to "+leakguardtest.RulesHost)
	clean := commit(t, "clean", base, "one\ntwo\n", "a message of no interest")
	push := func(t *testing.T, head string, extra ...string) error {
		t.Helper()
		return guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, extra...).Push(bound(t), PushRequest{
			Dir:     repo,
			Remote:  "origin",
			URL:     remote,
			Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: head, RemoteRef: "refs/heads/main", RemoteSHA: base}},
		})
	}
	for _, tc := range []struct {
		name, head string
		refused    bool
	}{
		{name: "a push whose records the rules refuse", head: refused, refused: true},
		{name: "a push whose records the rules clear", head: clean},
	} {
		t.Run(tc.name, func(t *testing.T) {
			without := push(t, tc.head)
			traced := push(t, tc.head, "GIT_TRACE=1")
			for _, err := range []error{without, traced} {
				if err != nil && strings.Contains(err.Error(), "invalid object name") {
					t.Errorf("the push = %v, which reads a line of git's trace as a commit", err)
				}
			}
			if !tc.refused {
				if without != nil || traced != nil {
					t.Fatalf("the push = %v without GIT_TRACE and %v under it; want it passed both ways", without, traced)
				}
				return
			}
			plain, underTrace := refusal(t, without), refusal(t, traced)
			if plain.By != byRules || len(plain.Lines) == 0 {
				t.Fatalf("the push without GIT_TRACE was refused by %q with the report %q, want the rules' report", plain.By, plain.Lines)
			}
			if underTrace.By != plain.By || !slices.Equal(underTrace.Lines, plain.Lines) {
				t.Errorf("the push under GIT_TRACE was refused by %q with the report %q, want %q with %q as without it",
					underTrace.By, underTrace.Lines, plain.By, plain.Lines)
			}
		})
	}
}

func TestATransportFailureUnderGhDebugFallsBackAsWithoutIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		env  []string
	}{
		{name: "without GH_DEBUG"},
		{name: "under the caller's GH_DEBUG=api", env: []string{"GH_DEBUG=api"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := filepath.Join(t.TempDir(), "gh-debug")
			rest := `printf '%s\n' "${GH_DEBUG-unset}" >> ` + shQuote(seen) + "\n" +
				`if [ -n "${GH_DEBUG-}" ]; then cat ` + shQuote(capturedRead(t, "debug", "stderr")) + " >&2; fi\n" +
				"cat " + shQuote(capturedRead(t, "transport", "stderr")) + " >&2\nexit 1\n"
			rig := newTransportRig(t, rest, noGraphQL, curlAnswers("private"), answersTheRefs, tc.env...)
			visibility, err := rig.guard.Visibility(bound(t), capturedRepo)
			if err != nil || visibility != Private {
				t.Fatalf("read %q, %v; want curl's private", visibility, err)
			}
			if want := []VisibilitySource{VisibilityFromCurl}; !slices.Equal(rig.sources, want) {
				t.Errorf("the guard reported the sources %q, want %q", rig.sources, want)
			}
			if rest, graphql, curl, git := rig.runs(t); rest != 1 || graphql != 0 || curl != 1 || git != 0 {
				t.Errorf("gh's REST read ran %d times, GraphQL %d, curl %d and git %d; want 1, 0, 1 and 0", rest, graphql, curl, git)
			}
			if given, err := os.ReadFile(seen); err != nil || string(given) != "\n" {
				t.Errorf("gh ran with GH_DEBUG %q (%v), want it set and empty", given, err)
			}
		})
	}
}

func TestAGhReadStoppedByItsBoundNamesWhatGhSaid(t *testing.T) {
	t.Parallel()
	const line = "invented: the TLS handshake with api.github.com has not finished"
	written := filepath.Join(t.TempDir(), "written")
	rig := newTransportRig(t, printsToStderr(line)+": >"+shQuote(written)+"\nexec sleep 86400\n", noGraphQL, curlAnswers("private"), answersTheRefs)
	passes := make(chan func(cause error), 1)
	rig.guard.ghReadDeadline = func(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		ctx, pass, cancel := testwait.StandInDeadline(parent)
		passes <- pass
		return ctx, cancel
	}
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err = rig.guard.ghVisibility(bound(t), theRepo)
	}()
	pass := testwait.Until(t, "the guard's bound on gh's REST read", func() (func(cause error), bool) {
		select {
		case <-done:
			t.Fatalf("the read answered %v before it made its bound", err)
		case got := <-passes:
			return got, true
		default:
		}
		return nil, false
	})
	testwait.Until(t, "the stand-in gh's line on standard error", func() (error, bool) {
		select {
		case <-done:
			t.Fatalf("the read answered %v before the stand-in gh wrote its line", err)
		default:
		}
		_, statErr := os.Stat(written)
		return statErr, statErr == nil
	})
	pass(nil)
	testwait.Receive(t, "the REST read whose gh never answers", done)
	var unreached *transportError
	if !errors.As(err, &unreached) {
		t.Fatalf("the read = %v, want gh's stop by the guard's own bound as a transport failure", err)
	}
	said := regexp.MustCompile(`^gh could not reach GitHub: gh ran ` + saidTime + ` and was stopped by its bound of ` + saidTime + `: ` + regexp.QuoteMeta(line) + `$`)
	if !said.MatchString(unreached.Error()) {
		t.Errorf("the failure says %q, want it to match %q", unreached, said)
	}
}
