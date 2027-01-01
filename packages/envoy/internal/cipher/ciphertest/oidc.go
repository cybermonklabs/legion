package ciphertest

import (
	"crypto/ecdsa"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/oidcissuer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
)

// The OIDC workload issuer WithOIDCIssuer lists in BROKER_OIDC_ISSUERS: its name, the audience it
// is verified at, the claims its account and instance are read from, and the accounts
// BROKER_OIDC_ACCOUNTS maps. OIDCAccount is an ExchangeProject account of ExchangePerson whose
// instances DaemonAccount registers, and OIDCDelegationAccount an ACME account of
// DelegationPerson whose instances DelegationDaemonAccount registers. OIDCUnlistedSpace's
// account is mapped by no entry.
const (
	OIDCIssuerName        = "actors"
	OIDCAudience          = "https://cipher.example"
	OIDCAccountClaim      = "/actor.example/space"
	OIDCInstanceClaim     = "/actor.example/uid"
	OIDCSpace             = "team-a"
	OIDCAccount           = oidcissuer.AccountPrefix + OIDCIssuerName + ":" + OIDCSpace
	OIDCDelegationSpace   = "acme"
	OIDCDelegationAccount = oidcissuer.AccountPrefix + OIDCIssuerName + ":" + OIDCDelegationSpace
	OIDCUnlistedSpace     = "team-z"
	OIDCUnlistedAccount   = oidcissuer.AccountPrefix + OIDCIssuerName + ":" + OIDCUnlistedSpace
)

// WithOIDCIssuer has the Rig serve a third issuer, an OIDC workload issuer listed in
// BROKER_OIDC_ISSUERS, with the accounts OIDCAccount and OIDCDelegationAccount in
// BROKER_OIDC_ACCOUNTS. BROKER_POD_REGISTRARS lists DaemonAccount for OIDCAccount's instances
// and DelegationDaemonAccount for OIDCDelegationAccount's. It also lists DaemonAccount for
// OIDCUnlistedAccount, as it lists WorkerAccount, so a registration of that account reaches the
// exchange policy's refusal (POD_ACCOUNT_NOT_LISTED), which a broker's boot never reaches, since
// it refuses a registrar pair whose OIDC account no entry maps.
func WithOIDCIssuer() Option {
	return func(c *rigConfig) { c.oidcIssuer = true }
}

func oidcSettings(issuerURL string) map[string]string {
	return map[string]string{
		oidcissuer.IssuersSetting: OIDCIssuerName + "=" + issuerURL + "=" + OIDCAudience + "=" + OIDCAccountClaim + "=" + OIDCInstanceClaim,
		oidcissuer.AccountsSetting: OIDCAccount + "=" + ExchangeProject + "=" + ExchangePerson +
			" " + OIDCDelegationAccount + "=" + DelegationProject + "=" + DelegationPerson,
	}
}

func oidcRegistrars() api.PodRegistrars {
	return api.PodRegistrars{
		{Registrar: DaemonAccount, Pod: OIDCAccount}:                     {},
		{Registrar: DaemonAccount, Pod: OIDCUnlistedAccount}:             {},
		{Registrar: DelegationDaemonAccount, Pod: OIDCDelegationAccount}: {},
	}
}

// MintOIDCToken mints a token of the Rig's OIDC workload issuer for OIDCAudience whose account
// claim is space and whose instance claim is instance; an instance of "" leaves that claim out.
func (r *Rig) MintOIDCToken(t *testing.T, space, instance string) string {
	t.Helper()
	if r.oidcIssuer == nil {
		t.Fatal("ciphertest: this Rig lists no OIDC issuer: build it WithOIDCIssuer")
	}
	claims := r.oidcIssuer.Claims("workload/"+space, OIDCAudience)
	actor := map[string]any{"space": space}
	if instance != "" {
		actor["uid"] = instance
	}
	claims["actor.example"] = actor
	return r.oidcIssuer.Mint(t, r.oidcKey, claims)
}

// OIDCIssuerURL is the URL of the Rig's OIDC workload issuer.
func (r *Rig) OIDCIssuerURL(t *testing.T) string {
	t.Helper()
	if r.oidcIssuer == nil {
		t.Fatal("ciphertest: this Rig lists no OIDC issuer: build it WithOIDCIssuer")
	}
	return r.oidcIssuer.URL()
}

// OIDCExchangeForm is the token exchange of an OIDC workload token, token, for the session
// session (none where session is ""): PodExchangeForm with the JWT subject token type.
func OIDCExchangeForm(token, session string) url.Values {
	form := PodExchangeForm(token, session)
	form.Set("subject_token_type", oauthwire.SubjectTokenTypeJWT)
	return form
}

// RegisterOIDCInstance registers the workload whose token is token for session at
// POST /v1/oauth/exchange/pod-sessions as registrar, bound to key's thumbprint.
func (r *Rig) RegisterOIDCInstance(t *testing.T, registrar, token, session string, key *ecdsa.PrivateKey) (int, []byte) {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("workload key thumbprint: %v", err)
	}
	return r.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
		map[string]string{"Authorization": "Bearer " + r.MintAccountToken(t, registrar, time.Hour)},
		map[string]any{"pod_token": token, "session": session, "thumbprint": thumbprint, "generation": 1})
}
