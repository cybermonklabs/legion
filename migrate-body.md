## Outcome

A setup that runs no secrets broker can make the tables of the NATS login itself, with one command: `envoy-login migrate`.

## Why

INFRA-9351. The login of the NATS hub becomes a program of its own, `envoy-login`, which will also run on setups without the secrets broker. Today only the broker makes the login's tables, at its start. So a setup without it has nobody to make them.

## Change

- **A new program, `envoy-login`, with the command `migrate` alone.** It makes the tables that are missing in the database of `BROKER_NATS_LOGIN_DATABASE_URL`, prints the database's id as its only line on stdout, and ends with 0. Its log goes to stderr. It reads no other setting, so it needs no key.
- **It can run before every start,** also several times at once. A second run changes nothing and prints the same id.
- **In a database that a later release has changed it changes nothing.** If every table of its own release is there, it warns, prints the id and ends with 0, so an older release can come back. If one is missing, it ends with 1 and names it.
- **Without a command the program says that this release has `migrate` alone,** and ends with 1.

The broker makes these tables at its start as before. The program that answers the hub, its image and its component come in later pull requests.

## Contract change census

| Contract | Written by | Read by | What the reader needs |
| --- | --- | --- | --- |
| The command `envoy-login migrate`: one line on stdout with the database's id, and its exit codes 0, 1 and 2 | `envoy-login` | nobody yet. An init container of the login's component will | nothing. The form of the line is fixed once it is released |
| The tables of the login and their record of changes | the broker, and now also `envoy-login`, by the same code and under the same lock | the broker | nothing. Both make the same tables |
| The setting `BROKER_NATS_LOGIN_DATABASE_URL` | whoever deploys | the broker, and now also `envoy-login` | nothing. Its meaning stays |

**The way back:** do not run the command. It makes only what the broker of the same release makes, so a broker can use the same database afterwards.

## Not proven

- **The command in an image.** No image holds the program yet. It comes with the program that answers the hub.
- **The program that uses these tables without the broker.** It is not built yet, so no test starts it on tables that this command made.
- **A database under load.** The tests use new ones without sign-ins.

## Verification

Every test ran on the build machines, before the join with `main`.

- **The tests, red without the code.** With a command that does nothing, all five tests fail (run `20270102T045905Z-c37b6e4e4e79-8de0`).
- **Planted faults,** each found by `TestTheCommandOnALaterDatabase`: every later database is refused (run `20270102T051658Z-f8a03266c6b4-b254`), and nobody looks for the changes of a later release (run `20270102T051657Z-041aa5563c47-5606`).
- **The built command against a PostgreSQL,** at `fc7a1dbc1ca5` (run `20270102T053129Z-fc7a1dbc1ca5-ff9f`): no database at the address, three commands at once, one more run, a later database with every table there, and one with a table missing. Each printed and ended as described above.
- **The packages `envoylogin`, `envoy-login`, `config` and `logindb`, the two references, the order of subjects and the changelog** at `d995799e4311` (run `20270102T053730Z-d995799e4311-f8ab`): all pass. Gazelle failed there on `cmd/cipherd/BUILD.bazel`, a file of the change below it that this one does not touch.
- **The same targets once more at this commit, on `main`:** that run is not through yet. Its result goes here.

Chain: none, this stands on `main` (`@MAIN@`).
Checks: `dispatch results --issue INFRA-9351`, at `@HEAD@`.
