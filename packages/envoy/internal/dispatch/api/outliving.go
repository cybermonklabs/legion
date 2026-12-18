package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
)

// OutlivingAsk is the question whether a person has access that outlives their browser session
// (cipher.Outliving), asked of deps' database and broker client, for the router's sign-out: the
// module order lets the router reach internal/dispatch/cipher only through this package. With no
// database it is nil, which asks nothing.
func OutlivingAsk(deps *Deps) auth.OutlivingAsk {
	if deps.Store == nil || deps.Store.Pool == nil {
		return nil
	}
	return cipher.OutlivingAsk(deps.Store.Pool, deps.AgentSecrets)
}
