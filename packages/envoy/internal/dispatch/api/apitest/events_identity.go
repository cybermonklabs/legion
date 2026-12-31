//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

type EndableIdentity struct{ Ended atomic.Bool }

func (i *EndableIdentity) Login(*http.Request) (string, error) {
	if i.Ended.Load() {
		return "", identity.ErrNoIdentity
	}
	return "alice@d.example", nil
}

type DocumentSocketRig struct {
	Database   *store.Store
	Pool       *oidctest.Issuer
	People     *peoplestore.PgPeopleStore
	Sessions   *peoplestore.PgSessionStore
	Documents  *docs.Service
	Logins     *CountedLogins
	Server     *httptest.Server
	Sockets    *ServedSockets
	Email      string
	Generation int64
	Cookie     *http.Cookie
	ArtifactID string
}
