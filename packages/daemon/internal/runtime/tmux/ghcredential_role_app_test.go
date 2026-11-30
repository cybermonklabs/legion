package tmux

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A pane whose role names no App — the checker, which the deployment no longer defines — is passed
// over by the refresher without a word, and its gh files keep what they hold until it expires:
// the pane launched as the checker keeps the lease its launch wrote, and a pane the runtime
// adopted, whose role is its claim token's (claim.Token.Role), gets no gh directory. In the same
// tick the pane of the critic, a role the deployment defines as the review App's, is refreshed as
// that App's, its root made again. The walk's memo reads each role's App over the deployment's
// roles the runtime holds (Options.DeploymentApps), the ones the daemon's credential function is
// built over, and refuses the checker (appauth.ErrRoleNotDefined) before that function is asked.
// The fault: the refusal logged for each such pane at every tick for the pane's life.
func TestTheRefresherPassesOverAPaneWhoseRoleNamesNoApp(t *testing.T) {
	ctx := context.Background()
	const checker, critic claim.Role = "checker", "critic"
	var logs strings.Builder
	repo := ghrepo.MustParse("sjawhar/widgets")
	r := &Runtime{
		stateDir: t.TempDir(),
		// The daemon's function over the same roles renders the critic's bundle as the review
		// App's (appauth.GitHubCredential's deployed).
		gitHubCredential: func(ctx context.Context, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			if role == critic {
				role = claim.RoleReviewer
			}
			return staticCredential(ctx, role, repo)
		},
		deploymentApps:       appauth.DeploymentApps{critic: appauth.Review},
		controllerCredential: staticControllerCredential,
		claimRepository:      func(context.Context, claim.Token) (ghrepo.Repository, error) { return repo, nil },
		log:                  slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		tracked:              map[string]*trackedProcess{},
	}
	token := func(issue string, role claim.Role) claim.Token {
		t.Helper()
		token, err := claim.NewToken("omp", issue, role)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	launched, adopted, refreshed := token("LEGION-50", checker), token("LEGION-51", checker), token("LEGION-52", critic)
	for i, pane := range []struct {
		token claim.Token
		issue string
	}{{launched, "LEGION-50"}, {adopted, ""}, {refreshed, "LEGION-52"}} {
		var at ghrepo.Repository
		if pane.issue != "" {
			at = repo
		}
		r.track(runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: pane.token, Incarnation: "4242:" + string(rune('1'+i)),
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%" + string(rune('1'+i))},
		}, pane.issue, at, "sjawhar")
	}
	root := func(token claim.Token) string { return runtime.GHConfigDir(r.stateDir, token) }
	written := ghconfig.Bundle{Default: "sjawhar", Dirs: map[string]ghconfig.Rendered{
		"sjawhar": ghconfig.Render("ghs_checker_launch_lease", string(appauth.Implement), staticCredentialExpiry),
	}}
	if _, err := ghconfig.WriteBundle(root(launched), written); err != nil {
		t.Fatal(err)
	}

	r.refreshGitHubCredentials(ctx)

	if failed := logLines(logs.String(), "refresh failed"); len(failed) != 0 {
		t.Errorf("the refresher logged %q, want no failure for a pane whose role names no App", failed)
	}
	if got := readHostsToken(t, ghconfig.Dir(root(launched), "sjawhar")); got != "ghs_checker_launch_lease" {
		t.Errorf("the checker's pane's sjawhar hosts.yml holds %q, want the lease its launch wrote", got)
	}
	if _, err := os.Stat(root(adopted)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refresher made a gh directory for the adopted checker's pane (%v), want none", err)
	}
	if got := readHostsToken(t, ghconfig.Dir(root(refreshed), "sjawhar")); got != staticCredentialToken(claim.RoleReviewer) {
		t.Errorf("the critic's pane's sjawhar hosts.yml holds %q, want the review App's refreshed %q", got, staticCredentialToken(claim.RoleReviewer))
	}
}
