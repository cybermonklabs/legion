package main

import (
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

func resultEntryDigest(profiles policy.Profiles, upstreams []config.PrivateUpstream) string {
	profile := profiles.Lookup(oauthwire.AirlockResultsName)
	if profile == nil || profile.Proxy == nil || len(profile.Proxy.Hosts) != 1 {
		return ""
	}
	for _, upstream := range upstreams {
		if upstream.Host == profile.Proxy.Hosts[0] {
			return config.MintedEntryDigest(profiles.Digest(oauthwire.AirlockResultsName), upstream)
		}
	}
	return ""
}
