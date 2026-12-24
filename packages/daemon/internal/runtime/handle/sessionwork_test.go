package handle

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestTheReviewRoundGoesToTheSessionWhoseRequestHasOne(t *testing.T) {
	t.Parallel()
	const key = "rh_0149118c-5d06-43bb-8027-50f529d29856"
	const request = "e115361e-9b32-48bd-a1d2-15ffe72d7132"
	const round = "f2475550-bfd9-4c92-a8e6-de899967c20a"
	for _, row := range []struct {
		name, role string
		round      bool
	}{
		{"the reviewer", "reviewer", true},
		{"a review role the repository defines", "critic", true},
		{"a tester, whose request has no round", "tester", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reviewRound := ""
				if row.round {
					reviewRound = fmt.Sprintf(`,"review_round":{"round_id":%q,"pull_requests":[]}`, round)
				}
				fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":"TEST-1","request_id":%q,"role":%q,"state":"open","run_epoch":1,"mode_epoch":1,"inputs":[]%s}`, key, request, row.role, reviewRound)
			}))
			t.Cleanup(server.Close)
			work := SessionWork{Resolver: &Resolver{base: server.URL, client: *server.Client()}}
			spec := runtime.SpawnSpec{Issue: "TEST-1", Role: claim.Role(row.role), Session: runtime.SessionStart{
				Issue: "TEST-1", Role: row.role, Mode: "a2", RequestID: request, RuntimeHandle: key, RunEpoch: 1, ModeEpoch: 1,
			}}
			if _, err := work.Resolve(t.Context(), &spec); err != nil {
				t.Fatal(err)
			}
			want := ""
			if row.round {
				want = round
			}
			if spec.Session.ReviewRoundID != want {
				t.Fatalf("the %s session's review round is %q, want %q", row.role, spec.Session.ReviewRoundID, want)
			}
		})
	}
}

func TestACheckoutTakesItsRepositorysDefaultBranch(t *testing.T) {
	t.Parallel()
	const key = "rh_0149118c-5d06-43bb-8027-50f529d29856"
	branches := map[string]string{"acme/widgets": "main", "acme/tools": "trunk"}
	for _, row := range []struct{ name, repo string }{
		{"the issue's repository", "acme/widgets"},
		{"another repository", "acme/tools"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":"TEST-1","request_id":"e115361e-9b32-48bd-a1d2-15ffe72d7132","role":"tester","state":"open","run_epoch":1,"mode_epoch":1,"inputs":[],"checkout":{"repo":%q,"ref":"main"}}`, key, row.repo)
			}))
			t.Cleanup(server.Close)
			var read []string
			work := SessionWork{Resolver: &Resolver{base: server.URL, client: *server.Client()}, ReadDefaultBranch: func(_ context.Context, repo ghrepo.Repository) (string, error) {
				read = append(read, repo.String())
				branch, ok := branches[repo.String()]
				if !ok {
					return "", errors.New("read an unknown repository")
				}
				return branch, nil
			}}
			spec := runtime.SpawnSpec{Issue: "TEST-1", Role: claim.RoleTester, Repository: ghrepo.MustParse("acme/widgets"), DefaultBranch: "recorded", Session: runtime.SessionStart{
				Issue: "TEST-1", Role: "tester", Mode: "a2", RequestID: "e115361e-9b32-48bd-a1d2-15ffe72d7132", RuntimeHandle: key, RunEpoch: 1, ModeEpoch: 1,
			}}
			if _, err := work.Resolve(t.Context(), &spec); err != nil {
				t.Fatal(err)
			}
			if spec.Repository.String() != row.repo || spec.DefaultBranch != branches[row.repo] || len(read) != 1 || read[0] != row.repo {
				t.Fatalf("launch of %s = %s at %s after reading %v; want %s at %s after one read of it", row.repo, spec.Repository, spec.DefaultBranch, read, row.repo, branches[row.repo])
			}
		})
	}
}

func TestE1OverlayDoesNotChangeTheRoleOrModel(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prepare := SessionWork{Prompts: composer, ReadRole: func(_ context.Context, _ ghrepo.Repository, base, role string) (string, error) {
		if base != "main" || role != "merger" {
			t.Fatalf("overlay read for %s at %s; want merger at main", role, base)
		}
		return "---\ntype: [ignored]\nmodel: [ignored]\n---\nrole text", nil
	}}
	spec := runtime.SpawnSpec{Role: claim.RoleMerger, Model: "deployment-default", Session: runtime.SessionStart{Mode: "a2", RuntimeHandle: "handle"}}
	work := Work{Checkout: &engineevent.EngineCheckout{Base: new("main")}}
	if err := prepare.Compose(t.Context(), &spec, work); err != nil {
		t.Fatal(err)
	}
	prompt, err := runtime.ComposePrompt(spec.Prompt)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Model != "deployment-default" || spec.Prompt.RepositoryRole != "role text" ||
		!strings.Contains(prompt, "legion gh pr merge NUMBER --repo REPO --match-head-commit HEAD") {
		t.Fatalf("overlay changed the launch role or model: %+v, %q", spec.Prompt, spec.Model)
	}
}

func TestOverlayReadErrorReachesTheLaunch(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outage := errors.New("overlay fetch interrupted")
	prepare := SessionWork{Prompts: composer, ReadRole: func(context.Context, ghrepo.Repository, string, string) (string, error) {
		return "", outage
	}}
	spec := runtime.SpawnSpec{Role: claim.RoleImplementer, Session: runtime.SessionStart{Mode: "a2", RuntimeHandle: "handle"}}
	work := Work{Checkout: &engineevent.EngineCheckout{Base: new("main")}}
	if err := prepare.Compose(t.Context(), &spec, work); !errors.Is(err, outage) {
		t.Fatalf("Compose returned %v; want the original fetch error", err)
	}
}
