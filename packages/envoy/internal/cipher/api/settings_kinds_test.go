package api_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

// TestTheSettingsNameEachDeclaredKind: GET /v1/settings lists the kinds the profiles file
// declares, in the file's order, each with the variables it declares and [] for a kind of none,
// which is where a client finds a dotted name's kind before it asks for it. A file that declares
// kinds and holds no profile, whose secret its own proxy tag puts behind one of them, lists them
// too: the policy applies no profile to such a set and serves it as the load read it. It lists no
// other kind the broker's rules hold, since no dotted name may start with one: not the inline rule
// of a dpop block, nor the kind each proxy block of a file of no kinds is served behind. So a file
// of proxy blocks alone answers [], as a broker with no profiles file does and one with no policy
// at all; the member is always written, since a broker from before it writes none. Each row reads
// the raw body, because a decode reads a missing member, a null and [] alike.
func TestTheSettingsNameEachDeclaredKind(t *testing.T) {
	t.Parallel()
	const (
		declared = `[{"name": "utest", "hosts": ["api.utest.example"], "ways": ["swap"], "variables": ["U_TOKEN", "U_KEY"]}, ` +
			`{"name": "novars", "hosts": ["api.novars.example"], "ways": ["swap"]}, ` +
			`{"name": "alpha", "hosts": ["api.alpha.example"], "ways": ["swap"], "variables": ["ALPHA_TOKEN"]}]`
		dpopBlock  = `{"name": "DISPATCH_APPROVE_TOKEN", "proxy": {"hosts": ["dispatch.example.com"], "headers": ["Authorization"], "kind": "dpop", "allow": [{"method": "POST", "pathPrefix": "/api/v1/"}]}}`
		proxyBlock = `{"name": "PROXIED_TOKEN", "proxy": {"hosts": ["api.example.com", "uploads.example.com"], "headers": ["Authorization"]}}`
	)
	for _, row := range []struct {
		name string
		// file is the broker's profiles file, "" for none; noPolicy is a broker that holds no
		// policy at all; proxied is the kind PROXIED_TOKEN's proxy tag puts it behind, "" for none.
		file     string
		noPolicy bool
		proxied  string
		want     string
	}{
		{name: "a file's declared kinds beside a dpop block", file: policytest.KindsFileOf(declared, dpopBlock),
			want: `[{"name":"utest","variables":["U_TOKEN","U_KEY"]},{"name":"novars","variables":[]},{"name":"alpha","variables":["ALPHA_TOKEN"]}]`},
		{name: "a file of kinds and no profile, with a secret behind one by its tag", file: policytest.KindsFileOf(declared), proxied: "utest",
			want: `[{"name":"utest","variables":["U_TOKEN","U_KEY"]},{"name":"novars","variables":[]},{"name":"alpha","variables":["ALPHA_TOKEN"]}]`},
		{name: "a file of proxy blocks alone", file: policytest.ProfilesFile(proxyBlock), want: `[]`},
		{name: "no profiles file", want: `[]`},
		{name: "no policy", noPolicy: true, want: `[]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			secret := policytest.Secret("PROXIED_TOKEN", policy.OwnerShared, policy.TierAgent, "proxied-v1")
			if row.proxied != "" {
				secret = policytest.Proxied(secret, row.proxied)
			}
			stored := memory.New(secret)
			deps := storeDeps(t, "aws")
			switch {
			case row.noPolicy:
			case row.file == "":
				deps.Machine = &requests.Machine{Policy: policytest.Current(t, stored)}
			default:
				profiles := policytest.Profiles(t, row.file)
				if row.proxied != "" {
					// The row shows the kinds of a set the policy applies no profile to, as a
					// file that holds no profile gives.
					if names := profiles.Names(); len(names) != 0 {
						t.Fatalf("UNKNOWN: the file holds the profiles %v, so the row shows no file of kinds alone", names)
					}
				} else {
					// The row shows a kind left out only where the file's rules hold more than
					// its declared kinds: a dpop block's inline rule, or a proxy block's kind.
					rules, inline := profiles.FileRules(), 0
					for _, binding := range rules.Names {
						if binding.Inline != nil {
							inline++
						}
					}
					if len(rules.Kinds) == len(profiles.Kinds()) && inline == 0 {
						t.Fatalf("UNKNOWN: the file's rules hold nothing beyond its declared kinds (%+v), so the row shows no kind left out", rules)
					}
				}
				current := policytest.ProfiledCurrent(t, stored, row.file)
				if binding := current.Get().ProxyRules().Lookup("PROXIED_TOKEN"); row.proxied != "" && (binding == nil || binding.Kind != row.proxied) {
					t.Fatalf("UNKNOWN: the live policy binds PROXIED_TOKEN as %+v; want it behind %s by its proxy tag", binding, row.proxied)
				}
				deps.Machine = &requests.Machine{Policy: current}
			}
			mux := http.NewServeMux()
			api.Register(mux, deps)
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			resp, err := http.Get(srv.URL + "/v1/settings")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /v1/settings = %d %s, want 200", resp.StatusCode, body)
			}
			switch got, written := rawMembers(t, body, "GET /v1/settings")["kinds"]; {
			case !written:
				t.Errorf("GET /v1/settings writes no kinds member; want %s: %s", row.want, body)
			case string(got) != row.want:
				t.Errorf("GET /v1/settings writes kinds %s; want %s: %s", got, row.want, body)
			}
		})
	}
}
