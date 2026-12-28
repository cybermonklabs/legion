package main

import (
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fold"
)

type approveCapability struct {
	host, entryDigest string
}

func approveCapabilityOf(profiles policy.Profiles, rules proxyrules.Rules, upstreams []config.PrivateUpstream) (approveCapability, bool) {
	for _, binding := range rules.Names {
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

func (c approveCapability) settings(proxyURL string, proxyRoots func() string) *oauth.ApproveSettings {
	return &oauth.ApproveSettings{EntryDigest: c.entryDigest, ProxyURL: proxyURL, ProxyRoots: proxyRoots, Host: c.host}
}

func (c approveCapability) kind(store *oauthstore.Store) requests.MintedKind {
	return requests.MintedKind{Name: oauth.ApproveName, Word: oauth.ApproveWord, Grants: oauthstore.ApproveGrants{Store: store}, EntryDigest: c.entryDigest}
}

func logApproveCapability(c approveCapability, served bool) {
	const line = "broker: the approve capability"
	if !served {
		slog.Info(line, "state", "off", "detail", "BROKER_PROFILES_FILE holds no dpop block named "+oauth.ApproveName+", so a person's sign-in is traded for no approve placeholder")
		return
	}
	slog.Info(line, "state", "on", "name", oauth.ApproveName, "host", c.host, "entry_digest", c.entryDigest)
}
