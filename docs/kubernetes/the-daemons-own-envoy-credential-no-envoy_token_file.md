# The daemon's own Envoy credential: no `envoy_token_file`

A daemon under `runtime: kubernetes` may leave `envoy_token_file` out where `runtime.kubernetes.agent_secrets.exchange_audience` is set (`checkKubernetesKeys`, `packages/daemon/internal/config/kubernetes.go`).
Then no pod is handed the Envoy bearer: a launch carries no `ENVOY_TOKEN`, and no role is told `ENVOY_TOKEN_FILE`.
Each role's Envoy client trades the pod's exchange identity for a broker token of the role's own session, as it does for Dispatch under `dispatch_token_broker`.
Without `exchange_audience` the file is required, because no pod would have any credential for the listener.
[`controller_only_exchange`](the-controllers-own-dispatch-credential-controller_only_exchange.md#the-controllers-own-dispatch-credential-controller_only_exchange) without `dispatch_token_broker` keeps the file required.
A daemon that names the file presents the bearer on its own calls and hands each pod a copy.

A pod's volumes are fixed when the pod is created, so a pod built before `exchange_audience` was set carries no exchange identity.
A role relaunched into such a pod by a daemon that holds no bearer would have no credential for the listener at all, so that launch is refused before anything of the pod is touched: `pod <name> carries no exchange identity and envoy_token_file is not set, so its role would hold no credential for the Envoy listener; its update round replaces it` (`runtime.ErrAwaitingPodRound`; `listenerCredential`, `packages/daemon/internal/runtime/sandbox/relaunch.go`).
The supervisor waits for the round, charging the claim nothing, as it waits for a Dispatch launch under `dispatch_token_broker` with no transition file.
There is no transition token for the listener: a project at work that cannot wait for its rounds keeps `envoy_token_file` until every pod carries the identity, and removes it then.

The daemon's own calls to the listener present its own broker token: the outbox's publishes, the role lookups and clean stops of its supervisor, and the controller sweep's probe (`Config.ListenerPresentsBrokerToken`; `listenerCredentialOf`, `packages/daemon/internal/daemon/daemon_credentials.go`).
The token is traded with the same pod identity, the same broker client and the same renewal as [the daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker), for the session `legion-daemon:<PROJECT>` (`settleCredentials`).
The daemon's pod therefore needs the identity variables and the `BROKER_EXCHANGE_ACCOUNTS` entry that `dispatch_token_broker` needs, with or without that setting.
A daemon that sets both makes one trade at boot, and its Dispatch and listener calls present the same token.
The first trade, its refusals and its renewal are those of the Dispatch credential: each refusal opens with `envoy_token_file is unset beside runtime.kubernetes.agent_secrets.exchange_audience`, or with both settings where both apply.

Each listener call carries `Authorization: DPoP <token>` and a proof of the call's URL (`cipherclient.NewTokenTransport`, `packages/envoy/cipherclient`), and follows no redirect (`notify.NewWithTransport`, `controller.ProberOptions.Transport`).
The listener checks that URL against its own `ENVOY_PUBLIC_URL`, so `envoy_url` must be that origin, and the listener must take broker tokens (`ENVOY_AGENT_SECRETS_URL` and the settings beside it, `packages/envoy/cmd/listener/brokerauth.go`); a listener without them that has a bearer of its own answers the token `401`.
So the boot, after its first trade, reads the project's controller role at the listener with the token.
It waits out a listener that does not answer, or answers `429`, `502`, `503` or `504`, and no boot budget bounds that wait, but a refusal of the secrets broker that no retry cures, which the token transport answers when it trades again for the lookup, refuses the boot in the broker's words (`tradeTransient`).
The boot goes on only on an answer the listener gives behind its credential check: a holder, no holder (its `404` naming the role unclaimed), or a `500`, which only its route handlers write.
Every other answer refuses the boot, naming `envoy_url` and `ENVOY_PUBLIC_URL` (`listenerCredentialOf`): a `401` or `403`, and a redirect or a body that is not the listener's, which is a server at `envoy_url` that is not the listener.
Without that check, every listener call the daemon makes would fail and no line would say why.
An open listener without the broker settings, one that checks no credential at all, admits the request with no check of the token (`credentialNoneBrokerToken`, `packages/envoy/cmd/listener/apiauth.go`), so the boot's check does not catch it.
The boot then logs `legion daemon's Envoy listener credential` with `credential=broker` and the `session`, and never a token.
A daemon that presents the bearer logs no such line.

A listener answers a broker token that the broker no longer holds as live, one a revoke ended, `401` with `code` `BROKER_TOKEN_NOT_ACTIVE`, as Dispatch does (`refuseBrokerToken`, `packages/envoy/cmd/listener/apiauth.go`).
After that complete refusal the presentation is invalidated or already superseded; the next request uses the current token and trades only when it must.
So a revoked token costs one failed call rather than every call until the renewal comes due.
Every other refused credential gets the plain `401`.

The listener holds a broker token to the session it names, and takes a Legion daemon's own token for what the shared bearer allows it (`daemonCaller`):
a token whose session is `legion-daemon:<P>`, under the named project scope, with the one project `P`, that carries the broker's Legion status, the scope `legion-status` that Dispatch reads a daemon's token by too.
The secrets broker grants that status only to a daemon's own `BROKER_EXCHANGE_ACCOUNTS` entry, one that names project `P` and fixes the session `legion-daemon:<P>` (`isLegionDaemon`, `packages/envoy/internal/cipher/identity/kubernetes/pods.go`), so only that entry mints the token.
The secrets broker gives a session that opens `legion-daemon:` only as the fixed session of an entry, which the broker reserves for that entry's own account from its start.
It refuses such a name in every request that names its own session, and in every pod-session registration (`DaemonNamed`, `packages/envoy/internal/cipher/exchange/exchange.go`).
A token without the status gets only what any other session's token gets, whatever its session, scope and projects: a self-named `legion-daemon:<P>` token that an older broker minted, and the token of an entry that fixes such a session and is not a daemon's own account entry, such as a Google machine's.
The daemon's own token may make the daemon's clean stop of another session's registration, a `DELETE /v1/sessions/<session>` that names `if_not_registered_after`, so a role whose process ended is still `gone` at once.
The stop's moment is the daemon's own clock when the process ended, and the listener takes it only up to five minutes past its own clock (`daemonCleanStopSkew`), which catches a daemon whose clock runs well ahead.
That bound does not narrow what the token can do: a stop dated at the listener's now removes every registration written before the request arrives, so a daemon's token can remove the current registration of any session, of any project, as the shared bearer can.
Only a later narrowing to sessions of the daemon's own project, which needs the listener's session record to carry its projects, will bound that.
Its unconditional delete of another session, a delete that names only `client_instance_id`, and a stop dated more than five minutes ahead are refused `403`.
The listener's sender limit does not count the notices its token sends (`senderLimit.take`, `packages/envoy/cmd/listener/sender_limit.go`): the token would name `legion-daemon:<P>` as their sender, and the daemon's whole outbox would then be held to one session's limit.
The listener recognises the daemon by that token's session, project and Legion status alone, not by the projects of the session it stops.

Roll a deployment onto the daemon's own token in this order: the secrets broker (`cipherd`) of this release, then a listener of this release, then a daemon with no `envoy_token_file`.
The broker goes first, since an earlier broker lets a caller name a `legion-daemon:` session for itself, which this release's broker refuses.
The listener must be of this release, which takes a daemon's own token (`daemonCaller`), before a daemon leaves `envoy_token_file` out.
A listener of an earlier release that takes broker tokens answers the boot's role lookup, so the boot goes on, but that listener then refuses every clean stop `403` (`sessionNotBound`) and counts every notice under the session `legion-daemon:<P>`, refusing the notices past the sender limit `429`.
