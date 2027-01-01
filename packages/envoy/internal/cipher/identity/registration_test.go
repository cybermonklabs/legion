package identity_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
)

func TestRegisteredSessionRefusalRefusesTheNamesNoWorkloadRegisters(t *testing.T) {
	const account = "oidc:actors:team-a"
	for _, row := range []struct {
		session, words string
	}{
		{"", "a session of 0 bytes"},
		{"has space", "a session of 9 bytes"},
		{"pod/0f1e2d3c", "a session of 12 bytes"},
		{"legion-daemon:acme", exchange.DaemonSessionRule},
	} {
		err := identity.RegisteredSessionRefusal(account, row.session)
		if !errors.Is(err, exchange.ErrSessionInvalid) || !strings.Contains(err.Error(), row.words) || !strings.Contains(err.Error(), account) {
			t.Errorf("RegisteredSessionRefusal(%q) = %v, want exchange.ErrSessionInvalid naming %s and %q", row.session, err, account, row.words)
		}
	}
	if err := identity.RegisteredSessionRefusal(account, "actor-session-1"); err != nil {
		t.Errorf("RegisteredSessionRefusal(an ordinary name) = %v, want none", err)
	}
}

func TestATypeWhoseIssuersNameTheirOwnAudiences(t *testing.T) {
	own := identity.TokenType{Name: "urn:example:own", Issuers: []identity.TypeIssuer{
		{URL: "https://actors.example", Keys: keys{}, Audience: "https://cipher.example"},
	}}
	if err := own.Validate(); err != nil {
		t.Fatalf("Validate(one issuer of its own audience) = %v, want it taken", err)
	}
	two := own
	two.Issuers = append(own.Issuers, identity.TypeIssuer{URL: "https://workers.example", Keys: keys{}, Audience: "https://cipher.example/other"})
	if err := two.Validate(); err != nil {
		t.Fatalf("Validate(two issuers of their own audiences) = %v, want it taken", err)
	}
	for iss, want := range map[string]string{
		"https://actors.example": "https://cipher.example", "https://workers.example": "https://cipher.example/other",
		"https://elsewhere.example": "", "": "",
	} {
		if got := two.AudienceFor(iss); got != want {
			t.Errorf("AudienceFor(%q) = %q, want %q", iss, got, want)
		}
	}
	if got := configured("urn:example:one").AudienceFor("https://anything.example"); got != "broker" {
		t.Errorf("AudienceFor on a type of one audience = %q, want that audience, broker", got)
	}
	for name, bad := range map[string]identity.TokenType{
		"an issuer of no audience beside one of its own": {Name: "urn:example:bad", Issuers: []identity.TypeIssuer{
			{URL: "https://actors.example", Keys: keys{}, Audience: "https://cipher.example"}, {URL: "https://workers.example", Keys: keys{}},
		}},
		"a type audience beside the issuers' own": {Name: "urn:example:bad", Audience: "broker", Issuers: own.Issuers},
		"an issuer of its own audience and no keys": {Name: "urn:example:bad", Issuers: []identity.TypeIssuer{
			{URL: "https://actors.example", Audience: "https://cipher.example"},
		}},
	} {
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "urn:example:bad") {
			t.Errorf("Validate(%s) = %v, want a refusal naming the type", name, err)
		}
	}
}
