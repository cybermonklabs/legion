//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/auth"
	"github.com/cybermonklabs/legion/internal/testkit/githubtest"
)

func AppInstallationServer(t *testing.T, github http.HandlerFunc) http.Handler {
	t.Helper()
	pemText := apitest.FixtureAppPEM(t)
	upstream := githubtest.Server(t, githubtest.Spec{Handle: github})
	handler, _, _ := NewTestServer(t, TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		GithubAPIBase: upstream,
	})
	return handler
}
