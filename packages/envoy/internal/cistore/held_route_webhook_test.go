package cistore_test

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
)

func init() {
	cistore.GitHubRoute = func(secret string, publisher cistore.RoutePublisher, ci *cistore.Store) http.Handler {
		return webhook.GitHubHandler(secret, "@legion", "", publisher, ci, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	}
}
