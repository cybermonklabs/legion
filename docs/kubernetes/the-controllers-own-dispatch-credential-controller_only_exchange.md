# The controller's own Dispatch credential: `controller_only_exchange`

`controller_only_exchange: true` gives the daemon-launched controller a broker-traded Dispatch credential for its own session.
The setting defaults to false and reuses `runtime.kubernetes.agent_secrets.url` and `runtime.kubernetes.agent_secrets.exchange_audience`.
It adds no audience or broker address.

Without `dispatch_token_broker`, only the controller's pod projects the exchange token for that audience.
Only the controller is told the exchange identity and `DISPATCH_TOKEN_BROKER=1`, with no `DISPATCH_TOKEN_FILE` or shared Dispatch token in its launch.
The daemon registers the controller's actual session at the broker after its shim's hello.
That session is the daemon-chosen id for a fresh launch, the recorded id on resume, and a new id after fresh-session replacement.
No issue-pod session is registered for exchange under this setting.

Every pod keeps `agent-secrets-token`, the enrollment projection, and its agent-secrets key directory.
Issue pods and the daemon keep their configured Dispatch credential and Envoy bearer.
The controller still runs as `runtime.kubernetes.pod.controller_service_account`, and issue pods still run as `runtime.kubernetes.pod.service_account`.

Beside `dispatch_token_broker: true`, every pod already receives the exchange identity and every role already trades for its own Dispatch credential.
The controller-only setting then changes nothing, so it can remain on through a later global-broker cutover.

**Required keys.**
The loader accepts true only under `runtime: kubernetes`, with `runtime.kubernetes.pod.controller_service_account` and `runtime.kubernetes.agent_secrets.exchange_audience` (`resolveControllerOnlyExchange`, `packages/daemon/internal/config/stage3.go`).
The account key itself requires `controller: daemon`.
It must also name another account than the issue pods run as, `runtime.kubernetes.pod.service_account` or the namespace's `default` while that is unset, since the broker tells the controller's trade from an issue pod's by the account each pod runs as.
A missing account is refused with `controller_only_exchange needs runtime.kubernetes.pod.controller_service_account`, the issue pods' own account with `controller_only_exchange needs runtime.kubernetes.pod.controller_service_account to differ from runtime.kubernetes.pod.service_account`, and a missing audience with `controller_only_exchange needs runtime.kubernetes.agent_secrets.exchange_audience`, each followed by the reason.
Without the global broker, `envoy_token_file` remains required because no issue pod can trade for a listener credential.
The operator's pod environment may set none of `AGENT_SECRETS_MACHINE_IDENTITY`, `AGENT_SECRETS_MACHINE_TOKEN_FILE` and `DISPATCH_TOKEN_BROKER`, since it reaches the controller's pod too.

**Broker configuration.**
The controller's ServiceAccount needs its own `BROKER_EXCHANGE_ACCOUNTS` entry and the daemon's `BROKER_POD_REGISTRARS` entry must permit that account.
The controller still needs its enrollment grants under `BROKER_SERVICES`.
The setting declares no account or grant at the broker and changes no production configuration.

**Existing pods and rollback.**
Turning the setting on replaces no issue pod.
An existing issue pod keeps any exchange projection until replacement, and earlier broker registrations can remain valid until their retention expires; this setting does not revoke them.
Its next role launch is told no exchange identity and receives the existing shared Dispatch credential.
A running controller keeps its launch credential until its next launch.
At that launch, a controller pod lacking the required projection is replaced through the existing controller drift path.
The state API does not expose this daemon-only setting.
A release predating the key refuses it as unknown, so remove it from `legion.yaml` before rolling back to that release.
