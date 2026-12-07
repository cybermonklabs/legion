package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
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
// text with, the dashboard, the end of /api/v1, and local and test runs.
var settings = []setting{
	{Name: "DATABASE_URL", Required: "yes",
		Description: "Postgres connection string. The server migrates the database before serving; `backfill-block-ids`, `backfill-anchor-blocks`, `backfill-graph-store`, `rebuild-refs`, `redeliver-webhooks`, `census`, `versions`, `backfill-files`, `keyword-versions-restore`, `stored-order`, `delivery-audit`, `project-owner` and `merge-window-tail` read it too. A `pool_max_conns` parameter is refused, and so is a URL holding an `@` after its user name and password, by the variable's name alone: write each `@` in a password, a user name or a query value as `%40`, and a `/` in a password as `%2F`; a database name holding an `@` is refused however it is written." +
			" Dispatch fixes the shared pool size in code. See the operating limits at " +
			"https://cybermonklabs.github.io/legion/dispatch/reference/limits/."},
	{Name: "DISPATCH_FILE_STORE_BUCKET", Required: "no",
		Description: "Bucket uploaded files (images, attachments) are stored in, keyed by their SHA-256. `gs://<bucket>` is a Google Cloud Storage bucket, reached with Application Default Credentials (on GKE the pod's Workload Identity principal), which needs `storage.objects.create` and `storage.objects.get` on it and nothing more; any other value is an S3 bucket's name, and the AWS SDK finds its region and credentials itself (`AWS_*`, the shared config files, the task role). `backfill-files` reads it too and opens the same store. Unset, every upload's bytes stay in Postgres, as before the bucket existed." +
			" Both Dispatch and `backfill-files` use the same store selection. The store keeps one object per " +
			"SHA-256 at `files/sha256/<hash>`. Document Markdown stays in PostgreSQL. Outside GKE, use " +
			"Application Default Credentials, for example through `GOOGLE_APPLICATION_CREDENTIALS` or gcloud. " +
			"`roles/storage.objectCreator` and `roles/storage.objectViewer` supply the Cloud Storage permissions. " +
			"For Cloud Storage, Dispatch reads object metadata before upload. It skips an existing object. It " +
			"otherwise sends CRC32C and MD5 and uses `ifGenerationMatch=0`. If another writer creates the object " +
			"first, Dispatch treats it as already stored. Dispatch never overwrites or deletes the object. A " +
			"`gs://` value must name a bucket without a path. On Fargate, grant the task role `s3:GetObject` and " +
			"`s3:PutObject` on `files/*` and `s3:ListBucket` on the bucket. Without `s3:ListBucket`, S3 reports a " +
			"missing object as a permission error and Dispatch reports a store failure. The AWS SDK must resolve " +
			"a region before Dispatch serves. Set `gs://` only after every running image supports Cloud Storage. " +
			"An older image can interpret it as an S3 bucket name. Dispatch checks for refusals with pooled reads " +
			"before it writes the object. The object write precedes the version row and does not hold the " +
			"transaction's connection or lock. " +
			fmt.Sprintf("Dispatch allows up to %g seconds for the object write. ", files.WriteTimeout.Seconds()) +
			"If the object write fails or reaches its deadline, Dispatch returns `502 FILE_STORE_UNAVAILABLE` without writing a version. An upload retains a database copy " +
			"while a registered live process has no bucket. Before setting a bucket, deploy a build that " +
			"registers each process. An unregistered process does not count. The version route serves bytes from " +
			"the row when present, or from the bucket otherwise. " +
			fmt.Sprintf("Dispatch allows up to %g seconds to open the object. ", files.OpenTimeout.Seconds()) +
			"It sets headers and `Content-Length` after it opens the object. It streams the bytes at the client's pace and verifies their hash. An unavailable " +
			"store returns 502. A missing object returns `500 FILE_MISSING`. Restore that object from bucket " +
			"version history if available. A row with no bytes and no configured store returns 503. A stream " +
			"error or hash mismatch aborts the response. `/healthz` reports `files` as null without a bucket. " +
			fmt.Sprintf("With a bucket it reports whether the bucket answers its probe within %g seconds. ", files.HealthTimeout.Seconds()) +
			"S3 uses `HeadBucket`. Cloud Storage " +
			"reads metadata for a key uploads never write. A missing key on an existing Cloud Storage bucket is " +
			"healthy. A missing bucket or denied permission fails the probe. The file store does not decide " +
			"overall health. Use `envoy-dispatch backfill-files` to move earlier uploads to the bucket. Use " +
			"`--restore` to put their bytes back in PostgreSQL."},
	{Name: "DISPATCH_AGENT_TOKEN", Required: "yes",
		Description: "Shared bearer token an agent may authenticate with: one value, or several separated by whitespace while it rotates, the first the current one, all accepted. Personal tokens minted in Settings are the usual agent credential." +
			" To rotate the token, put the new value first and keep the old value second. Move each consumer to " +
			"the new value. Then remove the old value. The API compares the bearer with every configured value " +
			"using constant-time comparison. The document WebSocket does not accept bearer tokens. Dispatch " +
			"ignores whitespace at the ends of the value. At startup it rejects adjacent separators, including " +
			"CRLF, and repeated values. It gives the entry position, not the value. A match on an older value " +
			"logs `dispatch: request authenticated with a previous shared agent token` at WARN. The line gives " +
			"`entry` (the 1-based position of the configured value the bearer matched), `address`, `user_agent` " +
			"and `path`, not the token. `DISPATCH_TRUSTED_PROXY_RANGES` controls how Dispatch finds the caller address. " +
			fmt.Sprintf("Dispatch logs at most once per address and User-Agent every %g minutes. ", auth.PreviousTokenLogWindow.Minutes()) +
			fmt.Sprintf("It keeps at most the first %d bytes of the address, User-Agent and path. ", auth.PreviousTokenCallerBytes) +
			"A shared address and User-Agent cannot identify an individual caller. " +
			fmt.Sprintf("Dispatch remembers up to %d callers. ", auth.PreviousTokenCallers) +
			"When the caller table is full, Dispatch logs each request from an untracked caller."},
	{Name: "DISPATCH_IDENTITY", Default: "`cookie`", Required: "no",
		Description: "How a browser request names its person: `cookie` (a signed session cookie, issued by Google sign-in through a Cognito sign-in pool or with Google directly where the `DISPATCH_SIGNIN_*` settings configure one, and issued by nothing where they are unset, so no person signs in and the server serves its agent-token API alone), `iap` (behind Google Cloud's Identity-Aware Proxy: the assertion IAP signs for each request in `X-Goog-IAP-JWT-Assertion`, verified against IAP's published keys for `DISPATCH_IAP_AUDIENCE`, names the person by its `email`, and only an account of `DISPATCH_SIGNIN_DOMAIN` is admitted; IAP's unsigned identity headers are never read) or `header:X-Dispatch-User` (tests and local harnesses only: the `X-Dispatch-User` header names the person by email; any other header name is refused, so header identity never reads a credential header such as `Authorization` or `Cookie`)." +
			" When cookie identity has no sign-in configured and dev sign-in is off, it also rejects cookies from " +
			"an earlier configuration. A request requiring a person returns `401 NO_IDENTITY`. " +
			fmt.Sprintf("A cookie could otherwise verify for its %g-day lifetime if `DISPATCH_SIGNING_KEY` still holds its key. No membership check would run. ", auth.SessionMaxAgeSeconds/(24.0*60*60)) +
			"The production Compose deployment defaults to `cookie` identity. GKE supports `iap` identity."},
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
		Description: "Most document rooms the server holds in memory at once; a document socket that would open one more is refused (503) until a room goes. A positive integer." +
			" The limit is per process. Admission reserves a room before loading it. It counts loaded rooms and " +
			"rooms reserved by pending sockets, each room once. Admission uses counters rather than scanning " +
			"rooms. At startup, `dispatch: document rooms' limits` logs `max_live_rooms`, `max_doc_connections` " +
			"and `read_budget_bytes`. No Dispatch setting sets the cold-read cache budget directly. " +
			fmt.Sprintf("The budget is 1/%d of the Go memory limit, with a minimum of %g MiB and a maximum of %g GiB. Without a Go memory limit, the budget is %g MiB.",
				docs.ColdReadBudgetDivisor, docs.ColdReadBudgetMin/float64(1<<20), docs.ColdReadBudgetMax/float64(1<<30), docs.ColdReadBudgetDefault/float64(1<<20))},
	{Name: "DISPATCH_MAX_DOC_CONNECTIONS", Default: "`1000`", Required: "no",
		Description: "Most browser connections to document rooms the server holds at once; one more document socket is refused (503) until one leaves. A positive integer." +
			" The limit is per process. Admission reserves a connection before loading the room. It counts open " +
			"connections and connections reserved by pending sockets. A connection or room limit returns 503 " +
			"before the WebSocket upgrade."},
	{Name: "XDG_CONFIG_HOME", Default: "`~/.config`", Required: "no",
		Description: "Directory whose `legion/envoy.json` is the user `envoy.json`, which `DISPATCH_SERVER_URL` and `NATS_URLS` fall back to; set but empty, it is `~/.config` too, and a path that is not absolute refuses startup."},
	{Name: "DISPATCH_SERVER_URL", Default: "`dispatch.serverUrl` from `envoy.json`", Required: "no",
		Description: "The origin people open in a browser, and, where the `DISPATCH_SIGNIN_*` settings configure browser sign-in, the sign-in callback origin (`<origin>/auth/callback`): an absolute http(s) URL with no path. Set, it overrides `envoy.json`; set but empty, it refuses startup." +
			" This URL is the canonical origin. Dispatch uses it when a router request's `Host` matches neither a " +
			"served nor a former address. Register `<origin>/auth/callback` for the canonical origin and for each " +
			"served origin with the sign-in client. Dispatch uses the canonical origin to build its own links " +
			"even when browser sign-in is off."},
	{Name: "DISPATCH_SERVED_ORIGINS", Required: "no",
		Description: "The other addresses Dispatch serves beside `DISPATCH_SERVER_URL`, which stays the canonical one: comma-separated origins, each an absolute `http` or `https` URL with no path, user, query or fragment, written as a browser writes an origin (a lowercase scheme and host, no default port); an entry refused is named by its position. A dashboard URL of one is read as a reference, wherever the server reads a Dispatch link; `rebuild-refs`, `backfill-block-ids` and `backfill-anchor-blocks` read it too. Refused when two addresses share a host name at any port, `DISPATCH_SERVER_URL`'s included (the names compared without case or a trailing dot), and with `DISPATCH_DEV_SIGNIN=1`." +
			" The router selects the request's origin using `Host`, not a forwarded header. It compares host " +
			"names without case or a final dot. It compares ports as numbers and treats an explicit scheme " +
			"default port as an omitted port. For a browser write with a session cookie or IAP assertion and no " +
			"authorization header, send the selected address as `Origin`. With no `Origin`, send `Sec-Fetch-Site: " +
			"same-origin`. Dispatch trims one trailing slash. Otherwise each entry must use the exact spelling a " +
			"browser sends in `Origin`. This list requires a canonical origin from `DISPATCH_SERVER_URL` or " +
			"`dispatch.serverUrl` in `envoy.json`. `rebuild-refs`, `backfill-block-ids` and " +
			"`backfill-anchor-blocks` apply the same checks to this list before opening the database."},
	{Name: "DISPATCH_FORMER_ORIGINS", Required: "no",
		Description: "Addresses Dispatch served before and serves no more: comma-separated origins, written as `DISPATCH_SERVED_ORIGINS` writes them; an entry refused is named by its position. A dashboard URL of one is read as a reference, wherever the server reads a Dispatch link, so a link written there keeps its target; `rebuild-refs`, `backfill-block-ids` and `backfill-anchor-blocks` read it too. Refused when one shares the host name, at any port, of `DISPATCH_SERVER_URL`, of a served address, of another former address or of a `DISPATCH_PROOF_ORIGINS` entry, and with `DISPATCH_DEV_SIGNIN=1`." +
			" A former origin matches its host name at any port. Dispatch does not serve it for sign-in or " +
			"browser writes. A former host returns `403 ORIGIN_REFUSED` on an unsafe request with a session " +
			"cookie or IAP assertion and no `Authorization` header. The `Origin` and `Sec-Fetch-Site` values " +
			"cannot permit it. A document WebSocket upgrade on a former host with a session cookie or IAP " +
			"assertion returns `403 ORIGIN_REFUSED` even if it sends `Authorization`. Dispatch does not accept " +
			"sign-in or cookie-origin writes at a former origin. A broker token's DPoP proof cannot name a former " +
			"origin at any request host. Other reads and agent writes at a former address still reach the router. " +
			"Dispatch uses its canonical origin when it needs to build links. The reference index, document " +
			"reconciliation, spec form and API URL parameters share the same list of origins. " +
			"On `GET /api/v1/references` the parameters are `to` and `from`. On `GET /api/v1/reference-targets` " +
			"the parameter is `ref`. On `GET /api/v1/block-links` the parameters are `from` and `to`. " +
			"Each of these parameters accepts a dashboard URL at the canonical origin or at a served or former origin. " +
			"Link matching ignores case in the scheme and host and treats the default port as an omitted port. Dispatch trims " +
			"one trailing slash. Otherwise each entry must use the exact spelling a browser sends in `Origin`. " +
			"This list requires a canonical origin from `DISPATCH_SERVER_URL` or `dispatch.serverUrl` in " +
			"`envoy.json`. `rebuild-refs`, `backfill-block-ids` and `backfill-anchor-blocks` apply the same " +
			"checks to this list before opening the database."},
	{Name: "DISPATCH_TRUSTED_PROXY_RANGES", Required: "no",
		Description: "The proxies whose `X-Forwarded-For` Dispatch trusts: comma-separated CIDRs, IPv4 or IPv6, each written as the network it names and none `/0`; unset, nothing is trusted. `auth.ForwardedAddress` reads it: the caller address every request is logged and keyed by, the request line's `address`, the previous-shared-token line's and the broker token check's per-address bucket. From a peer in them it is the entry second to last of the one `X-Forwarded-For` line, the client a proxy such as Google's internal Application Load Balancer appends before its forwarding rule's address (https://docs.cloud.google.com/load-balancing/docs/l7-internal), and for an IPv6 client its /64, never an entry to its left, which the caller wrote; a request from such a peer carrying other than one line, a line of fewer than two entries or a second-to-last entry that is no IP address is `400 FORWARDED_FOR_INVALID` before any credential is read, and its request line names the connection's own address. Any other peer keeps the rightmost entry, or the connection's own address when the header names none. An entry that is empty, no CIDR, an IPv4-mapped IPv6 prefix (which no peer is ever inside, since a peer's address is read as the IPv4 address it holds), not written as its network or `/0` refuses startup, named by its position." +
			" The `gcp:Dispatch` component applies the same prefix validation to `trustedProxyRanges`. A prefix " +
			"that matches every peer would let an untrusted caller choose the address Dispatch logs and " +
			"rate-limits. Write an IPv4-mapped prefix as an IPv4 prefix. The router resolves the caller address " +
			"once, before any credential check. It passes that address to the access log, the previous-token " +
			"warning and the broker token check. List only proxies that append both the client and forwarding " +
			"addresses, in that order."},
	{Name: "NATS_URLS", Default: "`envoy.natsUrls` from `envoy.json`", Required: "no",
		Description: "Comma-separated NATS server URLs; a URL after the first that carries a user name or password names its scheme (`nats://`, `tls://`, `ws://` or `wss://`), and a comma in a credential is written `%2C`. Set, it overrides `envoy.json`; set but empty, it refuses startup." +
			" Dispatch refuses a malformed list and gives the position of the rejected URL."},
	{Name: "ENVOY_ALLOW_REMOTE_NATS", Required: "no",
		Description: "Set to `1` to let Dispatch reach a NATS server that is not on this machine; without it Dispatch refuses one." +
			" Dispatch reconciles the `ENVOY_NOTIFICATIONS` stream on its first connection. If this setting " +
			"disallows a URL, the refusal gives that URL's position in the list: `NATS server URL <n> of <m> names another machine`."},
	{Name: "NATS_NKEY_SEED", File: true, Required: "no",
		Description: "Nkey seed of the NATS user Dispatch connects as; unset, it connects with no credential. A set but unusable seed refuses startup." +
			" The seed file takes precedence. Dispatch trims its contents. If NATS does not answer at startup or " +
			"rejects the credential, Dispatch still serves. Its NATS clients connect in the background and keep " +
			"retrying. " + fmt.Sprintf("Each client logs a rejected credential at ERROR at most once per %g-minute interval. ", natsconn.ReconnectErrorInterval.Minutes()) +
			"Dispatch refuses an empty " +
			"path, a file it cannot read, and a file that contains no valid user seed. For a read error it " +
			"reports the variable and the reason, not the path. For an invalid file it has read, it also gives " +
			"the path. Dispatch reads the variable itself only when the seed file variable is unset."},
	{Name: "NATS_SERVICE_TOKEN_FILE", Required: "no",
		Description: "File holding the platform identity token Dispatch presents to a NATS hub whose connections the auth service admits (user `service`, the token as the password): a projected Kubernetes ServiceAccount token for the NATS audience, read afresh at each connect. Set beside a seed variable, it refuses startup naming both." +
			" The secrets broker uses the corresponding `BROKER_NATS_SERVICES` entry to grant Dispatch access. " +
			"The NATS user expires with the token. " +
			fmt.Sprintf("Dispatch starts trying to reconnect with a later token %g minutes before expiry. ", natscred.ServiceRenewBefore.Minutes()) +
			"Dispatch refuses any other NATS credential variable set with this file and names both variables."},
	{Name: "NATS_SERVICE_GOOGLE_AUDIENCE", Required: "no",
		Description: "Audience of the Google identity token this VM's metadata server mints, which Dispatch presents to a NATS hub whose connections the auth service admits, as `NATS_SERVICE_TOKEN_FILE` presents a file's. Set beside another credential variable, it refuses startup naming both."},
	{Name: "ENVOY_NATS_SOCKS5_PROXY", Required: "no",
		Description: "SOCKS5 proxy, as `host:port`, that every NATS connection Dispatch makes goes through, each server's host name handed to the proxy unresolved; unset, Dispatch dials NATS directly. A set proxy needs `ENVOY_ALLOW_REMOTE_NATS=1`, since the proxy chooses the server. A deployment that reaches NATS through a tailnet sidecar's SOCKS5 server (tailscaled's `TS_SOCKS5_SERVER`) sets it." +
			" At startup, Dispatch rejects a malformed proxy address or an address that contains an nkey seed. " +
			"The error gives the setting name, not its value."},
	{Name: "ENVOY_NATS_REPLICAS", Default: "`1`", Required: "no",
		Description: "The deployment's NATS replica count, a whole number from 1 to 5: the `ENVOY_NOTIFICATIONS` stream and the webhook redelivery bucket are created with this many copies, and one found with fewer is raised to it at start and again every 30 seconds while Dispatch runs. More than 1 needs a clustered NATS. Every Envoy program of a deployment carries the same value, so a clustered deployment sets it in every envoy-listener and in Dispatch: a start with a lower or unset value can lower the stream's copies until a program with the higher one raises them back. Lowering copies needs every program's value lowered first. `redeliver-webhooks` reads it too. Any other value refuses startup; a server's refusal of the copies does not, since Dispatch connects in the background and reconciles the stream on its first connection, retrying until that reconcile succeeds, and is logged with `ENVOY_NATS_REPLICAS=<n>` as the warning `envoy nats reconnect hook failed; it is retried` while that reconcile has been due for less than a minute, and as the error `envoy nats reconnect hooks have not succeeded` from a minute on; the minute runs from Dispatch's first connection to NATS, not from the first retry, and `stall_ms` on both lines is how long the reconcile has been due; a refused redelivery bucket logs `webhook redelivery sweep failed`."},
	{Name: "ENVOY_STREAM_MAX_BYTES", Required: "no",
		Description: "Byte limit of the `ENVOY_NOTIFICATIONS` stream, a positive whole number of bytes: once the stream holds that much it refuses every new publish, and the sender gets an error it can retry (`stream ENVOY_NOTIFICATIONS is full`: the outbox retries the event with its backoff, and the listener answers a GitHub webhook 503), while a stored message leaves only by age, after 72 hours. Size it above what the stream takes in 72 hours at its busiest. Set, Dispatch raises a smaller limit, or none, to it at start and again every 30 seconds, and never lowers a deployed limit, so an operator's raise of a full stream stands. Unset, Dispatch creates the stream with no byte limit and keeps the one a deployed stream has. Programs with different values do not fight: the largest stands, so a clustered deployment sets the same value in every envoy-listener and in Dispatch. A concurrent start can put back a smaller limit it read until a program with the larger one raises it back. Lowering or removing the limit needs every program's value lowered or removed first. Any other value refuses startup; a limit the NATS server cannot reserve does not, since Dispatch connects in the background and reconciles the stream on its first connection, retrying until that reconcile succeeds, and is logged with `ENVOY_STREAM_MAX_BYTES=<n>` as the warning `envoy nats reconnect hook failed; it is retried` while that reconcile has been due for less than a minute, and as the error `envoy nats reconnect hooks have not succeeded` from a minute on; the minute runs from Dispatch's first connection to NATS, not from the first retry, and `stall_ms` on both lines is how long the reconcile has been due."},
	{Name: "DISPATCH_NATS_DISABLED", Required: "no",
		Description: "Set to `1` to run without NATS: no event is published, and the agent conversation relay and webhook redelivery are off." +
			" The database and live-socket paths still serve without a NATS connection."},
	{Name: "DISPATCH_MERGE_WINDOW_REPOS", Required: "no",
		Description: "Comma-separated owner/name repositories whose merge-window facts Dispatch records and reconciles; empty turns the window off. Requires NATS; an invalid repository or DISPATCH_NATS_DISABLED=1 refuses startup."},
	{Name: "DISPATCH_MERGE_WINDOW_WORKER_URL", Required: "when DISPATCH_MERGE_WINDOW_REPOS is set",
		Description: "Base URL of the merge window's conflict worker (`cmd/merge-window`), an absolute http(s) URL. Required when DISPATCH_MERGE_WINDOW_REPOS names a repository. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
	{Name: "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", Default: "no repository has a queue cap", Required: "no",
		Description: "Comma-separated `owner/name=<cap>` entries, each repository one DISPATCH_MERGE_WINDOW_REPOS names, its name compared without regard to case, and named once, and each cap a whole number of at least 1: the merge window frees a pull request for entry into that repository's merge queue only while the queue holds fewer entries than its cap, ready ones first, the highest delivery rank first. A repository with no entry has no cap. Any other entry refuses startup, naming the setting and the entry. `merge-window-tail` reads it too, and `GET /api/v1/merge-window/repos/{owner}/{name}/tail` plans at the cap it sets."},
	{Name: "DISPATCH_CLOSE_PULL_REQUESTS", Default: "no pull request is closed", Required: "no",
		Description: "Set to `on` to close attributed pull requests of done issues, issues in backlog for at least 1 hour, and priority issues with no running Legion tree or live or unresponsive session claim after more than 7 days without a GitHub update. Each delivery reconcile pass reads at most 20 pull requests afresh and records at most 5 closes. The GitHub App installation needs `pull_requests: write`; when the close step finds the grant missing, it logs it each pass, makes no write in that repository, and does not fail the pass. Leave unset in test, development and load-run Dispatch so a process with real App credentials and its own store does not close real pull requests. Any set value other than `on` refuses startup."},
	{Name: "ENVOY_URL", Default: "`" + defaultEnvoyURL + "`", Required: "no",
		Description: "Base URL of the Envoy listener Dispatch delivers mentions and messages through and reads live sessions from: an absolute http(s) URL. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone." +
			" The dashboard uses this listener to display live agent titles."},
	{Name: "ENVOY_TOKEN", Required: "no",
		Description: "Bearer token Dispatch sends on every Envoy listener call; unset, it sends none. Beside Dispatch's identity (`ENVOY_ACCOUNT_TOKEN_FILE` or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE`) it is sent only on a call that carries no role mark and whose identity token the listener did not take on two tries (401, or a token that could not be read): a listener that does not verify Dispatch's account yet, as one of the release before does while a deploy rolls it. A send for a `role:` route is never made on it." +
			" If the listener uses `ENVOY_API_TOKEN`, configure the same bearer value here for shared-token " +
			"calls."},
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
		Description: "GitHub App client ID, which names the App in the JWT its private key signs. Set, the App comes from the `DISPATCH_APP_*` variables instead of `~/.local/share/dispatch/app.json`." +
			" The configured App handles GitHub activity for webhook redelivery, architecture sources and the web " +
			"app."},
	{Name: "DISPATCH_APP_PEM_B64", Required: "no",
		Description: "GitHub App private key. With `DISPATCH_APP_CLIENT_ID` set, Dispatch reads a value containing `-----BEGIN` as PEM and base64-decodes any other nonempty value. A bad key stops startup with an error naming the setting, never the key." +
			" If the client ID is unset, Dispatch reads `app.json` from its data directory (by default `~/.local/share/dispatch`)." +
			" Without an App key Dispatch still starts, but the GitHub proxy returns `503 GITHUB_TOKEN_UNAVAILABLE` and saving a project's architecture source returns `409 SOURCE_ACCESS` for the missing key. Architecture import, webhook redelivery and the CI reconcile pass cannot use the App without the key." +
			" With `DISPATCH_DEV_SIGNIN=1`, use only a throwaway key from this setting and a loopback `DISPATCH_GITHUB_API_BASE`; a key in `app.json` is refused."},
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
		Description: "GitHub API origin the App calls, an absolute http(s) URL with a host (a GitHub Enterprise base keeps its path, such as `/api/v3`); tests point it at a fake. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone; any other value that is no absolute http(s) URL with a host is refused too, printed only as the URL rule prints a URL." +
			" Both the server and `redeliver-webhooks` refuse an invalid value before connecting. With `DISPATCH_DEV_SIGNIN=1` and an App private key loaded, the server requires the URL to name `127.0.0.1`, `[::1]` or `localhost`."},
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
	{Name: "DISPATCH_AGENT_SECRETS_URL", Required: "no",
		Description: "Base URL of the secrets broker's API, an absolute http(s) URL with no path; set, the credential-request pages are on. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
	{Name: "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", Required: "when `DISPATCH_AGENT_SECRETS_URL` is set",
		Description: "File holding Dispatch's own projected Kubernetes service-account token, which every call to the secrets broker presents; the broker verifies it and reads the caller from `BROKER_API_ACCOUNTS`. In the cluster it is the projected-token volume's path (`/var/run/secrets/…/token`), which the kubelet rewrites in place; the file is read at call time, so a rotation needs no restart, and a local run writes a token into a file of its own and names that."},
	{Name: "DISPATCH_PROOF_ORIGINS", Default: "`DISPATCH_SERVER_URL`'s origin alone", Required: "no",
		Description: "Comma-separated origins Dispatch is reached at beside `DISPATCH_SERVER_URL`, such as the in-cluster address pods and daemons call: a secrets-broker access token's DPoP proof may name any of them, or `DISPATCH_SERVER_URL`'s origin, in its `htu`, and is spent once whichever it names. Each entry is an absolute http(s) URL with no path, query, fragment or user; any other entry refuses startup, naming it, and an entry equal to `DISPATCH_SERVER_URL`'s origin or to another entry is taken once." +
			" A broker token's DPoP proof can also name a served origin in `htu`, regardless of the request's " +
			"`Host`. A former origin is not accepted."},
	{Name: "DISPATCH_SEARCH_FILL", Default: "`on`", Required: "no",
		Description: "`on` starts the keyword fill, which writes `search_text_versions`, the keyword table of each past version of the searchable text, from the event log while the server serves, and after each fill pass the spec vector pass, which narrows each issue version that a later version of the same issue replaced and marks it in `search_text_versions_spec`; `off` defers both: the process starts no fill, takes no hold, narrows nothing and writes no row of that table, its cursor or its marks, and logs `dispatch: the keyword fill is deferred; this process fills no keyword table` once at boot, with whether that table and its cursor each hold a row (`none`, `some`, or `unknown` with the read's error, which never stops the boot). A search at a past time reads the table only at a cut the fill has reached, so with the fill off it answers each cut up to the reach the fill stored and refuses a later one, and the present search answers alike either way. Read once at boot; any other value refuses startup."},
	{Name: "DISPATCH_SEARCH_HEDGE_AFTER", Default: "no hedge: a meaning statement that runs out its `15s` bound is followed by one keyword read of `1s`", Required: "no",
		Description: "How long a search of the present lets its meaning statement run alone before it starts its keyword statement beside it, a Go duration below `15s`, such as `9s`: the keyword statement runs on a second database connection, under what is left of the `15s` bound on a search statement. The search answers with the meaning answer whenever it comes within the bound, and cancels the keyword read if it still runs; otherwise it answers with the keyword hits, marked `degraded: \"meaning_timeout\"`, or `503 SEARCH_TIMEOUT` where the keyword read failed or found nothing. A search whose meaning statement answers sooner runs no second statement, and a search at a past time (`as_of`) keeps its own split of the bound. Read once at boot; a value that is not a positive Go duration below `15s` refuses startup." +
			" The keyword statement uses its own read transaction. Its `statement_timeout` is the time left of " +
			"the search statement bound. When Dispatch cancels the keyword read, pgx closes its connection. " +
			"PostgreSQL stops the backend statement when it detects that the connection closed. Dispatch waits " +
			"for PostgreSQL to end the meaning statement before it returns a keyword response. A timeout response " +
			"gives the meaning statement's bound. A past-time search reserves part of its statement budget for a " +
			"keyword read after the meaning statement. A search that starts its keyword statement before its " +
			"meaning statement ends can hold both database connections at once. A broad keyword can match many " +
			"rows. In one past production measurement, the keyword statement for `merge window` took 3.7 s. " +
			"The request log sets `search_fallback` to `keyword` when the keyword read decides the " +
			"response. It sets `keyword-cancelled` when Dispatch discards that read."},
	{Name: "DISPATCH_LEGION_STATUS_SCOPE", Default: "`off`", Required: "no",
		Description: "Set to `on` to refuse three writes of a Legion issue to a credential that holds neither the `person` scope nor `legion-status`. The three writes are a write of the issue's status, the removal of its `legion` label, and a move that leaves it under no labelled issue. Dispatch answers each of them `403 LEGION_STATUS_SCOPE_REQUIRED`. A Legion issue carries the `legion` label, in any letter case, or is under an issue of its own project that carries it. Unset or `off`, Dispatch refuses none of these writes, and any other value refuses startup. With it on, Dispatch lets the architect of an issue above a Legion issue, of that issue's own project, write that issue's status `done`, `backlog`, `icebox` or `triage` when the architect's broker token proves its session and the daemon's own token published that session as the architect of an issue above, and it takes a publication of role holders (`PUT /api/v1/issues/{key}/role-holders`) only from the daemon's own token. Before an operator turns it on, deploy the secrets broker release that grants `legion-status` and wait one broker access-token lifetime (`BROKER_ACCESS_TOKEN_SECONDS`, 15 minutes by default), then deploy this Dispatch release. Turn it on only once all four of these hold. (1) Each deployment's Legion daemon runs with `dispatch_token_broker` on and `exchange_audience` set, its own token from a broker account entry whose fixed session is `legion-daemon:<PROJECT>` of its own project, and its count of live launches whose Secret carries a Dispatch token, in `legion state --json`, is zero, with `dispatch_token_transition_file` removed, so no role writes with the shared token. (2) Each project's daemon runs the release that takes the architect's status write by Dispatch's rule, and has booted since this Dispatch release began to mark each stored pair of role holders (`issue_role_holders.daemon_proven`), so its boot published the role holders of its issues at work with that mark. (3) The deployment's instructions have each Legion controller admit an issue through the daemon's `set_status` and write no `todo` itself. (4) Each project's daemon, and then its controller, has started since those instructions were applied. After a controller adds the `legion` label, Dispatch refuses a status write that the controller sends itself. Nothing refuses another order: Dispatch turns the refusal on whichever conditions hold."},
	{Name: "DISPATCH_EMBEDDER", Default: "`bedrock`", Required: "no",
		Description: "Where meaning search reaches Cohere Embed v4: `bedrock` (AWS Bedrock, on the AWS SDK's own region and credentials; with no region, search is keyword-only) or `azure` (Azure AI Foundry, configured by the `DISPATCH_AZURE_EMBED_*` settings, each of which `bedrock` refuses, and by the shared Azure sign-in, which `DISPATCH_ANSWERER=azure` reads too)." +
			" Different processes can use different embedder settings during a release. Only processes configured " +
			"for the active embedder identity run the embedding queue. If the model service or Entra does not " +
			"answer, Dispatch still starts. Search returns keyword results and marks the fallback. The embedding " +
			"queue retries."},
	{Name: "DISPATCH_AZURE_EMBED_ENDPOINT", Required: "when `DISPATCH_EMBEDDER` is `azure`",
		Description: "The base URL the embeddings route is appended to, such as `https://<resource>.services.ai.azure.com/models`: an absolute https URL with a host and no query or fragment. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
	{Name: "DISPATCH_AZURE_EMBED_DEPLOYMENT", Default: "`embed-v-4-0`", Required: "no",
		Description: "Name of the Cohere Embed v4 deployment the endpoint serves, sent as each request's model." +
			" Use a new deployment name when changing the Azure model. Stored vectors identify the deployment, " +
			"not the model it serves."},
	{Name: "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", Required: "when `DISPATCH_EMBEDDER` is `azure`",
		Description: "The deployment's tokens-per-minute quota, a positive integer; background embedding takes two thirds of it, leaving the rest to search queries."},
	{Name: "DISPATCH_AZURE_EMBED_KEY", File: true, Required: "when `DISPATCH_EMBEDDER` is `azure` and the keyless sign-in is unset",
		Description: "The deployment's API key, the key form of credential; refused alongside the keyless sign-in (`DISPATCH_AZURE_TENANT_ID`, `DISPATCH_AZURE_CLIENT_ID`, `DISPATCH_AZURE_FEDERATED_TOKEN_FILE`)."},
	{Name: "DISPATCH_AZURE_TENANT_ID", Required: "when `DISPATCH_EMBEDDER` or `DISPATCH_ANSWERER` is `azure`, except with `DISPATCH_AZURE_EMBED_KEY` set for the embedder alone",
		Description: "Microsoft Entra tenant of the identity Dispatch signs in to Azure as, the keyless form of credential: it, `DISPATCH_AZURE_CLIENT_ID` and `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` are set together or not at all. The embedder and the answerer share the three, read by whichever of them is `azure`, so a deployment that embeds on Bedrock and answers on Azure sets them for the answerer." +
			" Dispatch refuses the shared Azure sign-in settings when neither the embedder nor the answerer uses " +
			"Azure."},
	{Name: "DISPATCH_AZURE_CLIENT_ID", Required: "when `DISPATCH_EMBEDDER` or `DISPATCH_ANSWERER` is `azure`, except with `DISPATCH_AZURE_EMBED_KEY` set for the embedder alone",
		Description: "Client ID of that identity, whose federated credential trusts the token `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` holds."},
	{Name: "DISPATCH_AZURE_FEDERATED_TOKEN_FILE", Required: "when `DISPATCH_EMBEDDER` or `DISPATCH_ANSWERER` is `azure`, except with `DISPATCH_AZURE_EMBED_KEY` set for the embedder alone",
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
		Description: "The deployment's tokens-per-minute quota, a positive integer, which paces the answerer's calls."},
	{Name: "DISPATCH_CHAT_ENDPOINT", Required: "when `DISPATCH_ANSWERER` is `endpoint`",
		Description: "The base URL `/chat/completions` is appended to: an absolute https URL with a host and no query or fragment. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
	{Name: "DISPATCH_CHAT_TOKEN_FILE", Required: "when `DISPATCH_ANSWERER` is `endpoint`",
		Description: "Path of the file holding the bearer token every call to that endpoint presents, re-read on each call, as `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` is, so a rotation needs no restart. It names a file rather than being the `_FILE` form of a value: there is no `DISPATCH_CHAT_TOKEN`."},
	{Name: "DISPATCH_CHAT_MODEL", Required: "when `DISPATCH_ANSWERER` is `endpoint`",
		Description: "The model each request names."},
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
		Description: "The instant `/api/v1` ends, an RFC 3339 time with its offset such as `2027-01-01T00:00:00Z`, which the `gcp:Dispatch` component's `apiV1End` input sets: while it is ahead an `/api/v1` answer carries a `Sunset` header naming it, and once it has passed a path under `/api/v1` answers `410 API_V1_ENDED`, pointing to `GET /api/v2`. The clock is read on each request, so the end needs no restart. A value that is not an RFC 3339 time refuses startup; empty is unset." +
			" Before the cutoff, v1 responses send `Sunset` with `Deprecation` and `Link`. After the cutoff, the " +
			"router refuses every v1 path, including unknown paths and test hooks. It returns `410 API_V1_ENDED`, " +
			"gives the cutoff in `error`, and points to `GET /api/v2` in `hint` and the successor `Link`. Set the " +
			"cutoff only after all deployment clients stop calling v1."},
	{Name: "DISPATCH_DEV_SIGNIN", Required: "no",
		Description: "Set to `1` on a loopback-only local server to sign anyone in by email at `/auth/_dev/signin` without the sign-in issuer; refused alongside any `DISPATCH_SIGNIN_*` setting, `DISPATCH_SIGNIN_DOMAIN` included." +
			" The local sign-in route is `GET /auth/_dev/signin`. The `login` parameter gives the email. The " +
			"optional `next` parameter gives the return path on the same origin. " +
			"Dispatch exits with status 1 if any of these startup requirements are not met. " +
			"`DISPATCH_IDENTITY` must be `cookie` and all `DISPATCH_SIGNIN_*` settings must be unset. " +
			"The listen address from `DISPATCH_LISTEN_HOST` or `DISPATCH_LISTEN_FD` must use a loopback IP literal. " +
			"The dashboard origin (`DISPATCH_SERVER_URL` or `dispatch.serverUrl`) must name `localhost` or a loopback IP literal such as `127.0.0.1` or `[::1]`. " +
			"Every `DATABASE_URL` host must be loopback or a Unix socket. `DISPATCH_SIGNING_KEY` must be unset. " +
			"`ENVOY_ALLOW_REMOTE_NATS=1` is not allowed while NATS is enabled. `ENVOY_URL` must name a loopback host. " +
			"If set, `DISPATCH_AGENT_SECRETS_URL` must also name a loopback host. An App private key cannot come " +
			"from `app.json`, even with a loopback GitHub base. If an App private key is configured, it " +
			"must come from `DISPATCH_APP_PEM_B64` and `DISPATCH_GITHUB_API_BASE` must name a loopback host. " +
			"A local signed-in " +
			"caller can ask Dispatch to probe or import repositories and to read GitHub as the configured App. " +
			"Use a throwaway App private key. Each App call sends a signed App JWT to the configured GitHub API. " +
			"The dashboard router returns `421 HOST_MISMATCH` when `Host` does not match the configured dashboard " +
			"origin. Each process generates a new session signing key at startup unless " +
			"`DISPATCH_DEV_SIGNIN_SHARED_KEY` gives the local harness a common key. Database writes still " +
			"persist. A local test session can mint a personal agent token with the `" + api.PersonalAgentTokenPrefix + "` prefix. " +
			"Signing out advances the person's session generation in the database. Every server on that database honors those rows. " +
			"Use a dedicated test database. A loopback address can reach a " +
			"shared database through a tunnel or another local process can use it. A process refuses to serve " +
			"beside a live peer with a different signing key. Processes in a local harness can serve together " +
			"when they use the same shared key. After a kill, a restart can wait for the previous process's " +
			"database row to expire. See the operating limits at " +
			"https://cybermonklabs.github.io/legion/dispatch/reference/limits/. Dispatch accepts `1` or an empty " +
			"value. It rejects other values at startup."},
	{Name: "DISPATCH_DEV_SIGNIN_SHARED_KEY", Default: "a key generated for each process", Required: "no",
		Description: "With `DISPATCH_DEV_SIGNIN=1`, a secret every process of one local harness is given, so a session cookie one of them mints is accepted by the others; each signs with HMAC-SHA256 of it under a dev-only label, never with the value itself, so no value placed here signs a cookie a production server accepts. Refused without `DISPATCH_DEV_SIGNIN=1`." +
			" The browser test harness gives both servers a fresh shared value for each two-process dev sign-in " +
			"run. Dispatch encodes the HMAC-SHA256 of the fixed label `dispatch dev sign-in` in base64url. The " +
			"setting is the HMAC key. Production and dev sign-in do not accept each other's cookies or " +
			"refresh-token seals. Dispatch refuses startup if `DISPATCH_SIGNING_KEY` is set."},
	{Name: "DISPATCH_DEV_EMBEDDER", Required: "no",
		Description: "Set to `1` on a local harness to embed meaning search's text by hashing its words, in the process and calling no model service, so searching by meaning works with no AWS or Azure account. Its vectors say only how many words two texts share, and the identity it records (`dev:…`) keeps them apart from a model's. Refused without `DISPATCH_DEV_SIGNIN=1`, and refused alongside `DISPATCH_EMBEDDER` and the `DISPATCH_AZURE_*` settings."},
	{Name: "DISPATCH_TEST_HOOKS", Required: "no",
		Description: "Set to `1` to mount the end-to-end tests' hook routes; never in a real deployment." +
			" Each process with test hooks uses a separate PostgreSQL connection to receive test requests from " +
			"its peers. A hook has a v1 path and a v2 path. For v2, remove `/api/v1` and `/_test` from its v1 " +
			"path, then prefix `/api/v2/_test`. The v1 path stops serving when v1 ends."},
	{Name: "DISPATCH_TEST_RUM_INTAKE_ORIGIN", Required: "no",
		Description: "Loopback HTTP origin of a local test's RUM capture. Do not include credentials, a path other than `/`, a query or a fragment. Dispatch accepts this setting only with a loopback listener and either trusted-header identity or fenced dev sign-in. A valid override applies only when all four RUM settings are present and the site is supported: Dispatch then sends the batches to this origin instead of Datadog, and the browser still posts them to Dispatch's `/api/v2/rum/forward` and never receives the override. Ordinary cookie mode, OIDC included, refuses the setting at boot."},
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
	{Name: "DISPATCH_TEST_PROCESS_HEARTBEAT", Default: "`" + processes.HeartbeatInterval.String() + "`", Required: "no",
		Description: "How often a test process stamps its row in the registry of live server processes, in place of the heartbeat a deployment runs it at. The live window stays three heartbeat intervals long. A process refused at boot waits that window and one heartbeat for the process that refused it to stop counting as live. A positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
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
// The settings subcommand connects to no database and opens no listener.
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
