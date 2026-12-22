package appauth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// A recorded issue repository absent from GitHub's token response does not cause a narrower
// retry or prevent the bundle from serving either installation. GitHub, not the claim, decides
// which repositories each installation-wide token reaches.
func TestAStaleIssueRepositoryDoesNotNarrowTheBundle(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"staleowner", "otherowner"}, slug: "legion-implementer"}
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, "gadgets", "widgets")
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	log, said := bundleLog()
	credential := GitHubCredential(tokens, servesOneOf("staleowner/gone"), ghrepo.Renames{}, nil, nil, RoleApps{}, log)

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("staleowner/gone"))
	if err != nil {
		t.Fatalf("credential with a stale issue repository: %v", err)
	}
	if want := []string{"otherowner", "staleowner"}; !slices.Equal(bundle.DirNames(), want) || bundle.Default != "staleowner" {
		t.Fatalf("bundle = %q with default %q, want %q from staleowner", bundle.DirNames(), bundle.Default, want)
	}
	minted := bundleTokens(t, bundle)
	if minted["otherowner"] == "" || minted["staleowner"] == "" || minted["otherowner"] == minted["staleowner"] {
		t.Errorf("tokens = %v, want a distinct token for each installation", minted)
	}
	texts := github.exchangeTexts()
	if len(texts) != 2 {
		t.Fatalf("%d exchanges, want one per installation and no repository retry", len(texts))
	}
	for i, text := range texts {
		keys, repositories, _ := namedInExchange(t, text)
		if slices.Contains(keys, "repositories") || slices.Contains(keys, "repository_ids") {
			t.Errorf("exchange %d restricted repositories to %q (keys %q)", i+1, repositories, keys)
		}
	}
	if said.Len() != 0 {
		t.Errorf("the bundle logged %q, want no repository or owner left out", said.String())
	}
}

// A permissions refusal for the default owner's installation fails the whole bundle. It must
// not be retried as a token for only the issue's repository.
func TestARefusedDefaultLeaseDoesNotFallBackToTheIssuesRepository(t *testing.T) {
	var minted []string
	tokens := countingTokens{ownerTokens: ownerTokens{unreachable: map[string]bool{"fallbackowner": true}}, minted: &minted}
	credential := GitHubCredential(sourceOf(tokens, installedOnOwners("fallbackowner", "otherowner")),
		servesOneOf("fallbackowner/widgets"), ghrepo.Renames{}, nil, nil, RoleApps{}, quietBundleLog())

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("fallbackowner/widgets"))
	if !errors.Is(err, ErrNarrowingRefused) || len(bundle.Dirs) != 0 {
		t.Fatalf("bundle = %q, %v; want no bundle and the permissions refusal", bundle.DirNames(), err)
	}
	if want := []string{"fallbackowner"}; !slices.Equal(minted, want) {
		t.Errorf("minted for %q, want %q: the default refusal is not retried for a repository", minted, want)
	}
}

// Leaving a refused non-default owner out depends on the error, not the words chosen for the
// warning. The other installed owner's directory remains available.
func TestLeavingOutAnOwnerDoesNotDependOnTheWarningWords(t *testing.T) {
	for cause, reason := range leaveOutReasons {
		t.Cleanup(func() { leaveOutReasons[cause] = reason })
		leaveOutReasons[cause] = "a reason in other words"
	}
	log, said := bundleLog()
	credential := GitHubCredential(sourceOf(ownerTokens{refuse: "wordsbad"}, installedOnOwners("wordsbad", "wordsowner")),
		servesOneOf("wordsowner/widgets"), ghrepo.Renames{}, nil, nil, RoleApps{}, log)

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("wordsowner/widgets"))
	if err != nil || !slices.Equal(bundle.DirNames(), []string{"wordsowner"}) || bundle.Default != "wordsowner" {
		t.Fatalf("bundle = %q with default %q, %v; want wordsowner alone", bundle.DirNames(), bundle.Default, err)
	}
	if got, want := bundleTokens(t, bundle)["wordsowner"], "implement-token-for-wordsowner"; got != want {
		t.Errorf("wordsowner holds %q, want %q", got, want)
	}
	if lines := leftOutLines(said, "wordsbad"); len(lines) != 1 || !strings.Contains(lines[0], "a reason in other words") {
		t.Errorf("the log holds %q for wordsbad, want one warning with the changed reason", lines)
	}
}
