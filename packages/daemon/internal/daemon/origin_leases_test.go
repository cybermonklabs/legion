package daemon

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestTheProvisioningLeaseUsesTheServedRepository(t *testing.T) {
	t.Parallel()
	oldRepo := ghrepo.MustParse("old-owner/widgets")
	repo := ghrepo.MustParse("acme/widgets")
	github := provisioningStandIn(t, provisioningInstallation{
		id: "77", owner: repo.Owner(),
		granted: map[string]string{"contents": "write", "metadata": "read"},
		answer: func(w http.ResponseWriter, permissions map[string]string) {
			mintedToken(w, "installation-read", permissions)
		},
	})
	var served []ghrepo.Repository
	tokens := newImplementTokens(github.tokens, func(asked ghrepo.Repository) ghrepo.Repository {
		served = append(served, asked)
		return repo
	})
	if got, err := tokens.Token(t.Context(), oldRepo); err != nil || got != "installation-read" {
		t.Fatalf("provisioning lease matched: %t, error: %v", got == "installation-read", err)
	}
	if !slices.Equal(served, []ghrepo.Repository{oldRepo}) {
		t.Errorf("the rename map was asked %v, want %s once", served, oldRepo)
	}
}
