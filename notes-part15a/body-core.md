## Outcome

Somebody who sets up the NATS hub's login with `gcp:EnvoyLogin` hears of three more wrong values before anything deploys. Two refusals now also name the right thing to change.

## Why

INFRA-9351. The [approving review of #22914](https://github.com/cybermonklabs/legion/pull/22914#pullrequestreview-6589618123) lists these points for the next change. INFRA-10180 builds a component for AWS on the same core, so they come before it.

## Change

- **Each issuer in `BROKER_K8S_OIDC_ISSUER` has to be an `https` address,** also where the setting lists several clusters by name. The program takes from that address the keys by which it checks a token. Before, only the issuer of AWS roles had to be one.
- **A `databaseUrl` with a `#` is refused.** A password could stand behind it and would have become a plain setting. `gcp:EnvoyLogin` never gives such an address, but a component for AWS can.
- **The names of the new servers are checked like those of the others.** An empty `BROKER_NATIVE_NATS_SERVER_NAMES` is refused. Where the setting is missing beside `nativeNatsUrls`, the preview warns. In both cases the login ends no connection at the new servers, and before only its log said so.
- **The refusal of an `@` behind the host in `databaseUrl`** now says that another `@` can stand only in the query, as `%40`. Before, it advised a form that the same check refuses in the database's name.
- **A value with `$(` or `$$` is refused under the operator's own name for it,** such as `natsAudience`. Before, the message named the program's setting.

The guides of the component come later, in the pull request that brings the program. They will also say what the `connection-cut` entry needs where the hub takes tokens of two clusters.

## Contract change census

| Contract | Written by | Read by | What the reader needs |
| --- | --- | --- | --- |
| The inputs of `envoy-infra:gcp:EnvoyLogin` | an operator's stack | this component | nothing for a setup that works. An `http` issuer of a cluster or an empty `BROKER_NATIVE_NATS_SERVER_NAMES` is refused now |
| `core.EnvoyLoginWorkload.CutWarning`, with a second argument: whether the setup has `nativeNatsUrls` | `infra/core` | `gcp:EnvoyLogin`, and the component of INFRA-10180 | that component has to pass the argument |
| `core.EnvoyLoginWorkload.Input`, new: the operator's name for a setting | `infra/core` | `gcp:EnvoyLogin` | nothing |

## Not proven

- No run starts the component on a real cluster, and no Envoy image has an `envoy-login` that answers yet.
- Whoever gives `nativeNatsUrls` as an empty list also gets the warning about the new servers' names, since the preview may not know the list yet.
- Left for later, from the same review: some wrong settings are still refused only by the program, such as a server named twice. The preview checks no value while one of the addresses is unknown. And the Deployment does not wait for its NetworkPolicy.

## Verification

Every test ran on the build machines.

- **All labels that the change reaches** (run `20270102T113753Z-55d3772d5fd8-f42e`): `core_test`, the whole `gcp_test`, `gazelle_test`, `airlock_mutants_apply_test` and `changelog_fragments_test`. 37 of 37 pass, with the check of the guides. The run was at `55d3772d5fd8`, which has the code of `1c493af8b598` and the later guides on top.
- **A list of two clusters** goes through the reader that the program shares with Cipher (`TestEachLoginSetupIsOneThatTheProgramReads`).
- **Red without the rules, `93050568349e`** (run `20270102T114917Z-93050568349e-a6b1`): eight checks fail in five tests of the core and the component. Four wrong values get no error, the warning about the new servers is missing in the core and in the preview, and two refusals have their old words.

Chain: none, this stands on `main` (`@MAIN@`), after #22914.
Checks: `dispatch results --issue INFRA-9351`, at `@HEAD@`.
