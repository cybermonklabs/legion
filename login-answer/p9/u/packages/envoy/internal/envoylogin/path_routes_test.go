package envoylogin_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/loginwire"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/envoylogin"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestAPathRouteSaysWhyItHasNoAnswer(t *testing.T) {
	t.Parallel()
	log := &logtest.Buffer{}
	login := open(t, storetest.DatabaseURL(t))
	routes := envoylogin.PathRoutes(natslogin.NewPaths(login.Pool, login.Schema, config.NATSSessionPaths{}, false, natscallout.NewMetrics(metrics.New())),
		slog.New(slog.NewTextHandler(log, nil)))
	ask := func(method, path, body string) (int, string) {
		answer := httptest.NewRecorder()
		routes.ServeHTTP(answer, httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body)))
		return answer.Code, answer.Body.String()
	}
	for _, path := range []string{loginwire.TellPath, loginwire.StoredPath, loginwire.DiffersPath} {
		for _, body := range []string{"", "example", `{"session":7}`, `{"session":"` + strings.Repeat("a", loginwire.MaxBytes) + `"}`} {
			status, answer := ask(http.MethodPost, path, body)
			require.Equal(t, http.StatusBadRequest, status, "%s", path)
			require.Contains(t, answer, "INVALID_REQUEST")
		}
		status, _ := ask(http.MethodGet, path, "")
		require.Equal(t, http.StatusMethodNotAllowed, status, "%s", path)
		require.Empty(t, log.String(), "%s", path)
	}
	for path, does := range map[string]string{
		loginwire.TellPath: "store and read", loginwire.StoredPath: "stored mail path", loginwire.DiffersPath: "list of projects",
	} {
		status, answer := ask(http.MethodPost, path, `{"session":"example-session"}`)
		require.Equal(t, http.StatusServiceUnavailable, status, "%s before the tables are there", path)
		require.Contains(t, answer, "DATABASE_UNAVAILABLE")
		require.NotContains(t, answer, "session_", "the answer names a table")
		require.Contains(t, log.String(), does, "%s", path)
	}
}
