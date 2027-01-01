//go:build testhooks

package apitest

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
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
		ProjectScope: ciphertoken.ProjectScopeDeploys,
		Scope:        ciphertoken.ScopeDeploys,
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}
