## Outcome

Once Envoy's image has the program `envoy-login`, somebody who runs Envoy on a GKE cluster of their own starts it with one component, `gcp:EnvoyLogin`. It works with Cipher, or with a sign-in service of their own.

## Why

INFRA-9351. The hub's login leaves Cipher and becomes a program of its own. Before the login's code leaves Cipher, everybody who runs a hub needs a way to start that program. INFRA-10180 writes a component for AWS and a compose file from the same core.

## Change

- **The component `gcp:EnvoyLogin`** makes a Deployment of three copies with its account, a Service for the program's routes, a NetworkPolicy, a PodDisruptionBudget and a PodMonitoring. It gives the program its settings, its tokens and the three seeds from a Secret that the operator makes. A copy gets 2 processors and 2Gi of memory where the operator names nothing else.
- **What no platform changes stands in `infra/core/envoy_login.go`:** the copies, ports and times, the settings, the tokens, and `envoy-login migrate` in an init container where there is no Cipher.
- **The core also fits AWS,** for the component of INFRA-10180. It takes the audience of the tokens that Kubernetes signs, or that of AWS roles' tokens with their issuer. The database's address is an entry of the Secret, or a plain setting where it holds no password. Each setup gives the path of each token, because on AWS each token has a directory of its own. It also gives the size of a copy, because on AWS 2 processors need at least 4 GB.
- **A wrong input is refused by its name** before anything starts. `settings` takes only names that the program knows and that the component does not write itself. It also takes the settings of the other platform: the three of a cluster together or none of them, and the two for the roles of AWS together or neither.
- **Setups with which the program does not start are refused before they deploy,** in the preview where their values are known by then.
  - On GKE `settings` has to hold `BROKER_K8S_OIDC_ISSUER` and `BROKER_K8S_OIDC_AUDIENCE`, and the audience of the program's routes is not that of the hub.
  - The names of the hub's servers need a `connection-cut` entry in `BROKER_NATS_SERVICES`, and the entry needs the names. On GKE one such entry has to name the component's own account. An empty list of names is refused, so a login never stops ending connections in silence.
  - No server stands in both lists, `databaseId` is a UUID in its usual form, and `BROKER_NATS_HOLD_READ` is not `true`.
- **No secret becomes a plain setting.** A `databaseUrl` with a password, or with a query that cannot be read, is refused. So is `$(` or `$$` in a value on GKE, where Kubernetes would put another setting in its place.
- **The issuer of AWS roles' tokens is an `https` address,** since the program takes from it the keys by which roles get in.
- **No audience serves the hub and another service.** Whoever got such a token from the program could sign in to the hub with it.
- **The preview warns** where the names of the hub's servers are missing, since such a login ends no connection.
- **The program records** (`programRecords`) are an entry of a ConfigMap that the operator makes. The component mounts it as a directory, so a running copy gets a change of it. An entry for Dispatch in `BROKER_NATS_SERVICES` needs them. A release of the program that does not know the file ignores the setting.
- **The names of the program's settings** stand in `internal/envoylogin/settingnames`, which imports nothing. So the plugin does not link Cipher's packages.
- **The guides come as a pull request of their own,** together with the program.

## The program is not there yet

No Envoy image has an `envoy-login` that answers. Whoever deploys the component today gets pods that do not start, and the changelog says so. Nothing of today uses the component, so its merge changes no running hub.

## Contract change census

| Contract | Written by | Read by | What the reader needs |
| --- | --- | --- | --- |
| The inputs of `envoy-infra:gcp:EnvoyLogin` and its output `serviceAccount` | an operator's stack | this component | nothing, it is new |
| The entries `callout.nk`, `account.nk`, `xkey.nk` and `database-url` of the Secret | the operator | the program's pods | the Secret stands before the component |
| The entry of the ConfigMap that `programRecords` names | the operator, with the same text as at Cipher | the program's pods | a release with #22819 reads it, an older one ignores it |
| The program's settings, by the names in `settingnames` | `core.EnvoyLoginWorkload.Env` | `envoy-login` | a release of the program that answers |
| `authCallout` and an entry of `users` | the operator, with the hub's values | the hub and this component | nothing, both forms are the hub's own |

## Not proven

- No AWS component uses the core's AWS form yet, so only the core's own tests show it.
- No run starts the component on a real cluster. INFRA-10180 does that on its own setup.
- **The settings that start with `ENVOY_LOGIN_`, and `BROKER_NATS_PROGRAM_RECORDS_FILE`,** are read by no test here, since their readers are not on `main`. All others go through the reader that the program shares with Cipher: seven setups of the core, and both setups of the component.
- In a rollout Cipher may briefly reach a copy that is closing. The program itself will keep its routes open for a moment, in a later pull request.

## Verification

Every test ran on the build machines.

- **All labels that the change reaches, at the head of this branch, `41997a88f09a`** (run `20270102T100239Z-41997a88f09a-b370`): `core_test`, `provider_test`, the whole `gcp_test`, `gazelle_test`, `changelog_fragments_test` and `airlock_mutants_apply_test`. 41 of 41 pass. `bun_test_semantic_line_breaks_guides` passed at `9f4e7c145e7b`, and no guide has changed since.
- **The three stored faults in full, at `9f4e7c145e7b`** (run `20270102T085507Z-9f4e7c145e7b-6b92`): each is caught by the test that it names. Since then only the lines around them changed.
- **Red without the rules of the second review, `206822d5dcb7`** (run `20270102T103209Z-206822d5dcb7-63f4`): 21 rows fail in the two tests of the core and the two of the component that refuse a wrong input. 19 get no error, and two get the old message about a password in the address.
- **Red without the refusals of the first review, and with its incomplete setups** (run `20270102T085656Z-27665591452e-ff64`): each new refusal's test fails, and the program's reader refuses both setups of the component for the missing `BROKER_K8S_OIDC_ISSUER`. It stops at that first fault, so this run does not show that it refuses the servers' names without `connection-cut` too.
- **Red without the program records** (run `20270102T075541Z-44ba5d75b48f-7f01`): the tests of the core and of the component that need them fail.
- **Red without the core** (run `20270102T054850Z-571969006ac2-8028`): seven of the eight core tests of that state fail. The eighth holds the list of settings against what the component writes. It fails when the component forgets one setting (run `20270102T063045Z-6e3400289530-b72d`).
- **Red without the component** (runs `20270102T062302Z-5aae4e54a178-5a22` and `20270102T062304Z-5aae4e54a178-4509`): all five `gcp` tests of that state and the schema test fail.
- **Red without the AWS form** (run `20270102T070506Z-8bd1bd2f9078-6c6f`): four core tests fail, each at the rows for AWS and for the plain address.
- **Red where `settings` refuses both platforms** (run `20270102T071326Z-e66f59946279-2838`): two core tests fail, in both directions.

Chain: none, this stands on `main` (`@MAIN@`).
Checks: `dispatch results --issue INFRA-9351`, at `@HEAD@`.
