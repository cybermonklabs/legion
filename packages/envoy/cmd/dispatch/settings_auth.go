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
		{Name: "DISPATCH_PROJECT_REPOSITORY_READERS", Required: "no",
			Description: "Whitespace-separated entries naming the verified service-account tokens (`DISPATCH_OIDC_ISSUER`, `DISPATCH_OIDC_AUDIENCE`) that may read `GET /api/v2/access/projects/{key}/repositories`: the repositories of every issue of a project and of their pull requests, a private project's included." +
				" Beside one bare issuer URL an entry is a subject (`sub`), such as " +
				"`system:serviceaccount:<namespace>:<name>`. Beside named issuers an entry is `<subject>=<issuer " +
				"name>`, such as `system:serviceaccount:cipher:cipherd=cipher`, and only that issuer's token of that " +
				"subject matches it, so a service account of the same name in another trusted cluster does not. " +
				"Startup refuses an entry with no subject, an issuer name beside one bare issuer URL or none, no " +
				"issuer name beside named issuers, and a name `DISPATCH_OIDC_ISSUER` does not hold." +
				" Every other caller with a credential, a broker token whose service is one of these subjects " +
				"included, is refused `403 PROJECT_REPOSITORY_READER_REQUIRED` there; unset, every caller is. " +
				"When any service-account list has entries, a verified token is admitted only on the routes for a list " +
				"that names its subject and issuer: repository reads here, membership and person reads for " +
				"`DISPATCH_ACCESS_ACCOUNTS`, consume and assign for `DISPATCH_SESSION_MOVE_CONSUMERS`, and privacy state and " +
				"acknowledgements for `DISPATCH_PRIVACY_STORES`. Other API routes and `GET /ws/live` return `401 UNAUTHORIZED`. " +
				"Paths that read no credentials are unchanged. With all lists empty, a token from one bare issuer URL is " +
				"not restricted by these lists outside the privacy-store routes, which always require an entry. With named issuers, " +
				"only listed tokens are admitted: an actor records its subject alone, and two clusters can run " +
				"service accounts of the same name."},
		{Name: "DISPATCH_SESSION_MOVE_CONSUMERS", Required: "no",
			Description: "Whitespace-separated entries, written as `DISPATCH_PROJECT_REPOSITORY_READERS` entries are, naming the " +
				"verified service-account tokens that may consume or record a session move at `POST /api/v2/session-moves/consume` " +
				"and `POST /api/v2/session-moves/assign`: the session watch, which records the session id on its current Sandbox. " +
				"Other authenticated callers are refused `403 SESSION_MOVE_CONSUMER_REQUIRED` on those routes. With an empty " +
				"list, Dispatch refuses reservations, consumes and assignments. Before or with enabling this list, set the destination " +
				"namespace's `BROKER_PERSON_POD_ATTESTED_AFTER` cutoff after verifying the admission rules that restrict Sandbox owner " +
				"references to the controller. Without attestation, Dispatch refuses the moved pod's token with `401 BROKER_TOKEN_NOT_A_SESSION`. " +
				"Keep the list empty until every Envoy listener that writes known-session records runs this build. The source must register " +
				"through an upgraded listener before reserving a move. A listed token is admitted on these two routes and on no other route " +
				"unless another list also names it."},
		{Name: sessionMoveLegacyWatchSetting, Required: "when `DISPATCH_SESSION_MOVE_LEGACY_ACCOUNT` is set",
			Description: "One `<subject>=<issuer name>` entry from `DISPATCH_SESSION_MOVE_CONSUMERS`. Only its token can " +
				"assign a move with a legacy source Sandbox UID. Leave both legacy settings unset to disable legacy moves."},
		{Name: sessionMoveLegacyAccountSetting, Required: "when `DISPATCH_SESSION_MOVE_LEGACY_WATCH` is set",
			Description: "The exact legacy Kubernetes account, `system:serviceaccount:<namespace>:<name>`. Dispatch returns " +
				"prior key evidence only when the stopped registration names this account as its service principal."},
		{Name: "DISPATCH_EXCLUSION_ROSTER_READERS", Required: "no",
			Description: "Whitespace-separated `PROJECT=service` entries authorizing only `GET /api/v2/projects/{key}/exclusion-roster` for their exact project. The broker must verify a read-only credential naming that service and a session of the same name, no person and no project scope. Wildcards, duplicate projects and malformed entries refuse startup. Unset, no caller may read a roster."},
		{Name: "DISPATCH_DEPLOY_RECORDER_ROWS", Default: "no deploy recorder grants", Required: "no",
			Description: "Whitespace-separated `SERVICE=SESSION=REPO=PROGRAM` entries naming the verified workflow service and session allowed to write each repository and program with a deploy-only token. A malformed entry or a repeated repository and program refuses startup. Unset, deploy-only tokens can read their own identity but cannot record a deploy."},
		{Name: "DISPATCH_REQUIRE_OUTSIDE_TASK_ARCHITECT_SESSION", Default: "`off`", Required: "no",
			Description: "`on` requires `architect_session` on an outside task take. While unset or `off`, only a proven daemon for the executing project that has an active native plan grant for the named run and a proven current architect may omit it. A supplied session must match the current architect in either phase. Enable enforcement after the daemons that take outside work send the field. Other values refuse startup."},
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
