package podperson_test

import (
	"net/http"
	"testing"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/podperson/podpersontest"
)

// TestStandInRejectsAnAudienceOutsideTheToken models an API server that accepts a token only for
// an audience in both the token and the TokenReview. The overlap is a control for the rejection.
func TestStandInRejectsAnAudienceOutsideTheToken(t *testing.T) {
	t.Parallel()
	cluster := podpersontest.New()
	cluster.AddPod(adaToken, session, "engineering", adaPodName, adaPodUID, podpersontest.Owned("ada"), "agent-secrets")
	server := &podperson.APIServer{URL: cluster.Serve(t, brokerBearer), HTTP: http.DefaultClient, Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: brokerBearer})}
	control, err := server.ReviewToken(t.Context(), adaToken, []string{"agent-secrets"})
	if err != nil || !control.Authenticated {
		t.Fatalf("ReviewToken for the token's audience = %+v, %v; want authenticated", control, err)
	}
	review, err := server.ReviewToken(t.Context(), adaToken, []string{"not-the-token-audience"})
	if err != nil || review.Authenticated {
		t.Fatalf("ReviewToken for an unrelated audience = %+v, %v; want unauthenticated", review, err)
	}
}
