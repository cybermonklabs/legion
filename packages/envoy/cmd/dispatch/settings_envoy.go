package main

const (
	historicalPositionURLSetting   = "DISPATCH_HISTORICAL_MAIL_POSITION_URL"
	historicalPositionTokenSetting = "DISPATCH_HISTORICAL_MAIL_POSITION_TOKEN_FILE"
)

var _ = declareSettingGroup(settingGroup{
	Order: 60,
	Settings: []setting{
		{Name: "ENVOY_URL", Default: "`" + defaultEnvoyURL + "`", Required: "no",
			Description: "Base URL of the Envoy listener Dispatch delivers mentions and messages through and reads live sessions from: an absolute http(s) URL. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone." +
				" The dashboard uses this listener to display live agent titles."},
		{Name: "ENVOY_TOKEN", Required: "no",
			Description: "Bearer token Dispatch sends on every Envoy listener call; unset, it sends none. Beside Dispatch's identity (`ENVOY_ACCOUNT_TOKEN_FILE` or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE`) it is sent only on a read or an unsubscribe whose identity token the listener did not take on two tries (401, or a token that could not be read): a listener that does not verify Dispatch's account yet, as one of the release before does while a deploy rolls it. Sends and role publishes never use this shared token. Each carries the source `dispatch`. A role publish also carries the post it delivers. The listener accepts that source and post from Dispatch's identity alone." +
				" If the listener uses `ENVOY_API_TOKEN`, configure the same bearer value here for shared-token " +
				"calls."},
		{Name: "ENVOY_ACCOUNT_TOKEN_FILE", Required: "no",
			Description: "File holding Dispatch's own projected Kubernetes service-account token for the Envoy listener's audience, which every listener call presents as its bearer in `ENVOY_TOKEN`'s place. The listener verifies it and takes every send's source `dispatch`, and a send's role mark, from that account alone (`ENVOY_DISPATCH_PRINCIPAL`): every message and mention is sent on it alone, and one for a `role:` route carries its role, so the session that takes the role from the one Dispatch sent it to receives it and may answer it. When a `role:` route's attempt names a stopped session whose Legion daemon the listener says takes the send, Dispatch sends to that session with no role mark, still on it alone. A message or mention for a `role:` route that no live session holds, whose project's Legion daemon answers for its stopped agents, is published for the role on it alone too, carrying the source `dispatch` and the post it delivers, which the listener takes from that account alone, whether the listener hands it to the role's stopped agent or keeps it for the role. The file is read at each call, and once more after a 401 or a read that failed, so the kubelet's rotation of it needs no restart; a token whose own expiry has passed, or is ten seconds away, is not presented. With neither it nor `ENVOY_ACCOUNT_GOOGLE_AUDIENCE`, every message and mention is refused, its attempt recording why (deploy/README.md, \"Dispatch's identity at the Envoy listener\"). In the cluster it is the projected-token volume's path."},
		{Name: "ENVOY_ACCOUNT_GOOGLE_AUDIENCE", Required: "no",
			Description: "On Google Cloud, the audience of the identity token Dispatch's machine's service account presents to the Envoy listener in `ENVOY_TOKEN`'s place: the listener's `ENVOY_OIDC_GOOGLE_AUDIENCE`, with that account's address its `ENVOY_DISPATCH_PRINCIPAL` and among its `ENVOY_OIDC_GOOGLE_ACCOUNTS`. The metadata server mints the token, which Dispatch keeps until ten seconds before its own expiry. A machine no Google metadata server answers for has no identity, and every message and mention is then refused, never sent on another credential. Set it or `ENVOY_ACCOUNT_TOKEN_FILE`, not both: both refuse startup."},
		{Name: historicalPositionURLSetting, Required: "no",
			Description: "Base URL of the full Envoy listener that confirms a historical mailbox position. Set beside `DISPATCH_HISTORICAL_MAIL_POSITION_TOKEN_FILE`."},
		{Name: historicalPositionTokenSetting, Required: "when `DISPATCH_HISTORICAL_MAIL_POSITION_URL` is set",
			Description: "Path to the same Dispatch service account's projected token for the full listener's historical mail audience."},
		{Name: "ENVOY_SESSION_LIVE_WINDOW", Default: "`5m`", Required: "no",
			Description: "How long after its last registration a session counts as live, as a positive Go duration. Dispatch judges a role route's holder by it, as the Envoy listener judges every session: within it the holder is live and the event is forwarded. Give the listeners of a deployment and Dispatch the same value, or Dispatch calls a holder the listener still serves lapsed, and the other way round. A value that is not a positive duration refuses startup; one no Go duration can be read from is a warning and the default."},
		{Name: "ENVOY_SESSION_GONE_HORIZON", Default: "`1h`", Required: "no",
			Description: "How long after its last registration a session reads unresponsive before it reads gone, as a positive Go duration. One no longer than `ENVOY_SESSION_LIVE_WINDOW` leaves no unresponsive state. Dispatch holds an ordinary role-routed event pending for an unresponsive holder, with its claim untouched, and keeps the event for the role's next holder, for about three hours, once this one is gone. Give the listeners of a deployment and Dispatch the same value, or the two can disagree about whether a stalled holder is gone: Dispatch can keep an event for a next holder while the listener still calls the old one unresponsive and leaves it the role. A value that is not a positive duration refuses startup; one no Go duration can be read from is a warning and the default."},
	},
})
