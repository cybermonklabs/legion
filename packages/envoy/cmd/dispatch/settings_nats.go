package main

var _ = declareSettingGroup(settingGroup{
	Order: 40,
	Settings: []setting{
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
			Description: "The webhook redelivery bucket's replica count, a whole number from 1 to 5. A sweep creates the bucket at this count or raises one it finds with fewer copies when it opens the bucket. More than 1 needs a clustered NATS. `redeliver-webhooks` reads it too. Any other value refuses startup."},
		{Name: "DISPATCH_NATS_DISABLED", Required: "no",
			Description: "Set to `1` to run without NATS: no event is published, and the agent conversation relay and webhook redelivery are off."},
	},
})
