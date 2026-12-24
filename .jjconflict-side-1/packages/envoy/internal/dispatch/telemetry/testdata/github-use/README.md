# c-github-use: the fixture and its hand count

`c-github-use` is the check of the views of GitHub API use.
`TestGithubUseViewsGiveTheHandCount` publishes `fixture.json` through the store's NATS, its notification stream `ENVOY_NOTIFICATIONS` under `notifications.envoy.github_rate.<scope>.<id>`, and its reader. It reads the views as `legion_reader` and compares them with `hand-count/`, which was written by hand from this page before the views were written.

## The fixture

`fixture.json` declares streams. A stream is the `github_rate` messages of one process for one scope: one message a minute from `first` for `minutes` minutes, with `seq` from 1. Each message lists every caller of `callers`, with the calls of each `calls` row whose minutes (`from` to `to`, every `every`) cover it, and `calls: []` for a caller with none. It also carries the windows and holds declared at that minute. A minute in `removed` sends no message on the lane, so its `seq` is missing; a removed minute in `retired` sends its message on its scope's retired CI subject, `notifications.ci.<scope>.<id>.github_rate`, alone, which the store keeps in `events.bus` and does not count. `telemetrytest.LoadGithubUseFixture` expands the streams. The messages have the keys and JSON types of the published example of the kind (`../ci_lane_examples/github_rate.json`), which `TestEachGithubRateFixtureHasTheExamplesKeysAndTypes` checks.

Two rules of the kind's contract shape the fixture. A call of status class `refused` is one the program refused locally under a hold: it never reached GitHub, so it is no call to GitHub. A `hold_id` is `<scope>@<started_at, unix ms>`, or `<scope>/<resource>@<started_at, unix ms>` for a hold that stops one REST resource, and a hold whose end a later write moves keeps its id, so a later message can carry it again with a later `until` and a new `detail`.

There is one installation (171974194, `theorem-labs`) and one App (5341305). The three hours are 2026-12-18 10:00Z to 13:00Z. Every message carries `leaving` false, so a program that stops sending stays expected. There are 663 messages: 662 on the lane, one of each program on the day before (3), A's 180 for each of two scopes (360), B's 60 for each of two scopes (120), and C's 180 less the removed one (179); and C's removed one, on the retired subject.

| Program | Who | What it publishes |
| --- | --- | --- |
| A | `dispatch` | One message on the day before (2026-12-17 10:30:30Z). Then every minute of the 3 hours, for the installation and for the App. `planted_caller` makes 2 `core`/`2xx` calls a minute under the installation in the first two hours, plus 1 `graphql`/`5xx` call every 15 minutes, and 1 `core`/`2xx` call a minute under the App's key. In the third hour it makes no call. `idle_caller` never makes a call. |
| B | `legion-daemon` of project `PUBLIC`, marked public | One message on the day before. Then every minute of the first hour only, for the installation and for the App. It sets two holds of the installation with a free minute between them. The first starts at 10:10:05, until 10:12:00 (`secondary_limit`, detail `Retry-After: 115`), and at minute 11 a later write moves its end to 10:12:30 (detail `Retry-After: 50`), so its id comes in two messages with two details. The second is 10:13:10 to 10:15:00 (`primary_limit`). `workflow_reads` makes 1 `core`/`2xx` call a minute under the installation, except under those holds: at minutes 10 and 11 it has 2 calls a minute refused, and at minutes 13 and 14 1 call a minute refused. So it makes 56 calls and has 6 refused. `token_mint` makes 1 call every 10 minutes under the App. B also sets one hold of the App that lasts 35 s and is in one message (10:20:45 to 10:21:20, `token_mint`, `own_backoff`), and the message of minute 21 has 1 `token_mint` call refused under it. |
| C | `broker` | One message on the day before. Then every minute of the 3 hours, for the installation, but seq 90 (read at 11:29:50) is removed between seq 89 and 91 and published on the retired CI subject `notifications.ci.theorem-labs._.github_rate` alone. `airlock:default` makes 2 `core`/`2xx` calls a minute, and `broker_mint` 1 every 30 minutes. |

## The hand count

`hand-count/calls.tsv` has one row for each hour, scope, program, caller, rate resource and status class: the calls to GitHub, and `collected`, `incomplete` or `not collected`. A refused call is not among them. An `incomplete` row keeps the observed calls, which can be a lower bound. Every process in this fixture ends without `leaving`, so after ten minutes its last hour is `incomplete`. A caller that the hour's messages list with no call reads 0. A program on a scope reads `not collected` for each of its callers in these cases:

- it was expected and sent nothing in the hour, because it sent figures in the 7 days before and its last message did not carry `leaving`;
- a `seq` of one of its processes is missing in the hour.

| Hour | A | B | C |
| --- | --- | --- | --- |
| 10:00 | installation: `planted_caller` `core`/`2xx` 120 and `graphql`/`5xx` 4 (minutes 0, 15, 30, 45), `idle_caller` 0. App: `planted_caller` 60, `idle_caller` 0 | installation: `workflow_reads` 56, `token_mint` 0. App: `token_mint` 6 (minutes 0, 10, …, 50), `workflow_reads` 0. Both scopes are incomplete: B stopped without leaving | `airlock:default` 120, `broker_mint` 2 (minutes 0, 30) |
| 11:00 | as at 10:00 (`graphql`/`5xx` at minutes 60, 75, 90, 105) | not collected | not collected: seq 90 is missing |
| 12:00 | every caller 0, under the installation and the App; incomplete because A stopped without leaving | not collected | `airlock:default` 120, `broker_mint` 2 (minutes 120, 150); incomplete because C stopped without leaving |

`hand-count/refused.tsv` has one row for each hour, scope, program and caller of `calls.tsv`, with the calls the caller had refused, by rate resource: 0, with no resource, where it had none, and null where the hour is `not collected`. Its state follows the calls view. At 10:00 B's `workflow_reads` has 6 `core` calls refused under the installation, and B's `token_mint` 1 under the App.

`hand-count/quota.tsv` has each reading's windows that the fixture declares, under the installation and the App. `hand-count/holds.tsv` has B's three holds, one row each, with each hold's scope, what it stopped, its start, end, cause and detail. The first hold's end is its latest, 10:12:30, and its detail is the one written with that end, `Retry-After: 50`.

## The wrong copies

`TestGithubUseViewsGiveTheHandCount` replaces a view with each wrong copy of the verification's negative control. Each copy must fail the comparison, and must show the figure the verification names:

1. A missing hour filled with zero: B reads 0 in its second and third hours.
2. A caller with no call dropped: no `idle_caller`.
3. Two holds of one scope merged: B's two installation holds are one.
4. A hold seen in one minute missed: no hold of B's App.
5. A quiet hour read as no data: A reads "not collected" in the third hour.
6. Sequence gaps ignored: C reads 118 in its second hour, the sum of its messages.

Three more wrong copies check the contract's two rules and the refused calls' rows, and must fail the same way:

7. A refused call counted as an error: B's `workflow_reads` reads 6 `core`/`error` calls under the installation, and B's `token_mint` 1 under the App.
8. A hold's first detail kept: B's first installation hold reads `Retry-After: 115`.
9. A refused-call row for each row of a caller's calls: A's `planted_caller` under the installation, which has two rows of calls at 10:00 and 11:00, reads its 0 refused calls twice in each.

Last, the control of the retired reading: C's seq 90, published again on its lane, makes C's second hour `collected`, with 120 `airlock:default` calls, so the hand count's `not collected` there is the views' leaving the retired subject out.
