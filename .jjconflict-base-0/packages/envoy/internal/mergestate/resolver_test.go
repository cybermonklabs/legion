package mergestate

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type mergeCatalog struct {
	repositories      []string
	err               error
	listingErr        error
	suspended         bool
	installationsRead []int64
	installationLists int
	freshListings     int
}

func (c *mergeCatalog) ReadInstallations(context.Context) ([]Installation, error) {
	c.installationLists++
	return []Installation{{ID: 7, AccountLogin: "acme", Suspended: c.suspended}, {ID: 8, AccountLogin: "not-acme"}}, c.err
}

func (c *mergeCatalog) ReadInstallationRepositoriesByID(ctx context.Context, id int64) ([]string, error) {
	c.installationsRead = append(c.installationsRead, id)
	if FreshToken(ctx) {
		c.freshListings++
		FreshTokenMinted(ctx)
	}
	if c.listingErr != nil {
		return nil, c.listingErr
	}
	return c.repositories, c.err
}

func TestMergeStateSuspendedInstallationResolvesNothing(t *testing.T) {
	catalog := &mergeCatalog{repositories: []string{"acme/site_io"}, suspended: true}
	matches, err := resolveRepository(t.Context(), catalog, PullRequest{Owner: "acme", Repo: "site_io", Number: "1"})
	if !errors.Is(err, ErrNoInstalledRepository) || matches != nil {
		t.Fatalf("a topic whose owner's only installation is suspended resolved to %v, %v; want ErrNoInstalledRepository", matches, err)
	}
	if len(catalog.installationsRead) != 0 {
		t.Fatalf("listed the repositories of suspended installations %v, want none", catalog.installationsRead)
	}
}

func TestMergeStateResolvesSanitizedTopicFromCanonicalCatalog(t *testing.T) {
	for _, test := range []struct {
		name         string
		repositories []string
		want         []string
		wantError    bool
	}{
		{"dot", []string{"acme/site.io"}, []string{"site.io"}, false},
		{"underscore", []string{"acme/site_io"}, []string{"site_io"}, false},
		{"collision", []string{"acme/site.io", "acme/site_io", "acme/site.io"}, []string{"site.io", "site_io"}, false},
		{"absent", []string{"acme/other"}, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			catalog := &mergeCatalog{repositories: test.repositories}
			matches, err := resolveRepository(context.Background(), catalog, PullRequest{Owner: "acme", Repo: "site_io", Number: "1"})
			if (err != nil) != test.wantError {
				t.Fatalf("resolve: %v, want error %t", err, test.wantError)
			}
			var got []string
			for _, p := range matches {
				if p.Owner != "acme" || p.Number != "1" || p.TopicOnly {
					t.Fatalf("invalid canonical target: %+v", p)
				}
				got = append(got, p.Repo)
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("lookup repositories %v, want every canonical match %v", got, test.want)
			}
			if !slices.Equal(catalog.installationsRead, []int64{7}) {
				t.Fatalf("read unrelated installations: %v", catalog.installationsRead)
			}
		})
	}
	catalog := &mergeCatalog{err: errors.New("catalog unavailable")}
	if _, err := resolveRepository(context.Background(), catalog, PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}); err == nil {
		t.Fatal("catalog failure guessed a repository")
	}
}

func TestMergeStateConfiguredCurrentCaseRetainsCatalogSpelling(t *testing.T) {
	catalog := &mergeCatalog{repositories: []string{"acme/Site.IO"}}
	got, err := resolveRepository(t.Context(), catalog, PullRequest{Owner: "AcMe", Repo: "SiTe_iO", Number: "1"})
	want := []PullRequest{{Owner: "acme", Repo: "Site.IO", Number: "1"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("configured current name did not retain the authoritative spelling: got=%+v err=%v want=%+v", got, err, want)
	}
}

func TestMergeStateDiscoverySharesOneFreshCatalogWithinEachPass(t *testing.T) {
	catalog := &mergeCatalog{repositories: []string{"acme/site_io", "acme/site.io"}}
	resolve := NewRepositoryResolver(catalog)
	for _, number := range []string{"1", "2"} {
		matches, err := resolve(context.Background(), PullRequest{Owner: "acme", Repo: "site_io", Number: number})
		if err != nil || len(matches) != 2 {
			t.Fatalf("fresh discovery targets=%v error=%v", matches, err)
		}
	}
	if catalog.installationLists != 1 || !slices.Equal(catalog.installationsRead, []int64{7}) {
		t.Fatalf("one pass repeated its fresh catalog: installation lists=%d repository lists=%v", catalog.installationLists, catalog.installationsRead)
	}
	catalog.repositories = []string{"acme/site_io"}
	withinPass, err := resolve(context.Background(), PullRequest{Owner: "acme", Repo: "site_io", Number: "3"})
	if err != nil || len(withinPass) != 2 {
		t.Fatalf("catalog changed within a pass: targets=%v error=%v", withinPass, err)
	}
	nextPass, err := NewRepositoryResolver(catalog)(context.Background(), PullRequest{Owner: "acme", Repo: "site_io", Number: "4"})
	if err != nil || len(nextPass) != 1 || catalog.installationLists != 2 || !slices.Equal(catalog.installationsRead, []int64{7, 7}) {
		t.Fatalf("new pass reused the old snapshot: targets=%v error=%v installation lists=%d repository lists=%v", nextPass, err, catalog.installationLists, catalog.installationsRead)
	}
}
