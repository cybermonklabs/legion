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
			Description: "The replica count of the webhook redelivery bucket and of the private-projects bucket, a whole number from 1 to 5. A redelivery sweep, and the writer of the private-projects bucket, creates its bucket at this count or raises one it finds with fewer copies when it opens the bucket. More than 1 needs a clustered NATS. `redeliver-webhooks` reads it too. Any other value refuses startup."},
		{Name: "ENVOY_CONSUMER_NAMES", Default: "`fixed`", Required: "no",
			Description: "How Dispatch's three held durables name their consumers, the delivery intakes' `delivery-events` and `delivery-jobs` and the Legion state intake's `legion-state-events`: `fixed` keeps each durable's one fixed name, as every release before the setting did; `fresh` gives each creation a physical name of its own, `<durable>~<generation>`, never created again, behind a row per durable in the `intake_consumers` table (`dispatch/<durable>`), and connects each generation's calls on a connection named for it (`dispatch-intake/<durable>/<generation>[/<old generation>]`, `dispatch-cleanup/<durable>/<generation>`), which the NATS auth service grants that generation's consumer calls alone. A hub's static Dispatch user is granted no generation whatever its connections are named, so `fresh` needs Dispatch to connect through the auth service (`NATS_SERVICE_TOKEN_FILE` or `NATS_SERVICE_GOOGLE_AUDIENCE`). In `fresh` an intake delivers nothing, and says why at ERROR, until the table's `envoy.sentinel/dispatch` row holds `{\"key\":\"envoy.sentinel/dispatch\",\"family\":\"dispatch\",\"cutover\":\"done\"}` and its own durable has a row, which the cutover writes; a missing table, row or sentinel is a refusal, never a fall back to `fixed`. In `fixed` the server reads that sentinel row alone and writes nothing to the table: at start, where it refuses to start once the row reads `done`, naming this setting, since the fixed names must not run over durables the cutover converted (a missing table or row, or a row not `done`, starts it; a database it cannot reach, a read Postgres refuses, or a row at that key that is no sentinel of Dispatch's, is read again until it answers); before each take-over of a durable, which a `done`, or a row it could not read, stops before it deletes or creates anything, a `done` making the server exit; and after each reconnect of its database or NATS, reading again until it answers, where a `done` makes it exit. The mode is logged at start and reported as `consumer_names` on `/healthz`. Read once at start: only a restart changes it. Any other value refuses startup, naming it."},
		{Name: "ENVOY_STREAMS_OPERATOR_MADE", Required: "no",
			Description: "Whether the deployment's streams are made by its operator rather than by Dispatch's start. This release reads it for one purpose: Dispatch writes its value, exactly as given (unset is empty), on the `dispatch: consumer names` line, beside `mode`, before it first connects to NATS, so a deploy's mode check reads both from that one line."},
		{Name: "DISPATCH_NATS_DISABLED", Required: "no",
			Description: "Set to `1` to run without NATS: no event is published, and the agent conversation relay, webhook redelivery and the writer of the private-projects bucket are off." +
				" The database and live-socket paths still serve without a NATS connection."},
	},
})
