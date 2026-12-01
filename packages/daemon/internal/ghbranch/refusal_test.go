package ghbranch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// answering is a scripted answer of the fake (github.answer): the request of method at path is
// answered status with body, and every other request as the fake answers it.
func answering(method, path string, status int, body string) func(*http.Request) (int, string, bool) {
	return func(r *http.Request) (int, string, bool) {
		if r.Method != method || r.URL.Path != path {
			return 0, "", false
		}
		return status, body, true
	}
}

// mainRefPath is the fake's route for a read of main's ref, which a scripted answer names.
const mainRefPath = "/repos/acme/widgets/git/ref/heads/main"

// creating is one call of Create against g: Create of branch (legion/WIDGETS-12 where none) at
// main, under rules.
func creating(t *testing.T, g *github, rules *leakguard.RuleSet, branch string) error {
	t.Helper()
	if branch == "" {
		branch = "legion/WIDGETS-12"
	}
	_, err := Create(context.Background(), widgets(g.serve(t)), ghrepo.MustParse("acme/widgets"), branch, "main", rules)
	return err
}

// Each failure of Create that the same call meets again is a Refusal of its kind
// (PermanentRefusal), and its text is the failure's own. The kinds are GitHub's documented refusals
// of the calls Create makes: a 403 that is no rate limit, a 404, a 409 and a 422 of the REST API;
// an answer that lacks what the call needs (no commit); and a name the deployment's rules match.
func TestEachRefusalForGoodNamesItsKind(t *testing.T) {
	rules, err := leakguard.LoadRules([]byte(leakguardtest.Rules))
	if err != nil {
		t.Fatalf("compile the fixture rules: %v", err)
	}
	created := func() (int, string) { return http.StatusCreated, `{}` }
	refusedCreate := func(status int, body string) func() (int, string) {
		return func() (int, string) { return status, body }
	}
	for _, tc := range []struct {
		name   string
		g      *github
		rules  *leakguard.RuleSet
		branch string
		want   RefusalKind
		prefix string
	}{
		{name: "a create of a name the rules match", g: &github{refs: map[string]string{"main": baseCommit}, create: created},
			rules: rules, branch: "legion/" + leakguardtest.RulesHost, want: RefusedName, prefix: "create a branch of acme/widgets: "},
		{name: "a create GitHub forbids", g: &github{refs: map[string]string{"main": baseCommit},
			create: refusedCreate(http.StatusForbidden, `{"message":"Resource not accessible by integration","status":"403"}`)}, want: RefusedForbidden,
			prefix: "create refs/heads/legion/WIDGETS-12 on acme/widgets at "},
		{name: "a create GitHub cannot process", g: &github{refs: map[string]string{"main": baseCommit},
			create: refusedCreate(http.StatusUnprocessableEntity, `{"message":"Reference name is invalid","status":"422"}`)}, want: RefusedUnprocessable,
			prefix: "create refs/heads/legion/WIDGETS-12 on acme/widgets at "},
		{name: "a create at a base GitHub does not have", g: &github{refs: map[string]string{}, create: created}, want: RefusedNotFound,
			prefix: "read refs/heads/main of acme/widgets: "},
		{name: "a create in a repository with no commit", g: &github{refs: map[string]string{"main": baseCommit}, create: created,
			answer: answering(http.MethodGet, mainRefPath, http.StatusConflict, `{"message":"Git Repository is empty.","status":"409"}`)}, want: RefusedConflict,
			prefix: "read refs/heads/main of acme/widgets: "},
		{name: "a create at a base ref with no commit", g: &github{refs: map[string]string{"main": baseCommit}, create: created,
			answer: answering(http.MethodGet, mainRefPath, http.StatusOK, `{"ref":"refs/heads/main","object":{"type":"commit"}}`)}, want: RefusedNoCommit,
			prefix: "read refs/heads/main of acme/widgets: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := creating(t, tc.g, tc.rules, tc.branch)
			if err == nil {
				t.Fatal("the create succeeded, want a refusal")
			}
			kind, refused := PermanentRefusal(err)
			if !refused || kind != tc.want {
				t.Fatalf("PermanentRefusal(%q) = %q, %v; want %q", err, kind, refused, tc.want)
			}
			var refusal *Refusal
			if !errors.As(err, &refusal) || refusal.Err == nil {
				t.Fatalf("the refusal %#v does not carry the failure it names", refusal)
			}
			if !strings.HasPrefix(refusal.Error(), tc.prefix) {
				t.Fatalf("the refusal's error %q does not start with %q, the call it failed in", refusal.Error(), tc.prefix)
			}
		})
	}
}

// A failure a retry may pass is no Refusal, and is returned as it was met: GitHub's trouble (a 5xx,
// the secondary limit's 403), and a call that got no answer at all. Each names its cause.
func TestAFailureARetryMayPassIsNoRefusal(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for _, tc := range []struct {
		name  string
		call  func(t *testing.T) error
		cause string
	}{
		{name: "a 502 of the create", cause: "with 502", call: func(t *testing.T) error {
			return creating(t, &github{refs: map[string]string{"main": baseCommit},
				create: func() (int, string) { return http.StatusBadGateway, `{"message":"Server Error"}` }}, nil, "")
		}},
		{name: "the secondary limit's 403 of the create", cause: "secondary rate limit", call: func(t *testing.T) error {
			return creating(t, &github{refs: map[string]string{"main": baseCommit}, create: func() (int, string) {
				return http.StatusForbidden, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
			}}, nil, "")
		}},
		{name: "no answer at all", cause: "connection refused", call: func(t *testing.T) error {
			_, err := Create(context.Background(), githubrest.Client{Token: "installation-token", API: githubrest.RepositoryAPI(closed.URL, ghrepo.MustParse("acme/widgets"))},
				ghrepo.MustParse("acme/widgets"), "legion/WIDGETS-12", "main", nil)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call(t)
			if err == nil || !strings.Contains(err.Error(), tc.cause) {
				t.Fatalf("the create = %v, want a failure naming %q", err, tc.cause)
			}
			if kind, refused := PermanentRefusal(err); refused {
				t.Fatalf("PermanentRefusal(%q) = %q, want no refusal: a retry may pass", err, kind)
			}
		})
	}
}
