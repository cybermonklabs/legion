package actors

import (
	"github.com/sjawhar/legion/daemon/internal/config"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
)

// EgressPolicy renders the entire singleton policy from validated configuration.
// No previous allow rule is carried into an update.
func EgressPolicy(c config.Actors, actor *ateapi.ObjectRef) *ateapi.EgressPolicy {
	policy := &ateapi.EgressPolicy{Metadata: &ateapi.ResourceMetadata{Atespace: actor.GetAtespace(), Name: "default"}}
	type endpoint struct {
		host string
		port int32
	}
	seen := make(map[endpoint]struct{})
	add := func(address string, credential *ateapi.CredentialHeader) {
		host, port, err := config.ActorEndpoint(address)
		if err != nil {
			return
		} // New rejects invalid configuration before creating the runtime.
		key := endpoint{host, port}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		ports := &ateapi.Ports{Numbers: []int32{port}}
		var rule ateapi.EgressRule
		if credential == nil {
			rule.TlsPassthrough = &ateapi.TlsPassthroughRule{Hostnames: []string{host}, Ports: ports}
		} else {
			rule.Https = &ateapi.HttpsRule{Hostnames: []string{host}, Ports: ports,
				Effects: &ateapi.HttpRuleEffects{ReplaceHeaders: []*ateapi.CredentialHeader{credential}}}
		}
		policy.Rules = append(policy.Rules, &rule)
	}
	for _, address := range c.Egress.PassthroughHosts() {
		add(address, nil)
	}
	add(c.Egress.CipherBootstrap, &ateapi.CredentialHeader{Header: "Authorization", Prefix: "Bearer ",
		ActorJwt: &ateapi.ActorJwtSource{Audiences: []string{c.Egress.CipherAudience}, ExpirationSeconds: 300}})
	for _, address := range c.Egress.GoogleHosts() {
		add(address, &ateapi.CredentialHeader{Header: "Authorization", Prefix: "Bearer ", TokenExchange: &ateapi.TokenExchangeSource{
			TokenUrl: "https://sts.googleapis.com/v1/token", Audiences: []string{c.Egress.GoogleAudience},
			SubjectActorJwt: &ateapi.ActorJwtSource{Audiences: []string{c.Egress.GoogleAudience}, ExpirationSeconds: 300},
			Scopes:          []string{"https://www.googleapis.com/auth/cloud-platform"}, RequestedTokenType: "urn:ietf:params:oauth:token-type:access_token",
		}})
	}
	return policy
}
