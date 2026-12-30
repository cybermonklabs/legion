package main

import (
	"fmt"
	"math"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	defaultSharedPoolSize    = *store.DefaultPoolSizes(roles.All).Shared
	_, defaultSystemPart     = store.SharedPartsFor(roles.Of(roles.API), store.DefaultPoolSizes(roles.Of(roles.API)))
	defaultWorkersRequest, _ = store.SharedPartsFor(roles.Of(roles.Worker), store.DefaultPoolSizes(roles.Of(roles.Worker)))
)

var _ = declareSettingGroup(settingGroup{
	Order: 30,
	Settings: []setting{
		{Name: "DISPATCH_ROLES", Default: "`all`", Required: "no",
			Description: "Run one or more of `api`, `rooms` and `worker`, separated by commas, or `all` for all three. Any other word refuses startup and is named in the error."},
		{Name: "DISPATCH_POOL_SIZE_SHARED", Default: fmt.Sprintf("`%d`", defaultSharedPoolSize), Required: "no", Integer: poolConnections,
			Description: fmt.Sprintf("Shared pool size, default %d and minimum 4. The server divides it into the request pool, which runs callers' statements under row security, and the system pool, which runs the server's own work: %d of each %d connections go to the system pool. A process that runs `worker` alone keeps %d for the request pool. Each part has at least 2, since the decision step holds one connection for its lock while its statements take another. Where the process's roles include `worker`, the size also counts the pool of %d connections that its background index builds take their sessions and lock watches from, so the server divides the size less %d, and the minimum is %d. A size for a pool the process's roles do not open refuses startup.", defaultSharedPoolSize, defaultSystemPart, defaultSharedPoolSize, defaultWorkersRequest, store.IndexBuildConnections, store.IndexBuildConnections, 4+store.IndexBuildConnections)},
		{Name: "DISPATCH_POOL_SIZE_ROOMS", Default: "`4`", Required: "no", Integer: poolConnections,
			Description: "Document rooms pool size, default 4 and minimum 1. A size for a pool the process's roles do not open refuses startup."},
		{Name: "DISPATCH_POOL_SIZE_ROOM_APPENDS", Default: "`8`", Required: "no", Integer: poolConnections,
			Description: "Document room appends pool size, default 8 and minimum 1. A size for a pool the process's roles do not open refuses startup."},
		{Name: "DISPATCH_POOL_SIZE_COMPACTION", Default: "`2`", Required: "no", Integer: poolConnections,
			Description: "Document compaction pool size, default 2 and minimum 1. A size for a pool the process's roles do not open refuses startup."},
		{Name: "DISPATCH_POOL_SIZE_EVENT_HORIZON", Default: "`2`", Required: "no", Integer: poolConnections,
			Description: "Event horizon pool size, default 2 and minimum 1. A size for a pool the process's roles do not open refuses startup."},
		{Name: "DISPATCH_POOL_SIZE_OUTBOX", Default: "`2`", Required: "no", Integer: poolConnections,
			Description: "Outbox pool size, default 2 and minimum 2. A size for a pool the process's roles do not open refuses startup."},
		{Name: "DISPATCH_POOL_SIZE_TEXT_TREES", Default: "`2`", Required: "no", Integer: poolConnections,
			Description: "Display tree fill pool size, default 2 and minimum 1. A size for a pool the process's roles do not open refuses startup."},
		{Name: "DISPATCH_POOL_SIZE_LEASES", Default: "the number of lease callers the process's roles declare", Required: "no", Integer: poolConnections,
			Description: "Lease pool size. The number of lease callers the process's roles declare is both the default and minimum. A size for a pool the process's roles do not open refuses startup."},
		{Name: "DISPATCH_LISTEN_HOST", Default: "every interface", Required: "no",
			Description: "Host the server binds; an IPv6 host may be written with or without brackets. With `DISPATCH_LISTEN_FD` set the server binds nothing, and a set host must be the IP address of the socket that names; an empty one is unset."},
		{Name: "DISPATCH_PORT", Default: "`" + defaultListenPort + "`", Required: "no",
			Integer:     &integerRule{Min: 1, Max: 65535, Expected: "a port number 1-65535"},
			Description: "Port the server binds. With `DISPATCH_LISTEN_FD` set the server binds nothing, and a set port must be the port of the socket that names; an empty one is unset."},
		{Name: "DISPATCH_LISTEN_FD", Required: "no",
			Integer:     &integerRule{Min: 3, Max: math.MaxInt32, Expected: "the number of an inherited descriptor, 3 or more", RefuseBlank: true},
			Description: "An inherited listening TCP socket (descriptor number) the server serves on instead of binding; for test harnesses that hold the port. `DISPATCH_PORT` and `DISPATCH_LISTEN_HOST`, when set and not empty, must name the socket's address; `DISPATCH_SERVER_URL` is not derived from it. A descriptor that is not a listening TCP socket, or a value that is set but empty, refuses startup, and the server binds nothing in its place."},
		{Name: "DISPATCH_PPROF_PORT", Required: "no",
			Integer:     &integerRule{Min: 0, Max: 65535, Expected: "a port number 1-65535, or 0 for a port the kernel chooses"},
			Description: "Port on `127.0.0.1` the Go profiler (`net/http/pprof`, under `/debug/pprof/`) and the process's `expvar` variables (`/debug/vars`, the document rooms' figures as `dispatch_rooms`) listen on, reachable only from inside the pod or through `kubectl port-forward`; unset or empty, nothing listens. `0` listens on a port the kernel chooses, which the `dispatch: pprof listening` line names; for test harnesses. Any other value that is not a port 1-65535 refuses startup."},
		{Name: "DISPATCH_MAX_LIVE_ROOMS", Default: "`1000`", Required: "no", Integer: positiveInteger,
			Description: "Most document rooms the server holds in memory at once; a document socket that would open one more is refused (503) until a room goes. A positive integer." +
				" The limit is per process. Admission reserves a room before loading it. It counts loaded rooms and " +
				"rooms reserved by pending sockets, each room once. Admission uses counters rather than scanning " +
				"rooms. At startup, `dispatch: document rooms' limits` logs `max_live_rooms`, `max_doc_connections` " +
				"and `read_budget_bytes`. No Dispatch setting sets the cold-read cache budget directly. " +
				fmt.Sprintf("The budget is 1/%d of the Go memory limit, with a minimum of %g MiB and a maximum of %g GiB. Without a Go memory limit, the budget is %g MiB.",
					docs.ColdReadBudgetDivisor, docs.ColdReadBudgetMin/float64(1<<20), docs.ColdReadBudgetMax/float64(1<<30), docs.ColdReadBudgetDefault/float64(1<<20))},
		{Name: "DISPATCH_MAX_DOC_CONNECTIONS", Default: "`1000`", Required: "no", Integer: positiveInteger,
			Description: "Most socket connections to document rooms the server holds at once; one more document socket is refused (503) until one leaves. A positive integer." +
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
		{Name: "DISPATCH_CONVERSATION_FRAME_ORIGINS", Required: "no",
			Description: "The sites that may frame an issue's conversation page (`/issues/<key>/conversation`): comma-separated origins, written as `DISPATCH_SERVED_ORIGINS` writes them, each `https`; an entry refused is named by its position. That page's `Content-Security-Policy` holds `frame-ancestors` with these origins alone, and it sends no `X-Frame-Options`, which cannot name a site; unset or empty, it refuses every frame. Every other page answers `frame-ancestors 'none'` and `X-Frame-Options: DENY` whatever this holds. Refused when an entry is not `https`, and when one shares the host name, at any port, of `DISPATCH_SERVER_URL`, of a served or a former address or of a `DISPATCH_PROOF_ORIGINS` entry. A page on Dispatch's own host name is Dispatch's, and framing Dispatch inside Dispatch needs no setting. The `gcp:Dispatch` input `conversationFrameOrigins` renders this setting."},
		{Name: "DISPATCH_TRUSTED_PROXY_RANGES", Required: "no",
			Description: "The proxies whose `X-Forwarded-For` Dispatch trusts: comma-separated CIDRs, IPv4 or IPv6, each written as the network it names and none `/0`; unset, nothing is trusted. `auth.ForwardedAddress` reads it: the caller address every request is logged and keyed by, the request line's `address`, the previous-shared-token line's and the broker token check's per-address bucket. From a peer in them it is the entry second to last of the one `X-Forwarded-For` line, the client a proxy such as Google's internal Application Load Balancer appends before its forwarding rule's address (https://docs.cloud.google.com/load-balancing/docs/l7-internal), and for an IPv6 client its /64, never an entry to its left, which the caller wrote; a request from such a peer carrying other than one line, a line of fewer than two entries or a second-to-last entry that is no IP address is `400 FORWARDED_FOR_INVALID` before any credential is read, and its request line names the connection's own address. Any other peer keeps the rightmost entry, or the connection's own address when the header names none. An entry that is empty, no CIDR, an IPv4-mapped IPv6 prefix (which no peer is ever inside, since a peer's address is read as the IPv4 address it holds), not written as its network or `/0` refuses startup, named by its position." +
				" The `gcp:Dispatch` component applies the same prefix validation to `trustedProxyRanges`. A prefix " +
				"that matches every peer would let an untrusted caller choose the address Dispatch logs and " +
				"rate-limits. Write an IPv4-mapped prefix as an IPv4 prefix. The router resolves the caller address " +
				"once, before any credential check. It passes that address to the access log, the previous-token " +
				"warning and the broker token check. List only proxies that append both the client and forwarding " +
				"addresses, in that order."},
	},
})
