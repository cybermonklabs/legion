package tmux

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestASlotSaysWhenItsFilesHoldTheCredentialUnderTmux(t *testing.T) {
	ctx := context.Background()
	g := newOwnerPaneRig(t)
	if _, err := g.Spawn(ctx, g.spec); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		acting, role claim.Role
		want         string
	}{
		{claim.RoleImplementer, claim.RoleImplementer, staticCredentialToken(claim.RoleImplementer)},
		{"", claim.RoleArchitect, staticCredentialToken(claim.RoleArchitect)},
	} {
		g.acting.Store(tc.acting)
		if err := g.WriteSlotCredential(ctx, g.spec.Claim); err != nil {
			t.Fatal(err)
		}
		if got := g.held(t); got != tc.want {
			t.Fatalf("slot held %q while acting as %s, want %q", got, tc.acting, tc.want)
		}
		if err := g.SlotHoldsCredential(ctx, g.spec.Claim, tc.role); err != nil {
			t.Fatalf("live slot proof for %s = %v", tc.role, err)
		}
	}
}

func TestASlotCredentialIsTheAppOfTheStepsRoleOnItsIssueUnderTmux(t *testing.T) {
	ctx := context.Background()
	widgets := ghrepo.MustParse("acme/widgets")
	architect, err := claim.NewToken("omp", "LEGION-43", claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	var acting atomic.Value
	apps := appauth.RoleApps{Plan: planOf43}
	r := &Runtime{
		stateDir:             t.TempDir(),
		newGitHubBundles:     appauth.GitHubBundles(appLeaseTokens{}, servesOneOf(widgets), ghrepo.Renames{}, nil, nil, apps, slog.Default()),
		controllerCredential: staticControllerCredential, claimRepository: acmeWidgets,
		actsAs: func(_ context.Context, token claim.Token) (claim.Role, bool, error) {
			return acting.Load().(claim.Role), token == architect, nil
		},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), tracked: map[string]*trackedProcess{}, writeBundle: ghconfig.WriteBundle,
	}
	r.track(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: architect, Incarnation: "4242:1", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}, "LEGION-43", widgets, "acme", claim.RoleArchitect)
	dir := ghconfig.Dir(runtime.GHConfigDir(r.stateDir, architect), "acme")
	for _, tc := range []struct {
		role claim.Role
		want string
	}{{"coder", "implement-write-acme"}, {"prober", "review-write-acme"}, {"coder", "implement-write-acme"}} {
		acting.Store(tc.role)
		if err := r.WriteSlotCredential(ctx, architect); err != nil {
			t.Fatalf("write %s = %v", tc.role, err)
		}
		if got := readHostsToken(t, dir); got != tc.want {
			t.Fatalf("%s slot held %q, want %q", tc.role, got, tc.want)
		}
	}
}

func TestTheOwnersPaneHoldsTheAppOfItsStep(t *testing.T) {
	ctx := context.Background()
	g := newOwnerPaneRig(t)
	g.acting.Store(claim.RoleImplementer)
	implement, review := staticCredentialToken(claim.RoleImplementer), staticCredentialToken(claim.RoleArchitect)
	if _, err := g.Spawn(ctx, g.spec); err != nil {
		t.Fatal(err)
	}
	if got := g.held(t); got != implement {
		t.Fatalf("initial owner implementation holds %q", got)
	}
	for _, tick := range []struct {
		acting claim.Role
		want   string
	}{{"", review}, {claim.RoleImplementer, implement}, {claim.RoleAcceptance, review}} {
		g.acting.Store(tick.acting)
		g.refreshGitHubCredentials(ctx)
		if got := g.held(t); got != tick.want {
			t.Fatalf("tick acting as %s held %q, want %q", tick.acting, got, tick.want)
		}
	}
}
