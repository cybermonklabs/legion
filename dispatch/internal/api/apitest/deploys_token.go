//go:build testhooks

package apitest

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
)

const (
	DeploysTokenSession = "example-deploys"
	DeploysTokenService = "example-org/example-repo/.github/workflows/deploy.yaml@refs/heads/main"
)

func DeploysOnlyToken(jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		ValidFor:     new(int64(8)),
		Session:      DeploysTokenSession,
		Service:      DeploysTokenService,
		ProjectScope: cipheroauth.ProjectScopeDeploys,
		Scope:        cipheroauth.ScopeDeploys,
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ClientID:     cipheroauth.ExchangeClientID,
		Thumbprint:   jkt,
	}
}
