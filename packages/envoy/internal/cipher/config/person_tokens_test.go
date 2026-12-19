package config

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// personTokensMinter is the Google account the fixture's deployment mints person tokens as.
const personTokensMinter = "person-token-minter@example-project.iam.gserviceaccount.com"

// personTokensEnv is namedIssuersEnv with a kubernetes-person secret bound to the second issuer's
// cluster, its minter account and the domain of the broker's people.
func personTokensEnv() map[string]string {
	e := namedIssuersEnv()
	e["BROKER_PERSON_TOKEN_ACCOUNT"] = personTokensMinter
	e["BROKER_PERSON_TOKEN_SECRETS"] = "KUBE_PERSON=" + secondIssuer.Name + "=gke-0123.us-central1.gke.goog=engineering"
	e["BROKER_PERSON_DOMAIN"] = "example.com"
	return e
}

// TestThePersonTokenSettingsBindEachSecretToItsCluster: BROKER_PERSON_TOKEN_SECRETS binds each
// kubernetes-person secret to the cluster of an issuer BROKER_K8S_OIDC_ISSUER names, by that
// issuer's name, with its URL, which every token the cluster answers must carry, the host of its
// API and the namespace of its person accounts; BROKER_PERSON_TOKEN_ACCOUNT is the Google account
// the broker mints them as.
func TestThePersonTokenSettingsBindEachSecretToItsCluster(t *testing.T) {
	cfg, err := Load(env(personTokensEnv()))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := secrets.PersonTokenCluster{Issuer: secondIssuer.Name, Host: "gke-0123.us-central1.gke.goog", Namespace: "engineering"}
	if len(cfg.PersonTokenSecrets) != 1 || cfg.PersonTokenSecrets["KUBE_PERSON"] != want {
		t.Fatalf("PersonTokenSecrets = %+v, want KUBE_PERSON bound to %+v", cfg.PersonTokenSecrets, want)
	}
	if cfg.PersonTokenAccount != personTokensMinter || cfg.PersonDomain != "example.com" {
		t.Fatalf("PersonTokenAccount, PersonDomain = %q, %q, want %q and example.com", cfg.PersonTokenAccount, cfg.PersonDomain, personTokensMinter)
	}
	unset, err := Load(env(namedIssuersEnv()))
	if err != nil || unset.PersonTokenSecrets != nil || unset.PersonTokenAccount != "" {
		t.Fatalf("Load with neither setting = %+v, %q, %v; want a broker that binds no secret", unset.PersonTokenSecrets, unset.PersonTokenAccount, err)
	}
}

// TestThePersonTokenSettingsRefuseWhatNoMintCouldUse: each setting is held to its form at the
// start, so a deployment that names a cluster, host, namespace or account no mint could reach
// refuses to start rather than fail every mint. The minter account's token can mint every
// person's token, so no other setting may hand it out: an account BROKER_SERVICE_ACCOUNT_SECRETS
// binds to a secret, or the directory's reader account, is refused. The settings need each other
// and BROKER_PERSON_DOMAIN, since a person's account is named for the local part of their address
// alone.
func TestThePersonTokenSettingsRefuseWhatNoMintCouldUse(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(map[string]string)
		says   string
	}{
		{"an entry of three fields", func(e map[string]string) {
			e["BROKER_PERSON_TOKEN_SECRETS"] = "KUBE_PERSON=" + secondIssuer.Name + "=gke-0123.us-central1.gke.goog"
		}, "BROKER_PERSON_TOKEN_SECRETS must be"},
		{"a name that is no secret's", func(e map[string]string) {
			e["BROKER_PERSON_TOKEN_SECRETS"] = "kube person=" + secondIssuer.Name + "=gke-0123.us-central1.gke.goog=engineering"
		}, "BROKER_PERSON_TOKEN_SECRETS"},
		{"an issuer the cluster issuers do not name", func(e map[string]string) {
			e["BROKER_PERSON_TOKEN_SECRETS"] = "KUBE_PERSON=third=gke-0123.us-central1.gke.goog=engineering"
		}, "third"},
		{"a host with a scheme", func(e map[string]string) {
			e["BROKER_PERSON_TOKEN_SECRETS"] = "KUBE_PERSON=" + secondIssuer.Name + "=https://gke-0123.us-central1.gke.goog=engineering"
		}, "host"},
		{"a host with a path", func(e map[string]string) {
			e["BROKER_PERSON_TOKEN_SECRETS"] = "KUBE_PERSON=" + secondIssuer.Name + "=gke-0123.us-central1.gke.goog/api=engineering"
		}, "host"},
		{"a host with a user", func(e map[string]string) {
			e["BROKER_PERSON_TOKEN_SECRETS"] = "KUBE_PERSON=" + secondIssuer.Name + "=user@gke-0123.us-central1.gke.goog=engineering"
		}, "host"},
		{"a namespace that is no namespace name", func(e map[string]string) {
			e["BROKER_PERSON_TOKEN_SECRETS"] = "KUBE_PERSON=" + secondIssuer.Name + "=gke-0123.us-central1.gke.goog=Engineering"
		}, "namespace"},
		{"a secret named twice", func(e map[string]string) {
			e["BROKER_PERSON_TOKEN_SECRETS"] += " KUBE_PERSON=" + firstIssuer.Name + "=gke-4567.us-west1.gke.goog=engineering"
		}, "twice"},
		{"an account that is no service account", func(e map[string]string) { e["BROKER_PERSON_TOKEN_ACCOUNT"] = "sami@example.com" }, "BROKER_PERSON_TOKEN_ACCOUNT"},
		{"a Google service agent", func(e map[string]string) {
			e["BROKER_PERSON_TOKEN_ACCOUNT"] = "service-123456789@gcp-sa-container.iam.gserviceaccount.com"
		}, "service agent"},
		{"an account a secret is bound to", func(e map[string]string) {
			e["BROKER_SERVICE_ACCOUNT_SECRETS"] = "GCP_MINTER=" + personTokensMinter
		}, "BROKER_SERVICE_ACCOUNT_SECRETS"},
		{"the directory's reader account", func(e map[string]string) { e["BROKER_DIRECTORY_ACCOUNT"] = personTokensMinter }, "BROKER_DIRECTORY_ACCOUNT"},
		{"secrets with no account", func(e map[string]string) { delete(e, "BROKER_PERSON_TOKEN_ACCOUNT") }, "BROKER_PERSON_TOKEN_ACCOUNT"},
		{"an account with no secret", func(e map[string]string) { delete(e, "BROKER_PERSON_TOKEN_SECRETS") }, "BROKER_PERSON_TOKEN_SECRETS"},
		{"secrets with no person domain", func(e map[string]string) { delete(e, "BROKER_PERSON_DOMAIN") }, "BROKER_PERSON_DOMAIN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := personTokensEnv()
			row.change(e)
			if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), row.says) {
				t.Fatalf("Load = %v, want a refusal saying %q", err, row.says)
			}
		})
	}
}
