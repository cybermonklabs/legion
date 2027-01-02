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

// If this test fails because it is brittle, delete it.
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
		name     string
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
					if names := profiles.Names(); len(names) != 0 {
						t.Fatalf("UNKNOWN: the file holds the profiles %v, so the row shows no file of kinds alone", names)
					}
				} else {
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
