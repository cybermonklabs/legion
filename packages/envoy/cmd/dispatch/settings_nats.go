package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/roleresolution"
)

var natsSettings = declareSettingGroup(settingGroup{
	Order: 40,
	Settings: []setting{
		{Name: "NATS_URLS", Default: "`envoy.natsUrls` from `envoy.json`", Required: "no",
			Description: "Comma-separated NATS server URLs; a URL after the first that carries a user name or password names its scheme (`nats://`, `tls://`, `ws://` or `wss://`), and a comma in a credential is written `%2C`. Set, it overrides `envoy.json`; set but empty, it refuses startup." +
				" Dispatch refuses a malformed list and gives the position of the rejected URL."},
		{Name: config.NativeNATSURLsVariable, Required: "no",
			Description: "Comma-separated URLs, in the form of `NATS_URLS`, of a second set of NATS servers: the one that native agents connect to." +
				" Dispatch's live view of an agent then listens and asks on both sets; every other connection stays on `NATS_URLS` alone." +
				" The second set takes the same login, `ENVOY_NATS_SOCKS5_PROXY` and `ENVOY_ALLOW_REMOTE_NATS`." +
				" Unset, the live view has the one connection to `NATS_URLS`; set but empty or malformed, it refuses startup, naming the position of the rejected URL." +
				" Dispatch starts while the second set is down or refuses the login, and keeps trying it in the background."},
		{Name: "ENVOY_ALLOW_REMOTE_NATS", Required: "no",
			Description: "Set to `1` to let Dispatch reach a NATS server that is not on this machine; without it Dispatch refuses one." +
				" If this setting disallows a URL, the refusal gives that URL's position in the list: `NATS server URL <n> of <m> names another machine`."},
		{Name: "NATS_NKEY_SEED", File: true, Required: "no",
			Description: "Nkey seed of the NATS user Dispatch connects as; unset, it connects with no credential. A set but unusable seed refuses startup." +
				" The seed file takes precedence. Dispatch trims its contents. If NATS does not answer at startup or " +
				"rejects the credential, Dispatch still serves. Its NATS clients connect in the background and keep " +
				"retrying. " + fmt.Sprintf("Each client logs a rejected credential at ERROR at most once per %g-minute interval. ", natsconn.ReconnectErrorInterval.Minutes()) +
				"Dispatch refuses either variable set to nothing but whitespace, a file it cannot read or that " +
				"holds nothing but whitespace, and a seed that is no valid user seed, naming the variable and the " +
				"reason, never the path. It reads the seed once at start and hands it to the publisher, the outbox, the agent " +
				"conversation relay, the document rooms and each intake, so a file rewritten after start changes nothing for the " +
				"running process. When `redeliver-webhooks`, `ci-backfill` or `ci-lane` connects to NATS, it reads the seed once for that run. Dispatch reads the variable itself only when the seed file " +
				"variable is unset."},
		{Name: "NATS_SERVICE_TOKEN_FILE", Required: "no",
			Description: "File holding the platform identity token Dispatch presents to a NATS hub whose connections the auth service admits (user `service`, the token as the password): a token of an issuer the auth service trusts, such as a projected Kubernetes ServiceAccount token for the NATS audience, read afresh at each connect." +
				" The secrets broker uses the corresponding `BROKER_NATS_SERVICES` entry to grant Dispatch access. " +
				fmt.Sprintf("The hub ends each NATS login at most %g minutes after it began, and no later than the token's expiry; a hub that draws the length of each login can end one as soon as %g minutes after it began, or sooner on a token with less than %g minutes left. ",
					natscred.LoginLife.Minutes(), natscred.ShortestCalloutLife(natscred.LoginLife).Minutes(), natscred.LoginLife.Minutes()) +
				fmt.Sprintf("Dispatch starts to log in again at a moment that it draws for each login, %g minutes before that shortest end at the latest. An attempt probes only a token that expires no sooner than the token Dispatch presented, and an attempt that begins in that token's last %g minutes only a later token. Dispatch reconnects once the hub admits the probe, and the reconnect reads the file again. ",
					natscred.ServiceLoginRenewBefore.Minutes(), natscred.ServiceRenewBefore.Minutes()) +
				"Dispatch refuses any other NATS credential variable set with this file and names both variables; this variable or a seed variable set to nothing but whitespace refuses startup naming only itself (`<NAME> is set but empty`)."},
		{Name: "NATS_SERVICE_GOOGLE_AUDIENCE", Required: "no",
			Description: "Audience of the Google identity token this VM's metadata server mints, which Dispatch presents to a NATS hub whose connections the auth service admits, as `NATS_SERVICE_TOKEN_FILE` presents a file's. Set beside another credential variable, it refuses startup naming both; a seed variable or `NATS_SERVICE_TOKEN_FILE` set to nothing but whitespace refuses startup naming only itself (`<NAME> is set but empty`)."},
		{Name: "ENVOY_NATS_SOCKS5_PROXY", Required: "no",
			Description: "SOCKS5 proxy, as `host:port`, that every NATS connection Dispatch makes goes through, each server's host name handed to the proxy unresolved; unset, Dispatch dials NATS directly. A set proxy needs `ENVOY_ALLOW_REMOTE_NATS=1`, since the proxy chooses the server. A deployment that reaches NATS through a tailnet sidecar's SOCKS5 server (tailscaled's `TS_SOCKS5_SERVER`) sets it." +
				" At startup, Dispatch rejects a malformed proxy address or an address that contains an nkey seed. " +
				"The error gives the setting name, not its value."},
		{Name: "ENVOY_MESSAGE_ID_KEY_FILE", Required: "no",
			Description: "Path to the optional shared message ID key file. It must contain exactly 64 lowercase ASCII hexadecimal bytes, representing 32 random bytes, with no whitespace or newline. An empty path, unreadable file or malformed key refuses startup even without a NATS credential or with DISPATCH_NATS_DISABLED=1." +
				" Each NATS client reads the key once and retains it across retries and reconnects. Its startup INFO line reports availability and, when present, the first 12 lowercase hexadecimal digits of SHA-256 over the file's raw bytes, never the key or path." +
				" Unset, Dispatch keeps the existing storage ID form. Mount the key only after every reader supports keyed storage IDs; removing it still requires reader-compatible releases."},
		{Name: "ENVOY_NATS_REPLICAS", Default: "`1`", Required: "no",
			Integer:     natsReplicasRule,
			Description: "The replica count of the webhook redelivery bucket, a whole number from 1 to 5. Unless `ENVOY_STREAMS_OPERATOR_MADE=1`, a redelivery sweep creates its bucket at this count or raises one it finds with fewer copies when it opens the bucket. More than 1 needs a clustered NATS. `redeliver-webhooks` reads it too. Any other value refuses startup."},
		{Name: "ENVOY_STREAMS_OPERATOR_MADE", Required: "no",
			Description: "Set to `1` and Dispatch makes no stream or bucket: it opens the webhook redelivery bucket as the topology Job (`envoy-infra topology apply`) made it from its table, without creating it or raising its replicas. A missing bucket fails the sweep's open, naming the bucket and the topology Job; the next sweep tries again. `0` or unset lets the sweep create or raise the bucket. In either mode the writer of the private-projects bucket only opens the bucket the topology Job made; a missing one waits for it, and with `1` the wait names the bucket and the topology Job, at least once a minute. Dispatch never creates or changes `ENVOY_NOTIFICATIONS` and runs no stream keeper in either mode. In either mode, startup reads the notification stream. It first tries each server of its NATS address list for up to five seconds, and begins no new try once 12 seconds have passed; with `NATS_SERVICE_GOOGLE_AUDIENCE`, reading the Google credential can add up to ten seconds to a try. It then waits up to five more seconds for the connection and the read together: a confirmed missing stream refuses startup before any port binds, naming a restart of the hub's session listener (`envoy-nats-listener`), whose start makes the stream; an unavailable connection or read is logged and Dispatch serves. Any other value refuses startup."},
		{Name: "DISPATCH_NATS_DISABLED", Required: "no",
			Description: "Set to `1` to run without NATS: no event is published, and the agent conversation relay, webhook redelivery and the writer of the private-projects bucket are off." +
				" The database and live-socket paths still serve without a NATS connection." +
				" The processes of a deployment coordinate their document rooms over NATS, so with it set run one Dispatch process on a database." +
				" GitHub deliveries reach Dispatch only through NATS, so with it set Dispatch finds no new merges or deploy runs."},
		{Name: "DISPATCH_SESSION_COPY_FORM", Required: "no", Default: "off",
			Description: "Set to `on` to store each message for one session on `notifications.dispatch.agent.<project>.<session>`, with `_` for an event of no project." +
				" Unset or empty, each goes to the session's inbox, `notifications.agent.<session>`. Any other value refuses startup." +
				" Set it only once every listener of the stack reads the project addresses when it hands a session's messages on, and applies the rule for a session with no record." +
				" Every reader, and the build you would roll back to, must read the new subject too." +
				" At `" + sessionDeliverySetting + "=" + sessionDeliveryEnvoy + "` what Dispatch sends to one session, such as a direct message or a mention, goes to the new subject also while this is unset."},
		{Name: machineIDSetting, Required: "no",
			Description: "The machine id that keys Dispatch's NATS grant: the id of the secrets broker's `BROKER_NATS_SERVICES` entry `dispatch/<machine id>` or of the hub's static Dispatch user. The outbox's own NATS connection takes its inbox under `_INBOX_envoy.dispatch.<machine id>.outbox`, which that grant alone admits, so the id must be the grant's: under another, the server refuses the outbox's subscriptions and Dispatch reports itself not ready and sends no event." +
				" Unset, the outbox's connection takes its answers under `_INBOX.`, which Dispatch's grant admits too and where a session can publish, so the outbox sends one publish at a time and no fast batch, whatever `" + outboxLaneWindowSetting + "` says; Dispatch logs one Warn line at startup, and `/healthz` reports `outbox_one_at_a_time` true." +
				" A value that holds a wildcard, a space, a percent sign, a double quote, a character that does not print, such as a control character or U+200B, or a byte that is not UTF-8, refuses startup, and so does one whose durable name `listener-<machine id>` is over NATS's 255-byte limit or is `listener-ci-repairs`, which the CI repair reader owns." +
				" At `" + roleDeliverySetting + "=" + roleDeliveryService + "` the id is required and is that of the broker's entry: Dispatch asks the role service on `envoy.roles.v1.send.dispatch.<machine id>` and takes the answers under `_INBOX_envoy.dispatch.<machine id>.roles`." +
				" The role service takes no dot in it, so an unset id or one with a dot then refuses startup, `config check` and `migrate`." +
				" `" + sessionDeliverySetting + "=" + sessionDeliveryEnvoy + "` holds the id to the same rule, and takes its answers under `_INBOX_envoy.dispatch.<machine id>.endpoints` and `.publisher`."},
		{Name: roleDeliverySetting, Default: "`" + deliveryListener + "`", Required: "no",
			Description: "How Dispatch sends a comment, a message or an event to a role: `listener` through the Envoy listener and the notification stream, or `service` through Envoy's role service, on a NATS connection of its own. `service` needs `ENVOY_MACHINE_ID`, and it refuses startup beside `DISPATCH_NATS_DISABLED=1`." +
				" At `service` a message that the role service does not take waits and is tried again; it never goes to the listener instead. " +
				"Dispatch then logs `dispatch outbox: role sends wait`, and at ERROR `dispatch outbox: role sends are not taken`, with its reason: for a right that the deployment lacks at once, and for a service that does not answer after five minutes. " +
				"Any other value refuses startup, `config check` and `migrate`."},
		{Name: sessionDeliverySetting, Default: "`" + deliveryListener + "`", Required: "no",
			Description: "How Dispatch reads sessions and their follows, and sends each message to one session: `listener` through the Envoy listener's routes, or `envoy` through Envoy's public interfaces: the presence records, the endpoints for Dispatch that a listener serves at `ENVOY_DISPATCH_ENDPOINTS=on`, and the notification stream." +
				" `envoy` needs `ENVOY_MACHINE_ID`, and it refuses startup beside `DISPATCH_NATS_DISABLED=1`. A process that runs `api` or `worker` then opens two more NATS connections." +
				" What such a process may not do yet stands in `missing` of `/readyz` as `session_endpoint_replies` or `session_presence`, and Dispatch logs `dispatch: NATS access is missing` at ERROR with that name." +
				" There, a session reads live until 5 minutes after its last record and gone after 1 hour, whatever `ENVOY_SESSION_LIVE_WINDOW` and `ENVOY_SESSION_GONE_HORIZON` say." +
				" Any other value refuses startup, `config check` and `migrate`."},
		{Name: nativeFollowersSetting, Required: "no", Default: "off",
			Description: "Set to `on` where sessions can be on Envoy's native path, which no listener knows. It needs `" + sessionDeliverySetting + "=" + sessionDeliveryEnvoy + "`." +
				" The list of who follows an issue or a document then also holds native sessions, and a person can ask for their removal. A write's answer names the ones that get its event, in `write_recipients`." +
				" A process that runs `api` opens one more NATS connection for both, and asks Envoy's fan-out on it." +
				" While NATS has not given it the answers of fan-out, `fanout_replies` stands in `missing` of `/readyz`. `/healthz` reports the setting as `native_followers`." +
				" Turn it on for a stack only once fan-out and the read service serve there, and each of its brokers runs `legion-envoy` 83.1.0 or later: without fan-out every list of followers answers 503 and a write's answer says `known: false`, and without the read service no stopped agent's claim gets free." +
				" The read service writes the presence of native sessions. While it is away, and for 5 minutes after it is back, Dispatch takes no session for stopped because of an old or missing presence:" +
				" another agent's claim of that session's issue answers 503, or the 409 of a running holder where that agent may not see the session, and the issue, the lists and the route read `unknown`." +
				" At `off` or unset, an old presence frees a claim whatever the read service does. Any other value refuses startup, `config check` and `migrate`, and so does `on` without `" + sessionDeliverySetting + "=" + sessionDeliveryEnvoy + "`."},
	},
})

const (
	machineIDSetting       = "ENVOY_MACHINE_ID"
	deliveryListener       = roleresolution.DeliveryListener
	roleDeliverySetting    = roleresolution.RoleDeliverySetting
	roleDeliveryService    = roleresolution.RoleDeliveryService
	sessionDeliverySetting = "DISPATCH_SESSION_DELIVERY"
	sessionDeliveryEnvoy   = "envoy"
	nativeFollowersSetting = "DISPATCH_NATIVE_FOLLOWERS"
)
