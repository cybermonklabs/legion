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
			Description: "OIDC issuers whose projected service-account tokens authenticate as agents: one issuer URL, or comma-separated `<name>=<issuer URL>` entries, one for each Kubernetes cluster Dispatch trusts, such as `cipher=https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster>`, the form of the secrets broker's `BROKER_K8S_OIDC_ISSUER`." +
				" A name is lowercase letters, digits and hyphens, at most 64. Dispatch checks each token against the " +
				"issuer its `iss` names, and a token whose `iss` names none of them is `401 OIDC_TOKEN_INVALID`. " +
				"Startup refuses an entry not of the form, two entries of one name or of one URL, a bare URL beside " +
				"named entries, and a URL that holds a user name, a password, a query or a fragment, naming the " +
				"setting and the entry by its place, never a URL. Dispatch can verify these tokens alongside the " +
				"shared `DISPATCH_AGENT_TOKEN`. If only one of the issuer and audience is set, startup refuses and " +
				"names the missing setting. Dispatch starts while it discovers each issuer in the background. Until " +
				"an issuer's discovery succeeds, a JWT-shaped bearer of that issuer returns `503 " +
				"OIDC_ISSUER_UNAVAILABLE`. Other credentials still work. `/healthz` reports `service_tokens` as false " +
				"until every issuer is discovered."},
		{Name: "DISPATCH_OIDC_AUDIENCE", Required: "when `DISPATCH_OIDC_ISSUER` is set",
			Description: "Audience those service-account tokens must carry, from every issuer." +
				" Set the audience your tokens carry, for example `dispatch`."},
		{Name: googleAudienceSetting, Required: "no",
			Description: "Audience that Google ID tokens must carry, for example `dispatch`. Set, Dispatch verifies Google ID tokens as " +
				"the issuer named `google`, beside the issuers of `DISPATCH_OIDC_ISSUER`, and records the token's `sub`, the account's " +
				"unique ID, as its service account: a list names it `<unique ID>=google`. Startup refuses it beside a bare " +
				"`DISPATCH_OIDC_ISSUER` URL, beside an entry named `google`, and beside an entry of Google's issuer URL. " +
				"Under `DISPATCH_ROLE_FRONT=enforce`, a Google ID token whose `email` is a workload principal " +
				"(`DISPATCH_ROLE_PRINCIPAL_PREFIX`), that carries no `email`, or whose `email_verified` is not true, is refused " +
				"`401 OIDC_TOKEN_INVALID`: a workload principal acts only through the front's mapping of its Kubernetes token."},
		{Name: roleFrontSetting, Default: "off", Required: "no",
			Description: "`enforce` makes the role front decide the roles of service accounts: the Envoy and Open Policy Agent front " +
				"that checks each caller's token and sets the header `x-theorem-roles` to the addresses of its groups that " +
				"hold the caller, after it removes any copy that the client sent. Under `enforce`, a verified service-account token is " +
				"refused `401 OIDC_TOKEN_INVALID` when it carries no `sub` (its `email` is never taken for it), and `401 UNAUTHORIZED` " +
				"when its request does not carry that header exactly once, or carries it in another " +
				"form than comma-separated lowercase addresses; the roles in it take the place " +
				"of `DISPATCH_ACCESS_ACCOUNTS` (role `access-read`), `DISPATCH_PROJECT_REPOSITORY_READERS` (`repo-read`), " +
				"`DISPATCH_SESSION_MOVE_CONSUMERS` and the legacy watch (`session-move`) and `DISPATCH_PRIVACY_STORES` (exactly one " +
				"`privacy-<store>` role names the caller's store), and `PUT /api/internal/groups` takes the group set from a caller " +
				"with the role `group-set`. The administrators are then the members of the group of the role `admin` in the last " +
				"group set that Google Workspace was read for within 15 minutes, not `DISPATCH_ADMINS`; while no such set is held, " +
				"the routes only an administrator reaches answer `503 GROUP_SET_STALE`. Those lists are still read at startup and " +
				"decide nothing. Unset or `off`, Dispatch reads no such header, a client that sends one changes nothing, and " +
				"`PUT /api/internal/groups` admits no caller. Set it only where every entrance reaches Dispatch through the front."},
		{Name: roleGroupSetting, Required: "when `DISPATCH_ROLE_FRONT` is `enforce`",
			Description: "The group address of each role, with `{role}` where the role's name goes, such as " +
				"`access-dispatch-{role}@example.com`: the role `admin` is then the group `access-dispatch-admin@example.com`. " +
				"A group in `x-theorem-roles` that is not of this form gives no role, and `PUT /api/internal/groups` takes only " +
				"groups of this address's domain. Startup refuses a value that is not one " +
				"lowercase address with `{role}` once before the `@`, and under `enforce` one whose `admin` group's local part " +
				"does not make a group name `workspace.<local part>` of at most 63 lowercase letters, digits, dots, underscores " +
				"and dashes."},
		{Name: rolePrincipalPrefixSetting, Required: "when `DISPATCH_ROLE_FRONT` is `enforce`",
			Description: "The start of the name of every workload principal, such as `wp-`: the disabled Google service accounts " +
				"that the role front maps each workload's Kubernetes token to. Under `enforce`, Dispatch refuses a Google ID token " +
				"whose `email` is a service-account address whose name begins with it (`DISPATCH_OIDC_GOOGLE_AUDIENCE`). " +
				"Startup refuses a value that is not lowercase letters, digits and hyphens."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 93,
	Settings: []setting{
		{Name: "DISPATCH_AGENT_SECRETS_URL", Required: "no",
			Description: "Base URL of the secrets broker's API, an absolute http(s) URL with no path; set, the credential-request pages are on. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", Required: "when `DISPATCH_AGENT_SECRETS_URL` is set",
			Description: "File holding Dispatch's own projected Kubernetes service-account token, which every call to the secrets broker presents; the broker verifies it and reads the caller from `BROKER_API_ACCOUNTS`. In the cluster it is the projected-token volume's path (`/var/run/secrets/…/token`), which the kubelet rewrites in place; the file is read again once what was last read is thirty seconds old or ten seconds from its own expiry, so a rotation needs no restart; a token that near its expiry is not presented, and a local run writes a token into a file of its own and names that."},
		{Name: "DISPATCH_PROOF_ORIGINS", Default: "`DISPATCH_SERVER_URL`'s origin alone", Required: "no",
			Description: "Comma-separated origins Dispatch is reached at beside `DISPATCH_SERVER_URL`, such as the in-cluster address pods and daemons call: a secrets-broker access token's DPoP proof may name any of them, or `DISPATCH_SERVER_URL`'s origin, in its `htu`, and is spent once whichever it names. Each entry is an absolute http(s) URL with no path, query, fragment or user; any other entry refuses startup, naming it, and an entry equal to `DISPATCH_SERVER_URL`'s origin or to another entry is taken once." +
				" A broker token's DPoP proof can also name a served origin in `htu`, regardless of the request's " +
				"`Host`. A former origin is not accepted."},
	},
})
