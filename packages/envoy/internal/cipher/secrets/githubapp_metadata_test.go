// packages/envoy/internal/cipher/secrets/githubapp_metadata_test.go
// GitHubApp.Metadata, the read a session's release of a github-app name behind the airlock makes in
// place of a mint, driven with the installation objects of testdata/github-installation-metadata.json:
// two real organization-scoped Installation objects of one GitHub App, with their ids and logins
// replaced before they were saved (the file's provenance says where they came from). The pages the
// stand-in below serves them in are a synthetic arrangement of this test, not a capture of the page
// boundaries of GET /app/installations: a full first page of 100 records made from the first object,
// and a second page made from the second, which a parser that stops after the first page never
// reads.
package secrets_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

const (
	// installationMetadataFixture is the file of captured Installation objects, and
	// installationMetadataPin its SHA-256: a changed fixture changes its pin.
	installationMetadataFixture = "testdata/github-installation-metadata.json"
	installationMetadataPin     = "761680cb2d32f94302c8c8fc2038870012592534ee415747e9ae40e7bd2c3080"
	// installationMetadataSource is the content SHA-256 of version 1 of the Dispatch artifact the
	// file's installations were taken from, which its provenance names.
	installationMetadataSource = "df6625107eefa777d85a8986278c55df986dd6c05180e123380d305eacab0bb5"
)

// capturedInstallations is the fixture file: its provenance, and the two Installation objects as
// the artifact holds them.
type capturedInstallations struct {
	Provenance struct {
		Source        string `json:"source"`
		Version       int    `json:"version"`
		ContentSHA256 string `json:"content_sha256"`
		Derived       string `json:"derived"`
	} `json:"provenance"`
	Installations []map[string]any `json:"installations"`
}

// readCapturedInstallations is the fixture file, held to its pin and to the provenance that says
// its pages are synthetic.
func readCapturedInstallations(t *testing.T) capturedInstallations {
	t.Helper()
	raw, err := os.ReadFile(installationMetadataFixture)
	if err != nil {
		t.Fatalf("read %s: %v", installationMetadataFixture, err)
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != installationMetadataPin {
		t.Fatalf("%s has sha256 %x; the pin is %s: a changed fixture changes its pin", installationMetadataFixture, sum, installationMetadataPin)
	}
	var captured capturedInstallations
	if err := json.Unmarshal(raw, &captured); err != nil {
		t.Fatalf("decode %s: %v", installationMetadataFixture, err)
	}
	if captured.Provenance.Version != 1 || captured.Provenance.ContentSHA256 != installationMetadataSource ||
		!strings.Contains(captured.Provenance.Derived, "Synthetic pagination") || len(captured.Installations) != 2 {
		t.Fatalf("%s's provenance is %+v with %d installations; want version 1 of the artifact %s, its pagination named synthetic, and its two installations",
			installationMetadataFixture, captured.Provenance, len(captured.Installations), installationMetadataSource)
	}
	return captured
}

// derivedRecord is record, one captured Installation object, with an id and a login of its own: a
// record of the synthetic pages, holding every other field as it was captured.
func derivedRecord(t *testing.T, record map[string]any, id int64, login string) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode a captured installation: %v", err)
	}
	var copied map[string]any
	if err := json.Unmarshal(encoded, &copied); err != nil {
		t.Fatalf("decode a captured installation: %v", err)
	}
	account, ok := copied["account"].(map[string]any)
	if !ok {
		t.Fatal("a captured installation holds no account object")
	}
	copied["id"], account["login"] = id, login
	return copied
}

// listingStand is GitHub for the fixture's App: GET /app/installations a page at a time, as
// GitHub serves it under per_page and page, and the access_tokens route, which answers a token of
// contents at read (readToken). It records the query of each listing it served and counts the
// tokens it minted. A stand set to answer malformed lists every page as an object, the shape of
// GitHub's organization endpoint, which the App's listing parser does not read.
type listingStand struct {
	server *httptest.Server

	mu        sync.Mutex
	pages     [][]map[string]any
	malformed bool
	listings  []string
	minted    int
}

func newListingStand(t *testing.T, pages ...[]map[string]any) *listingStand {
	t.Helper()
	s := &listingStand{pages: pages}
	s.server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.server.Close)
	return s
}

func (s *listingStand) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
		s.listings = append(s.listings, r.URL.RawQuery)
		page, err := strconv.Atoi(r.URL.Query().Get("page"))
		if err != nil || page < 1 || r.URL.Query().Get("per_page") != "100" {
			http.Error(w, "the stand-in lists 100 installations a page, from page 1", http.StatusBadRequest)
			return
		}
		answer := []map[string]any{}
		if page <= len(s.pages) {
			answer = s.pages[page-1]
		}
		if s.malformed {
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(answer), "installations": answer})
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		s.minted++
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(readToken("installation-token-"+id, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)))
	default:
		http.Error(w, "the stand-in serves GET /app/installations and POST /app/installations/{id}/access_tokens, not "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}
}

// listed is the query of every listing the stand served, in order.
func (s *listingStand) listed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.listings)
}

// tokens is how many tokens the stand minted.
func (s *listingStand) tokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.minted
}

// serves replaces the pages the stand lists from here on.
func (s *listingStand) serves(pages ...[]map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pages = pages
}

// answersMalformed sets whether the stand lists each page in a form the parser does not read.
func (s *listingStand) answersMalformed(malformed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.malformed = malformed
}

// bothPages is the query of a listing of both pages, in order: what one read of the whole listing
// sends.
var bothPages = []string{"per_page=100&page=1", "per_page=100&page=2"}

// TestInstallationMetadataUsesEveryPageAndRefreshesOnAMiss: GitHubApp.Metadata answers the
// installations a release would mint for from the App's whole listing, every page of it, and asks
// GitHub for no token. It holds that listing for InstallationListingLife, ten minutes: a read one
// second before that answers from it and lists nothing, and a read at ten minutes lists every page
// again. A scope naming an account the held listing has no usable installation on lists again at
// once, whatever the listing's age. Each refusal Mint makes before a token request is made the same
// way, a listing the parser cannot read is refused as the upstream's failure, and none of them
// mints. The installation identity Metadata answers is the one Mint carries beside the token it
// mints, for both value forms.
func TestInstallationMetadataUsesEveryPageAndRefreshesOnAMiss(t *testing.T) {
	t.Parallel()
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	captured := readCapturedInstallations(t)
	first, second := captured.Installations[0], captured.Installations[1]
	// The synthetic pages: 100 records made from the first captured object, which is a full page
	// and so asks for the next one, and the second captured object as it was saved.
	firstPage := make([]map[string]any, 100)
	for i := range firstPage {
		firstPage[i] = derivedRecord(t, first, int64(1000+i), fmt.Sprintf("example-org-1-%03d", i))
	}
	secondPage := []map[string]any{second}

	const appID = "123456"
	value := githubAppValue(t, appID, key)
	stand := newListingStand(t, firstPage, secondPage)
	start := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	now := start
	app := secrets.GitHubApp{Base: stand.server.URL, HTTP: stand.server.Client(), Now: func() time.Time { return now }, Listings: &secrets.InstallationListings{}}
	metadataOf := func(t *testing.T, scope *secrets.GitHubScope) (secrets.Metadata, error) {
		t.Helper()
		return app.Metadata(t.Context(), secrets.MintRequest{Value: value, GitHub: scope})
	}
	// requireListings fails t unless the stand served want since the mark taken before.
	requireListings := func(t *testing.T, mark int, want []string, when string) {
		t.Helper()
		if got := stand.listed()[mark:]; !slices.Equal(got, want) {
			t.Fatalf("%s, the stand served the listings %q; want %q", when, got, want)
		}
	}

	t.Run("every page", func(t *testing.T) {
		metadata, err := metadataOf(t, readScope("example-org-1-042", "example-org-2"))
		want := []secrets.Installation{{Account: "example-org-1-042", ID: 1042}, {Account: "example-org-2", ID: 2}}
		if err != nil || !slices.Equal(metadata.Installations, want) || !slices.Equal(metadata.Accounts, []string{"example-org-1-042", "example-org-2"}) ||
			metadata.LeftOut != nil || metadata.CheckMints {
			t.Fatalf("Metadata = %+v, %v; want the installations %v, the second of them from the second page, nothing left out and no check that mints", metadata, err, want)
		}
		requireListings(t, 0, bothPages, "the first read")
	})

	t.Run("the ten-minute boundary", func(t *testing.T) {
		mark := len(stand.listed())
		now = start.Add(secrets.InstallationListingLife - time.Second)
		if metadata, err := metadataOf(t, readScope("example-org-2")); err != nil || !slices.Equal(metadata.Installations, []secrets.Installation{{Account: "example-org-2", ID: 2}}) {
			t.Fatalf("Metadata one second before the listing's life ends = %+v, %v; want example-org-2's installation", metadata, err)
		}
		requireListings(t, mark, nil, "one second before the listing's ten minutes end")
		now = start.Add(secrets.InstallationListingLife)
		if _, err := metadataOf(t, readScope("example-org-2")); err != nil {
			t.Fatalf("Metadata at ten minutes: %v", err)
		}
		requireListings(t, mark, bothPages, "at ten minutes")
	})

	t.Run("a missing target lists again at once", func(t *testing.T) {
		// The App is installed on example-org-3 after the listing was read, one minute into its
		// ten: the held listing has no installation there.
		stand.serves(firstPage, append(slices.Clone(secondPage), derivedRecord(t, second, 3, "example-org-3")))
		now = now.Add(time.Minute)
		mark := len(stand.listed())
		if metadata, err := metadataOf(t, readScope("example-org-3")); err != nil || !slices.Equal(metadata.Installations, []secrets.Installation{{Account: "example-org-3", ID: 3}}) {
			t.Fatalf("Metadata of an account the held listing misses = %+v, %v; want the installation GitHub lists now", metadata, err)
		}
		requireListings(t, mark, bothPages, "a scope the held listing misses")
		now = now.Add(time.Minute)
		if _, err := metadataOf(t, readScope("example-org-3")); err != nil {
			t.Fatalf("Metadata of the account the new listing holds: %v", err)
		}
		requireListings(t, mark, bothPages, "a scope the new listing holds")
		// An account the App is not installed on misses every listing, so each release of it
		// lists again, and is refused as Mint refuses it.
		for range 2 {
			if _, err := metadataOf(t, readScope("example-org-9")); !errors.Is(err, secrets.ErrMintNoInstallation) {
				t.Fatalf("Metadata of an account with no installation = %v; want ErrMintNoInstallation", err)
			}
		}
		requireListings(t, mark, append(slices.Clone(bothPages), append(slices.Clone(bothPages), bothPages...)...), "two scopes no listing holds")
	})

	t.Run("each refusal Mint makes before a token request", func(t *testing.T) {
		suspended := derivedRecord(t, first, 41, "example-org-suspended")
		suspended["suspended_at"] = "2026-11-01T00:00:00Z"
		metadataOnly := derivedRecord(t, first, 42, "example-org-metadata")
		metadataOnly["permissions"] = map[string]string{"metadata": "read"}
		refusing := newListingStand(t, []map[string]any{
			suspended, metadataOnly,
			derivedRecord(t, second, 43, "example-org-twice"), derivedRecord(t, second, 44, "Example-Org-Twice"),
		})
		fresh := secrets.GitHubApp{Base: refusing.server.URL, HTTP: refusing.server.Client(), Listings: &secrets.InstallationListings{}}
		bareToken := &secrets.GitHubScope{Accounts: []string{"example-org-twice"}, Permissions: map[string]string{"contents": "read", "metadata": "read"}, Value: githubname.ValueToken}
		for _, row := range []struct {
			name  string
			scope *secrets.GitHubScope
			want  error
		}{
			{"a suspended installation", readScope("example-org-suspended"), secrets.ErrMintNoInstallation},
			{"an installation holding none of the profile's permissions", readScope("example-org-metadata"), secrets.ErrMintEmptyCut},
			{"a bare token of an account with two installations", bareToken, secrets.ErrMintSeveralInstallations},
		} {
			if _, err := fresh.Metadata(t.Context(), secrets.MintRequest{Value: value, GitHub: row.scope}); !errors.Is(err, row.want) {
				t.Errorf("Metadata of %s = %v; want %v", row.name, err, row.want)
			}
		}
		if minted := refusing.tokens(); minted != 0 {
			t.Fatalf("the refused reads minted %d tokens; want none", minted)
		}
	})

	t.Run("a listing the parser cannot read", func(t *testing.T) {
		malformed := newListingStand(t, secondPage)
		malformed.answersMalformed(true)
		fresh := secrets.GitHubApp{Base: malformed.server.URL, HTTP: malformed.server.Client(), Listings: &secrets.InstallationListings{}}
		metadata, err := fresh.Metadata(t.Context(), secrets.MintRequest{Value: value, GitHub: readScope("example-org-2")})
		if !errors.Is(err, secrets.ErrMintUpstream) || metadata.Installations != nil {
			t.Fatalf("Metadata of a listing in the organization endpoint's shape = %+v, %v; want ErrMintUpstream and no installation", metadata, err)
		}
		// Nothing was held, so the next read lists again and answers once GitHub does.
		malformed.answersMalformed(false)
		if metadata, err := fresh.Metadata(t.Context(), secrets.MintRequest{Value: value, GitHub: readScope("example-org-2")}); err != nil || len(metadata.Installations) != 1 {
			t.Fatalf("Metadata after the listing reads again = %+v, %v; want example-org-2's installation", metadata, err)
		}
		if minted := malformed.tokens(); minted != 0 {
			t.Fatalf("the metadata reads minted %d tokens; want none", minted)
		}
	})

	if minted := stand.tokens(); minted != 0 {
		t.Fatalf("Metadata minted %d tokens; want none", minted)
	}

	t.Run("the installation identity of both forms", func(t *testing.T) {
		for _, form := range []string{githubname.ValueInstallations, githubname.ValueToken} {
			scope := readScope("example-org-2")
			scope.Value = form
			metadata, err := metadataOf(t, scope)
			if err != nil {
				t.Fatalf("Metadata of the %s form: %v", form, err)
			}
			minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: scope})
			want := []secrets.Installation{{Account: "example-org-2", ID: 2}}
			if err != nil || !slices.Equal(metadata.Installations, want) || !slices.Equal(minted.Installations, want) {
				t.Fatalf("the %s form: Metadata answers %v and Mint carries %v (%v); want %v for both", form, metadata.Installations, minted.Installations, err, want)
			}
		}
		if minted := stand.tokens(); minted != 2 {
			t.Fatalf("the two mints asked for %d tokens; want one each", minted)
		}
	})
}

// TestAMintHandedItsReleasesListingListsNothing: a release whose check must mint lists the App's
// installations once. Metadata that lists them from GitHub, every page, answers that listing
// (Metadata.Listed), and a Mint handed it (MintRequest.Listed) mints from it and lists nothing. A
// Metadata that answers from its held listing answers none, and a Mint handed none, or one of
// another App, lists every page for itself.
//
// The negative control: have Mint list for itself whatever it is handed, as it did before, and the
// first Mint lists both pages again.
func TestAMintHandedItsReleasesListingListsNothing(t *testing.T) {
	t.Parallel()
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	captured := readCapturedInstallations(t)
	firstPage := make([]map[string]any, 100)
	for i := range firstPage {
		firstPage[i] = derivedRecord(t, captured.Installations[0], int64(1000+i), fmt.Sprintf("example-org-1-%03d", i))
	}
	stand := newListingStand(t, firstPage, []map[string]any{captured.Installations[1]})
	app := secrets.GitHubApp{Base: stand.server.URL, HTTP: stand.server.Client(), Listings: &secrets.InstallationListings{}}
	value, otherApp := githubAppValue(t, "123456", key), githubAppValue(t, "654321", key)
	release := func(value string) secrets.MintRequest {
		return secrets.MintRequest{Value: value, GitHub: readScope("example-org-2")}
	}
	requireListings := func(t *testing.T, mark int, want []string, when string) {
		t.Helper()
		if got := stand.listed()[mark:]; !slices.Equal(got, want) {
			t.Fatalf("%s, the stand served the listings %q; want %q", when, got, want)
		}
	}

	metadata, err := app.Metadata(t.Context(), release(value))
	if err != nil || metadata.Listed == nil {
		t.Fatalf("Metadata with no listing held = %+v, %v; want the listing it made", metadata, err)
	}
	requireListings(t, 0, bothPages, "after the release's Metadata")
	handed := release(value)
	handed.Listed = metadata.Listed
	minted, err := app.Mint(t.Context(), handed)
	if err != nil || !slices.Equal(minted.Installations, metadata.Installations) {
		t.Fatalf("Mint handed the release's listing = %+v, %v; want the installations Metadata answered, %v", minted, err, metadata.Installations)
	}
	requireListings(t, 0, bothPages, "after the release's Mint handed that listing")

	held, err := app.Metadata(t.Context(), release(value))
	if err != nil || held.Listed != nil {
		t.Fatalf("Metadata from the held listing = %+v, %v; want no listing answered", held, err)
	}
	requireListings(t, 0, bothPages, "after a Metadata from the held listing")

	other, err := app.Metadata(t.Context(), release(otherApp))
	if err != nil || other.Listed == nil {
		t.Fatalf("Metadata of another App = %+v, %v; want the listing it made", other, err)
	}
	mark := len(stand.listed())
	for _, row := range []struct {
		what   string
		listed *secrets.InstallationListing
	}{{"no listing", nil}, {"another App's listing", other.Listed}} {
		request := release(value)
		request.Listed = row.listed
		if _, err := app.Mint(t.Context(), request); err != nil {
			t.Fatalf("Mint handed %s: %v", row.what, err)
		}
	}
	requireListings(t, mark, append(slices.Clone(bothPages), bothPages...), "after a Mint handed no listing and one handed another App's")
	if tokens := stand.tokens(); tokens != 3 {
		t.Fatalf("the stand minted %d tokens; want one for each Mint", tokens)
	}
}
