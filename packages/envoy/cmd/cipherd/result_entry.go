package main

import (
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/requests"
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

// resultKind serves the results grants by the profiles file of the set each connection captured. A
// file with no results entry gives the digest "", which refuses every grant of the kind.
func resultKind(store *oauthstore.Store, upstreams []config.PrivateUpstream) requests.MintedKind {
	return requests.MintedKind{
		Name: oauthwire.AirlockResultsName, Word: oauthwire.AirlockResultsWord, Grants: store.ResultGrants(),
		Entry: func(set *policy.Set) (string, bool) {
			return resultEntryDigest(set.FileProfiles(), upstreams), true
		},
	}
}
