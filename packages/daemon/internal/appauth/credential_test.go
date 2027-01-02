package appauth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type ownerTokens struct {
	refuse      string
	unreachable map[string]bool
}

func (t ownerTokens) refusesNarrowing(owner string, read bool) error {
	named := strings.ToLower(owner)
	if t.unreachable[named] || (read && t.unreachable[named+" read"]) {
		return fmt.Errorf("%w (permissions contents: read)", ErrNarrowingRefused)
	}
	return nil
}

func (t ownerTokens) Token(_ context.Context, role AppRole, owner string) (Lease, error) {
	if strings.TrimSpace(owner) == "" {
		return Lease{}, errors.New("a write token names no owner")
	}
	if strings.EqualFold(owner, t.refuse) {
		return Lease{}, fmt.Errorf("%w: no installation on %s", ErrNotInstalled, owner)
	}
	if err := t.refusesNarrowing(owner, false); err != nil {
		return Lease{}, err
	}
	return Lease{Token: string(role) + "-token-for-" + strings.ToLower(owner), ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (t ownerTokens) ReadToken(_ context.Context, role AppRole, owner string) (Lease, error) {
	if strings.TrimSpace(owner) == "" {
		return Lease{}, errors.New("a read token names no owner")
	}
	if strings.EqualFold(owner, t.refuse) {
		return Lease{}, fmt.Errorf("%w: no installation on %s", ErrNotInstalled, owner)
	}
	if err := t.refusesNarrowing(owner, true); err != nil {
		return Lease{}, err
	}
	return Lease{Token: string(role) + "-read-for-" + strings.ToLower(owner), ExpiresAt: time.Now().Add(time.Hour)}, nil
}

type installedOn struct {
	mu     sync.Mutex
	owners []string
	fail   error
	reads  int
}

func installedOnOwners(owners ...string) *installedOn { return &installedOn{owners: owners} }

func installedEverywhere(names ...string) *installedOn {
	owners := map[string]bool{}
	for _, name := range names {
		owners[strings.ToLower(ghrepo.MustParse(name).Owner())] = true
	}
	return installedOnOwners(slices.Sorted(maps.Keys(owners))...)
}

func (i *installedOn) InstalledOwners(context.Context, AppRole) ([]string, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.reads++
	if i.fail != nil {
		return nil, i.fail
	}
	return slices.Clone(i.owners), nil
}

func sourceOf(tokens Tokens, installs OwnerInstallations) Source {
	return struct {
		Tokens
		OwnerInstallations
	}{tokens, installs}
}

func heldBy(dirs []string, bundle ghconfig.Bundle) bool {
	return !slices.ContainsFunc(dirs, func(dir string) bool { _, held := bundle.Dirs[dir]; return !held })
}

func bundleLog() (*slog.Logger, *bytes.Buffer) {
	said := &bytes.Buffer{}
	return slog.New(slog.NewTextHandler(said, &slog.HandlerOptions{Level: slog.LevelWarn})), said
}

func quietBundleLog() *slog.Logger {
	log, _ := bundleLog()
	return log
}

func bundleTokens(t *testing.T, bundle ghconfig.Bundle) map[string]string {
	t.Helper()
	tokens := map[string]string{}
	for dir, rendered := range bundle.Dirs {
		token, err := ghconfig.TokenFromHosts([]byte(rendered.Hosts))
		if err != nil {
			t.Fatalf("%s's hosts.yml: %v", dir, err)
		}
		tokens[dir] = token
	}
	return tokens
}

func servesOneOf(names ...string) func(ghrepo.Repository) bool {
	served := make([]ghrepo.Repository, 0, len(names))
	for _, name := range names {
		served = append(served, ghrepo.MustParse(name))
	}
	return func(repo ghrepo.Repository) bool {
		return slices.ContainsFunc(served, func(name ghrepo.Repository) bool { return strings.EqualFold(name.String(), repo.String()) })
	}
}

func TestGitHubCredentialBundlesEveryOwnerTheAppIsInstalledOn(t *testing.T) {
	served := servesOneOf("sjawhar/legion", "Acme/widgets", "acme/gadgets")
	installed := NewInstalled()
	installs := installedOnOwners("Acme", "sjawhar")
	credential := GitHubCredential(sourceOf(ownerTokens{}, installs), served, ghrepo.Renames{}, installed, nil, RoleApps{}, quietBundleLog())
	for _, tc := range []struct {
		name    string
		role    claim.Role
		repo    ghrepo.Repository
		def     string
		tokens  map[string]string
		appName string
	}{
		{"an implementer on one of acme's two repositories", claim.RoleImplementer, ghrepo.MustParse("Acme/widgets"), "acme",
			map[string]string{
				"acme":    "implement-token-for-acme",
				"sjawhar": "implement-token-for-sjawhar",
			}, "implement"},
		{"a reviewer on sjawhar's only repository", claim.RoleReviewer, ghrepo.MustParse("sjawhar/legion"), "sjawhar",
			map[string]string{
				"acme":    "review-token-for-acme",
				"sjawhar": "review-token-for-sjawhar",
			}, "review"},
		{"a merger on an unserved repository of an installed owner", claim.RoleMerger, ghrepo.MustParse("Acme/thing"), "acme",
			map[string]string{
				"acme":    "implement-token-for-acme",
				"sjawhar": "implement-token-for-sjawhar",
			}, "implement"},
		{"a role the daemon records no repository for", claim.RoleController, ghrepo.Repository{}, "acme",
			map[string]string{
				"acme":    "review-token-for-acme",
				"sjawhar": "review-token-for-sjawhar",
			}, "review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundle, err := credential(context.Background(), "", tc.role, tc.repo)
			if err != nil {
				t.Fatalf("credential: %v", err)
			}
			if bundle.Default != tc.def {
				t.Errorf("Default = %q, want %q", bundle.Default, tc.def)
			}
			if got := bundleTokens(t, bundle); !maps.Equal(got, tc.tokens) {
				t.Errorf("tokens = %v, want %v", got, tc.tokens)
			}
			for dir, rendered := range bundle.Dirs {
				if strings.Contains(dir, "/") {
					t.Errorf("the bundle holds the repository directory %s: a directory is an owner's", dir)
				}
				if rendered.App != tc.appName || rendered.Config != ghconfig.Config {
					t.Errorf("%s's render = App %q, config %q; want %q and the fixed config", dir, rendered.App, rendered.Config, tc.appName)
				}
			}
			if err := bundle.Validate(); err != nil {
				t.Errorf("the bundle does not validate: %v", err)
			}
			app, err := AppRoleFor(tc.role, Planned{})
			if err != nil {
				t.Fatal(err)
			}
			roles := []AppRole{app}
			if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, roles, tc.repo); !heldBy(dirs, bundle) ||
				(!tc.repo.IsZero() && !slices.Contains(dirs, tc.def)) {
				t.Errorf("GitHubDirs = %q, want the default %q among them and each one the bundle holds %q", dirs, tc.def, bundle.DirNames())
			}
		})
	}

	refused := GitHubCredential(sourceOf(ownerTokens{refuse: "acme"}, installs), served, ghrepo.Renames{}, nil, nil, RoleApps{}, quietBundleLog())
	if _, err := refused(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("acme/widgets")); err == nil ||
		!strings.Contains(err.Error(), "acme") || !strings.Contains(err.Error(), string(claim.RoleImplementer)) {
		t.Errorf("a mint that fails for the issue's own owner = %v, want an error naming the owner and the role", err)
	}
	notInstalled := GitHubCredential(sourceOf(ownerTokens{refuse: "other"}, installs), served, ghrepo.Renames{}, nil, nil, RoleApps{}, quietBundleLog())
	if _, err := notInstalled(context.Background(), "", claim.RoleMerger, ghrepo.MustParse("other/thing")); !errors.Is(err, ErrNotInstalled) || !strings.Contains(err.Error(), "other") {
		t.Errorf("a role whose default owner has no installation = %v, want ErrNotInstalled naming that owner", err)
	}
	other, err := GitHubCredential(sourceOf(ownerTokens{refuse: "sjawhar"}, installs), served, ghrepo.Renames{}, nil, nil, RoleApps{}, quietBundleLog())(
		context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("acme/widgets"))

	if err != nil || !slices.Equal(other.DirNames(), []string{"acme"}) || other.Default != "acme" {
		t.Errorf("a mint that fails for another owner = %q (default %q), %v; want acme's directory alone, served", other.DirNames(), other.Default, err)
	}
	withoutRepo, err := credential(context.Background(), "", claim.RoleController, ghrepo.Repository{})
	if err != nil || !slices.Equal(withoutRepo.DirNames(), []string{"acme", "sjawhar"}) || withoutRepo.Default != "acme" {
		t.Errorf("a role naming no repository = %q (default %q), %v; want both installed owners, defaulting to acme", withoutRepo.DirNames(), withoutRepo.Default, err)
	}
	const noOwner = "the review App for controller: the App is installed on no account, so there is no GitHub owner to mint a lease for"
	none := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners()), servesOneOf(), ghrepo.Renames{}, nil, nil, RoleApps{}, quietBundleLog())
	if _, err := none(context.Background(), "", claim.RoleController, ghrepo.Repository{}); !errors.Is(err, runtime.ErrNoGitHubOwner) || err.Error() != noOwner {
		t.Errorf("a bundle of an App installed on no account = %v, want runtime.ErrNoGitHubOwner saying %q", err, noOwner)
	}
}

func TestABundleReadsEachAppsInstallationsAgainOnceTheHeldListIsFiveMinutesOld(t *testing.T) {
	now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"acme", "sjawhar"}, slug: "legion-implementer"}
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, "widgets", "gadgets")
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	served := servesOneOf("acme/widgets")
	installed := NewInstalled()
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, installed, NewLeftOut(), RoleApps{}, quietBundleLog())
	issue := ghrepo.MustParse("acme/widgets")

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, issue)
	if err != nil {
		t.Fatalf("the implementer's bundle: %v", err)
	}
	if want := []string{"acme", "sjawhar"}; !slices.Equal(bundle.DirNames(), want) {
		t.Fatalf("the bundle holds %q, want %q: one directory per installed owner", bundle.DirNames(), want)
	}
	asked := github.exchanges()
	if len(asked) != 2 {
		t.Fatalf("%d exchanges, want one lease each: acme's and sjawhar's", len(asked))
	}
	for i, text := range github.exchangeTexts() {
		keys, repositories, _ := namedInExchange(t, text)
		if slices.Contains(keys, "repositories") || slices.Contains(keys, "repository_ids") {
			t.Errorf("exchange %d restricted repositories to %q: want the whole installation", i+1, repositories)
		}
	}
	roles := []AppRole{Implement}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, roles, issue); !slices.Equal(dirs, []string{"acme", "sjawhar"}) || !heldBy(dirs, bundle) {
		t.Errorf("GitHubDirs = %q, want both installed owners", dirs)
	}

	github.installOn("thirdlabs")
	now = now.Add(installationListKept)
	bundle, err = credential(context.Background(), "", claim.RoleImplementer, issue)
	if err != nil {
		t.Fatalf("the bundle after the App was installed on a third account: %v", err)
	}
	if want := []string{"acme", "sjawhar", "thirdlabs"}; !slices.Equal(bundle.DirNames(), want) {
		t.Errorf("the bundle holds %q, want %q: the installations are read again once the held list is five minutes old", bundle.DirNames(), want)
	}
	if asked := github.exchanges(); len(asked) != 3 {
		t.Fatalf("exchanges over the two bundles = %v, want one new lease for thirdlabs", asked)
	}
	keys, repositories, _ := namedInExchange(t, github.exchangeTexts()[2])
	if slices.Contains(keys, "repositories") || slices.Contains(keys, "repository_ids") {
		t.Errorf("the third owner's exchange restricted repositories to %q (keys %q)", repositories, keys)
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, roles, issue); !slices.Equal(dirs, []string{"acme", "sjawhar", "thirdlabs"}) || !heldBy(dirs, bundle) {
		t.Errorf("GitHubDirs = %q, want directories the second build holds %q", dirs, bundle.DirNames())
	}
	if err := bundle.Validate(); err != nil {
		t.Errorf("the bundle does not validate: %v", err)
	}
}

func TestABundleFailsWhenTheAppsInstallationsCannotBeRead(t *testing.T) {
	var minted []string
	served := servesOneOf("acme/widgets")
	installs := &installedOn{owners: []string{"acme"}, fail: errors.New("GitHub App installation discovery failed (503)")}
	credential := GitHubCredential(sourceOf(countingTokens{minted: &minted}, installs), served, ghrepo.Renames{}, NewInstalled(), nil, RoleApps{}, quietBundleLog())

	_, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("acme/widgets"))
	if err == nil || !strings.Contains(err.Error(), "installation discovery") || !strings.Contains(err.Error(), string(Implement)) {
		t.Fatalf("a bundle whose installations cannot be read = %v, want the read's failure naming the App", err)
	}
	if len(minted) != 0 {
		t.Errorf("minted %q, want nothing: the bundle is refused before anything is minted", minted)
	}

	controller := ControllerCredential(sourceOf(countingTokens{minted: &minted}, installs), served, ghrepo.Renames{}, NewInstalled(), nil, quietBundleLog())
	if _, err := controller(context.Background(), "acme"); err == nil || !strings.Contains(err.Error(), string(Review)) {
		t.Errorf("the controller's bundle whose installations cannot be read = %v, want the read's failure naming the review App", err)
	}
}

func TestAnOwnerThatIsNoDirectoryNameIsLeftOutOfTheBundle(t *testing.T) {
	var minted []string
	log, said := bundleLog()
	served := servesOneOf("acme/widgets")
	installed := NewInstalled()
	tooLong := strings.Repeat("x", 40)
	apps := sourceOf(countingTokens{minted: &minted}, installedOnOwners("acme", tooLong, "../escape"))
	credential := GitHubCredential(apps, served, ghrepo.Renames{}, installed, NewLeftOut(), RoleApps{}, log)
	issue := ghrepo.MustParse("acme/widgets")

	for build := range 2 {
		bundle, err := credential(context.Background(), "", claim.RoleImplementer, issue)
		if err != nil {
			t.Fatalf("build %d of a bundle beside two owners that are no directory names: %v", build+1, err)
		}
		if want := []string{"acme"}; !slices.Equal(bundle.DirNames(), want) || bundle.Default != "acme" {
			t.Fatalf("build %d holds %q with default %q, want %q served from acme", build+1, bundle.DirNames(), bundle.Default, want)
		}
		if err := bundle.Validate(); err != nil {
			t.Errorf("build %d does not validate: %v", build+1, err)
		}
	}
	if want := []string{"acme", "acme"}; !slices.Equal(minted, want) {
		t.Errorf("minted %q, want %q: no lease is asked for an owner that is left out", minted, want)
	}
	for _, owner := range []string{tooLong, "../escape"} {
		if lines := leftOutLines(said, owner); len(lines) != 1 || !strings.Contains(lines[0], noDirectoryReason) {
			t.Errorf("the log holds %q for %s, want one warning that the owner cannot name a directory", lines, owner)
		}
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, []AppRole{Implement}, issue); !slices.Equal(dirs, []string{"acme"}) {
		t.Errorf("GitHubDirs = %q, want acme alone: the set a pod is compared against is the set the bundle holds", dirs)
	}

	controller, err := ControllerCredential(apps, served, ghrepo.Renames{}, nil, nil, log)(context.Background(), "")
	if err != nil || !slices.Equal(controller.DirNames(), []string{"acme"}) || controller.Default != "acme" {
		t.Errorf("the controller's bundle = %q (default %q), %v; want acme's directory alone, served", controller.DirNames(), controller.Default, err)
	}
}

func TestABundleWhoseDefaultOwnerHoldsAnUnderscoreBuilds(t *testing.T) {
	var minted []string
	log, said := bundleLog()
	served := servesOneOf("acme/widgets")
	installed := NewInstalled()
	apps := sourceOf(countingTokens{minted: &minted}, installedOnOwners("acme", "mona-cat_octo"))
	issue := ghrepo.MustParse("Mona-Cat_Octo/widgets")

	bundle, err := GitHubCredential(apps, served, ghrepo.Renames{}, installed, NewLeftOut(), RoleApps{}, log)(context.Background(), "", claim.RoleImplementer, issue)
	if err != nil {
		t.Fatalf("the bundle of an issue on a managed user's repository: %v", err)
	}
	if want := []string{"acme", "mona-cat_octo"}; !slices.Equal(bundle.DirNames(), want) || bundle.Default != "mona-cat_octo" {
		t.Fatalf("the bundle holds %q with default %q, want %q served from mona-cat_octo", bundle.DirNames(), bundle.Default, want)
	}
	if err := bundle.Validate(); err != nil {
		t.Errorf("the bundle does not validate: %v", err)
	}
	if token, err := ghconfig.TokenFromHosts([]byte(bundle.Dirs["mona-cat_octo"].Hosts)); err != nil || token != "implement-token-for-mona-cat_octo" {
		t.Errorf("mona-cat_octo's directory holds %q (%v), want the implement App's lease of that owner", token, err)
	}
	if want := []string{"acme", "mona-cat_octo"}; !slices.Equal(minted, want) {
		t.Errorf("minted %q, want %q: each owner's own lease, the managed user's among them", minted, want)
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, []AppRole{Implement}, issue); !slices.Equal(dirs, []string{"acme", "mona-cat_octo"}) || !heldBy(dirs, bundle) {
		t.Errorf("GitHubDirs = %q, want both installed owners, which the bundle holds %q", dirs, bundle.DirNames())
	}

	controller, err := ControllerCredential(apps, served, ghrepo.Renames{}, nil, nil, log)(context.Background(), "Mona-Cat_Octo")
	if err != nil || controller.Default != "mona-cat_octo" || !slices.Equal(controller.DirNames(), []string{"acme", "mona-cat_octo"}) {
		t.Errorf("the controller asking for Mona-Cat_Octo = %q (default %q), %v; want both directories, served from mona-cat_octo", controller.DirNames(), controller.Default, err)
	}
	if said.Len() != 0 {
		t.Errorf("said %q, want nothing: no owner of this bundle is left out", said.String())
	}
}

func TestAControllerAskedForAnOwnerThatIsNoDirectoryNameIsRefused(t *testing.T) {
	var minted []string
	log, said := bundleLog()
	tooLong := strings.Repeat("x", 40)
	apps := sourceOf(countingTokens{minted: &minted}, installedOnOwners("acme", tooLong))

	_, err := ControllerCredential(apps, servesOneOf("acme/widgets"), ghrepo.Renames{}, nil, nil, log)(context.Background(), strings.ToUpper(tooLong))
	if err == nil || !strings.Contains(err.Error(), `"`+tooLong+`"`) {
		t.Errorf("the controller asking for an owner that is no directory name = %v; want a refusal naming it", err)
	}
	if len(minted) != 0 || said.Len() != 0 {
		t.Errorf("minted %q and said %q, want neither: a bundle that failed mints nothing and leaves nothing out", minted, said.String())
	}
}

var legionRename = ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion")

func TestGitHubCredentialBundlesARenamedPairAsOneOwner(t *testing.T) {
	served := servesOneOf("Cybermonklabs/legion", "cybermonklabs/tools", "acme/widgets")
	for _, tc := range []struct {
		name     string
		role     claim.Role
		repo     ghrepo.Repository
		def      string
		tokens   map[string]string
		minted   []string
		appName  string
		oneLease [][2]string
	}{
		{
			name: "an implementer on the repository as it was recorded", role: claim.RoleImplementer,
			repo: ghrepo.MustParse("sjawhar/legion"), def: "cybermonklabs", appName: "implement",
			tokens: map[string]string{
				"acme":          "implement-token-for-acme",
				"cybermonklabs": "implement-token-for-cybermonklabs",
				"sjawhar":       "implement-token-for-cybermonklabs",
			},
			minted:   []string{"acme", "cybermonklabs"},
			oneLease: [][2]string{{"sjawhar", "cybermonklabs"}},
		},
		{
			name: "an implementer on the repository as GitHub holds it now", role: claim.RoleImplementer,
			repo: ghrepo.MustParse("Cybermonklabs/legion"), def: "cybermonklabs", appName: "implement",
			tokens: map[string]string{
				"acme":          "implement-token-for-acme",
				"cybermonklabs": "implement-token-for-cybermonklabs",
				"sjawhar":       "implement-token-for-cybermonklabs",
			},
			minted:   []string{"acme", "cybermonklabs"},
			oneLease: [][2]string{{"sjawhar", "cybermonklabs"}},
		},
		{
			name: "an implementer on another owner of the project", role: claim.RoleImplementer,
			repo: ghrepo.MustParse("acme/widgets"), def: "acme", appName: "implement",
			tokens: map[string]string{
				"acme":          "implement-token-for-acme",
				"cybermonklabs": "implement-token-for-cybermonklabs",
				"sjawhar":       "implement-token-for-cybermonklabs",
			},
			minted:   []string{"acme", "cybermonklabs"},
			oneLease: [][2]string{{"sjawhar", "cybermonklabs"}},
		},
		{
			name: "a role whose claim records no repository", role: claim.RoleController,
			repo: ghrepo.Repository{}, def: "acme", appName: "review",
			tokens: map[string]string{
				"acme":          "review-token-for-acme",
				"cybermonklabs": "review-token-for-cybermonklabs",
				"sjawhar":       "review-token-for-cybermonklabs",
			},
			minted:   []string{"acme", "cybermonklabs"},
			oneLease: [][2]string{{"sjawhar", "cybermonklabs"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var minted []string
			renames := ghrepo.MustRenames(legionRename)
			installed := NewInstalled()
			installs := installedOnOwners("acme", "cybermonklabs")
			credential := GitHubCredential(sourceOf(countingTokens{minted: &minted}, installs), served, renames, installed, nil, RoleApps{}, quietBundleLog())
			bundle, err := credential(context.Background(), "", tc.role, tc.repo)
			if err != nil {
				t.Fatalf("credential: %v", err)
			}
			if bundle.Default != tc.def {
				t.Errorf("Default = %q, want %q", bundle.Default, tc.def)
			}
			if got := bundleTokens(t, bundle); !maps.Equal(got, tc.tokens) {
				t.Errorf("tokens = %v, want %v", got, tc.tokens)
			}
			if !slices.Equal(minted, tc.minted) {
				t.Errorf("minted for %v, want %v: the pair's directories hold one lease each, minted once", minted, tc.minted)
			}
			for _, pair := range tc.oneLease {
				from, to := bundle.Dirs[pair[0]], bundle.Dirs[pair[1]]
				if from != to {
					t.Errorf("%s's entry = %+v and %s's = %+v, want the one entry in both directories", pair[0], from, pair[1], to)
				}
			}
			for dir, rendered := range bundle.Dirs {
				if rendered.App != tc.appName {
					t.Errorf("%s's render = App %q, want %q", dir, rendered.App, tc.appName)
				}
			}
			if err := bundle.Validate(); err != nil {
				t.Errorf("the bundle does not validate: %v", err)
			}
			app, err := AppRoleFor(tc.role, Planned{})
			if err != nil {
				t.Fatal(err)
			}
			roles := []AppRole{app}
			if dirs := GitHubDirs(served, renames, installed, nil, roles, tc.repo); !heldBy(dirs, bundle) || (!tc.repo.IsZero() && !slices.Contains(dirs, tc.def)) {
				t.Errorf("GitHubDirs = %q, want the default %q among them and each one the bundle holds %q", dirs, tc.def, bundle.DirNames())
			}
		})
	}

	t.Run("no pair configured", func(t *testing.T) {
		var minted []string
		both := servesOneOf("Cybermonklabs/legion", "sjawhar/legion")
		credential := GitHubCredential(sourceOf(countingTokens{minted: &minted}, installedEverywhere("Cybermonklabs/legion", "sjawhar/legion")), both,
			ghrepo.Renames{}, nil, nil, RoleApps{},
			quietBundleLog())

		bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("cybermonklabs/legion"))
		if err != nil {
			t.Fatalf("credential: %v", err)
		}
		want := map[string]string{
			"cybermonklabs": "implement-token-for-cybermonklabs",
			"sjawhar":       "implement-token-for-sjawhar",
		}
		if got := bundleTokens(t, bundle); !maps.Equal(got, want) || bundle.Default != "cybermonklabs" {
			t.Errorf("Default %q and tokens %v, want cybermonklabs and %v", bundle.Default, got, want)
		}
		if !slices.Equal(minted, []string{"cybermonklabs", "sjawhar"}) {
			t.Errorf("minted for %v, want each owner its own lease", minted)
		}
	})

	t.Run("the owner it moved from is an owner of the project under the pair's own from", func(t *testing.T) {
		var minted []string
		both := servesOneOf("Cybermonklabs/legion", "sjawhar/legion")
		credential := GitHubCredential(sourceOf(countingTokens{minted: &minted}, installedEverywhere("Cybermonklabs/legion", "sjawhar/legion")), both,
			ghrepo.MustRenames(legionRename), nil, nil, RoleApps{},
			quietBundleLog())

		bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("cybermonklabs/legion"))
		if err != nil {
			t.Fatalf("credential: %v", err)
		}
		want := map[string]string{
			"cybermonklabs": "implement-token-for-cybermonklabs",
			"sjawhar":       "implement-token-for-sjawhar",
		}
		if got := bundleTokens(t, bundle); !maps.Equal(got, want) {
			t.Errorf("tokens = %v, want %v: each owner keeps its own token", got, want)
		}
		if !slices.Equal(minted, []string{"cybermonklabs", "sjawhar"}) {
			t.Errorf("minted for %v, want each owner its own lease", minted)
		}
		if _, err := credential(context.Background(), "", claim.RoleReviewer, ghrepo.MustParse("sjawhar/legion")); err != nil {
			t.Fatalf("credential: %v", err)
		}
	})
}

func TestEveryInstalledOwnerKeepsItsOwnLeaseWhileAPairResolves(t *testing.T) {
	base := servesOneOf("Cybermonklabs/legion", "acme/widgets", "sjawhar/oh-my-pi")
	renames := ghrepo.MustRenames(legionRename)
	for _, tc := range []struct {
		name     string
		installs []string
		repo     ghrepo.Repository
		dirs     []string
		tokens   map[string]string
		minted   []string
	}{
		{
			name: "an issue on the old owner's own other repository", repo: ghrepo.MustParse("sjawhar/oh-my-pi"),
			installs: []string{"acme", "cybermonklabs", "sjawhar"},
			dirs:     []string{"acme", "cybermonklabs", "sjawhar"},
			tokens: map[string]string{
				"acme":          "implement-token-for-acme",
				"cybermonklabs": "implement-token-for-cybermonklabs",
				"sjawhar":       "implement-token-for-sjawhar",
			},
			minted: []string{"acme", "cybermonklabs", "sjawhar"},
		},
		{
			name: "an issue on the repository the pair moved", repo: ghrepo.MustParse("cybermonklabs/legion"),
			installs: []string{"acme", "cybermonklabs", "sjawhar"},
			dirs:     []string{"acme", "cybermonklabs", "sjawhar"},
			tokens: map[string]string{
				"acme":          "implement-token-for-acme",
				"cybermonklabs": "implement-token-for-cybermonklabs",
				"sjawhar":       "implement-token-for-sjawhar",
			},
			minted: []string{"acme", "cybermonklabs", "sjawhar"},
		},
		{
			name:     "an issue recorded on the pair's from while the old owner serves one other repository",
			repo:     ghrepo.MustParse("sjawhar/legion"),
			installs: []string{"acme", "cybermonklabs", "sjawhar"},
			dirs:     []string{"acme", "cybermonklabs", "sjawhar"},
			tokens: map[string]string{
				"acme":          "implement-token-for-acme",
				"cybermonklabs": "implement-token-for-cybermonklabs",
				"sjawhar":       "implement-token-for-sjawhar",
			},
			minted: []string{"acme", "cybermonklabs", "sjawhar"},
		},
		{
			name:     "an issue recorded on the pair's from while the App is installed on the new owner alone",
			repo:     ghrepo.MustParse("sjawhar/legion"),
			installs: []string{"acme", "cybermonklabs"},
			dirs:     []string{"acme", "cybermonklabs", "sjawhar"},
			tokens: map[string]string{
				"acme":          "implement-token-for-acme",
				"cybermonklabs": "implement-token-for-cybermonklabs",
				"sjawhar":       "implement-token-for-cybermonklabs",
			},
			minted: []string{"acme", "cybermonklabs"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var minted []string
			installed := NewInstalled()
			credential := GitHubCredential(sourceOf(countingTokens{minted: &minted}, installedOnOwners(tc.installs...)), base,
				renames, installed, nil, RoleApps{},
				quietBundleLog())

			bundle, err := credential(context.Background(), "", claim.RoleImplementer, tc.repo)
			if err != nil {
				t.Fatalf("credential: %v", err)
			}
			tokens := bundleTokens(t, bundle)
			if !maps.Equal(tokens, tc.tokens) {
				t.Errorf("tokens = %v, want %v", tokens, tc.tokens)
			}
			for dir, token := range tokens {
				if !strings.Contains(token, "-token-for-") {
					t.Errorf("%s holds %q, want the role's own lease of an owner", dir, token)
				}
			}
			if !slices.Equal(minted, tc.minted) {
				t.Errorf("minted for %v, want %v: one lease per scope, each owner's own", minted, tc.minted)
			}
			if got := bundle.DirNames(); !slices.Equal(got, tc.dirs) {
				t.Errorf("the bundle's directories are %q, want %q: this rule renames none", got, tc.dirs)
			}
			if dirs := GitHubDirs(base, renames, installed, nil, []AppRole{Implement}, tc.repo); !heldBy(dirs, bundle) {
				t.Errorf("GitHubDirs = %q, want directories the bundle holds %q, which is what a running pod is compared against", dirs, tc.dirs)
			}
			if err := bundle.Validate(); err != nil {
				t.Errorf("the bundle does not validate: %v", err)
			}
		})
	}
}

var chainedRenames = ghrepo.MustRenames(legionRename, ghrepo.MustRename("cybermonklabs/deployment", "example-org/deployment"))

func TestASecondPairDoesNotRedirectTheOwnerThatServesTheRolesRepository(t *testing.T) {
	names := []string{"Cybermonklabs/legion", "cybermonklabs/tools", "example-org/deployment", "example-org/nats-server"}
	served := servesOneOf(names...)
	recorded := ghrepo.MustParse("sjawhar/legion")
	installed := NewInstalled()
	credential := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("cybermonklabs", "example-org")), served,
		chainedRenames, installed, nil, RoleApps{},
		quietBundleLog())

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, recorded)
	if err != nil {
		t.Fatalf("credential: %v", err)
	}
	tokens := bundleTokens(t, bundle)
	want := map[string]string{
		"cybermonklabs": "implement-token-for-cybermonklabs",
		"sjawhar":       "implement-token-for-cybermonklabs",
		"example-org":   "implement-token-for-example-org",
	}
	if !maps.Equal(tokens, want) {
		t.Errorf("tokens = %v, want %v", tokens, want)
	}
	reached := map[string]bool{}
	for _, token := range tokens {
		owner, ok := leaseOwner(token)
		if !ok {
			t.Fatalf("the lease %q names no owner: the fakes render every lease as <app>-token-for-<owner> or <app>-read-for-<owner>", token)
		}
		reached[owner] = true
	}
	for _, repo := range names {
		if owner := strings.ToLower(ghrepo.MustParse(repo).Owner()); !reached[owner] {
			t.Errorf("no lease of the bundle is minted on %s, which serves %s; the bundle holds %v minted on %v",
				owner, strings.ToLower(repo), slices.Sorted(maps.Keys(tokens)), slices.Sorted(maps.Keys(reached)))
		}
	}
	if dirs := GitHubDirs(served, chainedRenames, installed, nil, []AppRole{Implement}, recorded); !heldBy(dirs, bundle) {
		t.Errorf("GitHubDirs = %q, want directories the bundle holds %q, which is what a running pod is compared against", dirs, bundle.DirNames())
	}
}

func TestControllerCredentialIsReadOnlyForEveryOwner(t *testing.T) {
	served := servesOneOf("Cybermonklabs/legion", "cybermonklabs/tools", "acme/widgets")
	renames := ghrepo.MustRenames(legionRename)
	installs := installedOnOwners("acme", "cybermonklabs")
	want := map[string]string{
		"acme":          "review-read-for-acme",
		"cybermonklabs": "review-read-for-cybermonklabs",
		"sjawhar":       "review-read-for-cybermonklabs",
	}
	for asked, def := range map[string]string{"": "acme", "Cybermonklabs": "cybermonklabs", "Sjawhar": "sjawhar"} {
		bundle, err := ControllerCredential(sourceOf(ownerTokens{}, installs), served, renames, nil, nil, quietBundleLog())(context.Background(), asked)
		if err != nil {
			t.Fatalf("ControllerCredential(%q): %v", asked, err)
		}
		if bundle.Default != def {
			t.Errorf("ControllerCredential(%q).Default = %q, want %q", asked, bundle.Default, def)
		}
		if got := bundleTokens(t, bundle); !maps.Equal(got, want) {
			t.Errorf("ControllerCredential(%q) tokens = %v, want %v", asked, got, want)
		}
		if err := bundle.Validate(); err != nil {
			t.Errorf("the bundle does not validate: %v", err)
		}
	}

	var minted []string
	notInstalled := ControllerCredential(sourceOf(countingTokens{minted: &minted}, installs), served, renames, nil, nil, quietBundleLog())
	if _, err := notInstalled(context.Background(), "Not-Installed"); !errors.Is(err, ErrDefaultOwnerNotInstalled) ||
		!strings.Contains(err.Error(), `"not-installed"`) || len(minted) != 0 {
		t.Errorf("the controller asking for an owner the App is not installed on = %v, minted %q; want ErrDefaultOwnerNotInstalled naming it and no mint", err, minted)
	}
	const noOwner = "the review App for controller: the App is installed on no account, so there is no GitHub owner to mint a lease for"
	none := ControllerCredential(sourceOf(ownerTokens{}, installedOnOwners()), servesOneOf(), ghrepo.Renames{}, nil, nil, quietBundleLog())
	if _, err := none(context.Background(), ""); !errors.Is(err, runtime.ErrNoGitHubOwner) || err.Error() != noOwner {
		t.Errorf("a controller bundle of an App installed on no account = %v, want runtime.ErrNoGitHubOwner saying %q", err, noOwner)
	}
}

func TestTheControllerBundleReachesEveryInstalledOwner(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"acme", "globex", "other"}, slug: "legion-reviewer"}
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, "widgets", "gadgets")
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	served := servesOneOf("acme/widgets", "acme/gadgets", "other/thing")
	installed := NewInstalled()

	bundle, err := ControllerCredential(tokens, served, ghrepo.Renames{}, installed, NewLeftOut(), quietBundleLog())(context.Background(), "")
	if err != nil {
		t.Fatalf("the controller's bundle: %v", err)
	}
	if want := []string{"acme", "globex", "other"}; !slices.Equal(bundle.DirNames(), want) || bundle.Default != "acme" {
		t.Fatalf("the controller's bundle holds %q with default %q, want %q from acme", bundle.DirNames(), bundle.Default, want)
	}
	asked := github.exchanges()
	if len(asked) != 3 {
		t.Fatalf("%d exchanges, want one read lease per installed owner", len(asked))
	}
	wantPermissions := map[string]string{
		"actions": "read", "attestations": "read", "checks": "read", "contents": "read",
		"issues": "read", "metadata": "read", "pull_requests": "read", "statuses": "read",
	}
	for i, text := range github.exchangeTexts() {
		keys, repositories, permissions := namedInExchange(t, text)
		if slices.Contains(keys, "repositories") || slices.Contains(keys, "repository_ids") || !maps.Equal(permissions, wantPermissions) {
			t.Errorf("exchange %d asked for %v on %q (keys %q), want %v without a repository restriction", i+1, permissions, repositories, keys, wantPermissions)
		}
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, []AppRole{Review}, ghrepo.Repository{}); !slices.Equal(dirs, bundle.DirNames()) {
		t.Errorf("GitHubDirs for the controller's pod = %q, want the bundle's own %q", dirs, bundle.DirNames())
	}
	if bundle, err := ControllerCredential(tokens, served, ghrepo.Renames{}, nil, nil, quietBundleLog())(context.Background(), "globex"); err != nil ||
		!slices.Equal(bundle.DirNames(), []string{"acme", "globex", "other"}) || bundle.Default != "globex" {
		t.Errorf("the controller asking for globex = %q with default %q, %v; want all installed owners, defaulting to globex", bundle.DirNames(), bundle.Default, err)
	}
	if _, err := ControllerCredential(tokens, served, ghrepo.Renames{}, nil, nil, quietBundleLog())(context.Background(), "initech"); !errors.Is(err, ErrDefaultOwnerNotInstalled) {
		t.Errorf("the controller asking for initech = %v, want ErrDefaultOwnerNotInstalled: the review App is installed on no such account", err)
	}
}

func TestAControllerRefreshKeepsItsDefaultUntilTheInstallationLeaves(t *testing.T) {
	installs := installedOnOwners("alpha", "zeta")
	credential := ControllerCredential(sourceOf(ownerTokens{}, installs), servesOneOf(), ghrepo.Renames{}, nil, nil, quietBundleLog())

	launched, err := credential(context.Background(), "")
	if err != nil || launched.Default != "alpha" || !slices.Equal(launched.DirNames(), []string{"alpha", "zeta"}) {
		t.Fatalf("the launch's bundle = %q with default %q, %v; want both owners, defaulting to alpha", launched.DirNames(), launched.Default, err)
	}
	refreshed, err := credential(context.Background(), launched.Default)
	if err != nil || refreshed.Default != "alpha" || !slices.Equal(refreshed.DirNames(), []string{"alpha", "zeta"}) {
		t.Fatalf("the refresh = %q with default %q, %v; want both owners, still defaulting to alpha", refreshed.DirNames(), refreshed.Default, err)
	}

	installs.owners = []string{"zeta"}
	if _, err := credential(context.Background(), launched.Default); !errors.Is(err, ErrDefaultOwnerNotInstalled) {
		t.Errorf("refresh after alpha's installation left = %v, want ErrDefaultOwnerNotInstalled", err)
	}
	refreshed, err = credential(context.Background(), "")
	if err != nil || refreshed.Default != "zeta" || !slices.Equal(refreshed.DirNames(), []string{"zeta"}) {
		t.Errorf("a new launch after alpha's installation left = %q with default %q, %v; want zeta alone", refreshed.DirNames(), refreshed.Default, err)
	}
	installs.owners = nil
	if _, err := credential(context.Background(), ""); !errors.Is(err, runtime.ErrNoGitHubOwner) {
		t.Errorf("a launch with no installations = %v, want runtime.ErrNoGitHubOwner", err)
	}
}

type countingTokens struct {
	ownerTokens
	minted *[]string
}

func (t countingTokens) Token(ctx context.Context, role AppRole, owner string) (Lease, error) {
	*t.minted = append(*t.minted, strings.ToLower(owner))
	return t.ownerTokens.Token(ctx, role, owner)
}

func (t countingTokens) ReadToken(ctx context.Context, role AppRole, owner string) (Lease, error) {
	*t.minted = append(*t.minted, strings.ToLower(owner)+" read")
	return t.ownerTokens.ReadToken(ctx, role, owner)
}

func TestARefusedLeaseCostsItsOwnersDirectoryAndNotTheBundle(t *testing.T) {
	var minted []string
	log, said := bundleLog()
	names := []string{"sjawhar/legion", "refusedlabs/widgets", "refusedlabs/gadgets"}
	served := servesOneOf(names...)
	tokens := countingTokens{ownerTokens: ownerTokens{unreachable: map[string]bool{"refusedlabs": true}}, minted: &minted}
	credential := GitHubCredential(sourceOf(tokens, installedEverywhere(names...)), served, ghrepo.Renames{}, nil, nil, RoleApps{}, log)

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion"))
	if err != nil {
		t.Fatalf("credential: %v", err)
	}
	want := map[string]string{"sjawhar": "implement-token-for-sjawhar"}
	if got := bundleTokens(t, bundle); !maps.Equal(got, want) {
		t.Errorf("tokens = %v, want %v: the refused owner's directory is left out and the rest of the bundle stands", got, want)
	}
	if err := bundle.Validate(); err != nil {
		t.Errorf("the bundle does not validate: %v", err)
	}
	if asked := []string{"refusedlabs", "sjawhar"}; !slices.Equal(minted, asked) {
		t.Errorf("minted for %v, want %v: the refused owner's lease and the issue owner's, each asked once", minted, asked)
	}
	for _, named := range []string{"app=implement", "owner=refusedlabs"} {
		if count := strings.Count(said.String(), named); count != 1 {
			t.Errorf("the log holds %d lines naming %q, want one:\n%s", count, named, said.String())
		}
	}
}

func TestGitHubCredentialFailsOnARefusedDefaultOwnersLease(t *testing.T) {
	log, said := bundleLog()
	names := []string{"acme/widgets", "sjawhar/legion"}
	served := servesOneOf(names...)
	tokens := ownerTokens{unreachable: map[string]bool{"acme": true}}
	credential := GitHubCredential(sourceOf(tokens, installedEverywhere(names...)), served, ghrepo.Renames{}, nil, nil, RoleApps{}, log)

	bundle, err := credential(context.Background(), "", claim.RoleReviewer, ghrepo.MustParse("acme/widgets"))
	if !errors.Is(err, ErrNarrowingRefused) || len(bundle.Dirs) != 0 {
		t.Fatalf("a refused default owner's lease = %+v, %v; want no bundle and the refusal", bundle, err)
	}
	for _, named := range []string{"review", string(claim.RoleReviewer), "acme"} {
		if !strings.Contains(err.Error(), named) {
			t.Errorf("the refusal does not name %q: %v", named, err)
		}
	}
	if said.Len() != 0 {
		t.Errorf("the log holds %q, want nothing: a bundle nothing was served from leaves no directory out", said.String())
	}
}

func TestABundleTakesItsDefaultFromTheOwnersTheMintAnsweredFor(t *testing.T) {
	names := []string{"defaultlabs/widgets", "sjawhar/legion"}
	served := servesOneOf(names...)
	tokens := ownerTokens{unreachable: map[string]bool{"defaultlabs": true}}
	credential := GitHubCredential(sourceOf(tokens, installedEverywhere(names...)), served, ghrepo.Renames{}, nil, NewLeftOut(), RoleApps{}, quietBundleLog())

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.Repository{})
	if err != nil {
		t.Fatalf("a bundle whose first owner is refused: %v", err)
	}
	if bundle.Default != "sjawhar" {
		t.Errorf("the default is %q, want sjawhar: defaultlabs answered for nothing", bundle.Default)
	}
	if want := []string{"sjawhar"}; !slices.Equal(bundle.DirNames(), want) {
		t.Errorf("directories = %q, want %q", bundle.DirNames(), want)
	}
	if err := bundle.Validate(); err != nil {
		t.Errorf("the bundle does not validate: %v", err)
	}
}

func TestABundleRefusesADefaultOwnerGitHubRefusesEveryLeaseOf(t *testing.T) {
	names := []string{"deflabs/widgets", "deflabs/gadgets", "sjawhar/legion"}
	served := servesOneOf(names...)
	tokens := ownerTokens{unreachable: map[string]bool{"deflabs": true}}
	left := NewLeftOut()

	controller := ControllerCredential(sourceOf(tokens, installedEverywhere(names...)), served, ghrepo.Renames{}, nil, left, quietBundleLog())
	bundle, err := controller(context.Background(), "Deflabs")
	if !errors.Is(err, ErrNarrowingRefused) || len(bundle.Dirs) != 0 {
		t.Fatalf("the controller's bundle on a refused default owner = %+v, %v; want no bundle and ErrNarrowingRefused", bundle, err)
	}
	if !strings.Contains(err.Error(), "deflabs") {
		t.Errorf("the refusal does not name the owner: %v", err)
	}
	if _, err := controller(context.Background(), "sjawhar"); err != nil {
		t.Errorf("the controller asking for an owner that answers = %v, want its bundle", err)
	}
}

const refusedNarrowingAnswer = `{"message":"The permissions requested are not granted to this installation."}`

func TestADirectoryGitHubRefusesIsLeftOutAndHeldAgainOnceGitHubAnswers(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	grants := false
	github := &keyModeGitHub{owners: []string{"acme", "sjawhar"}, slug: "legion-implementer"}
	github.refuses = func(owner string) bool { return !grants && owner == "acme" }
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	served := servesOneOf("acme/gadgets", "acme/widgets", "sjawhar/legion")
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, NewInstalled(), NewLeftOut(), RoleApps{}, quietBundleLog())

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion"))
	if err != nil {
		t.Fatalf("the implementer's bundle while acme's lease is refused: %v", err)
	}
	if want := []string{"sjawhar"}; !slices.Equal(bundle.DirNames(), want) {
		t.Fatalf("the bundle holds %q, want %q: the refused owner's directory is left out", bundle.DirNames(), want)
	}
	if asked := github.exchanges(); len(asked) != 2 {
		t.Fatalf("%d exchanges, want the refused owner's lease and the issue owner's", len(asked))
	}

	now = now.Add(narrowingRefusalWindow - time.Minute)
	if _, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion")); err != nil {
		t.Fatalf("the second bundle inside the window: %v", err)
	}
	if asked := github.exchanges(); len(asked) != 2 {
		t.Errorf("%d exchanges, want none added: inside the window the refusal and the lease are both served from the Manager", len(asked))
	}

	grants = true
	now = now.Add(2 * time.Minute)
	bundle, err = credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion"))
	if err != nil {
		t.Fatalf("the bundle once the account granted the lease: %v", err)
	}
	if want := []string{"acme", "sjawhar"}; !slices.Equal(bundle.DirNames(), want) {
		t.Errorf("the bundle holds %q, want %q: past the window the owner's lease is asked for again", bundle.DirNames(), want)
	}
	if err := bundle.Validate(); err != nil {
		t.Errorf("the bundle does not validate: %v", err)
	}
}

func TestADirectoryIsServedFromTheOwnersCachedLeaseUntilItNearsExpiry(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	reaches := true
	github := &keyModeGitHub{owners: []string{"cachedlabs", "sjawhar"}, slug: "legion-implementer"}
	github.refuses = func(owner string) bool { return !reaches && owner == "cachedlabs" }
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	served := servesOneOf("cachedlabs/gadgets", "cachedlabs/widgets", "sjawhar/legion")
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, NewInstalled(), NewLeftOut(), RoleApps{}, quietBundleLog())

	cached, err := tokens.Token(context.Background(), Implement, "cachedlabs")
	if err != nil {
		t.Fatalf("the lease an earlier bundle minted for cachedlabs: %v", err)
	}

	reaches = false
	now = now.Add(time.Minute)
	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion"))
	if err != nil {
		t.Fatalf("the implementer's bundle once the account dropped the grant on cachedlabs: %v", err)
	}
	if got := bundleTokens(t, bundle)["cachedlabs"]; got != cached.Token {
		t.Errorf("cachedlabs' directory holds %q, want the cached lease %q", got, cached.Token)
	}
	if err := bundle.Validate(); err != nil {
		t.Errorf("the bundle does not validate: %v", err)
	}

	now = now.Add(40 * time.Minute)
	bundle, err = credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion"))
	if err != nil {
		t.Fatalf("the implementer's bundle once the cached lease neared its expiry: %v", err)
	}
	if want := []string{"sjawhar"}; !slices.Equal(bundle.DirNames(), want) {
		t.Errorf("the bundle holds %q, want %q: the directory goes with the lease that stood for it", bundle.DirNames(), want)
	}
}

func TestADirectoryLeftOutIsRecordedForTheDriftCheck(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"gonelabs", "sjawhar"}, slug: "legion-implementer"}
	github.refuses = func(owner string) bool { return owner == "gonelabs" }
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	log, _ := bundleLog()
	served := servesOneOf("gonelabs/gadgets", "gonelabs/widgets", "sjawhar/legion")
	installed, left := NewInstalled(), NewLeftOut()
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, installed, left, RoleApps{}, log)

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion"))
	if err != nil {
		t.Fatalf("the implementer's bundle once the App's installation refuses an owner: %v", err)
	}
	if want := []string{"sjawhar"}; !slices.Equal(bundle.DirNames(), want) {
		t.Errorf("the bundle holds %q, want %q: the owner's directory left out and the issue owner's whole", bundle.DirNames(), want)
	}
	if err := bundle.Validate(); err != nil {
		t.Errorf("the bundle does not validate: %v", err)
	}
	dirs := GitHubDirs(served, ghrepo.Renames{}, installed, left, []AppRole{Implement}, ghrepo.MustParse("sjawhar/legion"))
	if !slices.Equal(dirs, bundle.DirNames()) {
		t.Errorf("GitHubDirs = %q, want the bundle's own directories %q", dirs, bundle.DirNames())
	}
}

type troubledTokens struct{ ownerTokens }

func (troubledTokens) Token(context.Context, AppRole, string) (Lease, error) {
	return Lease{}, &TransientError{Err: fmt.Errorf("%w: GitHub App token exchange failed (422)", ErrNarrowingRefused)}
}

func TestGitHubsTroubleThatReadsAsARefusalFailsTheBundleAndLeavesNothingOut(t *testing.T) {
	log, said := bundleLog()
	installed, left := NewInstalled(), NewLeftOut()
	names := []string{"acme/gadgets", "acme/widgets", "sjawhar/legion"}
	served := servesOneOf(names...)
	credential := GitHubCredential(sourceOf(troubledTokens{}, installedEverywhere(names...)), served, ghrepo.Renames{}, installed, left, RoleApps{}, log)

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion"))
	var trouble *TransientError
	if !errors.As(err, &trouble) {
		t.Fatalf("the implementer's bundle under GitHub's trouble = %v, %v; want the trouble, so the caller asks again", bundle, err)
	}
	if said.Len() != 0 {
		t.Errorf("the log holds a left-out line for a refusal that is GitHub's trouble:\n%s", said.String())
	}
	dirs := GitHubDirs(served, ghrepo.Renames{}, installed, left, []AppRole{Implement}, ghrepo.MustParse("sjawhar/legion"))
	for _, want := range []string{"acme", "sjawhar"} {
		if !slices.Contains(dirs, want) {
			t.Errorf("the directories a bundle would hold are %v, want %s among them: nothing is recorded left out", dirs, want)
		}
	}
}

func TestGitHubDirsAnswersFromWhatTheLastBundleOfEachAppRead(t *testing.T) {
	served := servesOneOf("sjawhar/legion", "acme/widgets")
	issue := ghrepo.MustParse("sjawhar/legion")
	installed := NewInstalled()
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, Roles, issue); dirs != nil {
		t.Errorf("GitHubDirs before any bundle = %q, want none: nothing has been read for either App", dirs)
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, nil, nil, Roles, issue); dirs != nil {
		t.Errorf("GitHubDirs with no record = %q, want none", dirs)
	}

	implement := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("acme", "sjawhar")), served, ghrepo.Renames{}, installed, nil, RoleApps{}, quietBundleLog())
	if _, err := implement(context.Background(), "", claim.RoleImplementer, issue); err != nil {
		t.Fatalf("the implementer's bundle: %v", err)
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, Roles, issue); dirs != nil {
		t.Errorf("GitHubDirs = %q, want none while no bundle of the review App has been built", dirs)
	}
	if want := []string{"acme", "sjawhar"}; !slices.Equal(GitHubDirs(served, ghrepo.Renames{}, installed, nil, []AppRole{Implement}, ghrepo.Repository{}), want) {
		t.Errorf("GitHubDirs without a repository for the implement App = %q, want %q",
			GitHubDirs(served, ghrepo.Renames{}, installed, nil, []AppRole{Implement}, ghrepo.Repository{}), want)
	}
	if want := []string{"acme", "sjawhar"}; !slices.Equal(GitHubDirs(served, ghrepo.Renames{}, installed, nil, []AppRole{Implement}, issue), want) {
		t.Errorf("GitHubDirs of %s for the implement App = %q, want all installed owners %q",
			issue, GitHubDirs(served, ghrepo.Renames{}, installed, nil, []AppRole{Implement}, issue), want)
	}

	review := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("sjawhar")), served, ghrepo.Renames{}, installed, nil, RoleApps{}, quietBundleLog())
	if _, err := review(context.Background(), "", claim.RoleReviewer, issue); err != nil {
		t.Fatalf("the reviewer's bundle: %v", err)
	}
	if want := []string{"sjawhar"}; !slices.Equal(GitHubDirs(served, ghrepo.Renames{}, installed, nil, Roles, ghrepo.Repository{}), want) {
		t.Errorf("GitHubDirs for a pod of both Apps = %q, want %q: an owner one App is not installed on is in no pod of both",
			GitHubDirs(served, ghrepo.Renames{}, installed, nil, Roles, ghrepo.Repository{}), want)
	}
	if want := []string{"sjawhar"}; !slices.Equal(GitHubDirs(served, ghrepo.Renames{}, installed, nil, []AppRole{Review}, issue), want) {
		t.Errorf("GitHubDirs for the review App alone = %q, want %q",
			GitHubDirs(served, ghrepo.Renames{}, installed, nil, []AppRole{Review}, issue), want)
	}
}

func TestTheBootsReadOfEachAppIsNoSetAPodIsComparedAgainst(t *testing.T) {
	served := servesOneOf("sjawhar/legion", "acme/widgets")
	issue := ghrepo.MustParse("sjawhar/legion")
	installed := NewInstalled()
	booted := []string{"acme", "globex"}
	for _, role := range Roles {
		installed.RecordProof(role, booted)
	}
	for _, roles := range [][]AppRole{Roles, {Implement}, {Review}} {
		if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, roles, issue); dirs != nil {
			t.Errorf("GitHubDirs for %v after the boot's proof alone = %q, want none: no bundle of those Apps has been built", roles, dirs)
		}
	}
	for _, role := range Roles {
		if owners, read := installed.Owners(role); !read || !slices.Equal(owners, booted) {
			t.Errorf("Owners(%s) after the boot's proof = %q (read %v), want %q: a launch's addressing names its App's owners from the first launch on",
				role, owners, read, booted)
		}
		if dirs := AddressingDirs(served, ghrepo.Renames{}, installed, nil, role, ghrepo.Repository{}); !slices.Equal(dirs, booted) {
			t.Errorf("AddressingDirs(%s) after the boot's proof = %q, want %q", role, dirs, booted)
		}
	}

	implement := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("acme", "sjawhar")), served, ghrepo.Renames{}, installed, nil, RoleApps{}, quietBundleLog())
	bundle, err := implement(context.Background(), "", claim.RoleImplementer, issue)
	if err != nil {
		t.Fatalf("the implementer's bundle: %v", err)
	}
	if owners, _ := installed.Owners(Implement); !slices.Equal(owners, []string{"acme", "sjawhar"}) {
		t.Errorf("Owners(implement) after its bundle = %q, want the bundle's read, acme and sjawhar", owners)
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, []AppRole{Implement}, issue); !slices.Equal(dirs, []string{"acme", "sjawhar"}) || !heldBy(dirs, bundle) {
		t.Errorf("GitHubDirs for the implement App after its bundle = %q, want the bundle's own %q", dirs, bundle.DirNames())
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, Roles, issue); dirs != nil {
		t.Errorf("GitHubDirs for a pod of both Apps = %q, want none: the review App has the boot's read alone", dirs)
	}
	if owners, _ := installed.Owners(Review); !slices.Equal(owners, booted) {
		t.Errorf("Owners(review) = %q, want the boot's %q: no bundle of the review App has been built", owners, booted)
	}
	for app, want := range map[AppRole][]string{Implement: {"acme", "sjawhar"}, Review: booted} {
		if dirs := AddressingDirs(served, ghrepo.Renames{}, installed, nil, app, ghrepo.Repository{}); !slices.Equal(dirs, want) {
			t.Errorf("AddressingDirs(%s) after the implement App's bundle = %q, want %q", app, dirs, want)
		}
	}

	review := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("acme", "sjawhar")), served, ghrepo.Renames{}, installed, nil, RoleApps{}, quietBundleLog())
	reviewed, err := review(context.Background(), "", claim.RoleReviewer, issue)
	if err != nil {
		t.Fatalf("the reviewer's bundle: %v", err)
	}
	for name, dirs := range map[string][]string{
		"GitHubDirs":                GitHubDirs(served, ghrepo.Renames{}, installed, nil, Roles, ghrepo.Repository{}),
		"AddressingDirs for review": AddressingDirs(served, ghrepo.Renames{}, installed, nil, Review, ghrepo.Repository{}),
	} {
		if !slices.Equal(dirs, reviewed.DirNames()) {
			t.Errorf("%s of the project for a pod of both Apps after both bundles = %q, want what both bundles read %q", name, dirs, reviewed.DirNames())
		}
	}
}

func leftOutLines(said *bytes.Buffer, owner string) []string {
	var lines []string
	for _, line := range strings.Split(said.String(), "\n") {
		if strings.Contains(line, " owner="+owner+" ") {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestASuspendedInstallationIsSkippedAtDiscovery(t *testing.T) {
	now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"acme", "pausedlabs", "sjawhar"}, slug: "legion-implementer",
		suspended: map[string]bool{"pausedlabs": true}}
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	log, said := bundleLog()
	served := servesOneOf("acme/widgets", "pausedlabs/gadgets", "sjawhar/legion")
	installed, left := NewInstalled(), NewLeftOut()
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, installed, left, RoleApps{}, log)
	issue := ghrepo.MustParse("sjawhar/legion")

	if owners, err := tokens.InstalledOwners(context.Background(), Implement); err != nil || !slices.Equal(owners, []string{"acme", "sjawhar"}) {
		t.Fatalf("InstalledOwners = %q, %v; want acme and sjawhar: a suspended installation serves nothing", owners, err)
	}
	bundle, err := credential(context.Background(), "", claim.RoleImplementer, issue)
	if err != nil {
		t.Fatalf("the implementer's bundle beside a suspended installation: %v", err)
	}
	if want := []string{"acme", "sjawhar"}; !slices.Equal(bundle.DirNames(), want) || bundle.Default != "sjawhar" {
		t.Fatalf("the bundle holds %q with default %q, want %q served from sjawhar", bundle.DirNames(), bundle.Default, want)
	}
	if asked := github.exchanges(); len(asked) != 2 {
		t.Errorf("%d token requests, want acme's and sjawhar's alone: none is asked of a suspended installation", len(asked))
	}
	if said.Len() != 0 {
		t.Errorf("the log holds %q, want nothing: a suspended installation is no directory left out", said.String())
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, left, []AppRole{Implement}, issue); !slices.Equal(dirs, []string{"acme", "sjawhar"}) || !heldBy(dirs, bundle) {
		t.Errorf("GitHubDirs = %q, want the bundle's own directories %q", dirs, bundle.DirNames())
	}
	if err := bundle.Validate(); err != nil {
		t.Errorf("the bundle does not validate: %v", err)
	}
}

func TestAFailedMintForAnotherOwnerLeavesThatDirectoryOut(t *testing.T) {
	now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"forbiddenlabs", "grantlesslabs", "sjawhar"}, slug: "legion-implementer"}
	github.forbids = func(owner string) bool { return owner == "forbiddenlabs" }
	github.granted = func(installation string, _ int) (int, string) {
		if github.ownerOf(installation) == "grantlesslabs" {
			return http.StatusOK, installationGranting(installation, map[string]string{"pages": "write"})
		}
		return http.StatusOK, installationGranting(installation, grantedEverythingAsked)
	}
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	log, said := bundleLog()
	served := servesOneOf("sjawhar/legion")
	installed, left := NewInstalled(), NewLeftOut()
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, installed, left, RoleApps{}, log)
	issue := ghrepo.MustParse("sjawhar/legion")

	for build := range 2 {
		bundle, err := credential(context.Background(), "", claim.RoleImplementer, issue)
		if err != nil {
			t.Fatalf("build %d of the implementer's bundle beside two owners whose mint fails: %v", build+1, err)
		}
		if want := []string{"sjawhar"}; !slices.Equal(bundle.DirNames(), want) || bundle.Default != "sjawhar" {
			t.Fatalf("build %d holds %q with default %q, want %q served from sjawhar", build+1, bundle.DirNames(), bundle.Default, want)
		}
		if err := bundle.Validate(); err != nil {
			t.Errorf("build %d does not validate: %v", build+1, err)
		}
		if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, left, []AppRole{Implement}, issue); !slices.Equal(dirs, bundle.DirNames()) {
			t.Errorf("build %d: GitHubDirs = %q, want the bundle's own directories %q: both owners are recorded left out", build+1, dirs, bundle.DirNames())
		}
	}
	for owner, status := range map[string]string{"forbiddenlabs": "the installation is suspended", "grantlesslabs": "is granted none of the permissions"} {
		lines := leftOutLines(said, owner)
		if len(lines) != 1 || !strings.Contains(lines[0], "level=WARN") || !strings.Contains(lines[0], "app=implement") || !strings.Contains(lines[0], status) {
			t.Errorf("the log holds %q for %s, want one warning naming the implement App and %q:\n%s", lines, owner, status, said.String())
		}
	}
	if strings.Contains(said.String(), "ghs_") {
		t.Errorf("the log carries a token:\n%s", said.String())
	}
}

func TestAFailedMintForTheIssuesOwnOwnerFailsTheBundle(t *testing.T) {
	now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"acme", "ownlabs", "zedlabs"}, slug: "legion-implementer"}
	github.forbids = func(owner string) bool { return owner == "acme" || owner == "ownlabs" }
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	log, said := bundleLog()
	served := servesOneOf("ownlabs/widgets")
	installed, left := NewInstalled(), NewLeftOut()
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, installed, left, RoleApps{}, log)
	issue := ghrepo.MustParse("ownlabs/widgets")

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, issue)
	if err == nil || len(bundle.Dirs) != 0 {
		t.Fatalf("a bundle whose own owner's installation is suspended = %q, %v; want no bundle and the failure", bundle.DirNames(), err)
	}
	for _, named := range []string{"ownlabs", string(Implement), string(claim.RoleImplementer), "suspended"} {
		if !strings.Contains(err.Error(), named) {
			t.Errorf("the failure does not name %q: %v", named, err)
		}
	}
	if said.Len() != 0 {
		t.Errorf("the log holds %q, want nothing: a bundle nothing was served from leaves nothing out", said.String())
	}
	if dirs, want := GitHubDirs(served, ghrepo.Renames{}, installed, left, []AppRole{Implement}, issue), []string{"acme", "ownlabs", "zedlabs"}; !slices.Equal(dirs, want) {
		t.Errorf("GitHubDirs = %q, want %q: nothing is recorded left out of a bundle that failed", dirs, want)
	}
}

func TestABundleDefaultsToTheDirectoryItsIssuesRepositoryRoutesTo(t *testing.T) {
	served := servesOneOf("Cybermonklabs/legion", "sjawhar/oh-my-pi")
	renames := ghrepo.MustRenames(legionRename)
	credential := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("cybermonklabs", "sjawhar")), served, renames,
		NewInstalled(), NewLeftOut(), RoleApps{},
		quietBundleLog())

	for _, tc := range []struct {
		recorded, def, token string
	}{
		{"sjawhar/legion", "cybermonklabs", "implement-token-for-cybermonklabs"},
		{"Sjawhar/Legion", "cybermonklabs", "implement-token-for-cybermonklabs"},
		{"cybermonklabs/legion", "cybermonklabs", "implement-token-for-cybermonklabs"},
		{"sjawhar/oh-my-pi", "sjawhar", "implement-token-for-sjawhar"},
	} {
		t.Run(tc.recorded, func(t *testing.T) {
			recorded := ghrepo.MustParse(tc.recorded)
			bundle, err := credential(context.Background(), "", claim.RoleImplementer, recorded)
			if err != nil {
				t.Fatalf("credential: %v", err)
			}
			if bundle.Default != tc.def {
				t.Errorf("Default = %q, want %q", bundle.Default, tc.def)
			}
			if token := bundleTokens(t, bundle)[bundle.Default]; token != tc.token {
				t.Errorf("the default directory %s holds %q, want %q", bundle.Default, token, tc.token)
			}
			if dir, _, _ := ghconfig.RouteDir(bundle.Pairs, recorded.Owner(), recorded.Name()); dir != bundle.Default {
				t.Errorf("the bundle's pairs route %s to %q and its default is %q: GH_CONFIG_DIR must be the directory the wrappers answer the repository from", recorded, dir, bundle.Default)
			}
			if want := []string{"cybermonklabs", "sjawhar"}; !slices.Equal(bundle.DirNames(), want) {
				t.Errorf("the bundle holds %q, want %q: the default moves no directory", bundle.DirNames(), want)
			}
			if err := bundle.Validate(); err != nil {
				t.Errorf("the bundle does not validate: %v", err)
			}
		})
	}
}

type endedTokens struct {
	ownerTokens
	own string
}

func (t endedTokens) Token(ctx context.Context, role AppRole, owner string) (Lease, error) {
	if !strings.EqualFold(owner, t.own) && ctx.Err() != nil {
		return Lease{}, ctx.Err()
	}
	return t.ownerTokens.Token(ctx, role, owner)
}

func TestAMintTheCallersContextEndedLeavesNothingOut(t *testing.T) {
	log, said := bundleLog()
	served := servesOneOf("sjawhar/legion")
	installed, left := NewInstalled(), NewLeftOut()
	credential := GitHubCredential(sourceOf(endedTokens{own: "sjawhar"}, installedOnOwners("endedlabs", "sjawhar")), served,
		ghrepo.Renames{}, installed, left, RoleApps{},
		log)

	ended, cancel := context.WithCancel(context.Background())
	cancel()

	issue := ghrepo.MustParse("sjawhar/legion")
	if bundle, err := credential(ended, "", claim.RoleImplementer, issue); !errors.Is(err, context.Canceled) || len(bundle.Dirs) != 0 {
		t.Fatalf("a bundle whose caller went away = %q, %v; want no bundle and the context's end", bundle.DirNames(), err)
	}
	if said.Len() != 0 {
		t.Errorf("the log holds %q, want nothing said of an owner nobody answered for", said.String())
	}
	if dirs, want := GitHubDirs(served, ghrepo.Renames{}, installed, left, []AppRole{Implement}, issue), []string{"endedlabs", "sjawhar"}; !slices.Equal(dirs, want) {
		t.Errorf("GitHubDirs = %q, want %q: nothing is recorded left out", dirs, want)
	}
}

func TestAMintLeavesADirectoryOutOnlyOverAnAnswerAboutTheInstallation(t *testing.T) {
	for _, tc := range []struct {
		name, owner string
		suspended   bool
		answer      func(w http.ResponseWriter)
		leftOut     bool
	}{
		{name: "an installation whose read says it is suspended", owner: "pausedmintlabs", suspended: true, leftOut: true},
		{name: "a 403 whose message names a suspension the read did not", owner: "racedlabs", answer: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"This installation has been suspended","status":"403"}`)
		}},
		{name: "a 403 that is GitHub's secondary rate limit", owner: "limitedlabs", answer: func(w http.ResponseWriter) {
			w.Header().Set("X-RateLimit-Remaining", "4321")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
		}},
		{name: "a 502", owner: "brokenlabs", answer: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"message":"Server Error"}`)
		}},
		{name: "no answer at all", owner: "droppedlabs", answer: func(w http.ResponseWriter) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
			var stderr bytes.Buffer
			github := &keyModeGitHub{owners: []string{tc.owner, "sjawhar"}, slug: "legion-implementer"}
			github.forbids = func(owner string) bool { return tc.suspended && owner == tc.owner }
			github.answers = func(w http.ResponseWriter, owner string) bool {
				if tc.answer == nil || owner != tc.owner {
					return false
				}
				tc.answer(w)
				return true
			}
			github.answer = func(exchange int, body accessTokensBody) (int, string) {
				return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions)
			}
			tokens := keyModeManager(t, github, &now, &stderr)
			log, said := bundleLog()
			served := servesOneOf("sjawhar/legion")
			installed, left := NewInstalled(), NewLeftOut()
			issue := ghrepo.MustParse("sjawhar/legion")

			bundle, err := GitHubCredential(tokens, served, ghrepo.Renames{}, installed, left, RoleApps{}, log)(context.Background(), "", claim.RoleImplementer, issue)
			dirs := GitHubDirs(served, ghrepo.Renames{}, installed, left, []AppRole{Implement}, issue)
			if tc.leftOut {
				if err != nil || !slices.Equal(bundle.DirNames(), []string{"sjawhar"}) {
					t.Fatalf("the bundle = %q, %v; want sjawhar's directory alone, %s's left out", bundle.DirNames(), err, tc.owner)
				}
				if lines := leftOutLines(said, tc.owner); len(lines) != 1 || !strings.Contains(lines[0], "reason=suspended") {
					t.Errorf("the log holds %q for %s, want one line naming the suspension", lines, tc.owner)
				}
				if !slices.Equal(dirs, []string{"sjawhar"}) {
					t.Errorf("GitHubDirs = %q, want %s recorded left out", dirs, tc.owner)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.owner) || len(bundle.Dirs) != 0 {
				t.Fatalf("the bundle = %q, %v; want no bundle and the failure naming %s", bundle.DirNames(), err, tc.owner)
			}
			if said.Len() != 0 {
				t.Errorf("the log holds %q, want nothing: GitHub's trouble leaves no directory out", said.String())
			}
			if want := slices.Sorted(slices.Values([]string{tc.owner, "sjawhar"})); !slices.Equal(dirs, want) {
				t.Errorf("GitHubDirs = %q, want %q: nothing is recorded left out", dirs, want)
			}
		})
	}
}

func TestRetroKeepsAReadOnlyLeaseBesideAReviewersWritableLease(t *testing.T) {
	t.Parallel()
	const retro claim.Role = "retro"
	const issue = "ACME-2"
	repo := ghrepo.MustParse("acme/widgets")
	apps := RoleApps{Plan: func(context.Context, string, claim.Role) (Planned, error) {
		return Planned{Defines: true, Type: "review"}, nil
	}}
	bundles := GitHubBundles(sourceOf(ownerTokens{}, installedOnOwners("acme")), servesOneOf(repo.String()),
		ghrepo.Renames{}, NewInstalled(), nil, apps, quietBundleLog())
	read := func(b *Bundles, role claim.Role, want string) {
		t.Helper()
		bundle, err := b.Bundle(t.Context(), issue, role, repo)
		if err != nil {
			t.Fatalf("mint the GitHub bundle for %s: %v", role, err)
		}
		if got := bundleTokens(t, bundle)[bundle.Default]; got != want {
			t.Errorf("%s bundle uses %q, want %q", role, got, want)
		}
	}
	first := bundles()
	read(first, claim.RoleReviewer, "review-token-for-acme")
	read(first, retro, "review-read-for-acme")
	refresh := bundles()
	read(refresh, retro, "review-read-for-acme")
	read(refresh, claim.RoleReviewer, "review-token-for-acme")
}
