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
			Description: "The replica count of the webhook redelivery bucket and of the private-projects bucket, a whole number from 1 to 5. A redelivery sweep, and the writer of the private-projects bucket, creates its bucket at this count or raises one it finds with fewer copies when it opens the bucket. More than 1 needs a clustered NATS. `redeliver-webhooks` reads it too. Any other value refuses startup."},
		{Name: "DISPATCH_NATS_DISABLED", Required: "no",
			Description: "Set to `1` to run without NATS: no event is published, and the agent conversation relay, webhook redelivery and the writer of the private-projects bucket are off." +
				" The database and live-socket paths still serve without a NATS connection." +
				" GitHub deliveries reach Dispatch only through NATS, so with it set Dispatch finds no new merges or deploy runs."},
		{Name: roleDeliverySetting, Default: "`" + roleDeliveryListener + "`", Required: "no",
			Description: "How Dispatch sends a comment, a message or an event to a role: `listener` through the Envoy listener and the notification stream, or `service` through Envoy's role service, on a NATS connection of its own. `service` needs `ENVOY_MACHINE_ID`." +
				" At `service` a message that the role service does not take waits and is tried again; it never goes to the listener instead. " +
				"Dispatch then logs `dispatch outbox: role sends wait`, and at ERROR `dispatch outbox: role sends are not taken`, with its reason: for a right that the deployment lacks at once, and for a service that does not answer after five minutes. " +
				"Any other value refuses startup, `config check` and `migrate`."},
		{Name: machineIDSetting, Required: "no",
			Description: "The id of this Dispatch in the NATS auth service, as its `dispatch/<id>/*` entry in `BROKER_NATS_SERVICES` writes it. Dispatch reads it at `DISPATCH_ROLE_DELIVERY=service` alone, and there it is required: " +
				"it asks the role service on `envoy.roles.v1.send.dispatch.<id>` and takes the answers under `_INBOX_envoy.dispatch.<id>.roles`. " +
				"An unset id, or one that holds a dot, a wildcard or a space, then refuses startup, `config check` and `migrate`."},
	},
})

const (
	roleDeliverySetting  = "DISPATCH_ROLE_DELIVERY"
	roleDeliveryListener = "listener"
	roleDeliveryService  = "service"
	machineIDSetting     = "ENVOY_MACHINE_ID"
)
