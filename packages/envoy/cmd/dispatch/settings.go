package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/redact"
)

// setting is one row of envoy-dispatch's settings table: a Dispatch setting, an environment
// variable the server or one of its subcommands reads. The table is the only way Dispatch's own
// code reads its environment: main looks every row up once (processSettings), and each reader
// takes its value from that read through settingValues, which refuses a name the table does not
// list. The libraries Dispatch links read a few variables for themselves, outside the table:
// `HOME` (os.UserHomeDir), libpq's `PG*` (pgx), `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`
// (net/http), `SSL_CERT_FILE` and `SSL_CERT_DIR` (crypto/x509), the AWS SDK's `AWS_*` and its
// shared config files (the file store's region and credentials), and the Go runtime's `GO*` and
// `TZ`. `envoy-dispatch settings` prints the table, and the docs site's configuration reference is
// generated from that output. A new setting is a new row here, never an os.Getenv;
// TestNoReaderBypassesTheSettingsTable holds cmd/dispatch and internal/dispatch to that.
type setting struct {
	// Name is the environment variable.
	Name string
	// Default is what the server does when the variable is unset, in an operator's words, with
	// backticks around a literal value; empty when there is nothing in its place.
	Default string
	// File says the setting has a _FILE form: Name+"_FILE" names a file whose trimmed contents are
	// the value and win over Name.
	File bool
	// Required is "yes", "no", or "when " followed by the condition that makes it required.
	Required string
	// Description is one line saying what the setting does.
	Description string
}

// settings is every Dispatch setting, in the order an operator meets them: storage, identity,
// where the server listens and how many document rooms and connections it holds, NATS, the Envoy
// listener, projects, the issues the search bar files and the rule between a parent's status and
// its children's, the GitHub App, cookies, service-account tokens, the secrets broker and the
// Legion status scope it grants, meaning search's model service, the model the server generates
// text with, Rewrite and Define and the model group they call, the quotas of the model
// deployments, the dashboard, the end of /api/v1, and local and test runs.
var settings = []setting{
	{Name: "DATABASE_URL", Required: "yes",
		Description: "Postgres connection string. The server migrates the database before serving; `backfill-block-ids`, `backfill-anchor-blocks`, `backfill-graph-store`, `rebuild-refs`, `redeliver-webhooks`, `census`, `versions`, `backfill-files`, `keyword-versions-restore`, `stored-order`, `delivery-audit`, `project-owner` and `merge-window-tail` read it too. A `pool_max_conns` parameter is refused, and so is a URL holding an `@` after its user name and password, by the variable's name alone: write each `@` in a password, a user name or a query value as `%40`, and a `/` in a password as `%2F`; a database name holding an `@` is refused however it is written."},
	{Name: "DISPATCH_FILE_STORE_BUCKET", Required: "no",
		Description: "Bucket uploaded files (images, attachments) are stored in, keyed by their SHA-256. `gs://<bucket>` is a Google Cloud Storage bucket, reached with Application Default Credentials (on GKE the pod's Workload Identity principal), which needs `storage.objects.create` and `storage.objects.get` on it and nothing more; any other value is an S3 bucket's name, and the AWS SDK finds its region and credentials itself (`AWS_*`, the shared config files, the task role). `backfill-files` reads it too and opens the same store. Unset, every upload's bytes stay in Postgres, as before the bucket existed."},
	{Name: "DISPATCH_AGENT_TOKEN", Required: "yes",
		Description: "Shared bearer token an agent may authenticate with: one value, or several separated by whitespace while it rotates, the first the current one, all accepted. Personal tokens minted in Settings are the usual agent credential."},
	{Name: "DISPATCH_IDENTITY", Default: "`cookie`", Required: "no",
		Description: "How a browser request names its person: `cookie` (a signed session cookie, issued by Google sign-in through a Cognito sign-in pool or with Google directly where the `DISPATCH_SIGNIN_*` settings configure one, and issued by nothing where they are unset, so no person signs in and the server serves its agent-token API alone), `iap` (behind Google Cloud's Identity-Aware Proxy: the assertion IAP signs for each request in `X-Goog-IAP-JWT-Assertion`, verified against IAP's published keys for `DISPATCH_IAP_AUDIENCE`, names the person by its `email`, and only an account of `DISPATCH_SIGNIN_DOMAIN` is admitted; IAP's unsigned identity headers are never read) or `header:X-Dispatch-User` (tests and local harnesses only: the `X-Dispatch-User` header names the person by email; any other header name is refused, so header identity never reads a credential header such as `Authorization` or `Cookie`)."},
	{Name: "DISPATCH_IAP_AUDIENCE", Required: "when `DISPATCH_IDENTITY` is `iap`, and refused otherwise",
		Description: "The audience Identity-Aware Proxy signs its assertions for, which each assertion's `aud` must name: `/projects/<project number>/global/backendServices/<backend service id>` behind a load balancer, or another form Google documents, each beginning `/projects/<project number>/`. Dispatch verifies each assertion's ES256 signature against IAP's key set (`https://www.gstatic.com/iap/verify/public_key-jwk`, read on the first request and cached), its issuer `https://cloud.google.com/iap`, and its `exp` and `iat` with 30 seconds of clock skew; a request whose assertion fails any of these, or carries none, is `401 NO_IDENTITY`, and one that finds the key set unreadable is `503 SIGNIN_UNAVAILABLE`."},
	{Name: "DISPATCH_SIGNIN_ISSUER", Required: "when another `DISPATCH_SIGNIN_*` setting is set, except under `iap` identity, which refuses it; with none of them set the server boots and runs no browser sign-in",
		Description: "OpenID Connect issuer people sign in through: a Cognito sign-in pool, with `DISPATCH_SIGNIN_GROUP`, or Google itself (`https://accounts.google.com`), with `DISPATCH_SIGNIN_DOMAIN`; Dispatch reads its endpoints from the issuer's discovery document in the background from startup, and until then answers a sign-in `503 SIGNIN_UNAVAILABLE`. Google sign-in takes the issuer, client ID, client secret and exactly one of the group or the domain, or none of them; header identity and dev sign-in refuse every one of them, and `iap` identity takes the domain alone."},
	{Name: "DISPATCH_SIGNIN_CLIENT_ID", Required: "when another `DISPATCH_SIGNIN_*` setting is set, except under `iap` identity, which refuses it; with none of them set the server boots and runs no browser sign-in",
		Description: "Client ID of Dispatch's confidential client at the issuer: the sign-in pool's app client, or a Google OAuth web client."},
	{Name: "DISPATCH_SIGNIN_CLIENT_SECRET", Required: "when another `DISPATCH_SIGNIN_*` setting is set, except under `iap` identity, which refuses it; with none of them set the server boots and runs no browser sign-in",
		Description: "Client secret of that client."},
	{Name: "DISPATCH_SIGNIN_GROUP", Required: "when another `DISPATCH_SIGNIN_*` setting is set and `DISPATCH_SIGNIN_DOMAIN` is unset, except under `iap` identity, which refuses it; with none of them set the server boots and runs no browser sign-in",
		Description: "The pool group (`cognito:groups`) a person must be in to sign in through a Cognito sign-in pool; refused with Google's issuer. Dispatch confirms the membership at least hourly, and a person no longer in it loses every browser session."},
	{Name: "DISPATCH_SIGNIN_DOMAIN", Required: "when `DISPATCH_IDENTITY` is `iap`, or another `DISPATCH_SIGNIN_*` setting is set and `DISPATCH_SIGNIN_GROUP` is unset; with none of them set the server boots and runs no browser sign-in",
		Description: "The Google Workspace domain whose people may sign in with Google, a lowercase domain name such as `example.com`; with cookie identity it needs `DISPATCH_SIGNIN_ISSUER` `https://accounts.google.com`, and a Google web client whose OAuth consent screen is Internal. Name the organization's primary domain, which Google puts in `hd` for every account of the organization: a secondary domain admits nobody, and a member whose address is on a secondary domain signs in under that address. A person signs in when their Google ID token's `hd` is this domain and Google has verified their `email`; Dispatch confirms that at least hourly, and a person no longer in it loses every browser session. Under `iap` identity it is the only sign-in setting, and admits each request whose verified assertion's `hd` is this domain and whose `sub` names a Google account, named by the assertion's `email`; it is decided again on every request."},
	{Name: "DISPATCH_IDENTITY_HEADER_TRUSTED", Required: "when `DISPATCH_IDENTITY` is a header",
		Description: "Set to `1` to acknowledge header identity, which is for tests and local harnesses only; without it a header-identity server refuses to start."},
	{Name: "DISPATCH_LISTEN_HOST", Default: "every interface", Required: "no",
		Description: "Host the server binds; an IPv6 host may be written with or without brackets. With `DISPATCH_LISTEN_FD` set the server binds nothing, and a set host must be the IP address of the socket that names; an empty one is unset."},
	{Name: "DISPATCH_PORT", Default: "`" + defaultListenPort + "`", Required: "no",
		Description: "Port the server binds. With `DISPATCH_LISTEN_FD` set the server binds nothing, and a set port must be the port of the socket that names; an empty one is unset."},
	{Name: "DISPATCH_LISTEN_FD", Required: "no",
		Description: "An inherited listening TCP socket (descriptor number) the server serves on instead of binding; for test harnesses that hold the port. `DISPATCH_PORT` and `DISPATCH_LISTEN_HOST`, when set and not empty, must name the socket's address; `DISPATCH_SERVER_URL` is not derived from it. A descriptor that is not a listening TCP socket refuses startup, and the server binds nothing in its place."},
	{Name: "DISPATCH_PPROF_PORT", Required: "no",
		Description: "Port on `127.0.0.1` the Go profiler (`net/http/pprof`, under `/debug/pprof/`) and the process's `expvar` variables (`/debug/vars`, the document rooms' figures as `dispatch_rooms`) listen on, reachable only from inside the pod or through `kubectl port-forward`; unset or empty, nothing listens. `0` listens on a port the kernel chooses, which the `dispatch: pprof listening` line names; for test harnesses. Any other value that is not a port 1-65535 refuses startup."},
	{Name: "DISPATCH_MAX_LIVE_ROOMS", Default: "`1000`", Required: "no",
		Description: "Most document rooms the server holds in memory at once; a document socket that would open one more is refused (503) until a room goes. A positive integer."},
	{Name: "DISPATCH_MAX_DOC_CONNECTIONS", Default: "`1000`", Required: "no",
		Description: "Most browser connections to document rooms the server holds at once; one more document socket is refused (503) until one leaves. A positive integer."},
	{Name: "XDG_CONFIG_HOME", Default: "`~/.config`", Required: "no",
		Description: "Directory whose `legion/envoy.json` is the user `envoy.json`, which `DISPATCH_SERVER_URL` and `NATS_URLS` fall back to; set but empty, it is `~/.config` too, and a path that is not absolute refuses startup."},
	{Name: "DISPATCH_SERVER_URL", Default: "`dispatch.serverUrl` from `envoy.json`", Required: "no",
		Description: "The origin people open in a browser, and, where the `DISPATCH_SIGNIN_*` settings configure browser sign-in, the sign-in callback origin (`<origin>/auth/callback`): an absolute http(s) URL with no path. Set, it overrides `envoy.json`; set but empty, it refuses startup."},
	{Name: "DISPATCH_SERVED_ORIGINS", Required: "no",
		Description: "The other addresses Dispatch serves beside `DISPATCH_SERVER_URL`, which stays the canonical one: comma-separated origins, each an absolute `http` or `https` URL with no path, user, query or fragment, written as a browser writes an origin (a lowercase scheme and host, no default port); an entry refused is named by its position. A dashboard URL of one is read as a reference, wherever the server reads a Dispatch link; `rebuild-refs`, `backfill-block-ids` and `backfill-anchor-blocks` read it too. Refused when two addresses share a host name at any port, `DISPATCH_SERVER_URL`'s included (the names compared without case or a trailing dot), and with `DISPATCH_DEV_SIGNIN=1`."},
	{Name: "DISPATCH_FORMER_ORIGINS", Required: "no",
		Description: "Addresses Dispatch served before and serves no more: comma-separated origins, written as `DISPATCH_SERVED_ORIGINS` writes them; an entry refused is named by its position. A dashboard URL of one is read as a reference, wherever the server reads a Dispatch link, so a link written there keeps its target; `rebuild-refs`, `backfill-block-ids` and `backfill-anchor-blocks` read it too. Refused when one shares the host name, at any port, of `DISPATCH_SERVER_URL`, of a served address, of another former address or of a `DISPATCH_PROOF_ORIGINS` entry, and with `DISPATCH_DEV_SIGNIN=1`."},
	{Name: "DISPATCH_TRUSTED_PROXY_RANGES", Required: "no",
		Description: "The proxies whose `X-Forwarded-For` Dispatch trusts: comma-separated CIDRs, IPv4 or IPv6, each written as the network it names and none `/0`; unset, nothing is trusted. `auth.ForwardedAddress` reads it: the caller address every request is logged and keyed by, the request line's `address`, the previous-shared-token line's and the broker token check's per-address bucket. From a peer in them it is the entry second to last of the one `X-Forwarded-For` line, the client a proxy such as Google's internal Application Load Balancer appends before its forwarding rule's address (https://docs.cloud.google.com/load-balancing/docs/l7-internal), and for an IPv6 client its /64, never an entry to its left, which the caller wrote; a request from such a peer carrying other than one line, a line of fewer than two entries or a second-to-last entry that is no IP address is `400 FORWARDED_FOR_INVALID` before any credential is read, and its request line names the connection's own address. Any other peer keeps the rightmost entry, or the connection's own address when the header names none. An entry that is empty, no CIDR, an IPv4-mapped IPv6 prefix (which no peer is ever inside, since a peer's address is read as the IPv4 address it holds), not written as its network or `/0` refuses startup, named by its position."},
	{Name: "NATS_URLS", Default: "`envoy.natsUrls` from `envoy.json`", Required: "no",
		Description: "Comma-separated NATS server URLs; a URL after the first that carries a user name or password names its scheme (`nats://`, `tls://`, `ws://` or `wss://`), and a comma in a credential is written `%2C`. Set, it overrides `envoy.json`; set but empty, it refuses startup."},
	{Name: "ENVOY_ALLOW_REMOTE_NATS", Required: "no",
		Description: "Set to `1` to let Dispatch reach a NATS server that is not on this machine; without it Dispatch refuses one, and every deployment sets it."},
	{Name: "NATS_NKEY_SEED", File: true, Required: "no",
		Description: "Nkey seed of the NATS user Dispatch connects as; unset, it connects with no credential. A set but unusable seed refuses startup."},
	{Name: "NATS_SERVICE_TOKEN_FILE", Required: "no",
		Description: "File holding the platform identity token Dispatch presents to a NATS hub whose connections the auth service admits (user `service`, the token as the password): a projected Kubernetes ServiceAccount token for the NATS audience, read afresh at each connect, and the connection moves to a later token before the one it presented lapses. Set beside a seed variable, it refuses startup naming both."},
	{Name: "NATS_SERVICE_GOOGLE_AUDIENCE", Required: "no",
		Description: "Audience of the Google identity token this VM's metadata server mints, which Dispatch presents to a NATS hub whose connections the auth service admits, as `NATS_SERVICE_TOKEN_FILE` presents a file's. Set beside another credential variable, it refuses startup naming both."},
	{Name: "ENVOY_NATS_SOCKS5_PROXY", Required: "no",
		Description: "SOCKS5 proxy, as `host:port`, that every NATS connection Dispatch makes goes through, each server's host name handed to the proxy unresolved; unset, Dispatch dials NATS directly. A set proxy needs `ENVOY_ALLOW_REMOTE_NATS=1`, since the proxy chooses the server. A deployment that reaches NATS through a tailnet sidecar's SOCKS5 server (tailscaled's `TS_SOCKS5_SERVER`) sets it."},
	{Name: "ENVOY_NATS_REPLICAS", Default: "`1`", Required: "no",
		Description: "The deployment's NATS replica count, a whole number from 1 to 5: the `ENVOY_NOTIFICATIONS` stream and the webhook redelivery bucket are created with this many copies, and one found with fewer is raised to it at start and again every 30 seconds while Dispatch runs. More than 1 needs a clustered NATS. Every Envoy program of a deployment carries the same value, so a clustered deployment sets it in every envoy-listener and in Dispatch: a start with a lower or unset value can lower the stream's copies until a program with the higher one raises them back. Lowering copies needs every program's value lowered first. `redeliver-webhooks` reads it too. Any other value refuses startup; a server's refusal of the copies does not, since Dispatch connects in the background and reconciles the stream on its first connection, retrying until that reconcile succeeds, and is logged with `ENVOY_NATS_REPLICAS=<n>` as the warning `envoy nats reconnect hook failed; it is retried` while that reconcile has been due for less than a minute, and as the error `envoy nats reconnect hooks have not succeeded` from a minute on; the minute runs from Dispatch's first connection to NATS, not from the first retry, and `stall_ms` on both lines is how long the reconcile has been due; a refused redelivery bucket logs `webhook redelivery sweep failed`."},
	{Name: "ENVOY_STREAM_MAX_BYTES", Required: "no",
		Description: "Byte limit of the `ENVOY_NOTIFICATIONS` stream, a positive whole number of bytes: once the stream holds that much it refuses every new publish, and the sender gets an error it can retry (`stream ENVOY_NOTIFICATIONS is full`: the outbox retries the event with its backoff, and the listener answers a GitHub webhook 503), while a stored message leaves only by age, after 72 hours. Size it above what the stream takes in 72 hours at its busiest. Set, Dispatch raises a smaller limit, or none, to it at start and again every 30 seconds, and never lowers a deployed limit, so an operator's raise of a full stream stands. Unset, Dispatch creates the stream with no byte limit and keeps the one a deployed stream has. Programs with different values do not fight: the largest stands, so a clustered deployment sets the same value in every envoy-listener and in Dispatch. A concurrent start can put back a smaller limit it read until a program with the larger one raises it back. Lowering or removing the limit needs every program's value lowered or removed first. Any other value refuses startup; a limit the NATS server cannot reserve does not, since Dispatch connects in the background and reconciles the stream on its first connection, retrying until that reconcile succeeds, and is logged with `ENVOY_STREAM_MAX_BYTES=<n>` as the warning `envoy nats reconnect hook failed; it is retried` while that reconcile has been due for less than a minute, and as the error `envoy nats reconnect hooks have not succeeded` from a minute on; the minute runs from Dispatch's first connection to NATS, not from the first retry, and `stall_ms` on both lines is how long the reconcile has been due."},
	{Name: "DISPATCH_NATS_DISABLED", Required: "no",
		Description: "Set to `1` to run without NATS: no event is published, and the agent conversation relay and webhook redelivery are off."},
	{Name: "DISPATCH_MERGE_WINDOW_REPOS", Required: "no",
		Description: "Comma-separated owner/name repositories whose merge-window facts Dispatch records and reconciles; empty turns the window off. Requires NATS; an invalid repository or DISPATCH_NATS_DISABLED=1 refuses startup."},
	{Name: "DISPATCH_MERGE_WINDOW_WORKER_URL", Required: "when DISPATCH_MERGE_WINDOW_REPOS is set",
		Description: "Base URL of the merge window's conflict worker (`cmd/merge-window`), an absolute http(s) URL. Required when DISPATCH_MERGE_WINDOW_REPOS names a repository. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
	{Name: "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", Default: "no repository has a queue cap", Required: "no",
		Description: "Comma-separated `owner/name=<cap>` entries, each repository one DISPATCH_MERGE_WINDOW_REPOS names, its name compared without regard to case, and named once, and each cap a whole number of at least 1: the merge window frees a pull request for entry into that repository's merge queue only while the queue holds fewer entries than its cap, ready ones first, the highest delivery rank first. A repository with no entry has no cap. Any other entry refuses startup, naming the setting and the entry. `merge-window-tail` reads it too, and `GET /api/v1/merge-window/repos/{owner}/{name}/tail` plans at the cap it sets."},
	{Name: "DISPATCH_CLOSE_PULL_REQUESTS", Default: "no pull request is closed", Required: "no",
		Description: "Set to `on` to close attributed pull requests of done issues, issues in backlog for at least 1 hour, and priority issues with no running Legion tree or live or unresponsive session claim after more than 7 days without a GitHub update. Each delivery reconcile pass reads at most 20 pull requests afresh and records at most 5 closes. The GitHub App installation needs `pull_requests: write`; when the close step finds the grant missing, it logs it each pass, makes no write in that repository, and does not fail the pass. Leave unset in test, development and load-run Dispatch so a process with real App credentials and its own store does not close real pull requests. Any set value other than `on` refuses startup."},
	{Name: "ENVOY_URL", Default: "`" + defaultEnvoyURL + "`", Required: "no",
		Description: "Base URL of the Envoy listener Dispatch delivers mentions and messages through and reads live sessions from: an absolute http(s) URL. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
	{Name: "ENVOY_TOKEN", Required: "no",
		Description: "Bearer token Dispatch sends on every Envoy listener call; unset, it sends none. Beside Dispatch's identity (`ENVOY_ACCOUNT_TOKEN_FILE` or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE`) it is sent only on a call that carries no role mark and whose identity token the listener did not take on two tries (401, or a token that could not be read): a listener that does not verify Dispatch's account yet, as one of the release before does while a deploy rolls it. A send for a `role:` route is never made on it."},
	{Name: "ENVOY_ACCOUNT_TOKEN_FILE", Required: "no",
		Description: "File holding Dispatch's own projected Kubernetes service-account token for the Envoy listener's audience, which every listener call presents as its bearer in `ENVOY_TOKEN`'s place. The listener verifies it and takes a send's role mark from that account alone (`ENVOY_DISPATCH_PRINCIPAL`), so with this set a message or mention for a `role:` route carries its role, and the session that takes the role from the one Dispatch sent it to receives it and may answer it. The file is read at each call, and once more after a 401 or a read that failed, so the kubelet's rotation of it needs no restart; a token whose own expiry has passed, or is ten seconds away, is not presented. With neither it nor `ENVOY_ACCOUNT_GOOGLE_AUDIENCE`, every message or mention for a `role:` route is refused, its attempt recording why (deploy/README.md, \"Dispatch's identity at the Envoy listener\"). In the cluster it is the projected-token volume's path."},
	{Name: "ENVOY_ACCOUNT_GOOGLE_AUDIENCE", Required: "no",
		Description: "On Google Cloud, the audience of the identity token Dispatch's machine's service account presents to the Envoy listener in `ENVOY_TOKEN`'s place: the listener's `ENVOY_OIDC_GOOGLE_AUDIENCE`, with that account's address its `ENVOY_DISPATCH_PRINCIPAL` and among its `ENVOY_OIDC_GOOGLE_ACCOUNTS`. The metadata server mints the token, which Dispatch keeps until ten seconds before its own expiry. A machine no Google metadata server answers for has no identity, and every message or mention for a `role:` route is then refused, never sent unmarked. Set it or `ENVOY_ACCOUNT_TOKEN_FILE`, not both: both refuse startup."},
	{Name: "ENVOY_SESSION_LIVE_WINDOW", Default: "`5m`", Required: "no",
		Description: "How long after its last registration a session counts as live, as a positive Go duration. Dispatch judges a role route's holder by it, as the Envoy listener judges every session: within it the holder is live and the event is forwarded. Give the listeners of a deployment and Dispatch the same value, or Dispatch calls a holder the listener still serves lapsed, and the other way round. A value that is not a positive duration refuses startup; one no Go duration can be read from is a warning and the default."},
	{Name: "ENVOY_SESSION_GONE_HORIZON", Default: "`1h`", Required: "no",
		Description: "How long after its last registration a session reads unresponsive before it reads gone, as a positive Go duration. Dispatch holds a role-routed event pending for an unresponsive holder, with its claim untouched, and counts the route reached with nothing sent only for a gone one. Give the listeners of a deployment and Dispatch the same value: with a horizon only the listener carries, Dispatch marks an event sent to nobody while the listener still calls that holder unresponsive and keeps its role, so the event reaches it never. A value that is not a positive duration refuses startup; one no Go duration can be read from is a warning and the default."},
	{Name: "DISPATCH_PROJECT_OWNER_FALLBACK", Required: "when a project has no owner: the boot refuses to serve while one has none",
		Description: "The lowercase email of a full member who has signed in, whom the boot makes the owner of every project with no owner: a project whose default assignee had never signed in when migration `20261116015736_project_access` gave each project its default assignee as owner. Unset, or naming nobody who is a full member, the boot refuses to start naming each such project and both repairs, this setting and `envoy-dispatch project-owner <KEY> <email>`. A value that is not a lowercase email refuses startup."},
	{Name: "DISPATCH_NEW_ISSUE_LABEL", Default: "the issue carries no label", Required: "no",
		Description: "Label an issue carries that the search bar files from the words a person typed, when those words match nothing the bar found; it is added to that issue alone."},
	{Name: "DISPATCH_NEW_ISSUE_SESSION", Default: "the issue is made and no conversation is started on it", Required: "no",
		Description: "Envoy session an issue the search bar files from a person's typed words is routed to, written as the session's own id: the bar sets the issue's route to it and posts the person's words to it as the issue's first message."},
	{Name: "DISPATCH_SPEC_ROOTS", Default: "no document is judged for the form of The Spec", Required: "no",
		Description: "Issue keys of the roots of The Spec, separated by commas. Dispatch judges the spec and Verification documents under each root, and the root's terms.md. It refuses an approval request or an approval when one of their texts breaks the form of The Spec. `backfill-block-ids` and `backfill-anchor-blocks` read it too: a settlement they run carries an approval only through the same form gate."},
	{Name: "DISPATCH_PARENT_STATUS_RULE", Default: "`off`", Required: "no",
		Description: "`on` refuses a write that leaves a parent's status out of line with its children's, and runs the one-time fix of the pairs that break it at boot. Turn it on only when two conditions hold. First, each Legion daemon that writes to this Dispatch runs the releases with the daemon's side of the rule, which send the options of `POST /api/v1/issues/{key}/status-change`. Second, each project's instructions retry a failed root architect with a status write of `todo` alone, not `backlog` and then `todo`, and that project's daemon and controller have read them. The rule refuses that `backlog` while an issue under the root is in work. Turn it on by a rollout that stops every process of the earlier setting first. The fix runs once per database, so turning the setting off and on again runs nothing: a parent and a child that came to break the rule while it was off still break it once it is on again. The rule judges each status change of such a child against its parent, a move within a group too, so a daemon's move of the child from `in_progress` to `testing` under a `done` parent is refused with `409 PARENT_STATUS_CONFLICT` until a person takes the child off that parent (`dispatch issue-update <child> --parent \"\"`, or another parent) or closes it. A value other than `on` or `off` refuses startup."},
	{Name: "DISPATCH_APP_CLIENT_ID", Required: "no",
		Description: "GitHub App client ID, which names the App in the JWT its private key signs. Set, the App comes from the `DISPATCH_APP_*` variables instead of `~/.local/share/dispatch/app.json`."},
	{Name: "DISPATCH_APP_PEM_B64", Required: "no",
		Description: "GitHub App private key, as a PEM or the base64 of a PEM, which signs every App call: the web app's GitHub reads, the architecture import, webhook redelivery and the CI reconcile pass are off without one."},
	{Name: "DISPATCH_APP_ID", Required: "no",
		Description: "The GitHub App's numeric ID."},
	{Name: "DISPATCH_VERDICT_APP_ID", Required: "no",
		Description: "The verdict App's numeric ID, the App that writes the `legion-verdict` check run: the CI reconcile pass records a `tester` or `architect` check run only from that App and no `legion-verdict` run from any App, and leaves that App's check suites out of the record, as the listener does under `ENVOY_VERDICT_APP_ID`. Give it the listener's value so both programs accept `tester` and `architect` check runs from the same App. A value that is not a positive decimal number refuses startup. Unset or blank, the pass reads `DISPATCH_REVIEWER_APP_ID` in its place; with neither set, it records no verdict check run and leaves out no App's suites by this setting. Set or unset, the pass records only the check suites whose App can hold a head, GitHub Actions' or one naming no App."},
	{Name: "DISPATCH_REVIEWER_APP_ID", Required: "no",
		Description: "The verdict App's numeric ID under its former name, read only while `DISPATCH_VERDICT_APP_ID` is unset or blank. A value that is not a positive decimal number is logged at WARN and kept as it was set, which matches no App."},
	{Name: "DISPATCH_APP_SLUG", Required: "no",
		Description: "The GitHub App's slug."},
	{Name: "DISPATCH_APP_NAME", Required: "no",
		Description: "The GitHub App's display name."},
	{Name: "DISPATCH_GITHUB_API_BASE", Default: "`https://api.github.com`", Required: "no",
		Description: "GitHub API origin the App calls, an absolute http(s) URL with a host (a GitHub Enterprise base keeps its path, such as `/api/v3`); tests point it at a fake. `redeliver-webhooks` reads it too. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone; any other value that is no absolute http(s) URL with a host is refused too, printed only as the URL rule prints a URL."},
	{Name: "DISPATCH_SIGNING_KEY", Default: "a key kept in `~/.local/share/dispatch/signing-key`, created on first start", Required: "no",
		Description: "One or more HMAC keys separated by whitespace, which sign session cookies and seal the refresh tokens Dispatch stores: the first signs and seals, and every one verifies a cookie and opens a seal. Every server process takes the same keys, and one whose keys a live server process does not share refuses to start. Dropping the key a cookie or seal was made under signs its person out; to rotate, add the new key second, then move it first, then remove the old key no sooner than 30 days later."},
	{Name: "DISPATCH_INSECURE_COOKIE", Required: "no",
		Description: "Any value drops the `Secure` attribute from Dispatch's cookies, for browsers that reach it over plain http."},
	{Name: "DISPATCH_OIDC_ISSUER", Required: "when `DISPATCH_OIDC_AUDIENCE` is set",
		Description: "OIDC issuer whose projected service-account tokens authenticate as agents."},
	{Name: "DISPATCH_OIDC_AUDIENCE", Required: "when `DISPATCH_OIDC_ISSUER` is set",
		Description: "Audience those service-account tokens must carry."},
	{Name: "DISPATCH_AGENT_SECRETS_URL", Required: "no",
		Description: "Base URL of the secrets broker's API, an absolute http(s) URL with no path; set, the credential-request pages are on. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
	{Name: "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", Required: "when `DISPATCH_AGENT_SECRETS_URL` is set",
		Description: "File holding Dispatch's own projected Kubernetes service-account token, which every call to the secrets broker presents; the broker verifies it and reads the caller from `BROKER_API_ACCOUNTS`. In the cluster it is the projected-token volume's path (`/var/run/secrets/…/token`), which the kubelet rewrites in place; the file is read at call time, so a rotation needs no restart, and a local run writes a token into a file of its own and names that."},
	{Name: "DISPATCH_PROOF_ORIGINS", Default: "`DISPATCH_SERVER_URL`'s origin alone", Required: "no",
		Description: "Comma-separated origins Dispatch is reached at beside `DISPATCH_SERVER_URL`, such as the in-cluster address pods and daemons call: a secrets-broker access token's DPoP proof may name any of them, or `DISPATCH_SERVER_URL`'s origin, in its `htu`, and is spent once whichever it names. Each entry is an absolute http(s) URL with no path, query, fragment or user; any other entry refuses startup, naming it, and an entry equal to `DISPATCH_SERVER_URL`'s origin or to another entry is taken once."},
	{Name: "DISPATCH_SEARCH_FILL", Default: "`on`", Required: "no",
		Description: "`on` starts the keyword fill, which writes `search_text_versions`, the keyword table of each past version of the searchable text, from the event log while the server serves, and after each fill pass the spec vector pass, which narrows each issue version that a later version of the same issue replaced and marks it in `search_text_versions_spec`; `off` defers both: the process starts no fill, takes no hold, narrows nothing and writes no row of that table, its cursor or its marks, and logs `dispatch: the keyword fill is deferred; this process fills no keyword table` once at boot, with whether that table and its cursor each hold a row (`none`, `some`, or `unknown` with the read's error, which never stops the boot). A search at a past time reads the table only at a cut the fill has reached, so with the fill off it answers each cut up to the reach the fill stored and refuses a later one, and the present search answers alike either way. Read once at boot; any other value refuses startup."},
	{Name: "DISPATCH_SEARCH_HEDGE_AFTER", Default: "no hedge: a meaning statement that runs out its `15s` bound is followed by one keyword read of `1s`", Required: "no",
		Description: "How long a search of the present lets its meaning statement run alone before it starts its keyword statement beside it, a Go duration below `15s`, such as `9s`: the keyword statement runs on a second database connection, under what is left of the `15s` bound on a search statement. The search answers with the meaning answer whenever it comes within the bound, and cancels the keyword read if it still runs; otherwise it answers with the keyword hits, marked `degraded: \"meaning_timeout\"`, or `503 SEARCH_TIMEOUT` where the keyword read failed or found nothing. A search whose meaning statement answers sooner runs no second statement, and a search at a past time (`as_of`) keeps its own split of the bound. Read once at boot; a value that is not a positive Go duration below `15s` refuses startup."},
	{Name: "DISPATCH_LEGION_STATUS_SCOPE", Default: "`off`", Required: "no",
		Description: "Set to `on` to refuse three writes of a Legion issue to a credential that holds neither the `person` scope nor `legion-status`. The three writes are a write of the issue's status, the removal of its `legion` label, and a move that leaves it under no labelled issue. Dispatch answers each of them `403 LEGION_STATUS_SCOPE_REQUIRED`. A Legion issue carries the `legion` label, in any letter case, or is under an issue of its own project that carries it. Unset or `off`, Dispatch refuses none of these writes, and any other value refuses startup. With it on, Dispatch lets the architect of an issue above a Legion issue, of that issue's own project, write that issue's status `done`, `backlog`, `icebox` or `triage` when the architect's broker token proves its session and the daemon's own token published that session as the architect of an issue above, and it takes a publication of role holders (`PUT /api/v1/issues/{key}/role-holders`) only from the daemon's own token. Before an operator turns it on, deploy the secrets broker release that grants `legion-status` and wait one broker access-token lifetime (`BROKER_ACCESS_TOKEN_SECONDS`, 15 minutes by default), then deploy this Dispatch release. Turn it on only once all four of these hold. (1) Each deployment's Legion daemon runs with `dispatch_token_broker` on and `exchange_audience` set, its own token from a broker account entry whose fixed session is `legion-daemon:<PROJECT>` of its own project, and its count of live launches whose Secret carries a Dispatch token, in `legion state --json`, is zero, with `dispatch_token_transition_file` removed, so no role writes with the shared token. (2) Each project's daemon runs the release that takes the architect's status write by Dispatch's rule, and has booted since this Dispatch release began to mark each stored pair of role holders (`issue_role_holders.daemon_proven`), so its boot published the role holders of its issues at work with that mark. (3) The deployment's instructions have each Legion controller admit an issue through the daemon's `set_status` and write no `todo` itself. (4) Each project's daemon, and then its controller, has started since those instructions were applied. After a controller adds the `legion` label, Dispatch refuses a status write that the controller sends itself. Nothing refuses another order: Dispatch turns the refusal on whichever conditions hold."},
	{Name: "DISPATCH_EMBEDDER", Default: "`bedrock`", Required: "no",
		Description: "Where meaning search reaches Cohere Embed v4: `bedrock` (AWS Bedrock, on the AWS SDK's own region and credentials; with no region, search is keyword-only) or `azure` (Azure AI Foundry, configured by the `DISPATCH_AZURE_EMBED_*` settings, each of which `bedrock` refuses, and by the shared Azure sign-in, which `DISPATCH_ANSWERER=azure` reads too)."},
	{Name: "DISPATCH_AZURE_EMBED_ENDPOINT", Required: "when `DISPATCH_EMBEDDER` is `azure`",
		Description: "The base URL the embeddings route is appended to, such as `https://<resource>.services.ai.azure.com/models`: an absolute https URL with a host and no query or fragment. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
	{Name: "DISPATCH_AZURE_EMBED_DEPLOYMENT", Default: "`embed-v-4-0`", Required: "no",
		Description: "Name of the Cohere Embed v4 deployment the endpoint serves, sent as each request's model."},
	{Name: "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", Required: "when `DISPATCH_EMBEDDER` is `azure`",
		Description: "The deployment's tokens-per-minute quota, a positive integer; background embedding takes two thirds of it, leaving the rest to search queries."},
	{Name: "DISPATCH_AZURE_EMBED_KEY", File: true, Required: "when `DISPATCH_EMBEDDER` is `azure` and the keyless sign-in is unset",
		Description: "The deployment's API key, the key form of credential; refused alongside the keyless sign-in (`DISPATCH_AZURE_TENANT_ID`, `DISPATCH_AZURE_CLIENT_ID`, `DISPATCH_AZURE_FEDERATED_TOKEN_FILE`)."},
	{Name: "DISPATCH_AZURE_TENANT_ID", Required: "when `DISPATCH_EMBEDDER` or `DISPATCH_ANSWERER` is `azure`, except with `DISPATCH_AZURE_EMBED_KEY` set for the embedder alone, and when `DISPATCH_REWRITE_DEFINE_MODEL_KIND` is `azure` or `DISPATCH_TEST_MODELS` names an `azure` model, with `DISPATCH_TEST_MODEL_URL` unset",
		Description: "Microsoft Entra tenant of the identity Dispatch signs in to Azure as, the keyless form of credential: it, `DISPATCH_AZURE_CLIENT_ID` and `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` are set together or not at all. Its readers share the three: the embedder and the answerer, each when it is `azure`, Rewrite and Define's model group when its kind is `azure`, and a test process's `azure` test models (`DISPATCH_TEST_MODELS`). A deployment that embeds on Bedrock and answers on Azure sets them for the answerer, and one with neither on Azure sets them for an `azure` model group; with no reader of them set, they are refused."},
	{Name: "DISPATCH_AZURE_CLIENT_ID", Required: "when `DISPATCH_EMBEDDER` or `DISPATCH_ANSWERER` is `azure`, except with `DISPATCH_AZURE_EMBED_KEY` set for the embedder alone, and when `DISPATCH_REWRITE_DEFINE_MODEL_KIND` is `azure` or `DISPATCH_TEST_MODELS` names an `azure` model, with `DISPATCH_TEST_MODEL_URL` unset",
		Description: "Client ID of that identity, whose federated credential trusts the token `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` holds."},
	{Name: "DISPATCH_AZURE_FEDERATED_TOKEN_FILE", Required: "when `DISPATCH_EMBEDDER` or `DISPATCH_ANSWERER` is `azure`, except with `DISPATCH_AZURE_EMBED_KEY` set for the embedder alone, and when `DISPATCH_REWRITE_DEFINE_MODEL_KIND` is `azure` or `DISPATCH_TEST_MODELS` names an `azure` model, with `DISPATCH_TEST_MODEL_URL` unset",
		Description: "Path of the federated token (a Kubernetes projected service-account token) Dispatch exchanges with Entra for an Azure access token; re-read on every exchange, since the token rotates."},
	{Name: "DISPATCH_ANSWERER", Required: "no",
		Description: "Where Dispatch's server generates text: `azure` (a chat deployment of an Azure AI Foundry resource, configured by the `DISPATCH_AZURE_CHAT_*` settings and the shared Azure sign-in) or `endpoint` (any OpenAI-shaped chat completions service, configured by the `DISPATCH_CHAT_*` settings). Unset, no model is configured and the server starts and says so; each group is refused by the place that does not read it."},
	{Name: "DISPATCH_AZURE_CHAT_ENDPOINT", Required: "when `DISPATCH_ANSWERER` is `azure`",
		Description: "The base URL `/chat/completions` is appended to, such as `https://<resource>.services.ai.azure.com/models`: an absolute https URL with a host and no query or fragment. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
	{Name: "DISPATCH_AZURE_CHAT_DEPLOYMENT", Required: "when `DISPATCH_ANSWERER` is `azure`",
		Description: "Name of the chat deployment the endpoint serves, sent as each request's model."},
	{Name: "DISPATCH_AZURE_CHAT_API_VERSION", Required: "no",
		Description: "The `api-version` query value each request carries, such as `2024-05-01-preview`; unset, a request sends no `api-version`, which is what the Azure OpenAI endpoint takes."},
	{Name: "DISPATCH_AZURE_CHAT_SCOPE", Default: "`" + embed.DefaultEntraScope + "`, the scope the embedder asks for", Required: "no",
		Description: "The token scope the federated sign-in asks for. It is configuration because one Azure AI Foundry resource serves two inference families: the models inference endpoint (`https://<resource>.services.ai.azure.com/models`, an `api-version`, scope `https://cognitiveservices.azure.com/.default`) and the Azure OpenAI endpoint (`https://<resource>.services.ai.azure.com/openai/v1`, no `api-version`, scope `https://ai.azure.com/.default`), and which of the two a deployment serves is named by that deployment rather than here."},
	{Name: "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", Required: "when `DISPATCH_ANSWERER` is `azure`",
		Description: "The deployment's tokens-per-minute quota, a positive integer, which paces the answerer's calls. Every caller of that deployment in the process, a model group among them, shares one limiter, paced at this quota where `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` names none for the deployment. It is also the ceiling on the answerer's own share. Each answerer call reserves its request's estimated tokens before it is sent, at four characters a token and with no reply bound, and every call sends the rules' system prompt and the search tool, so a quota not more than that least, " + strconv.Itoa(answererLeastCharge) + " tokens, could serve no answer and refuses startup. A model group calls that deployment when its `_KIND` is `azure`, its `_ENDPOINT` has the host of `DISPATCH_AZURE_CHAT_ENDPOINT` and its `_DEPLOYMENT` is `DISPATCH_AZURE_CHAT_DEPLOYMENT`. Where this quota paces such a group, a quota not more than the least a call of the group is charged, its reply bound and its shortest system prompt (the group's `_TOKENS_PER_MINUTE` states it), could serve none of them and refuses startup."},
	{Name: "DISPATCH_CHAT_ENDPOINT", Required: "when `DISPATCH_ANSWERER` is `endpoint`",
		Description: "The base URL `/chat/completions` is appended to: an absolute https URL with a host and no query or fragment. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
	{Name: "DISPATCH_CHAT_TOKEN_FILE", Required: "when `DISPATCH_ANSWERER` is `endpoint`",
		Description: "Path of the file holding the bearer token every call to that endpoint presents, re-read on each call, as `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` is, so a rotation needs no restart. It names a file rather than being the `_FILE` form of a value: there is no `DISPATCH_CHAT_TOKEN`."},
	{Name: "DISPATCH_CHAT_MODEL", Required: "when `DISPATCH_ANSWERER` is `endpoint`",
		Description: "The model each request names."},
	{Name: "DISPATCH_REVIEWER_RULES", Default: "`" + strings.Join(ruleSetNames(reviewer.DefaultRules...), ",") + "`", Required: "no",
		Description: "A comma list of the rule sets Rewrite and Define apply: `noslop` (ce-noslop's tests and patterns, as Dispatch's copy of the plain-words rules holds them), `phrases` (the six phrase shapes of those rules), `reader_words` (the words the reader asked about before) and `ask_parts` (an ask's parts: the decision, why it is needed now, the facts, a recommendation, what each option causes). A name not in that list refuses startup."},
	{Name: "DISPATCH_REWRITE_DEFINE_MODEL_KIND", Required: "when another `DISPATCH_REWRITE_DEFINE_MODEL_*` setting is set; with none of them set Rewrite and Define are off",
		Description: "The kind of Rewrite and Define's model group: `azure`, a chat deployment of an Azure AI Foundry resource, reached with the shared Azure sign-in; or `anthropic`, an Anthropic Messages service such as the operator's model gateway, reached with the key `DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE` names. Any other value refuses startup. Rewrite and Define are on whenever the group is set, since a person chooses to use them; with none of its settings set, a Rewrite answers 503 `REWRITE_NO_MODEL` and a Define 503 `DEFINE_NO_MODEL`. The group is set whole or not at all: a group set in part refuses startup, naming each setting it is missing."},
	{Name: "DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT", Required: "when another `DISPATCH_REWRITE_DEFINE_MODEL_*` setting is set and `DISPATCH_TEST_MODEL_URL` is unset",
		Description: "The base URL the kind's route is appended to, with no query or fragment: for `azure`, `/chat/completions`, to an absolute https URL with a host; for `anthropic`, `/v1/messages`, to an absolute https URL with a host, or an http one to a host inside the cluster (localhost, a loopback address, or a Service name ending `.svc` or `.cluster.local`), since the model gateway serves plain HTTP inside the cluster and each call carries the group's key; http to any other host refuses startup. Refused beside `DISPATCH_TEST_MODEL_URL`."},
	{Name: "DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT", Required: "when another `DISPATCH_REWRITE_DEFINE_MODEL_*` setting is set",
		Description: "The name of the `azure` chat deployment, or the id of the `anthropic` model, which each request of Rewrite and Define names as its model."},
	{Name: "DISPATCH_REWRITE_DEFINE_MODEL_API_VERSION", Required: "no",
		Description: "The `api-version` query value each `azure` request of Rewrite and Define carries; unset, a request sends none. Refused with `anthropic`."},
	{Name: "DISPATCH_REWRITE_DEFINE_MODEL_SCOPE", Default: "`" + embed.DefaultEntraScope + "`, the scope the embedder asks for", Required: "no",
		Description: "The token scope the federated sign-in of an `azure` group asks for, as `DISPATCH_AZURE_CHAT_SCOPE` is the answerer's. Refused with `anthropic`, and beside `DISPATCH_TEST_MODEL_URL`."},
	{Name: "DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE", Required: "when `DISPATCH_REWRITE_DEFINE_MODEL_KIND` is `anthropic` and `DISPATCH_TEST_MODEL_URL` is unset",
		Description: "Path of the file holding the key every `anthropic` call of Rewrite and Define presents, read on each call, so a rotation needs no restart. It names a file rather than being the `_FILE` form of a value. Refused with `azure`, which signs in with the shared Azure sign-in, and beside `DISPATCH_TEST_MODEL_URL`."},
	{Name: "DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE", Required: "when another `DISPATCH_REWRITE_DEFINE_MODEL_*` setting is set",
		Description: "Rewrite and Define's ceiling on their share of their deployment's quota, a positive integer of tokens a minute. Each call reserves its whole reply bound, " + rewriteDefineReplyBound + " tokens, and its prompt's estimated tokens, the system prompt and the text, at four characters a token, before it is sent. The group sends rewrites and definitions: a ceiling not more than the least one of them is charged, the reply bound and the shortest system prompt of those calls under `DISPATCH_REVIEWER_RULES` (" + rewriteDefineLeastCharge + " tokens under the default rule sets), could serve no call and refuses startup. Set well more, since each call also carries its text: the group serves at most about ceiling / (" + rewriteDefineReplyBound + " + prompt) calls a minute. Every caller of one deployment in the process shares one limiter, paced at the deployment's quota in `DISPATCH_MODEL_DEPLOYMENT_QUOTAS`, else at `DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE` where the deployment is the answerer's, else at the largest ceiling any caller sets for it. The deployment is the answerer's when the group's kind is `azure`, its endpoint has the host of `DISPATCH_AZURE_CHAT_ENDPOINT` and its deployment is `DISPATCH_AZURE_CHAT_DEPLOYMENT`. The quota that paces the group's deployment, the one `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` names or else the answerer's, is held to the ceiling's floor: not more than it refuses startup."},
	{Name: "DISPATCH_MODEL_DEPLOYMENT_QUOTAS", Default: "each deployment is paced at the answerer's quota or at its callers' largest ceiling", Required: "no",
		Description: "Each model deployment's tokens-per-minute quota, as a comma list of `name=tokens_per_minute`, each name an Azure deployment's name or an Anthropic model's id: every caller of that deployment in the process, the answerer, Rewrite and Define's model group and each test model, shares one limiter paced at it. A deployment it names no quota for is paced at `DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE` where it is the answerer's deployment, else at the largest `_TOKENS_PER_MINUTE` any caller sets for it, so the caller with that ceiling can take the whole rate. Each call reserves its whole reply bound and its prompt's estimated tokens before it is sent, so a deployment's callers together make at most about quota / (bound + prompt) calls a minute. A quota not more than the least a call of Rewrite and Define's group, or of a test model, whose deployment it names is charged, the reply bound and the shortest system prompt of the rewrites and definitions, " + rewriteDefineLeastCharge + " tokens under the default rule sets (a reply bound of " + rewriteDefineReplyBound + "), could serve no call of theirs and refuses startup, and so does the answerer's quota where that paces their deployment; set well more, since each call also carries its text. A quota for the answerer's deployment (`DISPATCH_AZURE_CHAT_DEPLOYMENT`, or `DISPATCH_CHAT_MODEL` for the endpoint form) not more than the least an answerer call is charged, the rules' system prompt and the search tool with no reply bound, " + strconv.Itoa(answererLeastCharge) + " tokens, could serve no answer and refuses startup too. A quota for a deployment that no set group, no test model and not the answerer names is not held to a bound. An entry that is not a name, `=` and a positive integer, or a name given twice, refuses startup."},
	{Name: "DISPATCH_WEB_DIST", Default: "the `packages/dispatch/web/dist` directory found from the binary's location", Required: "no",
		Description: "Directory of the built dashboard the server serves."},
	{Name: "DISPATCH_RUM_APPLICATION_ID", Required: "when enabling browser RUM",
		Description: "Application ID for Datadog Browser RUM. Set all four `DISPATCH_RUM_*` settings to enable RUM. Dispatch warns at startup and disables RUM if the set is incomplete or the site is unsupported. Leave all four settings and the test override empty to disable RUM without a warning."},
	{Name: "DISPATCH_RUM_CLIENT_TOKEN", Required: "when enabling browser RUM",
		Description: "Browser client token for the RUM application, served only in the dashboard shell. Do not use a Datadog API or application key here."},
	{Name: "DISPATCH_RUM_SITE", Required: "when enabling browser RUM",
		Description: "Supported Datadog site that hosts the RUM application. Dispatch uses this site to choose the fixed intake origin."},
	{Name: "DISPATCH_RUM_ENV", Required: "when enabling browser RUM",
		Description: "Datadog environment name the dashboard reports."},
	{Name: "DISPATCH_API_V1_END", Default: "`/api/v1` has no end", Required: "no",
		Description: "The instant `/api/v1` ends, an RFC 3339 time with its offset such as `2027-01-01T00:00:00Z`, which the `gcp:Dispatch` component's `apiV1End` input sets: while it is ahead an `/api/v1` answer carries a `Sunset` header naming it, and once it has passed a path under `/api/v1` answers `410 API_V1_ENDED`, pointing to `GET /api/v2`. The clock is read on each request, so the end needs no restart. A value that is not an RFC 3339 time refuses startup; empty is unset."},
	{Name: "DISPATCH_DEV_SIGNIN", Required: "no",
		Description: "Set to `1` on a loopback-only local server to sign anyone in by email at `/auth/_dev/signin` without the sign-in issuer; refused alongside any `DISPATCH_SIGNIN_*` setting, `DISPATCH_SIGNIN_DOMAIN` included."},
	{Name: "DISPATCH_DEV_SIGNIN_SHARED_KEY", Default: "a key generated for each process", Required: "no",
		Description: "With `DISPATCH_DEV_SIGNIN=1`, a secret every process of one local harness is given, so a session cookie one of them mints is accepted by the others; each signs with HMAC-SHA256 of it under a dev-only label, never with the value itself, so no value placed here signs a cookie a production server accepts. Refused without `DISPATCH_DEV_SIGNIN=1`."},
	{Name: "DISPATCH_DEV_EMBEDDER", Required: "no",
		Description: "Set to `1` on a local harness to embed meaning search's text by hashing its words, in the process and calling no model service, so searching by meaning works with no AWS or Azure account. Its vectors say only how many words two texts share, and the identity it records (`dev:…`) keeps them apart from a model's. Refused without `DISPATCH_DEV_SIGNIN=1`, and refused alongside `DISPATCH_EMBEDDER` and the `DISPATCH_AZURE_*` settings."},
	{Name: "DISPATCH_TEST_HOOKS", Required: "no",
		Description: "Set to `1` to mount the end-to-end tests' hook routes; never in a real deployment."},
	{Name: "DISPATCH_TEST_RUM_INTAKE_ORIGIN", Required: "no",
		Description: "Loopback HTTP origin of a local test's RUM capture. Do not include credentials, a path other than `/`, a query or a fragment. Dispatch accepts this setting only with a loopback listener and either trusted-header identity or fenced dev sign-in. A valid override applies only when all four RUM settings are present and the site is supported. The browser never receives the override."},
	{Name: "DISPATCH_TEST_SETTLE_DELAY", Default: "`2s`", Required: "no",
		Description: "Document settlement delay for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_MARK_WAIT", Default: "`1s`", Required: "no",
		Description: "How long a mark a browser says it wrote is waited for before the server answers that the document does not hold it, for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_UNRECORDED_MARK_TTL", Default: "`1m0s`", Required: "no",
		Description: "How long a mark no comment, ask or suggestion records is kept before the settlement sweep expires it, for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_ROUTE_ROSTER_TTL", Default: "`5s`", Required: "no",
		Description: "How long a test process's stored listener answer serves issue reads' `route_status` and `GET /api/v1/agents`; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW", Default: "`12s`", Required: "no",
		Description: "How long a test process's sender keeps trying a listener that is being replaced before a send to a session that is gone settles failed; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_HORIZON_STALL_AFTER", Default: "`5s`", Required: "no",
		Description: "How long a test process's pending event-horizon observation waits before the process logs its stall warning, in place of the five seconds a deployment waits; a positive Go duration, for an end-to-end test whose own wait keys on that warning. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_HORIZON_WARN_EVERY", Default: "`30s`", Required: "no",
		Description: "How often a test process repeats each of its three event-horizon warnings (the stall warning while the stall stands, the failed-observation warning and the failed-persist warning), in place of the thirty seconds a deployment repeats them at; a positive Go duration, for an end-to-end test whose own wait keys on the stall warning. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_EDIT_NOTICE_QUIET", Default: "`30s`", Required: "no",
		Description: "How long a document stays quiet after a person's last settled version before its `artifact.human_edited` notice goes, for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_ROSTER_UNCACHED", Required: "no",
		Description: "Set to `1` so every read of the listener's session list (an issue's `route_status`, `GET /api/v1/agents`) asks the listener rather than Dispatch's five-second copy, for an end-to-end test process whose fake listener changes between reads. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_EMBEDDER_OFF", Required: "no",
		Description: "Set to `1` so the server builds no embedder whatever `DISPATCH_EMBEDDER` and the AWS SDK's own variables would have built: meaning search answers keyword-only and says so, and the embedding queue does nothing, for an end-to-end test process whose AWS variables address a file store rather than a model service. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_CREATE_STAGED", Required: "no",
		Description: "Set to `1` so a test process creates each element its manifest stages for the next version. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_RECONCILE_AT_START", Required: "no",
		Description: "Set to `1` so a test process runs the delivery reconcile's first pass as it starts, rather than at a random moment within its first 5 minutes, for an end-to-end test that must see a pass inside its window. Set only with `DISPATCH_TEST_HOOKS=1`."},
	// kept for one release: decisions-step
	{Name: "DISPATCH_TEST_HOLD_DECISIONS_STEP", Required: "no",
		Description: "Set to `1` so a test process runs no phase of the decisions step - the backfill of the asks and ask followers the release before wrote, and the catch-up of what a process of another build writes - at boot or on its tick, so a test driver's own command (`envoy-dispatch backfill-graph-store`) makes the first move. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START", Required: "no",
		Description: "Set to `1` so a test process runs the architecture import's first pass as it starts, rather than at a random moment within its first 5 minutes, for an end-to-end test that must see a pass inside its window. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_CI_RECONCILE_AT_START", Required: "no",
		Description: "Set to `1` so a test process makes its first CI reconcile tick at startup rather than waiting the five minutes a deployment waits. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_CI_RECONCILE_INTERVAL", Default: "`5m`", Required: "no",
		Description: "How often a test process's CI reconcile pass runs, in place of the five minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_REDELIVERY_INTERVAL", Default: "`2m`", Required: "no",
		Description: "How often a test process's webhook redelivery sweep runs, in place of the two minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", Default: "`5m`", Required: "no",
		Description: "How often a test process's delivery reconcile pass runs, in place of the five minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL", Default: "`1m`", Required: "no",
		Description: "How often a test process's maintenance sweep runs - the Idempotency-Keys and spent DPoP proofs past their windows, and the deliveries a process that died left owed - in place of the minute a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_PROCESS_HEARTBEAT", Default: "`5s`", Required: "no",
		Description: "How often a test process stamps its row in the registry of live server processes, in place of the five seconds a deployment runs it at; the live window a heartbeat is judged by stays three of it, so no run can set a window shorter than its own heartbeat, and a process refused at boot waits that window and one heartbeat for its refuser to lapse. A positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT", Required: "no",
		Description: "How long a test process's fill of the search coverage counts may run before it is a failed fill, in place of the bound a deployment runs it under; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_COVERAGE_FILL_BACKOFF", Default: "`10s`", Required: "no",
		Description: "The first bound of a test process's wait after a failed fill or recount of the search coverage counts, in place of the ten seconds a deployment draws its first retry within; each later bound still doubles, up to ten minutes, and each wait is still a random moment inside its bound. A positive Go duration of at most `10s`, so a test shortens the wait and never lengthens it, for an end-to-end test that waits out a failed fill. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT", Default: "`10s`", Required: "no",
		Description: "The statement_timeout of a test process's `GET /api/v1/search/coverage` read, in place of the 10 seconds a deployment holds it to; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_COVERAGE_FILL_FAILURES", Required: "no",
		Description: "How many of a test process's fills of the search coverage counts fail before their first statement, each logged and tried again as a failed fill is; a whole number of 1 or more, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", Default: "`5s`", Required: "no",
		Description: "The lock timeout of each read a test process booted with `DISPATCH_SEARCH_FILL=off` makes of the tables the keyword fill writes, in place of the five seconds a deployment waits; the statement timeout stays one second past it and the client's deadline four seconds past that, unless `DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT` sets the deadline, so a lock wait still ends with Postgres's lock timeout and a read that runs on with its statement timeout. A Go duration of at least `1ms`, since the reads send it to Postgres in whole milliseconds and Postgres reads `0ms` as no lock timeout, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", Default: "`10s`, four seconds past the statement timeout", Required: "no",
		Description: "How long a test process booted with `DISPATCH_SEARCH_FILL=off` waits on its own deadline for each read of whether a table the keyword fill writes holds a row, in place of the four seconds past the statement timeout a deployment waits (ten seconds in all at a deployment's lock timeout); Postgres's own lock timeout (`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT`) and statement timeout still end the read at the server. A Go duration longer than the statement timeout, for an end-to-end test that stages it past its run so that only Postgres ends the read, and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY", Default: "`10s`", Required: "no",
		Description: "How often a test process's keyword fill, standing by, tries for the fill's hold with no wake, in place of the ten seconds a deployment waits; a positive Go duration of at most `10s`, so a test shortens the retry and never lengthens it, for an end-to-end test that watches a process over several retries. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_HTTP_DRAIN", Default: "`11s`", Required: "no",
		Description: "How long a test process's shutdown waits for the requests in flight before its document service settles the documents owed with requests still running, in place of the eleven seconds a deployment waits; a positive Go duration of at most `11s`, so the document service's budget after it still ends at least five seconds inside the thirty-second stop grace, for an end-to-end test whose request holds the drain. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_MODEL_URL", Required: "no",
		Description: "The base URL of a stand-in model, for an end-to-end test process: an absolute http or https URL with a host and no query or fragment, answering Anthropic Messages (`/v1/messages`) and OpenAI Chat Completions (`/chat/completions`). Every model group's calls go to it with no credential, each still naming its group's `_DEPLOYMENT` as its model, and so do the test models' (`DISPATCH_TEST_MODELS`), each naming its own id; a group beside it takes its `_KIND`, `_DEPLOYMENT`, `_TOKENS_PER_MINUTE` and, for `azure`, `_API_VERSION`, refuses its `_ENDPOINT`, `_KEY_FILE` and `_SCOPE`, and needs no Azure sign-in. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_MODELS", Required: "no",
		Description: "The models a test request may name in its `Dispatch-Test-Model` header, for a test process that scores candidate models: a comma list of `name=kind`, each name once, kind `azure` or `anthropic`. A name is a model's id, or `<id>:<effort>`, which asks that model for that reasoning effort: `off`, `minimal`, `low`, `medium` or `high`; any other effort refuses startup. A name of the id alone asks for its kind's own, as a model group does: no thinking on `anthropic`, no reasoning effort at all on `azure`. A person's Rewrite of an ask and a person's Define that name one call it in place of Rewrite and Define's model group; the name's id is the deployment each request names. A request that names a model this list does not hold, or any test model on a server without `DISPATCH_TEST_HOOKS=1`, is refused 400 `TEST_MODEL_REFUSED`. The models of each kind are called as that kind's `DISPATCH_TEST_MODELS_<KIND>_*` settings say. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_MODELS_AZURE_ENDPOINT", Required: "when `DISPATCH_TEST_MODELS` names an `azure` model and `DISPATCH_TEST_MODEL_URL` is unset",
		Description: "The base URL `/chat/completions` is appended to for each `azure` test model, an absolute https URL with a host and no query or fragment; the models sign in with the shared Azure sign-in. Refused beside `DISPATCH_TEST_MODEL_URL`, whose stand-in every test model then calls."},
	{Name: "DISPATCH_TEST_MODELS_AZURE_API_VERSION", Required: "no",
		Description: "The `api-version` query value of each `azure` test model's requests; unset, a request sends none."},
	{Name: "DISPATCH_TEST_MODELS_AZURE_SCOPE", Default: "`" + embed.DefaultEntraScope + "`, the scope the embedder asks for", Required: "no",
		Description: "The token scope the `azure` test models' sign-in asks for. Refused beside `DISPATCH_TEST_MODEL_URL`."},
	{Name: "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE", Required: "when `DISPATCH_TEST_MODELS` names an `azure` model",
		Description: "Each `azure` test model's ceiling on its share of its deployment's quota, a positive integer, as a model group's `_TOKENS_PER_MINUTE` is. The test models serve Rewrite and Define's rewrites and definitions, so a ceiling not more than the least any of those calls is charged (" + testModelsLeastCharge + " tokens under the default rule sets) refuses startup, and so does a quota not more than it that paces a test model's deployment: the one `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` names for the test model, or else the answerer's where the test model is the answerer's deployment."},
	{Name: "DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT", Required: "when `DISPATCH_TEST_MODELS` names an `anthropic` model and `DISPATCH_TEST_MODEL_URL` is unset",
		Description: "The base URL `/v1/messages` is appended to for each `anthropic` test model, such as the model gateway's: an absolute https URL with a host and no query or fragment, or an http one to a host inside the cluster, as `DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT` says. Refused beside `DISPATCH_TEST_MODEL_URL`, whose stand-in every test model then calls."},
	{Name: "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE", Required: "when `DISPATCH_TEST_MODELS` names an `anthropic` model and `DISPATCH_TEST_MODEL_URL` is unset",
		Description: "The file holding the key the `anthropic` test models present, read on each call. Refused beside `DISPATCH_TEST_MODEL_URL`."},
	{Name: "DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE", Required: "when `DISPATCH_TEST_MODELS` names an `anthropic` model",
		Description: "Each `anthropic` test model's ceiling on its share of its deployment's quota, a positive integer, as a model group's `_TOKENS_PER_MINUTE` is, with the floor `DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE` says for the `azure` test models."},
	{Name: "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT", Default: "`2s`", Required: "no",
		Description: "How long each health probe a test process's shutdown runs to learn whether its database has stopped answering may take, in place of the two seconds a deployment's probe takes at most, with an eighth of it between two probes (a deployment's 250 ms at `2s`); a positive Go duration of at most `2s`, the store's own bound on a health probe, which bounds every probe whatever the value, so a longer one is refused at boot; for an end-to-end test whose database stops answering at shutdown, which waits three failed probes out before the process exits. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", Default: "`5s`", Required: "no",
		Description: "How long a test process's keyword fill may take to release its hold as the process stops, in place of the five seconds (the hold's renewal interval) a deployment allows; a positive Go duration of at most `5s`, the renewal interval, which bounds every release whatever the value, so a longer one is refused at boot; for an end-to-end test whose database stops answering at shutdown, which waits the release out. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_RATE_READING_BEFORE_RESET", Default: "`45s`", Required: "no",
		Description: "How long before a counter's reset a test process's GitHub rate reading takes its before-reset pass, in place of the forty-five seconds a deployment leads by; a positive Go duration of at most `60s`, the last minute before a reset, since a pass due earlier than that marks no reset tried and the process would read GitHub again at once, for an end-to-end test that waits for the before-reset reading. Set only with `DISPATCH_TEST_HOOKS=1`."},
	{Name: "DISPATCH_TEST_OIDC_DISCOVERY_RETRY", Default: "`1s` first wait, `5s` spacing", Required: "no",
		Description: "The first background wait and the minimum time between failed OIDC discovery attempts for both issuers, in place of a deployment's one-second wait and five-second spacing; a positive Go duration of at most `1s`, so an end-to-end test can watch discovery recover without lengthening either wait. Set only with `DISPATCH_TEST_HOOKS=1`."},
}

// removedSettings are the variables a release stopped reading, each with what replaced it. None is
// a setting: a deployment that still sets one carries configuration the server would silently
// ignore, so resolveBootConfig refuses to start naming it. readSettings reads them with the rows,
// so that refusal too reads the environment through the table.
var removedSettings = []struct{ Name, Replacement string }{
	{"DISPATCH_ALLOWED_LOGINS", "people sign in; DISPATCH_SIGNIN_GROUP or DISPATCH_SIGNIN_DOMAIN names who may"},
	{"DISPATCH_APP_CLIENT_SECRET", "nobody signs in through the GitHub App; its JWT needs only DISPATCH_APP_CLIENT_ID and DISPATCH_APP_PEM_B64"},
	{"COHERE_API_KEY", "meaning search (LEGION-549) calls Cohere Embed v4 through AWS Bedrock (the AWS SDK's default credential chain) or Azure AI Foundry (the DISPATCH_AZURE_EMBED_* settings and the shared Azure sign-in), chosen by DISPATCH_EMBEDDER, never with a Cohere API key"},
	{"DISPATCH_AGENT_SECRETS_TOKEN", noSharedBrokerBearer},
	{"DISPATCH_AGENT_SECRETS_TOKEN_FILE", noSharedBrokerBearer},
	{"DISPATCH_ASSET_STORE_BUCKET", "every server process now keeps its build's dashboard assets in Dispatch's database"},
	{"DISPATCH_REPO_PROJECTS", "a project's default repository: `PUT /api/v1/projects/{key}/default-repository`, or Settings → Projects"},
	{"DISPATCH_DEFAULT_PROJECT", "an import names its project in the create's `project`"},
}

// noSharedBrokerBearer is why the secrets broker's shared bearer and its file are gone: the
// broker (BROKER_UI_TOKEN removed with it) now identifies Dispatch by Dispatch's own projected
// Kubernetes ServiceAccount token, which DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE names.
const noSharedBrokerBearer = "the secrets broker takes Dispatch's own projected Kubernetes service-account token, not a shared bearer: name the file holding it in DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE and list that account in the broker's BROKER_API_ACCOUNTS"

// refuseRemovedSettings names the first removed setting env still sets, and what replaced it.
// resolveBootConfig runs it before it reads anything else.
func refuseRemovedSettings(env settingValues) error {
	for _, removed := range removedSettings {
		if env.get(removed.Name) != "" {
			return fmt.Errorf("%s is no longer read and must be unset: %s", removed.Name, removed.Replacement)
		}
	}
	return nil
}

// fileVariable is the _FILE form of a setting that has one.
func (s setting) fileVariable() string {
	return s.Name + "_FILE"
}

// settingValues is the environment as the table read it: each row's variable, the _FILE form of a
// row that has one, and each removed setting, with whether it was set.
type settingValues map[string]settingValue

type settingValue struct {
	value string
	set   bool
}

// readSettings looks up every variable the table lists, and every removed setting, once.
func readSettings(lookup func(string) (string, bool)) settingValues {
	values := make(settingValues, len(settings)+len(removedSettings))
	read := func(name string) {
		value, set := lookup(name)
		values[name] = settingValue{value: value, set: set}
	}
	for _, row := range settings {
		read(row.Name)
		if row.File {
			read(row.fileVariable())
		}
	}
	for _, removed := range removedSettings {
		read(removed.Name)
	}
	return values
}

// processSettings reads the table from the process environment. It is the one place Dispatch's own
// code reads its environment.
func processSettings() settingValues {
	return readSettings(os.LookupEnv)
}

// lookup answers as os.LookupEnv does, for a variable the table lists or a removed setting. Any
// other name panics: a reader of a variable missing from the table is a bug the settings tests
// catch, never a value.
func (values settingValues) lookup(name string) (string, bool) {
	value, ok := values[name]
	if !ok {
		panic(fmt.Sprintf("envoy-dispatch reads %s, which its settings table (cmd/dispatch/settings.go) does not list", name))
	}
	return value.value, value.set
}

// get answers as os.Getenv does, for a variable the table lists.
func (values settingValues) get(name string) string {
	value, _ := values.lookup(name)
	return value
}

// fileSetting resolves a File row's value: the trimmed contents of the file name+"_FILE" names,
// ahead of name's own trimmed value. A set but unreadable or blank file is an error naming both
// variables and why (fileerr.Class), never the path, which can be a credential pasted where it
// goes, and never a silent fallback to the bare variable.
func fileSetting(env settingValues, name string) (string, error) {
	fileVariable := name + "_FILE"
	if path := strings.TrimSpace(env.get(fileVariable)); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("%s names a file that cannot be read (%s), and %s is not read in its place", fileVariable, fileerr.Class(err), name)
		}
		value := strings.TrimSpace(string(data))
		if value == "" {
			return "", fmt.Errorf("%s names a file that is empty, and %s is not read in its place", fileVariable, name)
		}
		return value, nil
	}
	return strings.TrimSpace(env.get(name)), nil
}

// settingEntry is a row as `envoy-dispatch settings` prints it. Default and File are null when the
// row has none.
type settingEntry struct {
	Name        string  `json:"name"`
	File        *string `json:"file"`
	Default     *string `json:"default"`
	Required    string  `json:"required"`
	Description string  `json:"description"`
}

// writeSettings writes the table as `envoy-dispatch settings` prints it: {"settings": [...]}, in
// table order.
func writeSettings(w io.Writer) error {
	entries := make([]settingEntry, len(settings))
	for index, row := range settings {
		entry := settingEntry{Name: row.Name, Required: row.Required, Description: row.Description}
		if row.File {
			file := row.fileVariable()
			entry.File = &file
		}
		if row.Default != "" {
			value := row.Default
			entry.Default = &value
		}
		entries[index] = entry
	}
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(map[string]any{"settings": entries})
}

// mergeWindowRepos is DISPATCH_MERGE_WINDOW_REPOS as the boot takes it: each `owner/name`
// lowercased, once, in the order given, and none when the value is empty. A name
// the conflict worker refuses, or a list beside DISPATCH_NATS_DISABLED=1, refuses the start:
// the window's facts come through NATS.
func mergeWindowRepos(env settingValues, natsDisabled bool) ([]string, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_MERGE_WINDOW_REPOS"))
	if raw == "" {
		return nil, nil
	}
	if natsDisabled {
		return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_REPOS requires NATS; unset DISPATCH_NATS_DISABLED")
	}
	var repos []string
	seen := map[string]bool{}
	for _, value := range strings.Split(raw, ",") {
		entry := strings.TrimSpace(value)
		value = strings.ToLower(entry)
		if err := conflicts.CheckRepo(value); err != nil {
			return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_REPOS: repository %q: %w", entry, err)
		}
		if !seen[value] {
			repos = append(repos, value)
			seen[value] = true
		}
	}
	return repos, nil
}

// mergeWindowQueueCaps is DISPATCH_MERGE_WINDOW_QUEUE_CAPS as the boot takes it, each repository
// one of repos, DISPATCH_MERGE_WINDOW_REPOS as mergeWindowRepos takes it
// (mergewindow.ParseQueueCaps): unset, no repository has a cap, and a refused entry refuses the
// start, naming the setting.
func mergeWindowQueueCaps(env settingValues, repos []string) (mergewindow.QueueCaps, error) {
	caps, err := mergewindow.ParseQueueCaps(env.get("DISPATCH_MERGE_WINDOW_QUEUE_CAPS"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_QUEUE_CAPS: %w", err)
	}
	return caps, nil
}

// mergeWindowWorkerURL is DISPATCH_MERGE_WINDOW_WORKER_URL as the boot takes it, with no trailing
// slash: required when repos names a repository, since the window's verdicts need the worker's
// answers, and an absolute http(s) URL naming no credential whenever it is set.
func mergeWindowWorkerURL(env settingValues, repos []string) (string, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_MERGE_WINDOW_WORKER_URL"))
	if raw == "" {
		if len(repos) > 0 {
			return "", fmt.Errorf("DISPATCH_MERGE_WINDOW_WORKER_URL is required beside DISPATCH_MERGE_WINDOW_REPOS: the merge window asks its conflict worker")
		}
		return "", nil
	}
	return httpURLSetting("DISPATCH_MERGE_WINDOW_WORKER_URL", "the merge window's conflict worker", raw)
}

// httpURLSetting checks the shape of an absolute HTTP(S) URL with no credential.
func httpURLSetting(setting, what, raw string) (string, error) {
	if err := credentialURLRefusal(setting, what, raw); err != nil {
		return "", err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("%s=%q (expected an absolute http(s) URL)", setting, redact.URL(raw))
	}
	return strings.TrimSuffix(raw, "/"), nil
}
