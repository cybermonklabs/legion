package config

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
)

// If this test fails because it is brittle, delete it.
func TestAPrivateUpstreamSettingIsRefusedUnlessEachEntryIsOne(t *testing.T) {
	const setting = "BROKER_PROXY_PRIVATE_UPSTREAM"
	if cfg, err := Load(env(airlockEnv())); err != nil || cfg.ProxyPrivateUpstreams != nil {
		t.Fatalf("Load with %s unset = %+v, %v; want none", setting, cfg.ProxyPrivateUpstreams, err)
	}
	for _, row := range []struct {
		value, dialAllow string
		want             []string
	}{
		{"dispatch.test=http://dispatch.dispatch.svc.cluster.local:8766", "", []string{"dispatch.test=http://dispatch.dispatch.svc.cluster.local:8766"}},
		{" dispatch.test=https://10.0.0.5/ ", "", []string{"dispatch.test=https://10.0.0.5/"}},
		{"dispatch.test=http://127.0.0.1:8766", "127.0.0.1:8766", []string{"dispatch.test=http://127.0.0.1:8766"}},
		{"dispatch.test=http://localhost", "localhost:80", []string{"dispatch.test=http://localhost"}},
		{"dispatch.test=http://10.0.0.5:8766\n results.test=https://10.0.0.6", "", []string{"dispatch.test=http://10.0.0.5:8766", "results.test=https://10.0.0.6"}},
	} {
		e := airlockEnv()
		e[setting] = row.value
		if row.dialAllow != "" {
			e["BROKER_AIRLOCK_TEST_DIAL_ALLOW"] = row.dialAllow
		}
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatalf("Load(%s=%q, BROKER_AIRLOCK_TEST_DIAL_ALLOW=%q): %v", setting, row.value, row.dialAllow, err)
		}
		var got []string
		for _, upstream := range cfg.ProxyPrivateUpstreams {
			got = append(got, upstream.Host+"="+upstream.URL.String())
		}
		if !slices.Equal(got, row.want) {
			t.Fatalf("Load(%s=%q) read %q; want %q", setting, row.value, got, row.want)
		}
	}
	const userWord = "secret-word"
	for _, row := range []struct{ name, value, dialAllow, want string }{
		{"a host named twice", "dispatch.test=http://10.0.0.5:8766 dispatch.test=http://10.0.0.6:8766", "", "names the host dispatch.test twice"},
		{"a second entry with no URL", "dispatch.test=http://10.0.0.5:8766 results.test=", "", "must be <host>=<url> entries"},
		{"an entry with no =", "dispatch.test", "", "must be <host>=<url> entries"},
		{"an entry with no URL", "dispatch.test=", "", "must be <host>=<url> entries"},
		{"a host that is a pattern", "*.test=http://10.0.0.5:8766", "", "in lower case, with no"},
		{"a host with a capital letter", "Dispatch.test=http://10.0.0.5:8766", "", "in lower case, with no"},
		{"a URL that does not parse", "dispatch.test=http://[10.0.0.5", "", "does not parse"},
		{"an ftp URL", "dispatch.test=ftp://10.0.0.5:21/" + userWord, "", "must be http or https"},
		{"a URL with no host", "dispatch.test=http://:8766/" + userWord, "", "names no host"},
		{"a URL with port 0", "dispatch.test=http://10.0.0.5:0/" + userWord, "", "port outside 1 to 65535"},
		{"a URL with port 65536", "dispatch.test=http://10.0.0.5:65536", "", "port outside 1 to 65535"},
		{"a URL with a user", "dispatch.test=http://u:" + userWord + "@10.0.0.5:8766", "", "carries a user"},
		{"a URL with a path", "dispatch.test=http://10.0.0.5:8766/" + userWord, "", "has a path"},
		{"a URL with a query", "dispatch.test=http://10.0.0.5:8766?q=" + userWord, "", "has a query"},
		{"a URL with a fragment", "dispatch.test=http://10.0.0.5:8766#" + userWord, "", "has a fragment"},
		{"a URL with an empty fragment", "dispatch.test=http://10.0.0.5:8766#", "", "has a fragment"},
		{"localhost", "dispatch.test=http://localhost:8766", "", "resolves to loopback"},
		{"a name under .localhost", "dispatch.test=http://dispatch.localhost:8766", "", "resolves to loopback"},
		{"a loopback address", "dispatch.test=http://127.0.0.1:8766", "", "a loopback or link-local address"},
		{"a loopback IPv6 address", "dispatch.test=http://[::1]:8766", "", "a loopback or link-local address"},
		{"the IPv4 metadata server", "dispatch.test=http://169.254.169.254", "", "a loopback or link-local address"},
		{"an unspecified address", "dispatch.test=http://0.0.0.0:8766", "", "an unspecified or multicast address"},
		{"Google's IPv6 metadata server", "dispatch.test=http://[fd20:ce::254]", "", "a cloud metadata server's address"},
		{"Amazon's IPv6 metadata server", "dispatch.test=http://[fd00:ec2::254]", "", "a cloud metadata server's address"},
		{"the NAT64 form of the metadata server", "dispatch.test=http://[64:ff9b::a9fe:a9fe]", "", "an IPv6 address that carries an IPv4 address"},
		{"a loopback address the dial allow names on another port", "dispatch.test=http://127.0.0.1:8766", "127.0.0.1:8767", "a loopback or link-local address"},
		{"a second entry at loopback", "dispatch.test=http://10.0.0.5:8766 results.test=http://127.0.0.1:8766", "", "a loopback or link-local address"},
	} {
		e := airlockEnv()
		e[setting] = row.value
		if row.dialAllow != "" {
			e["BROKER_AIRLOCK_TEST_DIAL_ALLOW"] = row.dialAllow
		}
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), setting) || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: Load(%s=%q) = %v; want a refusal naming the setting and %q", row.name, setting, row.value, err, row.want)
			continue
		}
		if strings.Contains(err.Error(), userWord) {
			t.Errorf("%s: the refusal quotes a part of the URL a credential can sit in: %v", row.name, err)
		}
	}
	e := validEnv()
	e[setting] = "dispatch.test=http://10.0.0.5:8766"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), setting) || !strings.Contains(err.Error(), "needs BROKER_PROFILES_FILE") {
		t.Errorf("Load(%s with no profiles file) = %v; want a refusal naming the setting and BROKER_PROFILES_FILE", setting, err)
	}
}

func mintedEntry(name string) proxyrules.Binding {
	return proxyrules.Binding{Name: name, Way: proxyrules.WayDPoP, Inline: &proxyrules.Kind{
		Hosts: []string{"dispatch.test"}, Headers: []string{"Authorization"}, Ways: []string{proxyrules.WayDPoP},
		Allow: []proxyrules.Allow{{Method: "POST", PathPrefix: "/api/v1/"}},
	}}
}

func plainRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{{Name: "plain", Hosts: []string{"api.example.com"}, Ways: []string{proxyrules.WaySwap}}},
		Names: []proxyrules.Binding{{Name: "PLAIN_TOKEN", Kind: "plain", Way: proxyrules.WaySwap}},
	}
}

func dispatchUpstream(t *testing.T) PrivateUpstream {
	t.Helper()
	return upstreamsOf(t, "dispatch.test=http://dispatch.dispatch.svc.cluster.local:8766")[0]
}

func upstreamsOf(t *testing.T, value string) []PrivateUpstream {
	t.Helper()
	upstreams, err := ParsePrivateUpstreams(value)
	if err != nil {
		t.Fatal(err)
	}
	return upstreams
}

// If this test fails because it is brittle, delete it.
func TestEveryDPoPEntryIsHeldToItsOwnDestinationsHost(t *testing.T) {
	upstream := []PrivateUpstream{dispatchUpstream(t)}
	both := upstreamsOf(t, "dispatch.test=http://10.0.0.5:8766 results.test=http://10.0.0.6:8766")
	two := func() proxyrules.Rules {
		return proxyrules.Rules{Names: []proxyrules.Binding{mintedEntry("FIRST_TOKEN"), mintedEntry("SECOND_TOKEN")}}
	}
	if err := ProxyMintedRules(two(), upstream); err != nil {
		t.Fatalf("two dpop blocks on the destination's host: %v", err)
	}
	results := func() proxyrules.Binding {
		results := mintedEntry("RESULTS_TOKEN")
		results.Inline.Hosts = []string{"results.test"}
		return results
	}
	eachOwn := proxyrules.Rules{Names: []proxyrules.Binding{mintedEntry("FIRST_TOKEN"), results()}}
	if err := ProxyMintedRules(eachOwn, both); err != nil {
		t.Fatalf("two destinations, each bound by a dpop block of its own host: %v", err)
	}
	defaultHeader := mintedEntry("FIRST_TOKEN")
	defaultHeader.Inline.Headers = nil
	if err := ProxyMintedRules(proxyrules.Rules{Names: []proxyrules.Binding{defaultHeader}}, upstream); err != nil {
		t.Fatalf("the block with the default header: %v", err)
	}
	exact := mintedEntry("FIRST_TOKEN")
	exact.Inline.Allow = []proxyrules.Allow{{Method: "GET", PathExact: "/", QueryExact: proxyrules.NewExactQuery("")}}
	if err := ProxyMintedRules(proxyrules.Rules{Names: []proxyrules.Binding{exact}}, upstream); err != nil {
		t.Fatalf("the block with one exact path and an empty query: %v", err)
	}
	beside := plainRules()
	beside.Names = append(beside.Names, two().Names...)
	if err := ProxyMintedRules(beside, upstream); err != nil {
		t.Fatalf("a kind of another host beside the dpop blocks: %v", err)
	}
	if err := ProxyMintedRules(plainRules(), nil); err != nil {
		t.Fatalf("no destination and no dpop block: %v", err)
	}
	for _, c := range []struct {
		name, says string
		shape      bool
		upstreams  []PrivateUpstream
		spoil      func(*proxyrules.Rules)
	}{
		{"a dpop block of two hosts", "is of kind dpop and must bind one exact host", true, upstream, func(r *proxyrules.Rules) { r.Names[1].Inline.Hosts = []string{"dispatch.test", "other.test"} }},
		{"a dpop block of a *. host", "one exact host", true, upstream, func(r *proxyrules.Rules) { r.Names[1].Inline.Hosts = []string{"*.test"} }},
		{"a dpop block with no allow list", "is of kind dpop and must have a non-empty allow list", true, upstream, func(r *proxyrules.Rules) { r.Names[1].Inline.Allow = nil }},
		{"a dpop block with an empty allow list", "allow list", true, upstream, func(r *proxyrules.Rules) { r.Names[1].Inline.Allow = []proxyrules.Allow{} }},
		{"a dpop block allowing the path prefix \"\"", "path prefix", true, upstream, func(r *proxyrules.Rules) {
			r.Names[1].Inline.Allow = []proxyrules.Allow{{Method: "POST", PathPrefix: "/api/v1/"}, {Method: "POST", PathPrefix: ""}}
		}},
		{"a dpop block allowing the path prefix /", "is of kind dpop and allows GET on the path prefix", true, upstream, func(r *proxyrules.Rules) {
			r.Names[1].Inline.Allow = []proxyrules.Allow{{Method: "GET", PathPrefix: "/"}}
		}},
		{"a dpop block carried in X-Token", "is of kind dpop and must be carried in the Authorization header alone", true, upstream, func(r *proxyrules.Rules) { r.Names[1].Inline.Headers = []string{"X-Token"} }},
		{"a dpop block carried in Authorization and X-Token", "Authorization header alone", true, upstream, func(r *proxyrules.Rules) {
			r.Names[1].Inline.Headers = []string{"Authorization", "X-Token"}
		}},
		{"a kind of a *. host over the dpop block's host", "the kind wildcard of BROKER_PROFILES_FILE binds dispatch.test, the host of the profile FIRST_TOKEN of kind dpop: no kind may bind", true, upstream, func(r *proxyrules.Rules) {
			r.Kinds = append(r.Kinds, proxyrules.Kind{Name: "wildcard", Hosts: []string{"*.test"}, Ways: []string{proxyrules.WaySwap}})
		}},
		{"a kind of the dpop block's host itself", "the kind dispatch", true, upstream, func(r *proxyrules.Rules) {
			r.Kinds = append(r.Kinds, proxyrules.Kind{Name: "dispatch", Hosts: []string{"api.example.com", "dispatch.test"}, Ways: []string{proxyrules.WaySwap}})
		}},
		{"a dpop block of another host", "is of kind dpop and binds other.test, which no entry of BROKER_PROXY_PRIVATE_UPSTREAM names", false, upstream, func(r *proxyrules.Rules) { r.Names[1].Inline.Hosts = []string{"other.test"} }},
		{"a dpop block of a host no destination of two names", "other.test", false, both, func(r *proxyrules.Rules) {
			r.Names[1].Inline.Hosts = []string{"other.test"}
			r.Names = append(r.Names, results())
		}},
		{"dpop blocks and no destination", "is of kind dpop and binds dispatch.test, and BROKER_PROXY_PRIVATE_UPSTREAM is unset", false, nil, func(*proxyrules.Rules) {}},
		{"a destination no dpop block binds", "names the host dispatch.test", false, upstream, func(r *proxyrules.Rules) { *r = plainRules() }},
		{"the second of two destinations no dpop block binds", "names the host results.test, and no profile of BROKER_PROFILES_FILE of kind dpop binds it", false, both, func(*proxyrules.Rules) {}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rules := two()
			c.spoil(&rules)
			err := ProxyMintedRules(rules, c.upstreams)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("ProxyMintedRules = %v; want a refusal naming %q", err, c.says)
			}
			if shapeErr := MintedEntryRules(rules); (shapeErr != nil) != c.shape {
				t.Fatalf("MintedEntryRules = %v; want a refusal %v", shapeErr, c.shape)
			}
		})
	}
}

func TestTheMintedEntryDigestCoversTheProfileAndTheDestination(t *testing.T) {
	upstream := dispatchUpstream(t)
	digest := MintedEntryDigest("profile-digest-a", upstream)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(digest) {
		t.Fatalf("MintedEntryDigest = %q; want 64 hex digits", digest)
	}
	if again := MintedEntryDigest("profile-digest-a", dispatchUpstream(t)); again != digest {
		t.Fatalf("MintedEntryDigest of the same block and destination = %q, then %q; want one digest", digest, again)
	}
	other := func(raw string) PrivateUpstream {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return PrivateUpstream{Host: upstream.Host, URL: u}
	}
	for name, moved := range map[string]string{
		"another block":            MintedEntryDigest("profile-digest-b", upstream),
		"the destination's scheme": MintedEntryDigest("profile-digest-a", other("https://dispatch.dispatch.svc.cluster.local:8766")),
		"the destination's host":   MintedEntryDigest("profile-digest-a", other("http://evil.dispatch.svc.cluster.local:8766")),
		"the destination's port":   MintedEntryDigest("profile-digest-a", other("http://dispatch.dispatch.svc.cluster.local:8767")),
	} {
		if moved == digest || moved == "" {
			t.Errorf("MintedEntryDigest with %s = %q; want a digest other than %q", name, moved, digest)
		}
	}
	if got := MintedEntryDigest("", upstream); got != "" {
		t.Errorf("MintedEntryDigest of no block = %q; want none", got)
	}
	if got := MintedEntryDigest("profile-digest-a", PrivateUpstream{}); got != "" {
		t.Errorf("MintedEntryDigest with no destination = %q; want none", got)
	}
}
