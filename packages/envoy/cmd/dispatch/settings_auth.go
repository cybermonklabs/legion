package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

var _ = declareSettingGroup(settingGroup{
	Order: 90,
	Settings: []setting{
		{Name: "DISPATCH_SIGNING_KEY", Default: "a key kept in `~/.local/share/dispatch/signing-key`, created on first start", Required: "no",
			Description: fmt.Sprintf("One or more HMAC keys separated by whitespace, which sign session cookies and seal the refresh tokens Dispatch stores: the first signs and seals, and every one verifies a cookie and opens a seal. Dropping the key a cookie or seal was made under signs its person out; to rotate, add the new key second, then move it first, then remove the old key no sooner than %d days later.", auth.SessionMaxAgeSeconds/(24*60*60)) +
				" Dispatch derives a separate key from the current key to sign the sign-in state cookie. Dispatch " +
				"ignores whitespace at the ends and treats a whitespace-only value as unset. It rejects an empty or " +
				"repeated entry and gives the entry position, not the value. A process without the key that signed a " +
				"session cookie cannot verify it or open refresh tokens sealed with that key. Before serving, " +
				"Dispatch exits with status 1 if it and a live peer on the same database do not each hold the other's current signing key. " +
				"This rule also applies to a locally generated key. Give all processes serving one database the same keys outside a rotation."},
		{Name: "DISPATCH_INSECURE_COOKIE", Required: "no",
			Description: "Any value drops the `Secure` attribute from Dispatch's cookies, for browsers that reach it over plain http."},
		{Name: "DISPATCH_OIDC_ISSUER", Required: "when `DISPATCH_OIDC_AUDIENCE` is set",
			Description: "OIDC issuer whose projected service-account tokens authenticate as agents." +
				" Dispatch can verify these tokens alongside the shared `DISPATCH_AGENT_TOKEN`. If only one of the " +
				"issuer and audience is set, startup refuses and names the missing setting. Dispatch starts while it " +
				"discovers the issuer in the background. Until discovery succeeds, a JWT-shaped bearer returns `503 " +
				"OIDC_ISSUER_UNAVAILABLE`. Other credentials still work. `/healthz` reports `service_tokens` as false " +
				"during discovery."},
		{Name: "DISPATCH_OIDC_AUDIENCE", Required: "when `DISPATCH_OIDC_ISSUER` is set",
			Description: "Audience those service-account tokens must carry." +
				" Set the audience your tokens carry, for example `dispatch`."},
		{Name: "DISPATCH_PROJECT_REPOSITORY_READERS", Required: "no",
			Description: "Whitespace-separated subjects (`sub`) of verified service-account tokens (`DISPATCH_OIDC_ISSUER`, `DISPATCH_OIDC_AUDIENCE`), such as `system:serviceaccount:<namespace>:<name>`, that may read `GET /api/v2/access/projects/{key}/repositories`: the repositories of every issue of a project and of their pull requests, a private project's included." +
				" Every other caller with a credential, a broker token whose service is one of these subjects " +
				"included, is refused `403 PROJECT_REPOSITORY_READER_REQUIRED` there; unset, every caller is. While " +
				"it lists any subject, a verified service-account token is accepted as a listed subject on that " +
				"route, and as a subject `DISPATCH_ACCESS_ACCOUNTS` lists on the access answers (`GET " +
				"/api/v1/projects/{key}/membership`, `GET /api/v1/access/person` and their `/api/v2` rows), alone: " +
				"every other route of the API, public ones and the test hooks included, and `GET " +
				"/ws/live` answer a listed subject's token `401 UNAUTHORIZED` before anything is read, as a bearer " +
				"Dispatch does not know, and so does every route, that one included, for the token of a subject it " +
				"does not list. The paths that read no credential (`/healthz`, `/livez`, `/metrics`, `/auth/*`, the " +
				"dashboard's files) answer such a token as they answer any request. Unset, it narrows no " +
				"service-account token."},
		{Name: "DISPATCH_AGENT_SECRETS_URL", Required: "no",
			Description: "Base URL of the secrets broker's API, an absolute http(s) URL with no path; set, the credential-request pages are on. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", Required: "when `DISPATCH_AGENT_SECRETS_URL` is set",
			Description: "File holding Dispatch's own projected Kubernetes service-account token, which every call to the secrets broker presents; the broker verifies it and reads the caller from `BROKER_API_ACCOUNTS`. In the cluster it is the projected-token volume's path (`/var/run/secrets/…/token`), which the kubelet rewrites in place; the file is read at call time, so a rotation needs no restart, and a local run writes a token into a file of its own and names that."},
		{Name: "DISPATCH_PROOF_ORIGINS", Default: "`DISPATCH_SERVER_URL`'s origin alone", Required: "no",
			Description: "Comma-separated origins Dispatch is reached at beside `DISPATCH_SERVER_URL`, such as the in-cluster address pods and daemons call: a secrets-broker access token's DPoP proof may name any of them, or `DISPATCH_SERVER_URL`'s origin, in its `htu`, and is spent once whichever it names. Each entry is an absolute http(s) URL with no path, query, fragment or user; any other entry refuses startup, naming it, and an entry equal to `DISPATCH_SERVER_URL`'s origin or to another entry is taken once." +
				" A broker token's DPoP proof can also name a served origin in `htu`, regardless of the request's " +
				"`Host`. A former origin is not accepted."},
	},
})
