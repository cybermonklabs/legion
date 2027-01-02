package oauthwire_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func TestATokenIsHeldOnBehalfOfItsPersonItsServiceOrItsApprovedSignIn(t *testing.T) {
	t.Parallel()
	const signIn = "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d11"
	for _, row := range []struct {
		name            string
		person, service string
		consented       bool
		signIn          string
		want            string
	}{
		{"a person", "ada@example.com", "", false, "", "person:ada@example.com"},
		{"a person whose own sign-in made the token", "ada@example.com", "", false, signIn, "person:ada@example.com"},
		{"a service", "", "system:serviceaccount:example-ns:example-job", false, "", "service:system:serviceaccount:example-ns:example-job"},
		{"an approved sign-in", "ada@example.com", "", true, signIn, "consented:ada@example.com:" + signIn},
	} {
		if got := oauthwire.OnBehalfOf(row.person, row.service, row.consented, row.signIn); got != row.want {
			t.Errorf("%s: OnBehalfOf = %q, want %q", row.name, got, row.want)
		}
	}
}

func TestAPrincipalAddsTheRightsOfItsTokenToWhoIsBehindIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, onBehalfOf, scope string
		projects                []string
		readOnly                bool
		want                    string
	}{
		{"a person's", "person:ada@example.com", "person", nil, false, "person:ada@example.com"},
		{"a person's that names projects", "person:ada@example.com", "person", []string{"INFRA", "PRIV"}, false, "person:ada@example.com"},
		{"a person's that only reads", "person:ada@example.com", "person", nil, true, "read:person:ada@example.com"},
		{"named", "person:ada@example.com", "named", []string{"INFRA"}, false, "named:INFRA:ada@example.com"},
		{"named with no project", "person:ada@example.com", "named", nil, false, "named::ada@example.com"},
		{"named that only reads", "person:ada@example.com", "named", []string{"INFRA"}, true, "read:named:INFRA:ada@example.com"},
		{"a result entry's", "person:ada@example.com", "results", []string{"INFRA"}, false, "named:INFRA:ada@example.com"},
		{"a service's", "service:example-fleet", "person", nil, false, "service:example-fleet"},
		{"a job's that names projects", "service:example-job", "public", []string{"PRIVA", "PRIVB"}, false, "service:example-job"},
		{"a read entry's", "service:example-reader", "none", nil, true, "read:service:example-reader"},
		{"consented", "consented:ada@example.com:sign-in-1", "person", []string{"INFRA"}, false, "consented:ada@example.com:sign-in-1"},
	} {
		if got := oauthwire.Principal(row.onBehalfOf, row.scope, row.projects, row.readOnly); got != row.want {
			t.Errorf("%s: Principal = %q, want %q", row.name, got, row.want)
		}
	}
}
