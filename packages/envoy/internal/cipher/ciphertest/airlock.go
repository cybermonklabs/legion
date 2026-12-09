package ciphertest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// WithAirlockProxy starts the real airlock proxy, with a loopback listener and this rig's own
// authority, reading the live policy's rules as cmd/cipherd does. Use WithProfiles to supply
// those rules. Every bound host reaches one GitHub stand, never the network. The stand mints
// installation tokens for acme (1), ada (2) and cybermonklabs (3), using the throwaway App/key
// policytest.TypeValue(policy.TypeGitHubApp) supplies (App 123456). The GitHub minter and give-back
// are the production ones pointed at that stand, unless WithMinters supplies its own minter.
// directory is a captured fixture directory (proxyrulestest.ReadGitHubFixtures); "" keeps the
// stand's built-in routes. Without this option the rig starts no proxy or GitHub stand.
func WithAirlockProxy(directory string) Option {
	return func(c *rigConfig) { c.airlock, c.githubFixtures = true, directory }
}

// WithGrantLifetime caps grants at lifetime after their creation, including session-long grants.
// It changes only the rig's isolated database: a before-insert trigger shortens expires_at,
// leaving the production grant, release and proxy checks intact. A shorter requested lifetime
// stays shorter; zero keeps the broker's defaults. This lets renewal tests use real expiring
// grants without adding a test-only lifetime switch to the production request machine.
func WithGrantLifetime(lifetime time.Duration) Option {
	return func(c *rigConfig) { c.grantLifetime = lifetime }
}

// GitHubCall is a stand call's method, path, outcome and App/installation identity, without any
// bearer, placeholder, header, body or private-key bytes.
type GitHubCall = proxyrulestest.GitHubCall

// ProxyURL is the airlock proxy's loopback URL, without credentials, or "" without the option.
func (r *Rig) ProxyURL() string {
	if r.airlock == nil {
		return ""
	}
	return r.airlock.url
}

// ProxyCA is the PEM root certificate each grant releases, never a private key.
func (r *Rig) ProxyCA() string {
	if r.airlock == nil {
		return ""
	}
	return r.airlock.ca.ReleaseRoots()
}

// GitHubURL is the stand's direct TLS URL, for a negative control sent around the proxy.
// Its fixture routes refuse placeholders and credentials the stand never minted.
func (r *Rig) GitHubURL() string {
	if r.airlock == nil {
		return ""
	}
	return r.airlock.upstream.URL()
}

// GitHubCA is the stand's root, for a negative control that must reach its credential check
// rather than fail certificate verification. It is not the root the caller trusts the proxy by.
func (r *Rig) GitHubCA() string {
	if r.airlock == nil {
		return ""
	}
	return string(r.airlock.upstream.Authority().CertificatePEM())
}

// GitHubCalls answers a copy of the stand's credential-free call records, or nil without it.
func (r *Rig) GitHubCalls() []GitHubCall {
	if r.airlock == nil {
		return nil
	}
	return r.airlock.github.Calls()
}

type rigAirlock struct {
	ca                *proxy.Authority
	listener          net.Listener
	url               string
	github            *proxyrulestest.GitHubStand
	minting, upstream *proxyrulestest.Service
}

func newRigAirlock(t *testing.T, directory string) *rigAirlock {
	t.Helper()
	fixtures, err := proxyrulestest.ReadGitHubFixtures(directory)
	if err != nil {
		t.Fatal(err)
	}
	var app struct {
		AppID      string `json:"app_id"`
		PrivateKey string `json:"private_key"`
	}
	if err := json.Unmarshal([]byte(policytest.TypeValue(policy.TypeGitHubApp)), &app); err != nil {
		t.Fatal(err)
	}
	key, err := githubappjwt.ParseKey(app.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"acme": 1, "ada": 2, "cybermonklabs": 3}, AppID: app.AppID,
		AppSlug: "rig-app", AppKey: &key.PublicKey, DistinctTokens: true, Fixtures: fixtures,
	})
	minting, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(minting.Close)
	minting.AnswerWith(stand.Answer)
	authority, err := proxyrulestest.NewAuthority("broker rig proxy")
	if err != nil {
		t.Fatal(err)
	}
	cert, keyFile, err := authority.WriteFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ca, err := proxy.NewAuthority(cert, keyFile, proxy.AuthorityOptions{})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return &rigAirlock{ca: ca, listener: listener, url: "http://" + listener.Addr().String(), github: stand, minting: minting}
}

func (a *rigAirlock) configure(machine *requests.Machine) {
	machine.AirlockProxyURL, machine.ProxyRoots = a.url, a.ca.ReleaseRoots
	machine.Minters = maps.Clone(machine.Minters)
	if machine.Minters == nil {
		machine.Minters = map[string]requests.Minter{}
	}
	if _, supplied := machine.Minters[policy.TypeGitHubApp]; !supplied {
		minter := secrets.GitHubApp{Base: a.minting.URL()}
		machine.Minters[policy.TypeGitHubApp] = minter.Mint
		machine.GiveBacks = map[string]requests.GiveBack{policy.TypeGitHubApp: minter.GiveBack}
	}
}

func (a *rigAirlock) serve(t *testing.T, machine *requests.Machine, gate *hold.Gate) {
	t.Helper()
	var hosts []string
	for _, kind := range machine.AirlockRules().Kinds {
		hosts = append(hosts, kind.Hosts...)
	}
	for _, binding := range machine.AirlockRules().Names {
		if binding.Inline != nil {
			hosts = append(hosts, binding.Inline.Hosts...)
		}
	}
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: append([]string{"127.0.0.1", "localhost"}, hosts...)})
	if err != nil {
		t.Fatal(err)
	}
	a.upstream = upstream
	t.Cleanup(upstream.Close)
	upstream.AnswerWith(a.github.Answer)
	host := "api.github.com"
	if slices.Contains(hosts, "api.github.test") {
		host = "api.github.test"
	}
	server := proxy.New(proxy.Options{
		Grants: machine, Hold: gate, CA: a.ca, UpstreamRoots: upstream.Authority().Pool(), GitHubAPIHost: host,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			if !slices.Contains(hosts, host) {
				return nil, fmt.Errorf("the rig has no stand for %s", host)
			}
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != "93.184.216.34:443" {
				return nil, fmt.Errorf("the rig refuses an unconfigured upstream address")
			}
			return (&net.Dialer{}).DialContext(ctx, network, upstream.Addr())
		},
	})
	go func() {
		if err := server.Serve(a.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve rig proxy: %v", err)
		}
	}()
	t.Cleanup(func() { _ = server.Shutdown(testwait.Context(t)) })
}

func capGrantLifetime(t *testing.T, st *store.Store, lifetime time.Duration) {
	t.Helper()
	seconds := strconv.FormatFloat(lifetime.Seconds(), 'f', -1, 64)
	_, err := st.Pool.Exec(t.Context(), `create function rig_cap_grant_lifetime() returns trigger language plpgsql as $$
	begin
		new.expires_at := least(new.expires_at, now() + interval '`+seconds+` seconds');
		return new;
	end $$;
	create trigger rig_cap_grant_lifetime before insert on grants for each row execute function rig_cap_grant_lifetime()`)
	if err != nil {
		t.Fatalf("cap the rig's grant lifetime: %v", err)
	}
}
