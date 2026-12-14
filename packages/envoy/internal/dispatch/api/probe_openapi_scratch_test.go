package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// TestScratchActionsTokenOnPublicV2Routes logs what a GitHub Actions token is answered on the
// public /api/v2 routes, with and without a service-account verifier.
func TestScratchActionsTokenOnPublicV2Routes(t *testing.T) {
	for _, withService := range []bool{true, false} {
		issuer := oidctest.New(t)
		signing := issuer.PublishKey(t, "github-actions-key")
		options := testServerOptions{actionsTokens: oidc.NewLazyVerifier(issuer.URL(), actionsAudience)}
		if withService {
			options.oidc = newServiceTokenIssuer(t).verifier(t)
		}
		rig := &actionsResultsRig{specResultsRig: newSpecResultsRigOn(t, options), issuer: issuer, signing: signing}
		token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
		for _, path := range []string{"/api/v2/openapi", "/api/v2", "/api/v1/whoami"} {
			response := agentRequest(t, rig.handler, http.MethodGet, path, nil, token)
			body := response.Body.String()
			if len(body) > 300 {
				body = body[:300]
			}
			t.Logf("PROBE service=%v GET %s with an Actions token: %d %s", withService, path, response.Code, body)
		}
	}
}
