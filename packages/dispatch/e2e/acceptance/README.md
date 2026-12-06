# e2e/acceptance

In this file, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.

## Acceptance drivers

`e2e/acceptance/priority-list-production.sh` is the driver of the check `c-both-plans-production`:
it measures how long production's server takes to answer the issue list filtered by a priority, as
the p90 of the access log's `elapsed_ms` over 200 reads of each of three requests.
The three are the page of 50 (`page`), `&open=true` (`open`) and the whole list (`whole`) of the
priority with the most open issues.
The script sends them itself, one at a time, 200 of each form in turn, each with the User-Agent
`priority-list-production/<probe id>/<form>`, and stops after 21 reads of one form took over
1,000 ms by curl's clock.
It then reads their lines back from the deployment's container logs with `gcloud logging read`,
again every 30 s for at most 10 minutes until the log holds every line the probe sent.
A form's p90 is the value at rank ceil(0.9 n) of its lines' `elapsed_ms` in ascending order, and
the form passes at 200 ms or under.
Before it sends a read, the fleet must have served a commit carrying `MERGE_SHA` for three hours:
`/healthz`'s `fleet_commit`, the commit every live server process serves, must carry it by
GitHub's compare (`identical` or `ahead`).
`FLEET_SINCE` is the start of a look's three hours, which this look waits out before it sends its
probe.
The server writes a line once, when every live server process serves one build
(`packages/envoy/internal/dispatch/startup/started.go`):
`msg="dispatch: every live server process serves one build; announced it"`.
The look reads the newest such line of the deployment's container logs over the 7 days before now.
Where that line's `commit` field names the fleet's commit, a look's three hours start at the
moment the fleet began to serve it: `FLEET_SINCE` is the time of that log entry, a fraction of a
second counted as a whole one.
Where it names another commit, or the log holds no such line, `FLEET_SINCE` is the earlier look's
value where `FLEET_COMMIT` is the fleet's commit, and now otherwise.
A look that has to wait for the fleet's three hours ends on the line
`production's fleet serves <commit>, and its three hours start at <FLEET_SINCE>: read again at or after <FLEET_SINCE + 3 h> with FLEET_SINCE=<FLEET_SINCE> FLEET_COMMIT=<commit>`.
A look that has to wait for the probe's lines ends on `read again at or after <time> with ...`.
Each line names the values the next look takes, and the look exits 3.
A look that has to wait for the fleet to carry `MERGE_SHA` ends on a line of its own, and exits 3:
the fleet serves no one commit, it does not carry the merge (or, with `BEFORE_DEPLOY=1`, it does),
GitHub did not answer, or GitHub's compare says neither way.
That line names no value: the next look takes the inputs this one took.

Its inputs are `DISPATCH_URL`, the deployed Dispatch; the bearer, in `DISPATCH_TOKEN` or
`DISPATCH_TOKEN_FILE`; `MERGE_SHA`, the merge commit's 40 hex digits; and `LOGGING_PROJECT`, the
Google Cloud project that holds the deployment's container logs.
This public repository names no such project, so the driver refuses to start without it (exit 2).
Each time it takes or prints is UTC to the second, `YYYY-MM-DDTHH:MM:SSZ`.
A later look also takes the values the line of an earlier one names: `FLEET_SINCE` and
`FLEET_COMMIT`, the time the three hours started and the commit they count for, which the look
counts from only where the log does not say when the fleet began to serve its commit, so a deploy
in between starts them over; or `PROBE_ID`, `PROBE_AT` and `PROBE_STOPPED`, all three or none, with
which the look sends nothing and reads back that probe's lines.
`BEFORE_DEPLOY=1` is for the check's negative control alone: the look then requires a commit that
does not carry `MERGE_SHA`, and skips the three-hour wait.
`gh` and `gcloud` run as the accounts they are signed in with.
It exits 0 when every form's p90 is at most 200 ms; 1 when a form's p90 is over 200 ms, a line's
status is not 200 or the first answer of a form holds no issue; 2 when the look cannot measure (an
input unset or malformed, a first answer that is not 200, a `gcloud logging read` that fails, an
announcement of the fleet's commit whose entry holds no time as Logging writes one, no line of the
probe in the log after 10 minutes, or a probe id of another build); and 3 for a look that waits.
A look that finds a failure exits 1 even where it would also wait.
The first look, from the repository root; each later one adds the values the last one named:

```bash
DISPATCH_URL=https://dispatch.internal.example DISPATCH_TOKEN_FILE=<file holding the bearer> \
  MERGE_SHA=<merge commit> LOGGING_PROJECT=<project> \
  bash packages/dispatch/e2e/acceptance/priority-list-production.sh
```

`cd packages/dispatch && bun test e2e/__tests__/priority-list-production.test.ts` runs it against
stand-ins of `curl`, `gh`, `gcloud` and `sleep` that reach nothing past the host.

`e2e/acceptance/priorities-production.sh` is the driver of the check `c-both-forms-production`: it
measures how long production's server takes to answer the priorities read in each of its two
forms, as the p90 of the access log's `elapsed_ms`: for the full read over three hours of people's
own reads of `GET /api/v1/priorities`, and for the summary over a probe of 200 reads of
`GET /api/v1/priorities?summary=true` that the script sends itself.
It reads the lines of the route in those three hours back from the deployment's container logs
with `gcloud logging read`, and keeps those of `method=GET` and `status=200` whose `user_agent`
does not start with `priorities-production/`, a probe's.
A line carries no query string, so its `bytes`, the bytes sent after compression, tell the two
forms apart: a line at or above 2,048 bytes is the full read, and one below it a summary
(`?summary=true`, two counts and no row) that a person sent, which the look counts and no verdict
reads.
The probe starts once those three hours have run, so the server's pools hold connections of every
age up to the hour after which pgxpool closes one, and not only the deploy's new ones.
It sends its reads one at a time with the bearer, each with the User-Agent
`priorities-production/<probe id>/summary`, stops after 21 of them took over 1,000 ms by curl's
clock, and reads their lines back again every 30 s for at most 10 minutes until the log holds every
line it sent, as the probe of the look above does; `e2e/acceptance/lib.sh` holds the steps the two
probes share.
A form's p90 is the value at rank ceil(0.9 n) of its lines' `elapsed_ms` in ascending order, the
summary's over every line of the probe whatever its status, and the form passes at 200 ms or
under.
Before it reads the log, `/healthz`'s `fleet_commit`, the commit every live server process serves,
must carry `MERGE_SHA` by GitHub's compare (`identical` or `ahead`), and the three hours from
`FLEET_SINCE` must have passed.
`FLEET_SINCE` is the start of a look's three hours, as it is for the look above.
The server writes `msg="dispatch: every live server process serves one build; announced it"` once,
when every live server process serves one build
(`packages/envoy/internal/dispatch/startup/started.go`), and the look reads the newest such line of
the deployment's container logs over the 7 days before now.
Where that line's `commit` field names the fleet's commit, a look's three hours start at the
moment the fleet began to serve it: `FLEET_SINCE` is the time of that log entry, a fraction of a
second counted as a whole one.
Where it names another commit, or the log holds no such line, `FLEET_SINCE` is the earlier look's
value where `FLEET_COMMIT` is the fleet's commit, and now otherwise.
The three hours the look reads are the three from `FLEET_SINCE`.
It prints how many lines of the route the log holds in those hours, how many of them are a `GET`
answered 200 and how many of those a probe sent, and how many summaries people sent.
For the full read it then prints `the full read: p90 N ms over M reads, at most 200 ms` or
`..., over 200 ms`, and `the full read: smallest S bytes, largest L bytes`, and adds
`the full read: M reads, fewer than 200` where the three hours hold fewer than 200.
For the summary it prints the p90 of curl's clock and
`PROBE_ID=<id> PROBE_AT=<time> PROBE_STOPPED=<none or summary:reads>`, then from the probe's lines
`the summary: p90 N ms over M reads, at most 200 ms` (only with all 200 lines) or
`..., over 200 ms`, or `the summary: stopped after M reads, K of them over 200 ms on the server`.
A look that has to wait for the fleet's three hours ends on the line
`production's fleet serves <commit>, and its three hours start at <FLEET_SINCE>: read again at or after <FLEET_SINCE + 3 h> with FLEET_SINCE=<FLEET_SINCE> FLEET_COMMIT=<commit>`,
and one that has to wait for the full read's 200 reads or for the probe's lines on
`read again at or after <time> with ...`: `FLEET_SINCE=<time> FLEET_COMMIT=<commit>` for the next
three hours (`WINDOW_START=<time>` under `WINDOW_START`), then the probe's three values where the
next look reads its lines back, or `no PROBE_ID` where it sends a new probe.
Each line names the values the next look takes, and the look exits 3.
A look that has to wait for the fleet ends on a line of its own, and exits 3: the fleet serves no
one commit, it does not carry `MERGE_SHA`, GitHub did not answer, or GitHub's compare says neither
way.
That line names no value: the next look takes the inputs this one took.

Its inputs are `DISPATCH_URL`, the deployed Dispatch; the bearer the probe reads the summary with,
in `DISPATCH_TOKEN` or `DISPATCH_TOKEN_FILE`; `MERGE_SHA`, the merge commit's 40 hex digits; and
`LOGGING_PROJECT`, the Google Cloud project that holds the deployment's container logs.
This public repository names no such project, so the driver refuses to start without it (exit 2).
Each time it takes or prints is UTC to the second, `YYYY-MM-DDTHH:MM:SSZ`.
A later look also takes the values the line of an earlier one names: `FLEET_SINCE`, the start of
the three hours, and `FLEET_COMMIT`, the commit they count for, which the look counts from where
the log does not say when the fleet began to serve its commit, so a deploy in between starts them
over, and where the three hours it names start after that moment; and `PROBE_ID`, `PROBE_AT` and
`PROBE_STOPPED`, all three or none, with which the look sends no probe and reads back that probe's
lines, where the commit inside the probe id carries `MERGE_SHA`.
A look that found fewer than 200 reads of the full read names the end of the three hours it read,
where the next three start, and that value stands where it is past the announcement.
`WINDOW_START=<time>` is for the check's negative control alone: the look then reads the three
hours from that time, skips the test of the fleet's commit, sends no probe, since a probe reads the
build production serves now, and prints `the summary: not read under WINDOW_START`; it names
`WINDOW_START` in the line it ends on when it waits, and refuses `WINDOW_START` beside
`FLEET_SINCE` or a probe's values.
`gh` and `gcloud` run as the accounts they are signed in with.
It exits 0 when both forms are at most 200 ms, the full read over at least 200 reads and the
summary over all 200 lines of the probe; 1 when a form's p90 is over 200 ms, a line of the probe
answered a status other than 200, or a stopped probe holds 21 or more lines over 200 ms; 2 when the
look cannot measure (an input unset or malformed, no answer from `/healthz`, a first answer of the
probe that is not 200 or does not hold the summary's two counts, a log read that failed, an
announcement of the fleet's commit whose entry holds no time as Logging writes one, a line of the
route without its `user_agent`, `status`, `elapsed_ms` and `bytes`, no line of the probe in the log
after 10 minutes, a probe id of another build, or under `WINDOW_START` a full read that neither
fails nor waits, since the summary is not read); and 3 for a look that waits (a fleet that does
not carry the merge or serves no one commit, a compare GitHub does not answer, three hours still to
come, a full read with fewer than 200 reads, lines of the probe the log lacks, or a stopped probe
whose lines hold fewer than 21 over 200 ms).
A look that finds a failure exits 1 even where it would also wait.
The first look, from the repository root; each later one adds the values the last one named:

```bash
DISPATCH_URL=https://dispatch.internal.example DISPATCH_TOKEN_FILE=<file holding the bearer> \
  MERGE_SHA=<merge commit> LOGGING_PROJECT=<project> \
  bash packages/dispatch/e2e/acceptance/priorities-production.sh
```

`cd packages/dispatch && bun test e2e/__tests__/priorities-production.test.ts` runs it against
stand-ins of `curl`, `gh`, `gcloud`, `sleep` and `date` that reach nothing past the host.

`e2e/acceptance/with-harness.sh` runs one command against a stack of its own, for a driver that
has no server to speak to: it starts `e2e/harness-up.ts`, waits for the stack's exports, applies
them, runs the command with `DISPATCH_E2E_PORT` and the rest in its environment, and stops the
stack when the command ends, exiting with the command's own status. `node-projects.sh` needs no
input the stack does not export (its own head says how it finds the rest), so the check that runs
it is one command, from `packages/dispatch`:

```bash
DATABASE_URL=<a PostgreSQL this run may truncate> bash e2e/acceptance/with-harness.sh \
  bash e2e/acceptance/node-projects.sh
```

The command runs with every variable of the stack exported, and `e2e-token` is the agent bearer
the harness pins. The browser suite starts its stacks through Playwright's own global setup,
which no shell driver can reach.

Three drivers source `e2e/acceptance/lib.sh`: the two above, and
`e2e/acceptance/node-projects.sh`, the driver of the check `c-a-node-projects`.
It holds the preamble they share: it refuses an unset input or a missing command with exit 2, and
reads the bearer from `DISPATCH_TOKEN` or `DISPATCH_TOKEN_FILE` without printing it, unsetting
both so no process the script starts inherits it.
It holds the check vocabulary, `pass`, `fail`, `want_status` and `query`.
It also holds the steps the two looks at production share: `cannot_measure`, which ends a look
that cannot measure with exit 2; `stamp` and `epoch`, a time as a look prints one and back again;
`now`, the host's clock in seconds; `fetch`, one GET with its status and curl's time;
`p90_rank`, the rank of the p90 among n values;
`p90`; `fleet_commit`, the commit `/healthz` says the fleet serves; `carries`, GitHub's compare of
`MERGE_SHA` with a commit; `container_log`, the `gcloud logging read` of Dispatch's container logs
with the flags and terms it is given, through which `access_log` reads; `access_log`, the
`gcloud logging read` of the access log's lines; `announcement`, the server's newest announcement
of a build in those logs; `fleet_since`, the start of a look's three hours;
`fleet_waits`, the line that ends a look still waiting for the fleet's three hours (exit 3); and
the probe's steps: `probe_numbers`, the probe's numbers, which each look sets first;
`probe_inputs`, an earlier look's probe given back to it; `send_probe`, the
probe sent now; `probe_sent`, what it sent of each form; `read_probe_log`, its lines the log holds
now; `probe_complete`, whether the log holds every line it sent; `probe_lines`, its lines read
until they are all there or the window ends; `probe_verdicts`, each form's p90 by the server's
clock; `probe_over`, a form whose p90 is over the bound; and `probe_waits`, when the next look
comes where the lines decided nothing yet.
`with-harness.sh` is no driver and sources none of it.

`e2e/acceptance/outside-edge-refusals.sh` is the HTTPS refusal check of an outside edge: it asks the
edge's one IPv4 address, on 443, for each path and Host the edge must not forward, and reads
whether one of the edge's routes took the request, by the `X-Outside-Edge-Backend` marker every
route sets. The deployment's TCP reach check, `outside-path-reach.sh`, cannot see this, since an
address that answers on 443 forwards by path and by Host there. It needs bash 3.2 or later, curl
8.4.0 or later, `mktemp`, and `sha256sum` or `shasum`, and reads PASS (exit 0), FAIL (exit 1) or
UNKNOWN (exit 2):

```bash
OUTSIDE_EDGE_ADDRESS=192.0.2.10 OUTSIDE_EDGE_ROUTED=routed.txt \
  OUTSIDE_EDGE_REFUSALS=refusals.txt bash outside-edge-refusals.sh
```

[`e2e/acceptance/outside-edge-refusals.md`](outside-edge-refusals.md) says what its
inputs are, how it reads an answer, when a signal ends it, and what its three test files hold;
`cd packages/dispatch && bun test e2e/__tests__/outside-edge-refusals` runs them.

`e2e/acceptance/outside-agent-tailnet.sh` and `e2e/acceptance/outside-agent-public.sh` are the two
legs of the outside agent's acceptance: what a person from outside the sign-in domain gets when
their agents, on their own machine and on the public internet, work with ours through the edge
origins, and the gate both legs make before a real person from outside is named on an access
list. The tailnet leg is the one command and runs on a developer box; it starts the public leg
on a runner on the public internet. `e2e/acceptance/outside-agent-acceptance.md` says how to run
them, what each row reads, and the controls. `cd packages/dispatch && bun test
e2e/__tests__/outside-agent-acceptance.test.ts e2e/__tests__/outside-agent-public.test.ts` checks
that each leg prints `UNKNOWN`, never `PASS`, for a row whose target is absent, and that each leg
holds its rows to their controls (the public leg's P6, P7, P10 and T5 part; the tailnet leg's T2,
T3, T5, P7, the sweep, the workflow's inputs and the pins) against stand-ins of what it drives.
