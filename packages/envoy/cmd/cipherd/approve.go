package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/fold"
)

type approveCapability struct {
	host, entryDigest string
}

func approveCapabilityOf(profiles policy.Profiles, upstreams []config.PrivateUpstream) (approveCapability, bool) {
	for _, binding := range profiles.FileRules().Names {
		if binding.Name != oauth.ApproveName || binding.Way != proxyrules.WayDPoP || binding.Inline == nil || len(binding.Inline.Hosts) != 1 {
			continue
		}
		host := fold.ASCII(binding.Inline.Hosts[0])
		for _, upstream := range upstreams {
			if upstream.Host == host {
				return approveCapability{host: host, entryDigest: config.MintedEntryDigest(profiles.Digest(binding.Name), upstream)}, true
			}
		}
	}
	return approveCapability{}, false
}

// approveSettings and approveKind serve the capability by the profiles file of the set each trade
// and each connection captured, since this process can switch to a file that moves or drops it.
func approveSettings(upstreams []config.PrivateUpstream, proxyURL string, proxyRoots func() string) *oauth.ApproveSettings {
	return &oauth.ApproveSettings{
		Entry: func(set *policy.Set) (oauth.MintedEntry, bool) {
			c, served := approveCapabilityOf(set.FileProfiles(), upstreams)
			return oauth.MintedEntry{Digest: c.entryDigest, Hosts: []string{c.host}}, served
		},
		ProxyURL: proxyURL, ProxyRoots: proxyRoots,
	}
}

func approveKind(store *oauthstore.Store, upstreams []config.PrivateUpstream) requests.MintedKind {
	return requests.MintedKind{
		Name: oauth.ApproveName, Word: oauth.ApproveWord, Grants: oauthstore.ApproveGrants{Store: store},
		Entry: func(set *policy.Set) (string, bool) {
			c, served := approveCapabilityOf(set.FileProfiles(), upstreams)
			return c.entryDigest, served
		},
	}
}

func logApproveCapability(c approveCapability, served bool) {
	const line = "broker: the approve capability"
	if !served {
		slog.Info(line, "state", "off", "detail", "BROKER_PROFILES_FILE holds no dpop block named "+oauth.ApproveName+", so a person's sign-in is traded for no approve placeholder")
		return
	}
	slog.Info(line, "state", "on", "name", oauth.ApproveName, "host", c.host, "entry_digest", c.entryDigest)
}
