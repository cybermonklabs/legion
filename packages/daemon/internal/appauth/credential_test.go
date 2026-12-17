package appauth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// ownerTokens names each lease for the App, what kind of lease it is and the owner whose
// installation mints it, the repositories it names left out, so a test reads which mint answered
// for which directory. refuse is an owner the App is installed on none of,
// every mint for it answering ErrNotInstalled, and unreachable names the owners the App's installation
// cannot mint for, as GitHub's 422 says it: the key `<owner>` refuses both of that owner's
// leases, which is what leaves an owner's directory out of a role's bundle, and `<owner> read`
// refuses its reading lease alone, which leaves that owner out of a controller's bundle while
// the role's own lease of the same owner stands.
type ownerTokens struct {
	refuse      string
	unreachable map[string]bool
}

// refusesNarrowing reports that the App's installation on owner mints no lease of this kind, as
// a 422 says it: GitHub refuses the request whole and mints nothing.
func (t ownerTokens) refusesNarrowing(owner string, read bool) error {
	named := strings.ToLower(owner)
	if t.unreachable[named] || (read && t.unreachable[named+" read"]) {
		return fmt.Errorf("%w (permissions contents: read)", ErrNarrowingRefused)
	}
	return nil
}

func (t ownerTokens) Token(_ context.Context, role AppRole, owner string, _ []string) (Lease, error) {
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

func (t ownerTokens) ReadToken(_ context.Context, role AppRole, owner string, _ []string) (Lease, error) {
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

// installedOn is the owner accounts an App is installed on, which a bundle reads at every build
// (OwnerInstallations): the daemon's own reader makes a read for each call (InstalledOwners), so
// this one counts its reads and may be given an owner between two builds. fail is what every
// read answers instead, which is the bundle's own failure.
type installedOn struct {
	mu     sync.Mutex
	owners []string
	fail   error
	reads  int
}

// installedOnOwners is an App installed on owners and nothing else.
func installedOnOwners(owners ...string) *installedOn { return &installedOn{owners: owners} }

// installedEverywhere is an App installed on every owner of names, which is the ordinary
// deployment and what a test that is not about the two differing wants.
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

// sourceOf is tokens and installs as the one Source a credential takes, which the Manager is by
// itself: a test names the two apart, since which mint answers and where the App is installed
// are what its cases change one at a time.
func sourceOf(tokens Tokens, installs OwnerInstallations) Source {
	return struct {
		Tokens
		OwnerInstallations
	}{tokens, installs}
}

// claimsOf records names for every claim, as the daemon's reader of a claim's repositories does
// for one whose issue's pull requests are in them (ClaimRepositories).
func claimsOf(names ...string) ClaimRepositories {
	return func(context.Context, string, claim.Role) ([]ghrepo.Repository, error) {
		repos := make([]ghrepo.Repository, 0, len(names))
		for _, name := range names {
			repos = append(repos, ghrepo.MustParse(name))
		}
		return repos, nil
	}
}

// projectOf is the project's live repositories, names, as the daemon's repository state answers
// them for the controller's bundle (ControllerCredential).
func projectOf(names ...string) func() []ghrepo.Repository {
	return func() []ghrepo.Repository {
		repos := make([]ghrepo.Repository, 0, len(names))
		for _, name := range names {
			repos = append(repos, ghrepo.MustParse(name))
		}
		return repos
	}
}

// heldBy reports that every directory dirs names is one bundle holds: the drift check compares
// one way (GitHubDirs), so a bundle may hold more than it names, never less.
func heldBy(dirs []string, bundle ghconfig.Bundle) bool {
	return !slices.ContainsFunc(dirs, func(dir string) bool { _, held := bundle.Dirs[dir]; return !held })
}

// bundleLog is a logger a test reads what a bundle said on, and the lines it holds.
func bundleLog() (*slog.Logger, *bytes.Buffer) {
	said := &bytes.Buffer{}
	return slog.New(slog.NewTextHandler(said, &slog.HandlerOptions{Level: slog.LevelWarn})), said
}

// quietBundleLog is the logger of a test that reads no line of its own.
func quietBundleLog() *slog.Logger {
	log, _ := bundleLog()
	return log
}

// bundleTokens is each directory's token in bundle.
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

// servesOneOf is the rename rule's served predicate over names, as the daemon's repository state
// answers it (repositories.servesRepository): a repository is served when it is one of names,
// compared without case as GitHub compares names, which is a name both role Apps answered
// installed on.
func servesOneOf(names ...string) func(ghrepo.Repository) bool {
	served := make([]ghrepo.Repository, 0, len(names))
	for _, name := range names {
		served = append(served, ghrepo.MustParse(name))
	}
	return func(repo ghrepo.Repository) bool {
		return slices.ContainsFunc(served, func(name ghrepo.Repository) bool { return strings.EqualFold(name.String(), repo.String()) })
	}
}

// A role's gh bundle holds at most one directory per owner account its App is installed on, and
// nothing smaller, and only for an owner a repository of its claim is of: the repository it is
// built for and those the daemon records for the claim (ClaimRepositories). Each holds that
// owner's installation lease of those repositories, asked for at the role's own permissions, the
// implement App's write set or the review App's review set. A repository outside the served names
// still makes its owner's directory the default, since a role's repository is its issue's, from
// the daemon's own record. A call that names no repository holds the directories of its claim's
// recorded repositories and takes the first owner sorted as its default. A mint that fails for the
// issue's own owner fails the bundle, naming that owner, while one for any other owner leaves that
// owner's directory out; an App installed nowhere, or a claim naming no repository, has no bundle.
// The drift check names the directories of the repository the bundle is built for, each of which
// the bundle holds.
func TestGitHubCredentialBundlesEveryOwnerTheAppIsInstalledOn(t *testing.T) {
	served := servesOneOf("sjawhar/legion", "Acme/widgets", "acme/gadgets")
	installed := NewInstalled()
	// The App is installed on both accounts the served names hold, spelled as GitHub spells them:
	// every directory is lowercased, whatever case the account's login carries.
	installs := installedOnOwners("Acme", "sjawhar")
	claims := claimsOf("acme/gadgets", "sjawhar/legion")
	credential := GitHubCredential(sourceOf(ownerTokens{}, installs), served, ghrepo.Renames{}, installed, nil, RoleApps{}, claims, quietBundleLog())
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
		{"a merger on a repository outside the set", claim.RoleMerger, ghrepo.MustParse("Other/thing"), "other",
			map[string]string{
				"acme":    "implement-token-for-acme",
				"other":   "implement-token-for-other",
				"sjawhar": "implement-token-for-sjawhar",
			}, "implement"},
		{"a claim the daemon records no repository for", claim.RoleController, ghrepo.Repository{}, "acme",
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
			app, err := AppRoleFor(tc.role, nil, Planned{})
			if err != nil {
				t.Fatal(err)
			}
			roles := []AppRole{app}
			if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, nil, roles, tc.repo); !heldBy(dirs, bundle) ||
				(!tc.repo.IsZero() && !slices.Contains(dirs, tc.def)) {
				t.Errorf("GitHubDirs = %q, want the default %q among them and each one the bundle holds %q", dirs, tc.def, bundle.DirNames())
			}
		})
	}

	refused := GitHubCredential(sourceOf(ownerTokens{refuse: "acme"}, installs), served, ghrepo.Renames{}, nil, nil, RoleApps{}, claims, quietBundleLog())
	if _, err := refused(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("acme/widgets")); err == nil ||
		!strings.Contains(err.Error(), "acme") || !strings.Contains(err.Error(), string(claim.RoleImplementer)) {
		t.Errorf("a mint that fails for the issue's own owner = %v, want an error naming the owner and the role", err)
	}
	other, err := GitHubCredential(sourceOf(ownerTokens{refuse: "sjawhar"}, installs), served, ghrepo.Renames{}, nil, nil, RoleApps{}, claims, quietBundleLog())(
		context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("acme/widgets"))

	if err != nil || !slices.Equal(other.DirNames(), []string{"acme"}) || other.Default != "acme" {
		t.Errorf("a mint that fails for another owner = %q (default %q), %v; want acme's directory alone, served", other.DirNames(), other.Default, err)
	}
	alone, err := GitHubCredential(sourceOf(ownerTokens{}, installs), served, ghrepo.Renames{}, nil, nil, RoleApps{}, nil, quietBundleLog())(
		context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("acme/widgets"))
	if err != nil || !slices.Equal(alone.DirNames(), []string{"acme"}) || bundleTokens(t, alone)["acme"] != "implement-token-for-acme" {
		t.Errorf("a claim recording no further repository = %q, %v; want acme's directory alone: sjawhar holds none of its repositories", alone.DirNames(), err)
	}
	const noOwner = "the review App for controller reaches no repository the bundle names: the App is installed on no account, so there is no GitHub owner to mint a lease for"
	for name, none := range map[string]RoleCredential{
		"an App installed on no account": GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners()), servesOneOf(), ghrepo.Renames{}, nil, nil, RoleApps{}, claims, quietBundleLog()),
		"a claim naming no repository":   GitHubCredential(sourceOf(ownerTokens{}, installs), served, ghrepo.Renames{}, nil, nil, RoleApps{}, nil, quietBundleLog()),
	} {
		if _, err := none(context.Background(), "", claim.RoleController, ghrepo.Repository{}); !errors.Is(err, runtime.ErrNoGitHubOwner) || err.Error() != noOwner {
			t.Errorf("a bundle of %s = %v, want runtime.ErrNoGitHubOwner saying %q", name, err, noOwner)
		}
	}
}

// A bundle reads its App's installations at every build (OwnerInstallations) and keeps no set of
// its own, so an account the read names is in that build's bundle and one the read no longer
// names is out of it, with no clock moved, no timer and no restart. The drift check reads the
// record the last build wrote (Installed), never GitHub, and is handed what that build saw.
//
// The case: the App is installed on two accounts, and the implementer's claim works acme/widgets,
// a pull request of its issue in acme/gadgets, one in sjawhar/tools and one in thirdlabs/things.
// The bundle holds a directory for each installed account a repository of the claim is of, each
// lease naming that account's repositories and no other, and a second build, after GitHub gains
// a third installation, holds three.
func TestABundleReadsEachAppsInstallationsFromGitHubAtEveryBuild(t *testing.T) {
	now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"acme", "sjawhar"}, slug: "legion-implementer"}
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, body.Repositories...)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	served := servesOneOf("acme/widgets")
	installed := NewInstalled()
	claims := claimsOf("acme/gadgets", "sjawhar/tools", "thirdlabs/things")
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, installed, NewLeftOut(), RoleApps{}, claims, quietBundleLog())
	issue := ghrepo.MustParse("acme/widgets")

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, issue)
	if err != nil {
		t.Fatalf("the implementer's bundle: %v", err)
	}
	if want := []string{"acme", "sjawhar"}; !slices.Equal(bundle.DirNames(), want) {
		t.Fatalf("the bundle holds %q, want %q: one directory per installed owner of a repository of the claim", bundle.DirNames(), want)
	}
	asked := github.exchanges()
	if len(asked) != 2 {
		t.Fatalf("%d exchanges, want one lease each: acme's and sjawhar's", len(asked))
	}
	for i, want := range [][]string{{"gadgets", "widgets"}, {"tools"}} {
		if !slices.Equal(asked[i].Repositories, want) {
			t.Errorf("exchange %d named the repositories %q, want %q", i+1, asked[i].Repositories, want)
		}
	}
	// Each directory says what its lease reaches: the owner it was minted on and that owner's
	// repositories of the claim, as the exchange named them.
	for dir, want := range map[string][]string{"acme": {"gadgets", "widgets"}, "sjawhar": {"tools"}} {
		if rendered := bundle.Dirs[dir]; rendered.Owner != dir || !slices.Equal(rendered.Repositories, want) {
			t.Errorf("%s's lease says it reaches %s's %q, want %s's %q", dir, rendered.Owner, rendered.Repositories, dir, want)
		}
	}
	roles := []AppRole{Implement}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, nil, roles, issue); !slices.Equal(dirs, []string{"acme"}) || !heldBy(dirs, bundle) {
		t.Errorf("GitHubDirs = %q, want acme, the directory of the repository the bundle is built for", dirs)
	}

	// GitHub gains an installation. Nothing else changes: the clock stands still, the Manager
	// keeps the two leases it minted, and the next bundle holds the new owner all the same.
	github.installOn("thirdlabs")
	bundle, err = credential(context.Background(), "", claim.RoleImplementer, issue)
	if err != nil {
		t.Fatalf("the bundle after the App was installed on a third account: %v", err)
	}
	if want := []string{"acme", "sjawhar", "thirdlabs"}; !slices.Equal(bundle.DirNames(), want) {
		t.Errorf("the bundle holds %q, want %q: the installations are read at every build", bundle.DirNames(), want)
	}
	if asked := github.exchanges(); len(asked) != 3 || !slices.Equal(asked[2].Repositories, []string{"things"}) {
		t.Errorf("exchanges over the two bundles = %v, want the new owner's lease of thirdlabs/things alone added", asked)
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, nil, roles, issue); !heldBy(dirs, bundle) {
		t.Errorf("GitHubDirs = %q, want directories the second build holds %q", dirs, bundle.DirNames())
	}
	if err := bundle.Validate(); err != nil {
		t.Errorf("the bundle does not validate: %v", err)
	}
}

// A read of the App's installations that fails fails the bundle, naming the App: a bundle built
// from a set the daemon could not read would narrow or widen a role's reach without saying so,
// where a failure leaves the role's live gh files as they are and the next refresh asks again.
// Nothing is minted.
func TestABundleFailsWhenTheAppsInstallationsCannotBeRead(t *testing.T) {
	var minted []string
	served := servesOneOf("acme/widgets")
	installs := &installedOn{owners: []string{"acme"}, fail: errors.New("GitHub App installation discovery failed (503)")}
	credential := GitHubCredential(sourceOf(countingTokens{minted: &minted}, installs), served, ghrepo.Renames{}, NewInstalled(), nil, RoleApps{}, nil, quietBundleLog())

	_, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("acme/widgets"))
	if err == nil || !strings.Contains(err.Error(), "installation discovery") || !strings.Contains(err.Error(), string(Implement)) {
		t.Fatalf("a bundle whose installations cannot be read = %v, want the read's failure naming the App", err)
	}
	if len(minted) != 0 {
		t.Errorf("minted %q, want nothing: the bundle is refused before anything is minted", minted)
	}

	controller := ControllerCredential(sourceOf(countingTokens{minted: &minted}, installs), served, ghrepo.Renames{}, NewInstalled(), nil, nil, quietBundleLog())
	if _, err := controller(context.Background(), "acme"); err == nil || !strings.Contains(err.Error(), string(Review)) {
		t.Errorf("the controller's bundle whose installations cannot be read = %v, want the read's failure naming the review App", err)
	}
}

// An owner whose name is no directory's (ghconfig.IsOwner) — a name past GitHub's 39 characters,
// or a path, which discovery would hand on, since it takes any login GitHub lists — holds no
// repository a claim can record, since every recorded repository parses (ghrepo.Parse), so it is
// no owner of the bundle at all and costs no other owner its directory: no lease is asked for it,
// no directory is written from its name and nothing is said of it, however many bundles are
// built. The drift check names the directories the bundle holds (GitHubDirs), and the
// controller's bundle leaves the same owners out.
func TestAnOwnerThatIsNoDirectoryNameIsLeftOutOfTheBundle(t *testing.T) {
	var minted []string
	log, said := bundleLog()
	served := servesOneOf("acme/widgets")
	installed := NewInstalled()
	tooLong := strings.Repeat("x", 40)
	apps := sourceOf(countingTokens{minted: &minted}, installedOnOwners("acme", tooLong, "../escape"))
	credential := GitHubCredential(apps, served, ghrepo.Renames{}, installed, NewLeftOut(), RoleApps{}, nil, log)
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
		if lines := leftOutLines(said, owner); len(lines) != 0 {
			t.Errorf("the log holds %q for %s, want nothing: an owner of no repository of the claim is no owner of the bundle", lines, owner)
		}
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, nil, []AppRole{Implement}, issue); !slices.Equal(dirs, []string{"acme"}) {
		t.Errorf("GitHubDirs = %q, want acme alone: the set a pod is compared against is the set the bundle holds", dirs)
	}

	controller, err := ControllerCredential(apps, served, ghrepo.Renames{}, nil, nil, projectOf("acme/widgets"), log)(context.Background(), "")
	if err != nil || !slices.Equal(controller.DirNames(), []string{"acme"}) || controller.Default != "acme" {
		t.Errorf("the controller's bundle = %q (default %q), %v; want acme's directory alone, served", controller.DirNames(), controller.Default, err)
	}
}

// A managed user's login ends in `_<shortcode>`, and a repository of that account is one
// ghrepo parses and the daemon admits an issue on whenever both Apps are installed there. Its
// owner is a directory like any other: the bundle of such an issue builds, holding that owner's
// directory with its own lease minted, routes the issue's repository to it as the bundle's
// default, the directory GH_CONFIG_DIR names, and the drift check names it among the directories
// a pod must hold. A controller asked for that owner, in any case, is served from it. Nothing is
// left out and nothing is said.
func TestABundleWhoseDefaultOwnerHoldsAnUnderscoreBuilds(t *testing.T) {
	var minted []string
	log, said := bundleLog()
	served := servesOneOf("acme/widgets")
	installed := NewInstalled()
	apps := sourceOf(countingTokens{minted: &minted}, installedOnOwners("acme", "mona-cat_octo"))
	issue := ghrepo.MustParse("Mona-Cat_Octo/widgets")

	bundle, err := GitHubCredential(apps, served, ghrepo.Renames{}, installed, NewLeftOut(), RoleApps{}, claimsOf("acme/widgets"), log)(context.Background(), "", claim.RoleImplementer, issue)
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
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, nil, []AppRole{Implement}, issue); !slices.Equal(dirs, []string{"mona-cat_octo"}) || !heldBy(dirs, bundle) {
		t.Errorf("GitHubDirs = %q, want mona-cat_octo, which the bundle holds %q", dirs, bundle.DirNames())
	}

	controller, err := ControllerCredential(apps, served, ghrepo.Renames{}, nil, nil, projectOf("acme/widgets", "Mona-Cat_Octo/widgets"), log)(context.Background(), "Mona-Cat_Octo")
	if err != nil || controller.Default != "mona-cat_octo" || !slices.Equal(controller.DirNames(), []string{"acme", "mona-cat_octo"}) {
		t.Errorf("the controller asking for Mona-Cat_Octo = %q (default %q), %v; want both directories, served from mona-cat_octo", controller.DirNames(), controller.Default, err)
	}
	if said.Len() != 0 {
		t.Errorf("said %q, want nothing: no owner of this bundle is left out", said.String())
	}
}

// The one caller whose asked-for owner can still be no directory's name is the controller's: a
// role's default is a parsed repository's owner, which ghconfig's grammar always admits, while a
// controller is asked for a name its caller holds. Such a name is no directory any bundle could
// hold, so it is refused, naming it, even where the App is installed on an account of that name;
// nothing is minted, said or left out.
func TestAControllerAskedForAnOwnerThatIsNoDirectoryNameIsRefused(t *testing.T) {
	var minted []string
	log, said := bundleLog()
	tooLong := strings.Repeat("x", 40)
	apps := sourceOf(countingTokens{minted: &minted}, installedOnOwners("acme", tooLong))

	_, err := ControllerCredential(apps, servesOneOf("acme/widgets"), ghrepo.Renames{}, nil, nil, projectOf("acme/widgets"), log)(context.Background(), strings.ToUpper(tooLong))
	if err == nil || !strings.Contains(err.Error(), `"`+tooLong+`"`) {
		t.Errorf("the controller asking for an owner that is no directory name = %v; want a refusal naming it", err)
	}
	if len(minted) != 0 || said.Len() != 0 {
		t.Errorf("minted %q and said %q, want neither: a bundle that failed mints nothing and leaves nothing out", minted, said.String())
	}
}

// legionRename is the pair a deployment configures over sjawhar/legion's transfer to
// cybermonklabs: one repository under two names, whose owners the bundle holds one entry for.
var legionRename = ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion")

// An owner a configured rename moved a repository away from keeps its directory, with the token
// of the installation that repository moved to, which is this deployment's own case: the bundle
// holds sjawhar for sjawhar/legion, which GitHub serves as cybermonklabs/legion, while the App
// is installed on cybermonklabs alone. That directory holds cybermonklabs' lease, the same entry
// the cybermonklabs directory holds and minted once, whatever repository the issue names: the
// issue's own repository decides which directory is the default — the one that repository routes
// to by the bundle's pairs (ghconfig.RouteDir), which for sjawhar/legion is cybermonklabs' — and
// the claim's repositories decide the rest. Every owner outside the pair is minted for itself, as
// it always was. The claim here records acme/widgets and cybermonklabs/tools beside the issue's
// own repository.
func TestGitHubCredentialBundlesARenamedPairAsOneOwner(t *testing.T) {
	served := servesOneOf("Cybermonklabs/legion", "cybermonklabs/tools", "acme/widgets")
	for _, tc := range []struct {
		name    string
		role    claim.Role
		repo    ghrepo.Repository
		def     string
		tokens  map[string]string
		minted  []string
		appName string
		// oneLease are the directory pairs holding the one entry, minted once: the pair's two
		// owner directories wherever one lease is theirs to share.
		oneLease [][2]string
	}{
		{
			// The record still names sjawhar, and its repository routes to the cybermonklabs
			// directory by the pair, which is the default: the directory `legion gh` answers
			// sjawhar/legion from. sjawhar's directory holds the same lease, minted on
			// cybermonklabs, the owner the repository moved to.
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
			// The record names the repository as GitHub holds it. The bundle is the same one:
			// which repository the issue names decides the default directory and nothing else.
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
			// A claim the daemon records no repository for takes the first owner sorted as its
			// default; its directories hold the review App's own leases of the claim's recorded
			// repositories all the same.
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
			credential := GitHubCredential(sourceOf(countingTokens{minted: &minted}, installs), served, renames, installed, nil, RoleApps{}, claimsOf("acme/widgets", "cybermonklabs/tools"), quietBundleLog())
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
			// Every pair of directories that shares a lease holds the one entry, minted once.
			for _, pair := range tc.oneLease {
				from, to := bundle.Dirs[pair[0]], bundle.Dirs[pair[1]]
				if !reflect.DeepEqual(from, to) {
					t.Errorf("%s's entry = %+v and %s's = %+v, want the one entry in both directories", pair[0], from, pair[1], to)
				}
				if from.Owner != pair[1] {
					t.Errorf("%s's lease says it was minted on %q, want %s, the owner the repository moved to", pair[0], from.Owner, pair[1])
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
			app, err := AppRoleFor(tc.role, nil, Planned{})
			if err != nil {
				t.Fatal(err)
			}
			roles := []AppRole{app}
			if dirs := GitHubDirs(served, renames, installed, nil, nil, roles, tc.repo); !heldBy(dirs, bundle) || (!tc.repo.IsZero() && !slices.Contains(dirs, tc.def)) {
				t.Errorf("GitHubDirs = %q, want the default %q among them and each one the bundle holds %q", dirs, tc.def, bundle.DirNames())
			}
		})
	}

	// With no pair configured, the owner the repository moved from is an owner like any other:
	// its own lease, minted for itself, as today.
	t.Run("no pair configured", func(t *testing.T) {
		var minted []string
		both := servesOneOf("Cybermonklabs/legion", "sjawhar/legion")
		credential := GitHubCredential(sourceOf(countingTokens{minted: &minted}, installedEverywhere("Cybermonklabs/legion", "sjawhar/legion")), both,
			ghrepo.Renames{}, nil, nil, RoleApps{}, claimsOf("sjawhar/legion"),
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

	// Where the project serves the pair's `from` as well as its `to`, the pair resolves for
	// nobody (ghrepo.Renames.Serving: a name the project serves under its own name is a
	// repository of its own, somebody having made one at the old location, which deletes
	// GitHub's redirect). So the owner the repository moved from is no alias, its own entry
	// wins — its token is its own — and nothing is warned of anywhere: the rule decides it per
	// repository rather than leaving two owners to argue over one directory.
	t.Run("the owner it moved from is an owner of the project under the pair's own from", func(t *testing.T) {
		var minted []string
		both := servesOneOf("Cybermonklabs/legion", "sjawhar/legion")
		credential := GitHubCredential(sourceOf(countingTokens{minted: &minted}, installedEverywhere("Cybermonklabs/legion", "sjawhar/legion")), both,
			ghrepo.MustRenames(legionRename), nil, nil, RoleApps{}, claimsOf("sjawhar/legion"),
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

// A resolving pair moves one repository, never an owner: every directory named for an owner the
// App is installed on holds that owner's own lease, asked for at the role's permissions and whichever
// repository the issue is recorded on, and only a name no installation answers for — an owner a
// pair moved a repository away from while the App is installed on no such account — holds the
// lease of the owner that serves the moved repository (INFRA-2543 R2).
//
// The cases are the state production was in on 2026-11-06: the pair sjawhar/legion ->
// cybermonklabs/legion resolving while the project also serves sjawhar/oh-my-pi. Redirecting
// every directory of the pair to one owner's lease, as the bundle did while an alias owner's
// directory took its mint owner's lease whatever the issue's repository was, put a lease of
// sjawhar's installation in the directory named cybermonklabs, and left sjawhar's own
// repositories reachable from no directory at all for an issue on cybermonklabs/legion. Neither
// case may change a directory name, which is why each asserts the whole set against GitHubDirs
// as well: a pod's gh projection is fixed when the pod is created, so a name this rule added or
// dropped would be drift the sweep answers with an update round over every worker in the pod.
//
// The third case is that state with the tree recorded on the pair's `from`, which is the tree
// the failure stopped. Both accounts have the App, so both directories hold their own owner's
// lease: the repository the pair moved is written through the cybermonklabs directory, the name
// GitHub holds it under and the one every call the daemon makes for that tree already uses
// (internal/daemon's repositories.serving), while sjawhar's own repositories stay reachable
// from sjawhar's, which no other directory can reach. It is pinned here so that no later change
// can re-break the case this rule exists for, and it may not be deleted.
//
// The last case is that same tree where the App is installed on cybermonklabs alone, which is
// this deployment's own: the sjawhar directory is the rename's, there being no installation of
// that name to hold, and what it holds is cybermonklabs' whole lease, so `legion gh` and git
// answer for sjawhar/legion from it.
func TestEveryInstalledOwnerKeepsItsOwnLeaseWhileAPairResolves(t *testing.T) {
	base := servesOneOf("Cybermonklabs/legion", "acme/widgets", "sjawhar/oh-my-pi")
	renames := ghrepo.MustRenames(legionRename)
	for _, tc := range []struct {
		name string
		// installs is the owners the App is installed on, which decide the directories.
		installs []string
		repo     ghrepo.Repository
		dirs     []string
		tokens   map[string]string
		minted   []string
	}{
		{
			// Every one of the three accounts has the App, so every directory holds its own
			// owner's lease, whichever of their repositories the issue is recorded on.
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
			// The issue is the moved repository's, recorded under the name GitHub has: nothing
			// about the bundle turns on that, and the sjawhar directory holds sjawhar's own
			// installation's lease, so sjawhar/oh-my-pi is reachable and writable.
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
			// The production failure of 2026-11-06, which is why this case may not be deleted:
			// the tree is recorded on the pair's from while the old owner has an installation
			// of its own. Each directory holds its own owner's lease, so the moved repository
			// is written through cybermonklabs' directory — the name GitHub holds it under —
			// and sjawhar's own repositories through sjawhar's.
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
			// The same tree where the App is installed on cybermonklabs alone, which is this
			// deployment's: sjawhar is in the bundle because the rename puts it there, it has
			// no installation of its own to hold, and the lease it holds is cybermonklabs'
			// whole one, minted once for the two directories.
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
				renames, installed, nil, RoleApps{}, claimsOf("acme/widgets", "sjawhar/oh-my-pi", "cybermonklabs/legion"),
				quietBundleLog())

			bundle, err := credential(context.Background(), "", claim.RoleImplementer, tc.repo)
			if err != nil {
				t.Fatalf("credential: %v", err)
			}
			tokens := bundleTokens(t, bundle)
			if !maps.Equal(tokens, tc.tokens) {
				t.Errorf("tokens = %v, want %v", tokens, tc.tokens)
			}
			// No directory of a role's bundle holds a reading lease: a role's token is its
			// App's installation lease on one account, of the claim's repositories there.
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
			if dirs := GitHubDirs(base, renames, installed, nil, nil, []AppRole{Implement}, tc.repo); !heldBy(dirs, bundle) {
				t.Errorf("GitHubDirs = %q, want directories the bundle holds %q, which is what a running pod is compared against", dirs, tc.dirs)
			}
			if err := bundle.Validate(); err != nil {
				t.Errorf("the bundle does not validate: %v", err)
			}
		})
	}
}

// chainedRenames are two configured pairs whose owners chain while their repositories do not:
// sjawhar/legion moved to cybermonklabs, and cybermonklabs/deployment moved on to
// example-org. NewRenames holds them — its chain check compares whole repositories, and no
// owner's repositories move to two owners — so the owner whose installation serves a role's own
// repository is itself an owner a configured pair moved a repository away from.
var chainedRenames = ghrepo.MustRenames(legionRename, ghrepo.MustRename("cybermonklabs/deployment", "example-org/deployment"))

// An owner the App is installed on is minted for itself, whatever a second pair moved away from
// it: the lease a role recorded on sjawhar/legion writes cybermonklabs' repositories with is
// cybermonklabs' own, and the cybermonklabs directory is never redirected on to example-org.
// Redirected, that directory would hand out a token of a third owner's installation, which
// GitHub would refuse, and example-org's directory holds that owner's lease already.
func TestASecondPairDoesNotRedirectTheOwnerThatServesTheRolesRepository(t *testing.T) {
	names := []string{"Cybermonklabs/legion", "cybermonklabs/tools", "example-org/deployment", "example-org/nats-server"}
	served := servesOneOf(names...)
	recorded := ghrepo.MustParse("sjawhar/legion")
	installed := NewInstalled()
	credential := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("cybermonklabs", "example-org")), served,
		chainedRenames, installed, nil, RoleApps{}, claimsOf("cybermonklabs/tools", "example-org/deployment", "example-org/nats-server"),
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
	if dirs := GitHubDirs(served, chainedRenames, installed, nil, nil, []AppRole{Implement}, recorded); !heldBy(dirs, bundle) {
		t.Errorf("GitHubDirs = %q, want directories the bundle holds %q, which is what a running pod is compared against", dirs, bundle.DirNames())
	}
}

// ControllerCredential is one read-only directory per owner of a repository of the project the
// review App is installed on, each lease naming that owner's repositories of the project and the
// bundle holding no repository directory of its own: the controller's own gh writes to none. Its
// default is the owner it is asked for — an alias owner included, which its launch may have
// recorded — or the first owner sorted when it is asked for none. An owner the bundle holds no
// directory for is refused before anything is minted, and an App installed nowhere, or a project
// with no live repository, has no bundle.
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
		bundle, err := ControllerCredential(sourceOf(ownerTokens{}, installs), served, renames, nil, nil, projectOf("Cybermonklabs/legion", "cybermonklabs/tools", "acme/widgets"), quietBundleLog())(context.Background(), asked)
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
	notInstalled := ControllerCredential(sourceOf(countingTokens{minted: &minted}, installs), served, renames, nil, nil, projectOf("acme/widgets"), quietBundleLog())
	if _, err := notInstalled(context.Background(), "Not-Installed"); !errors.Is(err, ErrDefaultOwnerNotInstalled) ||
		!strings.Contains(err.Error(), `"not-installed"`) || len(minted) != 0 {
		t.Errorf("the controller asking for an owner the App is not installed on = %v, minted %q; want ErrDefaultOwnerNotInstalled naming it and no mint", err, minted)
	}
	const noOwner = "the review App for controller reaches no repository the bundle names: the App is installed on no account, so there is no GitHub owner to mint a lease for"
	for name, none := range map[string]func(context.Context, string) (ghconfig.Bundle, error){
		"an App installed on no account":      ControllerCredential(sourceOf(ownerTokens{}, installedOnOwners()), servesOneOf(), ghrepo.Renames{}, nil, nil, projectOf("acme/widgets"), quietBundleLog()),
		"a project with no live repository":   ControllerCredential(sourceOf(ownerTokens{}, installs), served, renames, nil, nil, projectOf(), quietBundleLog()),
		"a project of no owner the App is on": ControllerCredential(sourceOf(ownerTokens{}, installs), served, renames, nil, nil, projectOf("globex/thing"), quietBundleLog()),
	} {
		if _, err := none(context.Background(), ""); !errors.Is(err, runtime.ErrNoGitHubOwner) || err.Error() != noOwner {
			t.Errorf("a controller bundle of %s = %v, want runtime.ErrNoGitHubOwner saying %q", name, err, noOwner)
		}
	}
}

// The controller's bundle names the project's live repositories: one reading lease per owner of
// one the review App is installed on, each exchange naming that owner's repositories of the
// project and no other, and no directory for an installed owner none of them is of. The drift
// check's set for the controller's pod is the same directories.
func TestTheControllerBundleNamesTheProjectsRepositories(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"acme", "globex", "other"}, slug: "legion-reviewer"}
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, body.Repositories...)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	project := projectOf("acme/widgets", "Acme/Gadgets", "other/thing")
	served := servesOneOf("acme/widgets", "acme/gadgets", "other/thing")
	installed := NewInstalled()

	bundle, err := ControllerCredential(tokens, served, ghrepo.Renames{}, installed, NewLeftOut(), project, quietBundleLog())(context.Background(), "")
	if err != nil {
		t.Fatalf("the controller's bundle: %v", err)
	}
	if want := []string{"acme", "other"}; !slices.Equal(bundle.DirNames(), want) || bundle.Default != "acme" {
		t.Fatalf("the controller's bundle holds %q with default %q, want %q from acme: globex holds no repository of the project", bundle.DirNames(), bundle.Default, want)
	}
	asked := github.exchanges()
	if len(asked) != 2 {
		t.Fatalf("%d exchanges, want acme's lease and other's", len(asked))
	}
	for i, want := range [][]string{{"gadgets", "widgets"}, {"thing"}} {
		if !slices.Equal(asked[i].Repositories, want) || !maps.Equal(asked[i].Permissions, readPermissions) {
			t.Errorf("exchange %d asked for %v on %q, want the read set on %q", i+1, asked[i].Permissions, asked[i].Repositories, want)
		}
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, project, []AppRole{Review}, ghrepo.Repository{}); !slices.Equal(dirs, bundle.DirNames()) {
		t.Errorf("GitHubDirs for the controller's pod = %q, want the bundle's own %q", dirs, bundle.DirNames())
	}
	if bundle, err := ControllerCredential(tokens, served, ghrepo.Renames{}, nil, nil, project, quietBundleLog())(context.Background(), "globex"); err != nil ||
		!slices.Equal(bundle.DirNames(), []string{"acme", "other"}) || bundle.Default != "acme" {
		t.Errorf("the controller asking for globex = %q with default %q, %v; want acme's and other's directories, defaulting to acme: globex holds no repository of the project", bundle.DirNames(), bundle.Default, err)
	}
	if _, err := ControllerCredential(tokens, served, ghrepo.Renames{}, nil, nil, project, quietBundleLog())(context.Background(), "initech"); !errors.Is(err, ErrDefaultOwnerNotInstalled) {
		t.Errorf("the controller asking for initech = %v, want ErrDefaultOwnerNotInstalled: the review App is installed on no such account", err)
	}
}

// A controller's refresh is never refused because its recorded default owner has no live issue
// left. The shape: a project whose small owner has two live issues and whose big owner has many,
// the small owner sorting first, so the controller's launch defaults to it. Once the small owner's
// last issue closes, the refresh, still asking for the small owner, is answered the directories of
// the owners the project's live repositories are of — the big owner's — and its default is the
// first of them; once no live repository remains at all, the controller has no GitHub owner.
func TestAControllerRefreshServesTheRestWhenItsDefaultOwnerLeavesTheProject(t *testing.T) {
	small := []ghrepo.Repository{ghrepo.MustParse("alpha/one"), ghrepo.MustParse("alpha/two")}
	big := []ghrepo.Repository{ghrepo.MustParse("zeta/a"), ghrepo.MustParse("zeta/b"), ghrepo.MustParse("zeta/c")}
	live := slices.Concat(small, big)
	project := func() []ghrepo.Repository { return live }
	credential := ControllerCredential(sourceOf(ownerTokens{}, installedOnOwners("alpha", "zeta")), servesOneOf(), ghrepo.Renames{}, nil, nil, project, quietBundleLog())

	launched, err := credential(context.Background(), "")
	if err != nil || launched.Default != "alpha" || !slices.Equal(launched.DirNames(), []string{"alpha", "zeta"}) {
		t.Fatalf("the launch's bundle = %q with default %q, %v; want both owners, defaulting to alpha", launched.DirNames(), launched.Default, err)
	}

	live = big
	refreshed, err := credential(context.Background(), launched.Default)
	if err != nil {
		t.Fatalf("the refresh after alpha's last issue closed = %v, want the big owner served", err)
	}
	if refreshed.Default != "zeta" || !slices.Equal(refreshed.DirNames(), []string{"zeta"}) {
		t.Errorf("the refresh after alpha's last issue closed = %q with default %q, want zeta's directory alone", refreshed.DirNames(), refreshed.Default)
	}

	live = nil
	if _, err := credential(context.Background(), launched.Default); !errors.Is(err, runtime.ErrNoGitHubOwner) {
		t.Errorf("the refresh once no live repository remains = %v, want runtime.ErrNoGitHubOwner", err)
	}
}

// countingTokens records the scope of each mint, in the order the bundle asked, and answers as
// the ownerTokens it holds: a write lease is its owner's name and a read lease that name with
// `read` after it, so a test reads both what was asked for and what was refused.
type countingTokens struct {
	ownerTokens
	minted *[]string
}

func (t countingTokens) Token(ctx context.Context, role AppRole, owner string, _ []string) (Lease, error) {
	*t.minted = append(*t.minted, strings.ToLower(owner))
	return t.ownerTokens.Token(ctx, role, owner, []string{"legion"})
}

func (t countingTokens) ReadToken(ctx context.Context, role AppRole, owner string, _ []string) (Lease, error) {
	*t.minted = append(*t.minted, strings.ToLower(owner)+" read")
	return t.ownerTokens.ReadToken(ctx, role, owner, []string{"legion"})
}

// GitHub answers 422 to a token request its installation cannot serve and mints nothing, so one
// owner's lease is refused whole. The refusal costs that owner's directory alone: the directory
// is left out, said once on the log, and the bundle is served rather than the role's launch
// failing for every owner. One ask decides it.
func TestARefusedLeaseCostsItsOwnersDirectoryAndNotTheBundle(t *testing.T) {
	var minted []string
	log, said := bundleLog()
	names := []string{"sjawhar/legion", "refusedlabs/widgets", "refusedlabs/gadgets"}
	served := servesOneOf(names...)
	tokens := countingTokens{ownerTokens: ownerTokens{unreachable: map[string]bool{"refusedlabs": true}}, minted: &minted}
	credential := GitHubCredential(sourceOf(tokens, installedEverywhere(names...)), served, ghrepo.Renames{}, nil, nil, RoleApps{}, claimsOf("refusedlabs/widgets"), log)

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

// The lease of the bundle's own default owner is not softened: a role that cannot act on its
// own issue's repository has nothing to do, so a refusal of that one directory fails the whole
// bundle, naming the role, the App and the owner the lease would have been minted on. Nothing
// is said on the log for it: the one line an owner gets for the life of the process says a
// directory was left out of a bundle that was served, and no bundle was.
func TestGitHubCredentialFailsOnARefusedDefaultOwnersLease(t *testing.T) {
	log, said := bundleLog()
	names := []string{"acme/widgets", "sjawhar/legion"}
	served := servesOneOf(names...)
	tokens := ownerTokens{unreachable: map[string]bool{"acme": true}}
	credential := GitHubCredential(sourceOf(tokens, installedEverywhere(names...)), served, ghrepo.Renames{}, nil, nil, RoleApps{}, nil, log)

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

// An owner GitHub refuses is refused at every launch and every refresh of every role, so the
// line is said once for the life of the process rather than at each of them, as a Manager says a
// grant shortfall once.
func TestGitHubCredentialSaysARefusedOwnerOnceOverTwoBundles(t *testing.T) {
	log, said := bundleLog()
	names := []string{"oncelabs/served", "oncelabs/twice"}
	served := servesOneOf(names...)
	tokens := ownerTokens{unreachable: map[string]bool{"oncelabs": true}}
	credential := GitHubCredential(sourceOf(tokens, installedEverywhere(names...)), served, ghrepo.Renames{}, nil, nil, RoleApps{}, claimsOf("oncelabs/served"), log)

	for i := range 2 {
		if _, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("other/thing")); err != nil {
			t.Fatalf("bundle %d: %v", i+1, err)
		}
	}
	if count := strings.Count(said.String(), "owner=oncelabs"); count != 1 {
		t.Errorf("the log holds %d lines over two bundles, want one:\n%s", count, said.String())
	}
}

// A bundle's default is the directory its GH_CONFIG_DIR names, so it is chosen from the owners
// the mint answered for and not from the installations read: a caller that names no repository
// of its own — a tmux tree pane whose claim records none, every controller launch — would
// otherwise take the first owner sorted, and where GitHub refuses that owner's lease the bundle
// would come back without the one directory it is served from, which ghconfig.Bundle.Validate
// refuses long after the ask that could say why.
func TestABundleTakesItsDefaultFromTheOwnersTheMintAnsweredFor(t *testing.T) {
	names := []string{"defaultlabs/widgets", "sjawhar/legion"}
	served := servesOneOf(names...)
	tokens := ownerTokens{unreachable: map[string]bool{"defaultlabs": true}}
	credential := GitHubCredential(sourceOf(tokens, installedEverywhere(names...)), served, ghrepo.Renames{}, nil, NewLeftOut(), RoleApps{}, claimsOf(names...), quietBundleLog())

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

// A caller that names the default owner itself — the controller route carrying the owner its
// GH_CONFIG_DIR already names, and a role whose issue's repository is that owner's — cannot be
// served another owner's directory instead, so an owner GitHub refuses the lease of is
// ErrNarrowingRefused, naming the owner the lease would have been minted on.
func TestABundleRefusesADefaultOwnerGitHubRefusesEveryLeaseOf(t *testing.T) {
	names := []string{"deflabs/widgets", "deflabs/gadgets", "sjawhar/legion"}
	served := servesOneOf(names...)
	tokens := ownerTokens{unreachable: map[string]bool{"deflabs": true}}
	left := NewLeftOut()

	controller := ControllerCredential(sourceOf(tokens, installedEverywhere(names...)), served, ghrepo.Renames{}, nil, left, projectOf(names...), quietBundleLog())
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

// refusedNarrowingAnswer is GitHub's 422 to a token request its installation cannot serve: it
// mints nothing, whatever else the request named.
const refusedNarrowingAnswer = `{"message":"The permissions requested are not granted to this installation."}`

// A directory whose owner's lease GitHub refuses is left out of the bundle, and the Manager
// remembers that refusal for five minutes (narrowingRefusalWindow): a bundle built inside the
// window is served from that memory with GitHub asked nothing, and the first bundle past it
// holds the directory again once the account has granted what the mint asks for. The rest of
// the bundle — the issue owner's own directory, the launch and the controller's own pod —
// waits on none of it (INFRA-513).
func TestADirectoryGitHubRefusesIsLeftOutAndHeldAgainOnceGitHubAnswers(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	// Whether the account grants the App what the role's lease asks for: it approves the grant
	// part-way through.
	grants := false
	github := &keyModeGitHub{owners: []string{"acme", "sjawhar"}, slug: "legion-implementer"}
	github.refuses = func(owner string) bool { return !grants && owner == "acme" }
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, body.Repositories...)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	served := servesOneOf("acme/gadgets", "acme/widgets", "sjawhar/legion")
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, NewInstalled(), NewLeftOut(), RoleApps{}, claimsOf("acme/widgets"), quietBundleLog())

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

// A lease the Manager minted for an owner is served to every bundle until fewer than twenty
// minutes remain on it (refreshWindow), so a bundle built after an account changed the App's
// installation is served the token minted before it: a cached answer says a token was minted
// within the hour, never what GitHub would mint now. The directory it belongs to goes when the
// lease nears its expiry and the ask that replaces it is GitHub's answer of that moment, which
// is what a caller reading a directory as the installation's reach must know (lease,
// INFRA-513).
func TestADirectoryIsServedFromTheOwnersCachedLeaseUntilItNearsExpiry(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	// Whether the App's installation on cachedlabs mints what the role's lease asks for: the
	// account drops the grant part-way through.
	reaches := true
	github := &keyModeGitHub{owners: []string{"cachedlabs", "sjawhar"}, slug: "legion-implementer"}
	github.refuses = func(owner string) bool { return !reaches && owner == "cachedlabs" }
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, body.Repositories...)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	served := servesOneOf("cachedlabs/gadgets", "cachedlabs/widgets", "sjawhar/legion")
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, NewInstalled(), NewLeftOut(), RoleApps{}, claimsOf("cachedlabs/legion"), quietBundleLog())

	// An earlier bundle minted cachedlabs' lease, and the Manager holds it for the hour it
	// lasts.
	cached, err := tokens.Token(context.Background(), Implement, "cachedlabs", []string{"legion"})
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

	// Fewer than twenty minutes are left on that lease, so the next bundle asks GitHub, which
	// refuses: the directory goes, and the issue owner's directory and the bundle stand.
	now = now.Add(40 * time.Minute)
	bundle, err = credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion"))
	if err != nil {
		t.Fatalf("the implementer's bundle once the cached lease neared its expiry: %v", err)
	}
	if want := []string{"sjawhar"}; !slices.Equal(bundle.DirNames(), want) {
		t.Errorf("the bundle holds %q, want %q: the directory goes with the lease that stood for it", bundle.DirNames(), want)
	}
}

// A directory left out is said on the log once, naming the owner, and recorded left out
// (LeftOut), so the drift check's own answer names what a bundle built now holds and no pod is
// replaced for a directory no mint produces. The rest of the bundle — the issue owner's own
// directory among it — is minted and served.
func TestADirectoryLeftOutIsSaidOnceAndRecorded(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"gonelabs", "sjawhar"}, slug: "legion-implementer"}
	github.refuses = func(owner string) bool { return owner == "gonelabs" }
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, body.Repositories...)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	log, said := bundleLog()
	served := servesOneOf("gonelabs/gadgets", "gonelabs/widgets", "sjawhar/legion")
	installed, left := NewInstalled(), NewLeftOut()
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, installed, left, RoleApps{}, claimsOf("gonelabs/widgets"), log)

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
	dirs := GitHubDirs(served, ghrepo.Renames{}, installed, left, nil, []AppRole{Implement}, ghrepo.MustParse("sjawhar/legion"))
	if !slices.Equal(dirs, bundle.DirNames()) {
		t.Errorf("GitHubDirs = %q, want the bundle's own directories %q", dirs, bundle.DirNames())
	}
	if count := strings.Count(said.String(), "owner=gonelabs"); count != 1 {
		t.Errorf("the log holds %d lines naming the owner left out, want one:\n%s", count, said.String())
	}
}

// One ask decides a directory. The bundle asks the owner's lease once and a refusal leaves the
// directory out, so a refused owner costs one exchange, and the next bundle inside the window
// costs none: the Manager answers it from the refusal it remembers (narrowingRefusalWindow).
// An ask per repository would cost one for each, and a rate limit on those asks would fail
// every bundle of the project.
func TestOneRefusedAskDecidesADirectoryAndGitHubIsAskedNoMore(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"pairlabs", "sjawhar"}, slug: "legion-implementer"}
	github.refuses = func(owner string) bool { return owner == "pairlabs" }
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, body.Repositories...)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	served := servesOneOf("pairlabs/gadgets", "pairlabs/widgets", "sjawhar/legion")
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, NewInstalled(), NewLeftOut(), RoleApps{}, claimsOf("pairlabs/widgets"), quietBundleLog())

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion"))
	if err != nil {
		t.Fatalf("the implementer's bundle against an installation that refuses an owner: %v", err)
	}
	if want := []string{"sjawhar"}; !slices.Equal(bundle.DirNames(), want) {
		t.Errorf("the bundle holds %q, want %q: the refused owner's directory is left out", bundle.DirNames(), want)
	}
	if asked := github.exchanges(); len(asked) != 2 {
		t.Fatalf("%d exchanges, want the one refused owner's lease and the issue owner's", len(asked))
	}
	if _, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion")); err != nil {
		t.Fatalf("the second bundle: %v", err)
	}
	if asked := github.exchanges(); len(asked) != 2 {
		t.Errorf("%d exchanges over two bundles, want none added: the refusal and the issue owner's lease are both served from the Manager", len(asked))
	}
}

// troubledTokens answers every mint with GitHub's trouble that also reads as a narrowing
// refusal, which a rate-limited 422 is: the lease a caller is refused that way says nothing
// about what the account grants the App's installation.
type troubledTokens struct{ ownerTokens }

func (troubledTokens) Token(context.Context, AppRole, string, []string) (Lease, error) {
	return Lease{}, &TransientError{Err: fmt.Errorf("%w: GitHub App token exchange failed (422)", ErrNarrowingRefused)}
}

// GitHub's trouble on the issue's own owner fails the bundle as any failure of the default
// directory's lease does, so the caller asks again, and a bundle that fails leaves nothing out of
// anything: no other owner's trouble in the same build is recorded or said (mintBundle), where
// recording it would name an owner unreachable after a build nothing was served from.
func TestGitHubsTroubleThatReadsAsARefusalFailsTheBundleAndLeavesNothingOut(t *testing.T) {
	log, said := bundleLog()
	installed, left := NewInstalled(), NewLeftOut()
	names := []string{"acme/gadgets", "acme/widgets", "sjawhar/legion"}
	served := servesOneOf(names...)
	credential := GitHubCredential(sourceOf(troubledTokens{}, installedEverywhere(names...)), served, ghrepo.Renames{}, installed, left, RoleApps{}, nil, log)

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion"))
	var trouble *TransientError
	if !errors.As(err, &trouble) {
		t.Fatalf("the implementer's bundle under GitHub's trouble = %v, %v; want the trouble, so the caller asks again", bundle, err)
	}
	if said.Len() != 0 {
		t.Errorf("the log holds a left-out line for a refusal that is GitHub's trouble:\n%s", said.String())
	}
	dirs := GitHubDirs(served, ghrepo.Renames{}, installed, left, nil, []AppRole{Implement}, ghrepo.MustParse("sjawhar/legion"))
	for _, want := range []string{"sjawhar"} {
		if !slices.Contains(dirs, want) {
			t.Errorf("the directories a bundle would hold are %v, want %s among them: nothing is recorded left out", dirs, want)
		}
	}
}

// GitHubDirs answers from the record the last bundle of each App wrote, never from GitHub: the
// drift check reads it on every evaluation of every pod, so a call of its own would be one per
// pod per sweep. A pod's projection is its roles' bundles intersected, so an owner one of its
// Apps is not installed on is in no answer for it, and an App no bundle has been built for
// leaves the answer unknown — no set at all, which leaves every pod where it is. The controller's
// pod, asked with no repository, is named the owners of the project's repositories.
func TestGitHubDirsAnswersFromWhatTheLastBundleOfEachAppRead(t *testing.T) {
	served := servesOneOf("sjawhar/legion", "acme/widgets")
	issue := ghrepo.MustParse("sjawhar/legion")
	installed := NewInstalled()
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, nil, Roles, issue); dirs != nil {
		t.Errorf("GitHubDirs before any bundle = %q, want none: nothing has been read for either App", dirs)
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, nil, nil, nil, Roles, issue); dirs != nil {
		t.Errorf("GitHubDirs with no record = %q, want none", dirs)
	}

	// The implement App is installed on both owners and the review App on sjawhar alone.
	project := projectOf("sjawhar/legion", "acme/widgets")
	implement := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("acme", "sjawhar")), served, ghrepo.Renames{}, installed, nil, RoleApps{}, claimsOf("acme/widgets"), quietBundleLog())
	if _, err := implement(context.Background(), "", claim.RoleImplementer, issue); err != nil {
		t.Fatalf("the implementer's bundle: %v", err)
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, nil, Roles, issue); dirs != nil {
		t.Errorf("GitHubDirs = %q, want none while no bundle of the review App has been built", dirs)
	}
	if want := []string{"acme", "sjawhar"}; !slices.Equal(GitHubDirs(served, ghrepo.Renames{}, installed, nil, project, []AppRole{Implement}, ghrepo.Repository{}), want) {
		t.Errorf("GitHubDirs of the project for the implement App alone = %q, want %q",
			GitHubDirs(served, ghrepo.Renames{}, installed, nil, project, []AppRole{Implement}, ghrepo.Repository{}), want)
	}
	if want := []string{"sjawhar"}; !slices.Equal(GitHubDirs(served, ghrepo.Renames{}, installed, nil, project, []AppRole{Implement}, issue), want) {
		t.Errorf("GitHubDirs of %s for the implement App alone = %q, want %q: the directory of the repository a pod is made for",
			issue, GitHubDirs(served, ghrepo.Renames{}, installed, nil, project, []AppRole{Implement}, issue), want)
	}

	review := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("sjawhar")), served, ghrepo.Renames{}, installed, nil, RoleApps{}, nil, quietBundleLog())
	if _, err := review(context.Background(), "", claim.RoleReviewer, issue); err != nil {
		t.Fatalf("the reviewer's bundle: %v", err)
	}
	if want := []string{"sjawhar"}; !slices.Equal(GitHubDirs(served, ghrepo.Renames{}, installed, nil, project, Roles, ghrepo.Repository{}), want) {
		t.Errorf("GitHubDirs of the project for a pod of both Apps = %q, want %q: an owner one App is not installed on is in no pod of both",
			GitHubDirs(served, ghrepo.Renames{}, installed, nil, project, Roles, ghrepo.Repository{}), want)
	}
	if want := []string{"sjawhar"}; !slices.Equal(GitHubDirs(served, ghrepo.Renames{}, installed, nil, nil, []AppRole{Review}, issue), want) {
		t.Errorf("GitHubDirs for the review App alone = %q, want %q",
			GitHubDirs(served, ghrepo.Renames{}, installed, nil, nil, []AppRole{Review}, issue), want)
	}
}

// The boot's proof of each App's key reads the same installations a bundle does, and the record
// keeps that read apart from a bundle's (Installed.RecordProof): a launch's addressing reads it
// from the first launch on (Owners, AddressingDirs), while the drift check never compares a pod
// against it (GitHubDirs). No mint has run at boot, so nothing is recorded left out (LeftOut),
// and a set built from the boot's read would name an owner whose mint GitHub refuses and read
// every pod as lacking that owner's directory: an issue pod would be sent an update round and
// the controller's pod replaced at its relaunch (INFRA-513). So GitHubDirs names nothing until a
// bundle of each of a pod's Apps is built, and then names what those bundles read, as Owners
// then answers.
//
// The case: the boot read both Apps installed on acme and globex. The implement App's first
// bundle reads it installed on acme and sjawhar, and the review App's bundle, built after it,
// reads the same two.
//
// The control is shared reading the boot's owners for the drift check too (GitHubDirs passing
// proofs true to gitHubDirs): GitHubDirs then names acme, globex and sjawhar from the boot's
// read alone, and the first assertion fails.
func TestTheBootsReadOfEachAppIsNoSetAPodIsComparedAgainst(t *testing.T) {
	served := servesOneOf("sjawhar/legion", "acme/widgets")
	project := projectOf("sjawhar/legion", "acme/widgets", "globex/thing")
	issue := ghrepo.MustParse("sjawhar/legion")
	installed := NewInstalled()
	booted := []string{"acme", "globex"}
	for _, role := range Roles {
		installed.RecordProof(role, booted)
	}
	for _, roles := range [][]AppRole{Roles, {Implement}, {Review}} {
		if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, nil, roles, issue); dirs != nil {
			t.Errorf("GitHubDirs for %v after the boot's proof alone = %q, want none: no bundle of those Apps has been built", roles, dirs)
		}
	}
	for _, role := range Roles {
		if owners, read := installed.Owners(role); !read || !slices.Equal(owners, booted) {
			t.Errorf("Owners(%s) after the boot's proof = %q (read %v), want %q: a launch's addressing names its App's owners from the first launch on",
				role, owners, read, booted)
		}
	}
	if dirs := AddressingDirs(served, ghrepo.Renames{}, installed, nil, project, Roles, ghrepo.Repository{}); !slices.Equal(dirs, booted) {
		t.Errorf("AddressingDirs after the boot's proof = %q, want the boot's owners %q: what a launch's addressing names them against", dirs, booted)
	}

	implement := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("acme", "sjawhar")), served, ghrepo.Renames{}, installed, nil, RoleApps{}, claimsOf("acme/widgets"), quietBundleLog())
	bundle, err := implement(context.Background(), "", claim.RoleImplementer, issue)
	if err != nil {
		t.Fatalf("the implementer's bundle: %v", err)
	}
	if owners, _ := installed.Owners(Implement); !slices.Equal(owners, []string{"acme", "sjawhar"}) {
		t.Errorf("Owners(implement) after its bundle = %q, want the bundle's read, acme and sjawhar", owners)
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, nil, []AppRole{Implement}, issue); !slices.Equal(dirs, []string{"sjawhar"}) || !heldBy(dirs, bundle) {
		t.Errorf("GitHubDirs for the implement App after its bundle = %q, want the bundle's own %q", dirs, bundle.DirNames())
	}
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, nil, nil, Roles, issue); dirs != nil {
		t.Errorf("GitHubDirs for a pod of both Apps = %q, want none: the review App has the boot's read alone", dirs)
	}
	if owners, _ := installed.Owners(Review); !slices.Equal(owners, booted) {
		t.Errorf("Owners(review) = %q, want the boot's %q: no bundle of the review App has been built", owners, booted)
	}
	if dirs, want := AddressingDirs(served, ghrepo.Renames{}, installed, nil, project, Roles, ghrepo.Repository{}), []string{"acme"}; !slices.Equal(dirs, want) {
		t.Errorf("AddressingDirs for a pod of both Apps = %q, want %q: the implement App's bundle read intersected with the review App's boot read", dirs, want)
	}

	review := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("acme", "sjawhar")), served, ghrepo.Renames{}, installed, nil, RoleApps{}, claimsOf("acme/widgets"), quietBundleLog())
	reviewed, err := review(context.Background(), "", claim.RoleReviewer, issue)
	if err != nil {
		t.Fatalf("the reviewer's bundle: %v", err)
	}
	for name, dirs := range map[string][]string{
		"GitHubDirs":     GitHubDirs(served, ghrepo.Renames{}, installed, nil, project, Roles, ghrepo.Repository{}),
		"AddressingDirs": AddressingDirs(served, ghrepo.Renames{}, installed, nil, project, Roles, ghrepo.Repository{}),
	} {
		if !slices.Equal(dirs, reviewed.DirNames()) {
			t.Errorf("%s of the project for a pod of both Apps after both bundles = %q, want what both bundles read %q", name, dirs, reviewed.DirNames())
		}
	}
}

// leftOutLines is every line of said naming owner as the directory left out.
func leftOutLines(said *bytes.Buffer, owner string) []string {
	var lines []string
	for _, line := range strings.Split(said.String(), "\n") {
		if strings.Contains(line, " owner="+owner+" ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// An installation GitHub lists as suspended is no owner the App is installed on: GitHub refuses
// every token of it, which is its own statement that the installation serves nothing. Discovery
// skips it, so the bundle holds no directory for it, asks GitHub for no token of it and says
// nothing of it — there is no directory to leave out — while every other owner's directory and
// the issue owner's default are served, and the drift check compares a pod against the owners the
// read found (Installed, GitHubDirs).
func TestASuspendedInstallationIsSkippedAtDiscovery(t *testing.T) {
	now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"acme", "pausedlabs", "sjawhar"}, slug: "legion-implementer",
		suspended: map[string]bool{"pausedlabs": true}}
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, body.Repositories...)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	log, said := bundleLog()
	served := servesOneOf("acme/widgets", "pausedlabs/gadgets", "sjawhar/legion")
	installed, left := NewInstalled(), NewLeftOut()
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, installed, left, RoleApps{}, claimsOf("acme/widgets", "pausedlabs/gadgets"), log)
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
	if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, left, nil, []AppRole{Implement}, issue); !slices.Equal(dirs, []string{"sjawhar"}) || !heldBy(dirs, bundle) {
		t.Errorf("GitHubDirs = %q, want the bundle's own directories %q", dirs, bundle.DirNames())
	}
	if err := bundle.Validate(); err != nil {
		t.Errorf("the bundle does not validate: %v", err)
	}
}

// A mint that fails for an owner other than the issue's own costs that owner's directory alone,
// however it fails: here the read of one installation says its account suspended it, after the
// listing was read, and another is granted none of the role's permissions (exchangeGranted).
// Each directory is left out, recorded left out (LeftOut, so GitHubDirs names what the bundle
// holds) and said once on the log, naming the owner, the App and how the mint failed; the issue
// owner's directory and the bundle stand, and a second build says nothing again.
func TestAFailedMintForAnotherOwnerLeavesThatDirectoryOut(t *testing.T) {
	now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"forbiddenlabs", "grantlesslabs", "sjawhar"}, slug: "legion-implementer"}
	github.forbids = func(owner string) bool { return owner == "forbiddenlabs" }
	github.granted = func(installation string, _ int) (int, string) {
		if github.ownerOf(installation) == "grantlesslabs" {
			// `pages` is in no role's set and in readPermissions neither, so this installation is
			// granted none of what any lease asks for. The grant named here must stay outside
			// those sets: it read `issues` until main's #4043 put issues:read in readPermissions,
			// which made this installation grant something and the row stop proving its point.
			return http.StatusOK, installationGranting(installation, map[string]string{"pages": "write"})
		}
		return http.StatusOK, installationGranting(installation, grantedEverythingAsked)
	}
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, body.Repositories...)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	log, said := bundleLog()
	served := servesOneOf("sjawhar/legion")
	installed, left := NewInstalled(), NewLeftOut()
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, installed, left, RoleApps{}, claimsOf("forbiddenlabs/widgets", "grantlesslabs/widgets"), log)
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
		if dirs := GitHubDirs(served, ghrepo.Renames{}, installed, left, nil, []AppRole{Implement}, issue); !slices.Equal(dirs, bundle.DirNames()) {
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

// The issue's own owner is the one owner whose failed mint is not left out: the bundle is served
// from that directory, and a role that cannot act on its own issue's repository has nothing to
// do, so a suspension of it fails the whole bundle, naming the owner, the App and the role, and
// leaves nothing out of anything — no line said, nothing recorded — even for another owner whose
// mint failed in the same build. A failed read of the installations fails the bundle too, before
// anything is minted (TestABundleFailsWhenTheAppsInstallationsCannotBeRead).
func TestAFailedMintForTheIssuesOwnOwnerFailsTheBundle(t *testing.T) {
	now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"acme", "ownlabs", "zedlabs"}, slug: "legion-implementer"}
	github.forbids = func(owner string) bool { return owner == "acme" || owner == "ownlabs" }
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, body.Repositories...)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	log, said := bundleLog()
	served := servesOneOf("ownlabs/widgets")
	installed, left := NewInstalled(), NewLeftOut()
	credential := GitHubCredential(tokens, served, ghrepo.Renames{}, installed, left, RoleApps{}, claimsOf("acme/widgets", "zedlabs/widgets"), log)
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
	if dirs, want := GitHubDirs(served, ghrepo.Renames{}, installed, left, nil, []AppRole{Implement}, issue), []string{"ownlabs"}; !slices.Equal(dirs, want) {
		t.Errorf("GitHubDirs = %q, want %q: nothing is recorded left out of a bundle that failed", dirs, want)
	}
}

// A bundle's default is the directory its issue's own repository routes to, the one `legion gh`
// and `legion git-credential` answer that repository from (ghconfig.RouteDir, ghroute.DirFor),
// and never the recorded owner's by name alone. With the App installed on both
// accounts of the pair sjawhar/legion -> cybermonklabs/legion, sjawhar's directory holds
// sjawhar's own lease, which cannot write the repository that moved: an issue recorded on
// sjawhar/legion defaults to the cybermonklabs directory, whose lease can, and so does one
// recorded under the name GitHub holds it by. An issue on another repository of sjawhar's, which
// no pair moved, keeps sjawhar's own.
func TestABundleDefaultsToTheDirectoryItsIssuesRepositoryRoutesTo(t *testing.T) {
	served := servesOneOf("Cybermonklabs/legion", "sjawhar/oh-my-pi")
	renames := ghrepo.MustRenames(legionRename)
	credential := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("cybermonklabs", "sjawhar")), served, renames,
		NewInstalled(), NewLeftOut(), RoleApps{}, claimsOf("cybermonklabs/legion", "sjawhar/oh-my-pi"),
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

// endedTokens answers the lease of own from what it holds, as a Manager answers a lease it has
// cached whatever the caller's context, and every other owner's with the caller's context's end,
// as a mint asked after its caller went away is answered.
type endedTokens struct {
	ownerTokens
	own string
}

func (t endedTokens) Token(ctx context.Context, role AppRole, owner string, _ []string) (Lease, error) {
	if !strings.EqualFold(owner, t.own) && ctx.Err() != nil {
		return Lease{}, ctx.Err()
	}
	return t.ownerTokens.Token(ctx, role, owner, []string{"legion"})
}

// A mint the caller's own context ended says nothing about the owner's installation: the bundle
// fails with the context's end rather than leave that owner's directory out, so nothing is said
// or recorded of an owner whose mint nobody answered.
func TestAMintTheCallersContextEndedLeavesNothingOut(t *testing.T) {
	log, said := bundleLog()
	served := servesOneOf("sjawhar/legion")
	installed, left := NewInstalled(), NewLeftOut()
	credential := GitHubCredential(sourceOf(endedTokens{own: "sjawhar"}, installedOnOwners("endedlabs", "sjawhar")), served,
		ghrepo.Renames{}, installed, left, RoleApps{}, claimsOf("endedlabs/widgets"),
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
	if dirs, want := GitHubDirs(served, ghrepo.Renames{}, installed, left, nil, []AppRole{Implement}, issue), []string{"sjawhar"}; !slices.Equal(dirs, want) {
		t.Errorf("GitHubDirs = %q, want %q: nothing is recorded left out", dirs, want)
	}
}

// A mint's failure leaves an owner's directory out only where it is GitHub's definitive answer
// about that installation (leaveOutReason), here the installation's own read saying that its
// account suspended it. Every other failure fails the bundle and records and says nothing. A
// 403 to the token request is one, even where its message names a suspension, as GitHub answers
// an installation suspended after the read found it standing: the daemon reads a suspension
// from the installation's suspended_at and never from a message GitHub may reword, and the next
// mint's read finds it. The others are GitHub's secondary rate limit, which it also answers 403
// and which the body and the headers name, a 5xx, and no answer at all. Failing costs a retry,
// since a refresh that fails keeps the last tokens and asks again a minute later; leaving a
// directory out over a blip would narrow a role's reach with nothing to read it by.
func TestAMintLeavesADirectoryOutOnlyOverAnAnswerAboutTheInstallation(t *testing.T) {
	for _, tc := range []struct {
		name, owner string
		// suspended makes the owner's installation one its account suspended after GitHub
		// listed it (keyModeGitHub.forbids). answer, when it is set, answers the owner's token
		// request.
		suspended bool
		answer    func(w http.ResponseWriter)
		leftOut   bool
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
				return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, body.Repositories...)
			}
			tokens := keyModeManager(t, github, &now, &stderr)
			log, said := bundleLog()
			served := servesOneOf("sjawhar/legion")
			installed, left := NewInstalled(), NewLeftOut()
			issue := ghrepo.MustParse("sjawhar/legion")

			bundle, err := GitHubCredential(tokens, served, ghrepo.Renames{}, installed, left, RoleApps{}, claimsOf(tc.owner+"/widgets"), log)(context.Background(), "", claim.RoleImplementer, issue)
			dirs := GitHubDirs(served, ghrepo.Renames{}, installed, left, nil, []AppRole{Implement}, issue)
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
			if want := []string{"sjawhar"}; !slices.Equal(dirs, want) {
				t.Errorf("GitHubDirs = %q, want %q: nothing is recorded left out", dirs, want)
			}
		})
	}
}

// shiftingTokens answers owner's every mint with *err, and every other owner's as ownerTokens
// does: an installation whose answer a test changes between two bundles.
type shiftingTokens struct {
	ownerTokens
	owner string
	err   *error
}

func (t shiftingTokens) Token(ctx context.Context, role AppRole, owner string, _ []string) (Lease, error) {
	if strings.EqualFold(owner, t.owner) {
		return Lease{}, *t.err
	}
	return t.ownerTokens.Token(ctx, role, owner, []string{"legion"})
}

// The line a directory left out is said on is said once per App, owner and reason: a second
// bundle leaving it out for the same reason says nothing, and one leaving it out for another
// reason says so, since a changed reason is news an operator acts on differently.
func TestALeftOutDirectoryIsSaidAgainWhenItsReasonChanges(t *testing.T) {
	log, said := bundleLog()
	refusal := fmt.Errorf("%w: no installation on shiftlabs", ErrNotInstalled)
	tokens := shiftingTokens{owner: "shiftlabs", err: &refusal}
	credential := GitHubCredential(sourceOf(tokens, installedOnOwners("shiftlabs", "sjawhar")), servesOneOf("sjawhar/legion"),
		ghrepo.Renames{}, NewInstalled(), NewLeftOut(), RoleApps{}, claimsOf("shiftlabs/widgets"),
		log)

	build := func(when string) {
		t.Helper()
		if bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/legion")); err != nil || !slices.Equal(bundle.DirNames(), []string{"sjawhar"}) {
			t.Fatalf("%s: the bundle = %q, %v; want sjawhar's directory alone", when, bundle.DirNames(), err)
		}
	}
	build("the first bundle")
	build("a second bundle for the same reason")
	refusal = fmt.Errorf("the implement App's installation on shiftlabs is granted none of the permissions its token asks for: %w", errGrantedNone)
	build("a bundle for another reason")

	lines := leftOutLines(said, "shiftlabs")
	if len(lines) != 2 || !strings.Contains(lines[0], `reason="not installed"`) || !strings.Contains(lines[1], `reason="granted none"`) {
		t.Errorf("the log holds %q for shiftlabs, want one line for each of its two reasons", lines)
	}
}
