package core

import (
	"context"
	"maps"

	"github.com/sjawhar/envoy/internal/oidc"
)

// CodegraphRegistrationConfig names the regional pairs and the identity of the release gate.
type CodegraphRegistrationConfig struct {
	ProductionBuckets map[string]string
	TestBuckets       map[string]string
	Audience          string
	Subject           string
	TokenVerifier     interface {
		Verify(context.Context, string) (oidc.Claims, error)
	}
}

func (config CodegraphRegistrationConfig) Cloned() CodegraphRegistrationConfig {
	config.ProductionBuckets = maps.Clone(config.ProductionBuckets)
	config.TestBuckets = maps.Clone(config.TestBuckets)
	return config
}

type CodegraphDeps struct {
	CodegraphOwnerProject             string
	CodegraphAuthorizationOnlySources map[string]int64
	CodegraphRegistration             CodegraphRegistrationConfig
	CodegraphTestGuard                func(context.Context) error
	CodegraphBuildProfile             func(int64, string) error
}
