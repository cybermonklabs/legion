package leakguard

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

// ghAnswers is a stand-in gh whose every call appends a line to the file reads names, prints
// lines to standard error and exits with exit: what `legion gh` does when it refuses a call before
// any gh runs.
func ghAnswers(reads string, exit int, lines ...string) string {
	return "echo read >> " + shQuote(reads) + "\n" + printsToStderr(lines...) + fmt.Sprintf("exit %d\n", exit)
}

// A read of a repository of an owner the project does not serve: `legion gh` refuses the guard's
// REST read, exit 2, because the gh bundle holds no directory for the owner, and so holds no token
// that could read the repository. The guard then reads the visibility with git's ls-remote and no
// credential, once, as it does for a spent rate limit: the credential helper, the extra headers
// and http.proactiveAuth emptied after the package's pins, GIT_TERMINAL_PROMPT=0, and an empty
// HOME. Where ls-remote lists the repository's refs, the repository is public. Where GitHub asks
// ls-remote for a credential, as it does for a private repository and for a name no repository
// has, and where ls-remote fails another way, the read is refused, naming both reads. gh is asked
// once, and never through GraphQL, and curl never runs: the guard makes no REST read with no
// credential, whose budget every reader of GitHub from the address shares (readUnservedOwner).
func TestTheVisibilityOfAnOwnerLegionGhDoesNotServeIsReadWithNoCredential(t *testing.T) {
	// owners is the bundle LEGION_GH_OWNERS_DIR names. Nothing reads it: Guard.unservedOwner
	// compares that name, as text, with the one in `legion gh`'s refusal.
	const owners = "/var/run/invented/gh"
	public := func(t *testing.T, visibility Visibility, err error, sources []VisibilitySource) {
		t.Helper()
		if err != nil || visibility != Public {
			t.Fatalf("read %q, %v; want public from ls-remote", visibility, err)
		}
		if want := []VisibilitySource{VisibilityFromLsRemote}; !slices.Equal(sources, want) {
			t.Errorf("the guard reported the sources %q, want %q", sources, want)
		}
	}
	refusedSaying := func(wants ...string) func(*testing.T, Visibility, error, []VisibilitySource) {
		return func(t *testing.T, visibility Visibility, err error, sources []VisibilitySource) {
			t.Helper()
			if err == nil || visibility != "" {
				t.Fatalf("read %q, %v; want the read refused", visibility, err)
			}
			for _, want := range append([]string{
				"gh api repos/" + theRepo + " exited 2: " + ownerNotServedLine("invented-org", owners) +
					", and git ls-remote with no credential could not answer: git ls-remote of " + theRepo + " exited 128",
			}, wants...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the failure %q does not say %q", err, want)
				}
			}
			if len(sources) != 0 {
				t.Errorf("the guard reported the sources %q for a read that failed, want none", sources)
			}
		}
	}
	for _, tc := range []struct {
		name string
		// git is what the stand-in git does after it records its call.
		git string
		// check reads the read's answer and the sources the guard reported.
		check func(t *testing.T, visibility Visibility, err error, sources []VisibilitySource)
	}{
		{name: "ls-remote lists the refs", git: answersTheRefs, check: public},
		{name: "GitHub asks ls-remote for a credential", git: asksForACredential, check: refusedSaying("could not read Username")},
		{name: "ls-remote fails another way", git: cannotConnect, check: refusedSaying("Could not resolve host")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, records := t.TempDir(), t.TempDir()
			reads, graphql, record := filepath.Join(records, "reads"), filepath.Join(records, "graphql"), filepath.Join(records, "git")
			curl := filepath.Join(records, "curl")
			writeProgram(t, bin, "gh", ghStandIn(ghAnswers(reads, 2, ownerNotServedLine("invented-org", owners)), graphQLAnswers(graphql, "PRIVATE")))
			writeProgram(t, bin, "curl", curlStandIn(curl, filepath.Join(records, "curl-stdin"), curlAnswers("private")))
			writeProgram(t, bin, "git", recordsItsCall(record)+tc.git)
			var sources []VisibilitySource
			guard := New(Options{
				OnVisibility: func(source VisibilitySource) { sources = append(sources, source) },
				Env:          append(fixtureenv.Isolated(t.TempDir()), pathWith(bin), "XDG_STATE_HOME="+t.TempDir(), "LEGION_GH_OWNERS_DIR="+owners),
			})
			// The guard's curl is the stand-in, where the guard would otherwise run curlProgram:
			// with curlProgram, a curl read would run a curl this test never counts, and the
			// assertion below that curl never runs could not fail.
			guard.curl = filepath.Join(bin, "curl")
			visibility, err := guard.Visibility(bound(t), theRepo)
			tc.check(t, visibility, err, sources)
			if got := countLines(t, reads); got != 1 {
				t.Errorf("gh's REST read ran %d times, want once", got)
			}
			if got := len(readCalls(t, graphql)); got != 0 {
				t.Errorf("gh's GraphQL read ran %d times, want none: the pod holds no token for the owner", got)
			}
			if got := countLines(t, curl); got != 0 {
				t.Errorf("curl ran %d times, want never: the read with no credential is ls-remote's, which makes no API request", got)
			}
			calls := readCalls(t, record)
			if len(calls) != 1 {
				t.Fatalf("git ran %d times, want once", len(calls))
			}
			if want := strings.Join(gitPins, " ") + " " + theResets + " ls-remote " + theURL + " HEAD"; calls[0]["argv"] != want {
				t.Errorf("git ran as\n%s\nwant\n%s", calls[0]["argv"], want)
			}
			if calls[0]["prompt"] != "0" || calls[0]["homeholds"] != "" || calls[0]["netrc"] != "unset" {
				t.Errorf("git ran with GIT_TERMINAL_PROMPT=%s, a HOME holding %q and NETRC=%s; want 0, an empty HOME and no NETRC",
					calls[0]["prompt"], calls[0]["homeholds"], calls[0]["netrc"])
			}
		})
	}
}

// Only `legion gh`'s refusal of the repository's owner sends the read to ls-remote: exit 2, and
// that one line for the owner of the repository read, lowercased as `legion gh` names it, and for
// the bundle LEGION_GH_OWNERS_DIR names. An owner spelled in capitals is read with no credential
// at the URL as it was spelled. Every other answer is refused, and git never runs, although the
// stand-in git would answer public: another refusal of `legion gh`; the line for another owner,
// for another bundle, under another exit status, beside another line or with no `legion gh: ` in
// front; the refusal of a configured rename whose new owner the bundle holds no directory for,
// which holds these words inside a longer line; the line where the guard's environment names no
// bundle at all, each of these the failure it was; and GitHub's own 404 through gh, which the
// read tells as GitHub's answer for the repository.
func TestOnlyLegionGhsRefusalOfTheOwnerIsReadWithNoCredential(t *testing.T) {
	const owners = "/var/run/invented/gh"
	theRefusal := ownerNotServedLine("invented-org", owners)
	renameRefusal := "legion gh: the configured rename invented-org/invented-repo -> moved-org/invented-repo serves invented-org/invented-repo " +
		"from moved-org's gh directory, and " + (&OwnerNotServedError{Owner: "moved-org", OwnersDir: owners}).Error() +
		"; GitHub holds the repository under the name it moved to, so no other token of this bundle reaches it"
	// GitHub's 404 as gh prints it: the status line and the body on standard output, and gh's own
	// line on standard error (testdata/gh-rest-read/not-found).
	notFound := printsResponse("HTTP/2.0 404 Not Found", nil, `{"message":"Not Found","status":"404"}`)
	for _, tc := range []struct {
		name string
		// slug is the repository read, theRepo where it is empty; exit, stdout and lines are what
		// the stand-in gh exits with, prints on standard output (sh that prints it) and prints on
		// standard error; env is what the guard's environment holds beyond the test's own,
		// LEGION_GH_OWNERS_DIR=owners where it is nil.
		slug   string
		exit   int
		stdout string
		lines  []string
		env    []string
		// public is whether the read answers public through ls-remote; a read that does not fails
		// saying `gh api repos/<slug> <fails>`, or says where it is set.
		public bool
		fails  string
		says   string
	}{
		{name: "the refusal", exit: 2, lines: []string{theRefusal}, public: true},
		{name: "the refusal of an owner spelled in capitals", slug: "Invented-Org/invented-repo", exit: 2, lines: []string{theRefusal}, public: true},
		{
			name: "another refusal of legion gh", exit: 2,
			lines: []string{"legion gh: GH_CONFIG_DIR is unset: a Legion pane or pod sets it, and nothing else runs this gh"},
			fails: "exited 2: legion gh: GH_CONFIG_DIR is unset",
		},
		{name: "the refusal of another owner", exit: 2, lines: []string{ownerNotServedLine("other-owner", owners)}, fails: "exited 2: " + ownerNotServedLine("other-owner", owners)},
		{name: "the refusal for another bundle", exit: 2, lines: []string{ownerNotServedLine("invented-org", "/var/run/other/gh")}, fails: "exited 2: " + ownerNotServedLine("invented-org", "/var/run/other/gh")},
		{name: "the refusal under exit 1", exit: 1, lines: []string{theRefusal}, fails: "exited 1: " + theRefusal},
		{name: "the refusal and another line after it", exit: 2, lines: []string{theRefusal, "usage: legion gh"}, fails: "exited 2: " + theRefusal},
		{name: "another line and the refusal after it", exit: 2, lines: []string{"warning: invented", theRefusal}, fails: "exited 2: warning: invented"},
		{
			name: "the refusal with no legion gh in front", exit: 2, lines: []string{strings.TrimPrefix(theRefusal, "legion gh: ")},
			fails: "exited 2: " + (&OwnerNotServedError{Owner: "invented-org", OwnersDir: owners}).Error(),
		},
		{
			name: "the refusal of a configured rename whose new owner has no directory", exit: 2,
			lines: []string{renameRefusal}, fails: "exited 2: " + renameRefusal,
		},
		{name: "GitHub's own 404", exit: 1, stdout: notFound, lines: []string{"gh: Not Found (HTTP 404)"}, says: "GitHub answers 404 for " + theRepo},
		{name: "the refusal where no bundle is named", exit: 2, lines: []string{theRefusal}, env: []string{"LEGION_GH_OWNERS_DIR="}, fails: "exited 2: " + theRefusal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slug := cmp.Or(tc.slug, theRepo)
			env := tc.env
			if env == nil {
				env = []string{"LEGION_GH_OWNERS_DIR=" + owners}
			}
			bin, records := t.TempDir(), t.TempDir()
			reads, record := filepath.Join(records, "reads"), filepath.Join(records, "git")
			writeProgram(t, bin, "gh", tc.stdout+ghAnswers(reads, tc.exit, tc.lines...))
			writeProgram(t, bin, "git", recordsItsCall(record)+answersTheRefs)
			visibility, err := New(Options{
				Env: append(append(fixtureenv.Isolated(t.TempDir()), pathWith(bin), "XDG_STATE_HOME="+t.TempDir()), env...),
			}).Visibility(bound(t), slug)
			calls := readCalls(t, record)
			if tc.public {
				if err != nil || visibility != Public {
					t.Fatalf("read %q, %v; want public from ls-remote", visibility, err)
				}
				if len(calls) != 1 || !strings.Contains(calls[0]["argv"], " ls-remote "+githubOrigin+"/"+slug+".git HEAD") {
					t.Errorf("git ran as %q, want one ls-remote of %s", calls, slug)
				}
			} else {
				want := cmp.Or(tc.says, "gh api repos/"+slug+" "+tc.fails)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("read %q, %v; want the read refused saying %q", visibility, err, want)
				}
				if len(calls) != 0 {
					t.Errorf("git ran %d times, want never: only the refusal of the owner is read with no credential", len(calls))
				}
			}
			if got := countLines(t, reads); got != 1 {
				t.Errorf("gh's REST read ran %d times, want once", got)
			}
		})
	}
}

// A read of a repository of an owner the project serves is read as before: gh's REST read answers
// it with the repository's token, and git never runs.
func TestTheVisibilityOfAnOwnerLegionGhServesIsReadAsBefore(t *testing.T) {
	for _, want := range []Visibility{Public, Private} {
		t.Run(string(want), func(t *testing.T) {
			bin, records := t.TempDir(), t.TempDir()
			reads, record := filepath.Join(records, "reads"), filepath.Join(records, "git")
			writeProgram(t, bin, "gh", "echo read >> "+shQuote(reads)+"\n"+
				printsResponse("HTTP/2.0 200 OK", []string{"X-Ratelimit-Remaining: 4999"}, string(want))+"exit 0\n")
			writeProgram(t, bin, "git", recordsItsCall(record)+answersTheRefs)
			var sources []VisibilitySource
			guard := New(Options{
				OnVisibility: func(source VisibilitySource) { sources = append(sources, source) },
				Env:          append(fixtureenv.Isolated(t.TempDir()), pathWith(bin), "XDG_STATE_HOME="+t.TempDir(), "LEGION_GH_OWNERS_DIR="+t.TempDir()),
			})
			if visibility, err := guard.Visibility(bound(t), theRepo); err != nil || visibility != want {
				t.Fatalf("read %q, %v; want %s", visibility, err, want)
			}
			if want := []VisibilitySource{VisibilityFromGitHub}; !slices.Equal(sources, want) {
				t.Errorf("the guard reported the sources %q, want %q", sources, want)
			}
			if got := countLines(t, reads); got != 1 {
				t.Errorf("gh's REST read ran %d times, want once", got)
			}
			if calls := readCalls(t, record); len(calls) != 0 {
				t.Errorf("git ran %d times, want never", len(calls))
			}
		})
	}
}
