# forward-count-control.sh

Runs the count of retro and merge returns against controlled records from three real daemons and a scratch Dispatch.
It checks that a merger's return for a failed required check is exempt.
A merger's return for its own defect and a retro's return both count against R23.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/forward-count-control.sh [--control unread|no-failure|blocked|captured]     # → "forward count control e2e: PASS …", exit 0
```

The script tests the count of returns from the retro and the merge (check `c-forward-count-control`).
Nine issues in three projects (`ACME`, `DECOY`, `CLEAR`) walk through three real daemons over one real Dispatch.
Each return is the role's own `request_backward_move` through `POST /legion/v1/phase/backward`.
The count's `collect` then reads Dispatch, the run's GitHub stand-in and the DECOY mergers' transcripts.
Run it on a Linux host with `go`, `git`, `jj` 0.38 or later, `awk`, `bun` (after `bun install` at the checkout's root) and `python3`.
Set `LEGION_TEST_PG_DSN` to a loopback server, as for [`step-records.sh`](step-records.md#step-recordssh).
The driver creates Dispatch's database on that server and drops it on exit.
A run takes ten to twenty-five minutes: three daemons boot, and nine issues walk their plans.

The driver (`internal/daemon/forward_count_live_test.go`, `-tags e2e`, `TestForwardCountControlEventsLive`) runs `collect` itself, because the Dispatch and the GitHub it reads live inside the driver's own process; the script runs `resolve` after the driver and judges each project's summary, line by line, with `grep -x`.
The program writes each line it judges, so the script's own echo of a line cannot match it.
The driver counts the days from yesterday to tomorrow with `collect --now` at the start of the day after that window: every run of the control has ended before `collect` starts, and the summaries print that clock.

| project | what walks | what the summary must hold |
| :--- | :--- | :--- |
| `ACME` | a merger's return for its own defect, a merger's return for the failed required check `unit-limits`, and a retro's return on a task of the implementer and the reviewer | `ACME-1 against-R23`, `ACME-2 exempt:ci`, `ACME-3 against-R23`, `against R23: 2`, `verdict: fail` |
| `DECOY` | five mergers' returns: one with GitHub reading the head clear, one whose reason names a conflict against that same clear answer, one whose block GitHub answered outside `gh`, one with no answer at all, and one whose payload stands only in text the role wrote and in a delivery | `DECOY-1 against-R23`, `DECOY-2 against-R23`, `DECOY-3 mixed`, `DECOY-4 pending`, `DECOY-5 pending`, `against R23: 2`, `pending: 2`, `verdict: fail` |
| `CLEAR` | one issue whose retro and merge pass, with no return | `last steps passed: 1`, `verdict: pass` |

[`control-readings.jsonl`](../../../packages/pi-legion/scripts/forward-count/control-readings.jsonl) gives the ACME and DECOY readings.
Reader 1 alone reads DECOY-1 as `merge-blocked: false` and DECOY-2 as `merge-blocked: true`.
Readers 1 and 2 both read DECOY-3, DECOY-4 and DECOY-5 as `merge-blocked: true`.

Its four controls, each of which bites on its own line and leaves every other line standing:

| control | what it changes | the line it bites on |
| :--- | :--- | :--- |
| `--control unread` | `resolve` is given no readings | `verdict: unknown` for `ACME` and for `DECOY`, and every return of theirs `pending` |
| `--control no-failure` | GitHub's deliveries report the check run `unit-limits` passing at ACME-2's head | `ACME-2 unexplained`, where it reads `exempt:ci` |
| `--control blocked` | DECOY-2's timeline holds a removal from the merge queue at its head, after the transcript time of its `clear` answer | `DECOY-2 pending`, where it reads `against-R23`: reader 1 leaves it out, and the readings hold no reader 2 of it |
| `--control captured` | DECOY-4's transcript gains the result of a `curl` to the GraphQL route that reads its head `CONFLICTING` | `DECOY-4 mixed`, with `DECOY-5 pending` in the same run |

What the run stands in for lies outside the records: GitHub is the driver's own stand-in (`doneByChecksGitHub`, which Dispatch's App, the three daemons and the count all read), the Apps' tokens are placeholders, Envoy's session routes are the package's `noticeListener`, and no agent runs: each claim is launched by the package's fake runtime and played by the driver.
ACME-2's CI reaches Dispatch as GitHub's webhooks deliver it: the driver posts the check run `unit-limits`, its suite's `workflow_run` and its completed `check_suite`, signed, to the real Envoy listener (`packages/envoy/cmd/listener`), which it starts with the CI copies on (`ENVOY_GITHUB_CI_COPIES=on`), and waits until Dispatch's CI intake has applied each one (`applied_deliveries`).
Dispatch reads CI only from its own CI record, which those copies fill, so the stand-in serves no check runs, and a request for them fails the run.
NATS is a `nats-server` the script starts with JetStream and its monitoring endpoint, and names to the driver in `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`.
The driver takes NATS from `testnats`, which starts a Docker container where those two name no running server, so the run needs no Docker.
The server is `LEGION_E2E_NATS_BIN`'s, or v2.15.4, the version `packages/envoy` pins, built into a directory of the run's own: `testnats` refuses a server older than nats-server 2.15.3.
`FORWARD_COUNT_CONTROL_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, that server's log (`nats-driver.log`), the daemons' own logs, Dispatch's, the listener's (`listener.log`), the driver's output, the DECOY transcripts (`transcripts/`), the count's `returns.jsonl` and each summary (`count/`).
