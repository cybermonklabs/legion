package leakguard

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// The tests of the guard's answer to GitHub's 404 for its REST visibility read: the read through
// gh, and the same read through curl that the guard makes after gh could not reach GitHub. A 404
// is GitHub saying that no repository of that name exists or that the read's credential cannot
// see it, and the read says what GitHub answered (*notFoundError). Every other failure of the read
// is a failure that says something else, a 500 among them.

// ghPrints is a gh REST read that prints answer on standard output alone and exits 1. Where answer
// holds gh's own line after the body, as leakguardtest's GhReadNotFound does, the guard's read of
// standard output finds that line there too and nothing on standard error.
func ghPrints(answer string) string {
	return "printf '%s' " + shQuote(answer) + "\nexit 1\n"
}

// curlServerError is a curl to which GitHub answered 500.
var curlServerError = curlPrints("HTTP/2 500", []string{"content-type: application/json; charset=utf-8"}, `{"message":"Server Error"}`)

// GitHub's 404 for the REST visibility read is told as such, and no other read runs after it:
// GitHub answered, so neither GraphQL, nor curl, nor ls-remote could answer otherwise. The rows:
// gh's 404 (leakguardtest.GhReadNotFound, as gh 2.98.0 printed it), and the 404 that curl reads
// after gh could not reach GitHub, after which no ls-remote runs. Neither reports a source.
func TestAVisibilityRead404IsToldAsNotFound(t *testing.T) {
	for _, tc := range []struct {
		name string
		// rest is what gh's REST read does, and curl what curl does (newTransportRig); curlRuns is
		// how often curl ran.
		rest, curl string
		curlRuns   int
	}{
		{name: "gh's REST read", rest: ghPrints(leakguardtest.GhReadNotFound), curl: curlAnswers("private")},
		{name: "the curl read after gh could not reach GitHub", rest: ghTLSTimeout, curl: curlNotFound, curlRuns: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTransportRig(t, tc.rest, noGraphQL, tc.curl, answersTheRefs)
			visibility, err := rig.guard.Visibility(bound(t), theRepo)
			if err == nil {
				t.Fatalf("read %q, want the read refused", visibility)
			}
			if !errors.As(err, new(*notFoundError)) {
				t.Errorf("the answer %q is a %T, want a *notFoundError", err, err)
			}
			if want := "GitHub answers 404 for invented-org/invented-repo"; !strings.Contains(err.Error(), want) {
				t.Errorf("the answer %q does not say %q", err, want)
			}
			rest, graphql, curl, git := rig.runs(t)
			if rest != 1 || graphql != 0 || curl != tc.curlRuns || git != 0 {
				t.Errorf("gh's REST read ran %d times, GraphQL %d, curl %d and git %d; want 1, 0, %d and 0", rest, graphql, curl, git, tc.curlRuns)
			}
			if len(rig.sources) != 0 {
				t.Errorf("the guard reported the sources %q, want none for a refused read", rig.sources)
			}
		})
	}
}

// Every other failure of the REST visibility read is no not-found: a 500 that gh reads
// (leakguardtest.GhReadServerError), which runs no other read and quotes gh's own line, and a 500
// that curl reads after gh could not reach GitHub, which runs no ls-remote.
func TestAVisibilityRead500IsNoNotFound(t *testing.T) {
	// gh prints the answer on standard output and its own line on standard error, as it printed
	// the 404 (testdata/gh-rest-read/not-found), so the stand-in prints GhReadServerError so too:
	// the guard quotes gh's standard error alone.
	serverErrorLine := strings.TrimSuffix(leakguardtest.GhReadServerErrorLine, "\n")
	ghServerError := "printf '%s' " + shQuote(strings.TrimSuffix(leakguardtest.GhReadServerError, leakguardtest.GhReadServerErrorLine)) + "\n" +
		printsToStderr(serverErrorLine) + "exit 1\n"
	for _, tc := range []struct {
		name       string
		rest, curl string
		// says is what the failure holds; curlRuns is how often curl ran.
		says     []string
		curlRuns int
	}{
		{
			name: "gh's REST read", rest: ghServerError, curl: curlAnswers("private"),
			says: []string{"gh api repos/" + theRepo + " exited 1: " + serverErrorLine},
		},
		{
			name: "the curl read after gh could not reach GitHub", rest: ghTLSTimeout, curl: curlServerError,
			says:     []string{"gh could not reach GitHub", "curl could not answer", "answered the status 500", "Server Error"},
			curlRuns: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTransportRig(t, tc.rest, noGraphQL, tc.curl, answersTheRefs)
			_, err := rig.guard.Visibility(bound(t), theRepo)
			if err == nil {
				t.Fatal("the read answered, want it refused")
			}
			for _, want := range tc.says {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the failure %q does not say %q", err, want)
				}
			}
			if errors.As(err, new(*notFoundError)) || strings.Contains(err.Error(), "GitHub answers 404") {
				t.Errorf("the failure %q says GitHub answered 404", err)
			}
			rest, graphql, curl, git := rig.runs(t)
			if rest != 1 || graphql != 0 || curl != tc.curlRuns || git != 0 {
				t.Errorf("gh's REST read ran %d times, GraphQL %d, curl %d and git %d; want 1, 0, %d and 0", rest, graphql, curl, git, tc.curlRuns)
			}
		})
	}
}
