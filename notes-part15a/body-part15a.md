## Outcome

An operator can give the NATS hub new login keys one server after another, and nobody is refused meanwhile. This pull request gives the hub's login the ability. The settings that switch it on, and the guide, come next.

## Why

INFRA-9351. The hub's file names three keys of its login: the one by which the login signs in, the one with which it signs its answers, and the one to which a server seals its question. A server takes new ones only when it restarts. So for a while some servers have the old file and some the new one. A login with one set of keys is then no use to one of the two groups, and every sign-in there fails.

## Change

- **One login can hold a second set of keys** (`Settings.Next`), with a connection of its own for each set. What belongs to one connection is now the type `hubLogin`. Everything else stays one: the limits, the answers, the counts.
- **A question is opened with either set, and the set that opened it signs and seals the answer.** A server sends its question to the whole queue, so the question of a restarted server can arrive over either connection.
- **The login is ready, and answers, as soon as the hub knows one of its sets.** It reports a refusal as an error only where the hub refuses both. Otherwise it writes one information line, such as "the hub doesn't know the next keys yet".
- **Its own refused tries cost nothing.** A server that does not know a key asks the login about it. The login refuses its own keys at once, with no read and no line in the log. `broker_nats_callout_decisions_total` counts them with the reason `own_key`.
- **The name of the connection says which sets a copy holds,** as in `envoy-broker-callout keys=AB3DEFGH levels=0-8`. An operator can so compare each copy with the hub's file before the first server restarts.
- **`BROKER_NATS_CLICKHOUSE_ISSUER` may be the signing key of neither set.** Before, only one was compared.

**Nothing gives a second set yet.** For Cipher two things change: the word `keys=` in the connection's name, and the quick refusal of its own key with the reason `own_key`. The changelog, the hub's guide and the table of the metrics say so.

## Contract change census

| Contract | Written by | Read by | What the reader needs |
| --- | --- | --- | --- |
| The name of the login's connection at the hub, with the new word `keys=` | Cipher's login | `natslevel.ParseOffer`, which reads the levels word by word; `callout-check.sh` and Cipher's tests, which compare the start of the name | nothing. A tool outside this repository that compares the whole name has to take the new word |
| The reason `own_key` of `broker_nats_callout_decisions_total` | Cipher's login | dashboards and alerts | nothing, unless one lists every reason |
| `natscallout.Settings.Next` | nobody yet | `natscallout.Start` | nothing, it is optional |

## Not proven

- No program gives a second set yet, so only the tests of `natscallout` show two sets at work.
- The change of keys is shown with the same login level in both files. A change that also raises the level comes with the pull request that adds the level.

## Verification

Every test ran on the build machines.

- **All labels that the change reaches, at the head of this branch, `4cde7114640e`** (run `20270102T124126Z-4cde7114640e-e1b3`): `natscallout_login_keys_test`, the whole `natscallout_test`, `natslogin_test` and `cipherd_test`, `airlock_mutants_apply_test`, `gazelle_test`, `changelog_fragments_test` and `bun_test_semantic_line_breaks_guides`. 69 of 69 pass.
- **The change of keys itself,** `TestTheKeysChangeServerByServer`: a hub of three servers under steady sign-ins. The new file reaches each running server, then one after another restarts. The first goes back to its old file and forward again, and a third copy joins in the middle. Nobody is refused at a server that runs, and at the end the old key opens no server.
- **Why an operator looks at the names first,** `TestACopyWithTheOldKeysAloneIsNoUseToARestartedServer`: a copy with the old set alone answers no question of a restarted server.
- **Red with three faults and the old name, `a5592a462e92`** (run `20270102T120450Z-a5592a462e92-cabf`): six of the seven new tests fail by assertions. In nine of the sixteen pairs of states a copy says the wrong thing about its readiness. An answer comes with the keys of the wrong set, the login admits its own key, the names show no keys, and a client is refused at the first server that restarts.
- **Red where only the first set is compared with the key of ClickHouse, `93bda83e7d44`** (run `20270102T125948Z-93bda83e7d44-be6a`): only `TestNeitherSetOfKeysSignsAsClickHouse`, the seventh, fails. The login starts although its next signing key is the key of ClickHouse.
- **Six stored faults in full, at `44f6a7ec3149`** (run `20270102T121457Z-44f6a7ec3149-0189`): each is caught by the tests that it names. Three are new, and three older ones have moved lines. Since then only one line of a build file came in, from the branch below.

Chain: this stands on #23208 (`legion/INFRA-9351.login-start`, `14df8e5c671d`).
Checks: `dispatch results --issue INFRA-9351`, at `@HEAD@`.
