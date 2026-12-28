package main

import (
	"fmt"

	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
)

var _ = declareSettingGroup(settingGroup{
	Order: 40,
	Settings: []setting{
		{Name: "NATS_URLS", Default: "`envoy.natsUrls` from `envoy.json`", Required: "no",
			Description: "Comma-separated NATS server URLs; a URL after the first that carries a user name or password names its scheme (`nats://`, `tls://`, `ws://` or `wss://`), and a comma in a credential is written `%2C`. Set, it overrides `envoy.json`; set but empty, it refuses startup." +
				" Dispatch refuses a malformed list and gives the position of the rejected URL."},
		{Name: "ENVOY_ALLOW_REMOTE_NATS", Required: "no",
			Description: "Set to `1` to let Dispatch reach a NATS server that is not on this machine; without it Dispatch refuses one." +
				" If this setting disallows a URL, the refusal gives that URL's position in the list: `NATS server URL <n> of <m> names another machine`."},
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
			Description: "File holding the platform identity token Dispatch presents to a NATS hub whose connections the auth service admits (user `service`, the token as the password): a token of an issuer the auth service trusts, such as a projected Kubernetes ServiceAccount token for the NATS audience, read afresh at each connect. Set beside a seed variable, it refuses startup naming both." +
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
			Description: "The webhook redelivery bucket's replica count, a whole number from 1 to 5. Unless `ENVOY_STREAMS_OPERATOR_MADE=1`, a sweep creates the bucket at this count or raises one it finds with fewer copies when it opens the bucket. More than 1 needs a clustered NATS. `redeliver-webhooks` reads it too. Any other value refuses startup."},
		{Name: "ENVOY_STREAMS_OPERATOR_MADE", Required: "no",
			Description: "Set to `1` before the hub's broker sets `BROKER_NATS_STREAMS_OPERATOR_MADE=true`, which removes stream create, update, delete and restore permissions from non-operator clients. Dispatch then opens the webhook redelivery bucket as the operator made it, without creating it or raising its replicas. A missing bucket fails the sweep's open, naming the bucket and `envoy-infra streams update`; the next sweep tries again. `0` or unset lets the sweep create or raise the bucket. Dispatch never creates or changes `ENVOY_NOTIFICATIONS` and runs no stream keeper in either mode. In either mode, startup waits up to five seconds to connect and then up to five seconds to read the notification stream: a confirmed missing stream refuses startup before any port binds; an unavailable connection or read is logged and Dispatch serves. Provision the streams before starting Dispatch in operator-made mode, then enable the broker setting only after every program beside the auth service runs in this mode. Any other value refuses startup."},
		{Name: "DISPATCH_NATS_DISABLED", Required: "no",
			Description: "Set to `1` to run without NATS: no event is published, and the agent conversation relay, webhook redelivery and the writer of the private-projects bucket are off." +
				" The database and live-socket paths still serve without a NATS connection." +
				" GitHub deliveries reach Dispatch only through NATS, so with it set Dispatch finds no new merges or deploy runs."},
	},
})
