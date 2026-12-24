package worldauth

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// The daemon's token source reaches the whole installation at the requested permissions.
func TestTheWorldsAppsAreTheDaemonsTokenSource(t *testing.T) {
	w := githubtest.NewWorld(t, githubtest.WorldSpec{
		Apps: []githubtest.App{{
			Slug: "legion-implement", ID: 101, Login: "legion-implementer[bot]", Role: "implement",
			Owners: map[string]string{"Acme": "write", "other": "read"},
		}},
		Repos: []githubtest.Repo{
			{Owner: "acme", Name: "widgets", DefaultBranch: "main", Issues: []int{1}},
			{Owner: "other", Name: "library", Private: true, DefaultBranch: "main", Issues: []int{1}},
			{Owner: "acme", Name: "gadgets", Private: true, DefaultBranch: "main", Issues: []int{1}},
			{Owner: "acme", Name: "tools", DefaultBranch: "main", Issues: []int{1}},
		},
	})
	tokens := Source(w)
	ctx := context.Background()
	requestStatus := func(lease appauth.Lease, method, path string, body io.Reader) int {
		t.Helper()
		request, err := http.NewRequest(method, w.URL()+path, body)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "token "+lease.Token)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		return response.StatusCode
	}
	write := func(lease appauth.Lease, repo string) int {
		t.Helper()
		return requestStatus(lease, http.MethodPost, "/repos/"+repo+"/issues/1/comments", bytes.NewBufferString(`{"body":"a comment"}`))
	}

	lease, err := tokens.Token(ctx, appauth.Implement, " Acme ")
	if err != nil {
		t.Fatalf("the implement lease on acme: %v", err)
	}
	if lease.Identity.Name != "legion-implementer[bot]" || lease.Installation == "" || !lease.ExpiresAt.After(lease.Minted) {
		t.Errorf("the implement lease is %+v, want the App's bot identity, an installation and an expiry after its mint", lease)
	}
	for _, repo := range []string{"widgets", "gadgets", "tools"} {
		if status := write(lease, "acme/"+repo); status != http.StatusCreated {
			t.Errorf("the write lease's comment on acme/%s#1 answered %d, want 201", repo, status)
		}
	}
	read, err := tokens.ReadToken(ctx, appauth.Implement, "acme")
	if err != nil {
		t.Fatalf("the implement read lease on acme: %v", err)
	}
	if status := requestStatus(read, http.MethodGet, "/repos/acme/gadgets", nil); status != http.StatusOK {
		t.Errorf("the read lease's lookup of acme/gadgets answered %d, want 200", status)
	}
	if status := write(read, "acme/gadgets"); status != http.StatusForbidden {
		t.Errorf("the read lease's comment on acme/gadgets#1 answered %d, want 403", status)
	}
	if status := requestStatus(read, http.MethodGet, "/repos/other/library", nil); status != http.StatusNotFound {
		t.Errorf("the acme read lease's lookup of another owner's private repository answered %d, want 404", status)
	}
	other, err := tokens.Token(ctx, appauth.Implement, "other")
	if err != nil {
		t.Fatalf("the implement lease on other: %v", err)
	}
	if status := requestStatus(other, http.MethodGet, "/repos/other/library", nil); status != http.StatusOK {
		t.Errorf("the other owner's lease lookup of its private repository answered %d, want 200", status)
	}
	if status := write(other, "other/library"); status != http.StatusForbidden {
		t.Errorf("the lease on other, which the App may only read, answered %d for a comment, want 403", status)
	}
	for _, repo := range []string{"widgets", "gadgets", "tools"} {
		if got := w.Comments("acme", repo, 1); len(got) != 1 {
			t.Errorf("acme/%s#1 holds %+v, want the one comment the write lease made", repo, got)
		}
	}
	if got := w.Comments("other", "library", 1); len(got) != 0 {
		t.Errorf("other/library#1 holds %+v, want no comments", got)
	}

	if _, err := tokens.Token(ctx, appauth.Implement, "stranger"); !errors.Is(err, appauth.ErrNotInstalled) {
		t.Errorf("a lease on an owner the App is not installed on answered %v, want appauth.ErrNotInstalled", err)
	}
	if _, err := tokens.Token(ctx, appauth.Implement, " \t"); err == nil || errors.Is(err, appauth.ErrNotInstalled) {
		t.Errorf("a lease with a blank owner answered %v, want a refusal before installation lookup", err)
	}
	if _, err := tokens.Token(ctx, appauth.Review, "acme"); err == nil {
		t.Error("a lease of a role the World has no App of was minted")
	}
	owners, err := tokens.InstalledOwners(ctx, appauth.Implement)
	if err != nil || !slices.Equal(owners, []string{"acme", "other"}) {
		t.Errorf("the implement App is installed on %v (%v), want [acme other]", owners, err)
	}
}
