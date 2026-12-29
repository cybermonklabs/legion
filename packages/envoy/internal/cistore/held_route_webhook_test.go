package cistore_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/webhook"
)

func init() {
	cistore.GitHubRoute = func(secret string, publisher cistore.RoutePublisher, ci *cistore.Store) http.Handler {
		return webhook.GitHubHandler(secret, "@legion", "", publisher, ci, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	}
}
