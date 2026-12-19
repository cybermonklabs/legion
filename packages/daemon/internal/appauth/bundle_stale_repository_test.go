package appauth

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// installationTokens mints a lease of owner naming repositories only where owner's installation
// holds every one of them, as GitHub's access_tokens answers: one repository it does not hold
// refuses the whole request with a 422 and mints nothing. holds is each owner's repositories, and
// several, where set, refuses any request naming more than one repository whatever it holds, as a
// 422 about the request's permissions does. Each lease names its owner and repositories, and
// asked records each request in order.
type installationTokens struct {
	holds   map[string][]string
	several bool
	mu      sync.Mutex
	asked   []string
}

func (t *installationTokens) mint(role AppRole, owner string, repositories []string) (Lease, error) {
	names := slices.Sorted(slices.Values(repositories))
	t.mu.Lock()
	t.asked = append(t.asked, owner+":"+strings.Join(names, ","))
	t.mu.Unlock()
	if t.several && len(names) > 1 {
		return Lease{}, fmt.Errorf("%w (permissions contents: write)", ErrNarrowingRefused)
	}
	for _, name := range names {
		if !slices.Contains(t.holds[owner], name) {
			return Lease{}, fmt.Errorf("%w (repositories %s)", ErrNarrowingRefused, strings.Join(names, ", "))
		}
	}
	return Lease{Token: string(role) + "-token-for-" + owner + ":" + strings.Join(names, ","), ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (t *installationTokens) Token(_ context.Context, role AppRole, owner string, repositories []string) (Lease, error) {
	return t.mint(role, owner, repositories)
}

func (t *installationTokens) ReadToken(_ context.Context, role AppRole, owner string, repositories []string) (Lease, error) {
	return t.mint(role, owner, repositories)
}

// A repository the claim names that the owner's installation no longer holds (deleted,
// transferred with no configured rename, or deselected) costs that repository alone: GitHub
// refuses the owner's lease naming it whole, so the bundle asks for each repository on its own,
// mints the lease of the ones the installation holds and says each it left out by name. Before,
// one stale recorded pull request on the issue's own owner failed the role's whole bundle.
func TestARepositoryOutsideTheInstallationLeavesTheRestOfTheClaimServed(t *testing.T) {
	tokens := &installationTokens{holds: map[string][]string{"staleowner": {"gadgets", "widgets"}}}
	log, said := bundleLog()
	credential := GitHubCredential(sourceOf(tokens, installedOnOwners("staleowner")),
		servesOneOf("staleowner/widgets", "staleowner/gadgets", "staleowner/gone"), ghrepo.Renames{}, nil, nil,
		RoleApps{}, claimsOf("staleowner/gone", "staleowner/gadgets"), log)

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("staleowner/widgets"))
	if err != nil {
		t.Fatalf("credential = %v, want the bundle served for the repositories the installation holds", err)
	}
	if got, want := bundleTokens(t, bundle)["staleowner"], "implement-token-for-staleowner:gadgets,widgets"; got != want {
		t.Fatalf("the staleowner directory holds %q, want %q: the lease of the claim's repositories but the one outside the installation", got, want)
	}
	if !strings.Contains(said.String(), "staleowner/gone") {
		t.Errorf("the bundle said %q, want the repository it left out named", said.String())
	}
	if strings.Contains(said.String(), "staleowner/gadgets") || strings.Contains(said.String(), "staleowner/widgets") {
		t.Errorf("the bundle said %q, want no repository it kept named as left out", said.String())
	}
}

// Where the owner's lease of the repositories its installation holds is still refused, the
// issue's own owner's directory holds the lease of the issue's repository alone, and the bundle
// says each repository it left out: a role that can act on its own issue's repository has work to
// do, where a bundle refused whole has none. A directory of another owner gets no such fallback,
// since it is no repository of the role's own issue.
func TestTheIssuesOwnerFallsBackToTheIssuesRepositoryAlone(t *testing.T) {
	tokens := &installationTokens{
		holds:   map[string][]string{"fallbackowner": {"gadgets", "widgets"}, "otherowner": {"a", "b"}},
		several: true,
	}
	log, said := bundleLog()
	credential := GitHubCredential(sourceOf(tokens, installedOnOwners("fallbackowner", "otherowner")),
		servesOneOf("fallbackowner/widgets", "fallbackowner/gadgets", "otherowner/a", "otherowner/b"), ghrepo.Renames{}, nil, nil,
		RoleApps{}, claimsOf("fallbackowner/gadgets", "otherowner/a", "otherowner/b"), log)

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("fallbackowner/widgets"))
	if err != nil {
		t.Fatalf("credential = %v, want the bundle served with the issue's repository alone on its owner", err)
	}
	minted := bundleTokens(t, bundle)
	if got, want := minted["fallbackowner"], "implement-token-for-fallbackowner:widgets"; got != want {
		t.Fatalf("the fallbackowner directory holds %q, want %q", got, want)
	}
	if _, held := minted["otherowner"]; held {
		t.Errorf("the bundle holds otherowner's directory %q, want it left out: no repository of the issue is there", minted["otherowner"])
	}
	if !strings.Contains(said.String(), "fallbackowner/gadgets") {
		t.Errorf("the bundle said %q, want fallbackowner/gadgets named as left out", said.String())
	}
}

// The bundle lists the repositories its leases name (ghconfig.Bundle.Repositories), which
// `legion gh` and `legion git-credential` read to say a repository is outside the claim: each
// repository as `<owner>/<name>` of the owner whose installation minted the lease, once, sorted,
// and only those a lease the bundle holds names, so a repository a refused lease left out, and a
// directory left out whole, list none.
func TestTheBundleListsTheRepositoriesItsLeasesName(t *testing.T) {
	tokens := &installationTokens{holds: map[string][]string{"staleowner": {"gadgets", "widgets"}, "otherowner": {"a"}}}
	log, _ := bundleLog()
	credential := GitHubCredential(sourceOf(tokens, installedOnOwners("staleowner", "otherowner")),
		servesOneOf("staleowner/widgets", "staleowner/gadgets", "staleowner/gone", "otherowner/a"), ghrepo.Renames{}, nil, nil,
		RoleApps{}, claimsOf("staleowner/gone", "StaleOwner/Gadgets", "otherowner/a"), log)
	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("staleowner/widgets"))
	if err != nil {
		t.Fatalf("credential = %v, want the bundle served", err)
	}
	if want := []string{"otherowner/a", "staleowner/gadgets", "staleowner/widgets"}; !slices.Equal(bundle.Repositories, want) {
		t.Fatalf("the bundle lists %q, want %q: each repository a lease it holds names, and not the one left out", bundle.Repositories, want)
	}
}

// What the retry reads of a refusal is the refusal itself, never the words it is said in: a
// deployment's checks read those words in the daemon's log, and a change to them changes no
// bundle. The case is the first one above, with every reason's words replaced.
func TestTheRetryReadsTheRefusalAndNotItsWords(t *testing.T) {
	for cause, reason := range leaveOutReasons {
		t.Cleanup(func() { leaveOutReasons[cause] = reason })
		leaveOutReasons[cause] = "a reason in other words"
	}
	tokens := &installationTokens{holds: map[string][]string{"wordsowner": {"gadgets", "widgets"}}}
	credential := GitHubCredential(sourceOf(tokens, installedOnOwners("wordsowner")),
		servesOneOf("wordsowner/widgets", "wordsowner/gadgets", "wordsowner/gone"), ghrepo.Renames{}, nil, nil,
		RoleApps{}, claimsOf("wordsowner/gone", "wordsowner/gadgets"), quietBundleLog())

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("wordsowner/widgets"))
	if err != nil {
		t.Fatalf("credential = %v, want the bundle served whatever words each reason is said in", err)
	}
	if got, want := bundleTokens(t, bundle)["wordsowner"], "implement-token-for-wordsowner:gadgets,widgets"; got != want {
		t.Fatalf("the wordsowner directory holds %q, want %q", got, want)
	}
}
