package worldauth

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// The daemon's token source over the World: the implement App's lease on the owner it may write
// writes there, its read lease and its lease on the owner it may only read are refused that write,
// an owner it is not installed on and a request naming no repository mint nothing, and its
// installed owners are the World's.
func TestTheWorldsAppsAreTheDaemonsTokenSource(t *testing.T) {
	w := githubtest.NewWorld(t, githubtest.WorldSpec{
		Apps: []githubtest.App{{
			Slug: "legion-implement", ID: 101, Login: "legion-implementer[bot]", Role: "implement",
			Owners: map[string]string{"Acme": "write", "other": "read"},
		}},
		Repos: []githubtest.Repo{
			{Owner: "acme", Name: "widgets", DefaultBranch: "main", Issues: []int{1}},
			{Owner: "other", Name: "library", DefaultBranch: "main", Issues: []int{1}},
		},
	})
	tokens := Source(w)
	ctx := context.Background()
	write := func(lease appauth.Lease, repo string) int {
		t.Helper()
		request, err := http.NewRequest(http.MethodPost, w.URL()+"/repos/"+repo+"/issues/1/comments", bytes.NewBufferString(`{"body":"a comment"}`))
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

	lease, err := tokens.Token(ctx, appauth.Implement, "acme", []string{"widgets"})
	if err != nil {
		t.Fatalf("the implement lease on acme: %v", err)
	}
	if lease.Identity.Name != "legion-implementer[bot]" || lease.Installation == "" || !lease.ExpiresAt.After(lease.Minted) {
		t.Errorf("the implement lease is %+v, want the App's bot identity, an installation and an expiry after its mint", lease)
	}
	if status := write(lease, "acme/widgets"); status != http.StatusCreated {
		t.Errorf("the implement lease's comment on acme/widgets#1 answered %d, want 201", status)
	}
	read, err := tokens.ReadToken(ctx, appauth.Implement, "acme", []string{"widgets"})
	if err != nil {
		t.Fatalf("the implement read lease on acme: %v", err)
	}
	if status := write(read, "acme/widgets"); status != http.StatusForbidden {
		t.Errorf("the read lease's comment on acme/widgets#1 answered %d, want 403", status)
	}
	other, err := tokens.Token(ctx, appauth.Implement, "other", []string{"library"})
	if err != nil {
		t.Fatalf("the implement lease on other: %v", err)
	}
	if status := write(other, "other/library"); status != http.StatusForbidden {
		t.Errorf("the lease on other, which the App may only read, answered %d for a comment, want 403", status)
	}
	if got := w.Comments("acme", "widgets", 1); len(got) != 1 {
		t.Errorf("acme/widgets#1 holds %+v, want the one comment the write lease made", got)
	}

	if _, err := tokens.Token(ctx, appauth.Implement, "stranger", []string{"x"}); err == nil {
		t.Error("a lease on an owner the App is not installed on was minted")
	}
	if _, err := tokens.Token(ctx, appauth.Implement, "acme", nil); err == nil {
		t.Error("a lease naming no repository was minted")
	}
	if _, err := tokens.Token(ctx, appauth.Review, "acme", []string{"widgets"}); err == nil {
		t.Error("a lease of a role the World has no App of was minted")
	}
	owners, err := tokens.InstalledOwners(ctx, appauth.Implement)
	if err != nil || !slices.Equal(owners, []string{"acme", "other"}) {
		t.Errorf("the implement App is installed on %v (%v), want [acme other]", owners, err)
	}
}
