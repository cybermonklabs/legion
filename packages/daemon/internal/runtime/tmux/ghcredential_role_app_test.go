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
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// appLeaseTokens is leaseTokens with each write lease named for its App as well, so a test reads
// which App a directory's lease was minted as.
type appLeaseTokens struct{ leaseTokens }

func (appLeaseTokens) Token(_ context.Context, app appauth.AppRole, owner string, _ []string) (appauth.Lease, error) {
	return appauth.Lease{Token: string(app) + "-write-" + owner, ExpiresAt: staticCredentialExpiry}, nil
}

// A pane whose role names no App — the checker, which no plan in force of its issue defines — is
// passed over by the refresher without a word, and its gh files keep what they hold until it
// expires: the pane launched as the checker keeps the lease its launch wrote, and an adopted pane
// whose stored role is checker gets no gh directory. In the same tick the pane of the critic, a
// role LEGION-52's plan defines of the type review, is refreshed with the review App's lease, its
// root made again. The runtime's one bundle source is built as the daemon builds it
// (appauth.GitHubBundles). The fault: the refusal logged for each checker pane at every tick for
// the pane's life.
func TestTheRefresherPassesOverAPaneWhoseRoleNamesNoApp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const checker, critic claim.Role = "checker", "critic"
	var logs strings.Builder
	repo := ghrepo.MustParse("sjawhar/widgets")
	planned := func(_ context.Context, issue string, role claim.Role) (appauth.Planned, error) {
		if issue == "LEGION-52" && role == critic {
			return appauth.Planned{Defines: true, Type: plan.TypeReview}, nil
		}
		return appauth.Planned{}, nil
	}
	r := &Runtime{
		stateDir: t.TempDir(),
		newGitHubBundles: appauth.GitHubBundles(appLeaseTokens{}, servesOneOf(repo), ghrepo.Renames{}, nil, nil,
			appauth.RoleApps{Plan: planned}, nil,
			slog.Default()),

		controllerCredential: staticControllerCredential,
		claimRepository:      func(context.Context, claim.Token) (ghrepo.Repository, error) { return repo, nil },
		claimRole:            func(context.Context, claim.Token) (claim.Role, error) { return checker, nil },
		log:                  slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		tracked:              map[string]*trackedProcess{},
		writeBundle:          ghconfig.WriteBundle,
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
		role  claim.Role
	}{{launched, "LEGION-50", checker}, {adopted, "", ""}, {refreshed, "LEGION-52", critic}} {
		var at ghrepo.Repository
		if pane.issue != "" {
			at = repo
		}
		r.track(runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: pane.token, Incarnation: "4242:" + string(rune('1'+i)),
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%" + string(rune('1'+i))},
		}, pane.issue, at, "sjawhar", pane.role)
	}
	root := func(token claim.Token) string { return runtime.GHConfigDir(r.stateDir, token) }
	written := ghconfig.Bundle{Default: "sjawhar", Dirs: map[string]ghconfig.Rendered{
		"sjawhar": ghconfig.Render("ghs_checker_launch_lease", string(appauth.Implement), staticCredentialExpiry),
	}}
	if _, err := ghconfig.WriteBundle(root(launched), written, paneuser.Modes{}); err != nil {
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
	if got, want := readHostsToken(t, ghconfig.Dir(root(refreshed), "sjawhar")), "review-write-sjawhar"; got != want {
		t.Errorf("the critic's pane's sjawhar hosts.yml holds %q, want the review App's refreshed %q", got, want)
	}
}
