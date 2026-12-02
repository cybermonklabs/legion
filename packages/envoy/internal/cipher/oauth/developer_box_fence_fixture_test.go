package oauth_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
)

// newDeveloperBoxFenceFixture starts the project open. Setting closed also advances the
// broker's clock beyond the lifetime of the answers it read before the change.
func newDeveloperBoxFenceFixture(t *testing.T) (*signInFixture, *ecdsa.PrivateKey, string, *atomic.Bool) {
	t.Helper()
	closed := new(atomic.Bool)
	now := time.Now()
	client := compatibilityAccess(t, func(w http.ResponseWriter, r *http.Request) {
		who := r.URL.Query().Get("person")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/access/person":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"person": who, "member_kind": "full", "held": false, "as_of": now.UTC(),
			})
		case "/api/v1/access/projects/" + project:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"project": project, "visibility": "public", "owner": person, "person": who,
				"member_kind": "full", "visible": true, "slack_channels": []string{},
				"closed_to_developer_boxes": closed.Load(),
			})
		default:
			http.NotFound(w, r)
		}
	})
	client.UseClock(func() time.Time {
		if closed.Load() {
			return now.Add(projectaccess.CacheTTL + time.Second)
		}
		return now
	})
	f := newSignInFixtureWith(t, func(c *oauth.Config) { c.Exchange.Projects = client })
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)
	return f, key, machine, closed
}
