package kubernetes_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

// TestLoadRefusesAnAudienceEqualToANamedIssuersURL holds the refusal of an audience equal to the
// issuer of the clusters' tokens to every issuer BROKER_K8S_OIDC_ISSUER names, the second of two as
// well as the first: an audience BROKER_K8S_OIDC_AUDIENCE lists beside another,
// BROKER_EXCHANGE_K8S_AUDIENCE, BROKER_NATS_K8S_AUDIENCE and BROKER_POD_REGISTRATION_AUDIENCE, each
// equal to an issuer's URL, a trailing / on either side aside, is refused naming its setting,
// BROKER_K8S_OIDC_ISSUER and the issuer's name, and never the URL. Every audience of its own that
// begins with an issuer's URL loads, and a bare BROKER_K8S_OIDC_ISSUER is refused in the words it
// always was.
func TestLoadRefusesAnAudienceEqualToANamedIssuersURL(t *testing.T) {
	const first, second = "https://oidc.first.example", "https://oidc.second.example"
	// own is the two named issuers with each audience set to a value of its own that begins with
	// the second issuer's URL, the exchange taking both, and set over them; so a row is refused for
	// the one audience it makes an issuer's URL and nothing else.
	own := func(set map[string]string) map[string]string {
		e := map[string]string{
			"BROKER_K8S_OIDC_ISSUER":           "first=" + first + ",second=" + second,
			"BROKER_K8S_OIDC_AUDIENCE":         "agent-secrets " + second + "/broker",
			"BROKER_EXCHANGE_K8S_AUDIENCE":     second + "/exchange",
			"BROKER_EXCHANGE_K8S_ISSUER":       "first,second",
			"BROKER_NATS_K8S_AUDIENCE":         second + "/nats",
			"BROKER_POD_REGISTRATION_AUDIENCE": second + "/registration",
		}
		maps.Copy(e, set)
		return e
	}
	for _, row := range []struct {
		name string
		env  map[string]string
		// refused is the setting the refusal names beside BROKER_K8S_OIDC_ISSUER, and issuer the
		// name it gives the issuer; none for the environment that loads.
		refused, issuer string
	}{
		{name: "a listed audience beside another", env: own(map[string]string{"BROKER_K8S_OIDC_AUDIENCE": "agent-secrets " + second}), refused: "BROKER_K8S_OIDC_AUDIENCE lists", issuer: "second"},
		{name: "the token exchange's audience", env: own(map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": second}), refused: "BROKER_EXCHANGE_K8S_AUDIENCE is", issuer: "second"},
		{name: "the NATS auth service's audience", env: own(map[string]string{"BROKER_NATS_K8S_AUDIENCE": second}), refused: "BROKER_NATS_K8S_AUDIENCE is", issuer: "second"},
		{name: "the registration audience", env: own(map[string]string{"BROKER_POD_REGISTRATION_AUDIENCE": second}), refused: "BROKER_POD_REGISTRATION_AUDIENCE is", issuer: "second"},
		{name: "the registration audience with a trailing /", env: own(map[string]string{"BROKER_POD_REGISTRATION_AUDIENCE": second + "/"}), refused: "BROKER_POD_REGISTRATION_AUDIENCE is", issuer: "second"},
		{
			name:    "the second issuer with a trailing / and the NATS auth service's audience without",
			env:     own(map[string]string{"BROKER_K8S_OIDC_ISSUER": "first=" + first + ",second=" + second + "/", "BROKER_NATS_K8S_AUDIENCE": second}),
			refused: "BROKER_NATS_K8S_AUDIENCE is", issuer: "second",
		},
		{name: "the first issuer's URL", env: own(map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": first}), refused: "BROKER_EXCHANGE_K8S_AUDIENCE is", issuer: "first"},
		{name: "every audience its own, each beginning with an issuer's URL", env: own(nil)},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := kubernetes.LoadConfig(getenv(row.env))
			if row.refused == "" {
				if err != nil {
					t.Fatalf("LoadConfig = %v, want no refusal", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("LoadConfig took an audience equal to the URL of the issuer %s, want a refusal naming %s and BROKER_K8S_OIDC_ISSUER", row.issuer, row.refused)
			}
			want := row.refused + ` the issuer BROKER_K8S_OIDC_ISSUER names "` + row.issuer + `", a trailing / aside`
			if !strings.HasPrefix(err.Error(), want) {
				t.Fatalf("LoadConfig = %q, want a refusal beginning %q", err, want)
			}
			if strings.Contains(err.Error(), "oidc.") {
				t.Fatalf("LoadConfig = %q, which quotes an issuer's URL", err)
			}
		})
	}
	// One bare issuer URL has no name, and the refusal is the sentence the broker gave it.
	_, err := kubernetes.LoadConfig(getenv(map[string]string{
		"BROKER_K8S_OIDC_ISSUER": first, "BROKER_K8S_OIDC_AUDIENCE": "agent-secrets", "BROKER_EXCHANGE_K8S_AUDIENCE": first + "/",
	}))
	const bare = "BROKER_EXCHANGE_K8S_AUDIENCE is the issuer BROKER_K8S_OIDC_ISSUER names, a trailing / aside: the Kubernetes API server takes a ServiceAccount token whose audience is its issuer, so a token of it would be a Kubernetes API token of its account too; give the setting an audience of its own"
	if err == nil || err.Error() != bare {
		t.Fatalf("LoadConfig of a bare issuer as the exchange's audience = %v, want %q", err, bare)
	}
}
