# e2e/acceptance

In this file, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.

## Acceptance drivers

`e2e/acceptance/block-coverage.sh` takes `DISPATCH_URL`, the server; `DISPATCH_TOKEN`, an agent
bearer, or `DISPATCH_TOKEN_FILE`, a file holding one, which the script reads itself and never
prints; and an optional `PROJECT` (unset, every project). It only reads. For every document it can
list (each project's documents and each issue's documents), it counts the document as not indexed
when `GET /api/v1/artifacts/{id}/blocks` lists blocks while
`GET /api/v1/references?to=<document>&kind=part_of` lists none, and prints
`documents=<n> indexed=<n> not_indexed=<n>`, then each not-indexed document's reference. A document
with no blocks counts as indexed, since it owes no nodes.

`e2e/acceptance/graph-sizing.sh` is a tool, not a test: it reads production, so no CI job runs it,
and the tester who decides the check c-growth runs it by hand. It drives
`envoy-dispatch census --store --sizing`: the write rate by kind, every table this branch's
migrations touch, where the two store tables reach in a year, two runs printing one report, and
the block-index backlog, with the reconciliation's own drain timed beside a request that indexes
the same document itself, a reading that gates nothing. It takes `DISPATCH_URL`, the bearer,
`PROJECT` (an existing project key), `DATABASE_URL`, the built `envoy-dispatch` on `PATH`, and two
required inputs of the production reading: `PRODUCTION_PROJECT`, the Google Cloud project whose
Cloud Monitoring holds production's disk use, and `PRODUCTION_DATABASE_ID`, the Cloud SQL instance
whose disk use it reads, through this pod's own Google identity. This repository is public and
names neither, so the tool refuses to start without them (exit 2). `PRODUCTION_WINDOW_DAYS` is
optional (21 unset, refused below 14). It writes a corpus under an issue of its own and removes
it on exit, since a corpus left behind is read by the next run as growth:

```bash
DATABASE_URL=postgres://dispatch@127.0.0.1:5433/dispatch_e2e DISPATCH_URL=http://127.0.0.1:8777 \
  DISPATCH_TOKEN=e2e-token PROJECT=CORE PRODUCTION_PROJECT=<gcp-project> \
  PRODUCTION_DATABASE_ID=<gcp-project>:<cloud-sql-instance> \
  bash packages/dispatch/e2e/acceptance/graph-sizing.sh
```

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
forms, as the p90 of the access log's `elapsed_ms` over three hours of production's own reads of
`GET /api/v1/priorities`.
It sends no read of the priorities itself: it reads the lines of that route back from the
deployment's container logs with `gcloud logging read`, and keeps those of `method=GET` and
`status=200`.
A line carries no query string, so its `bytes`, the bytes sent after compression, tell the two
forms apart: a line below 2,048 bytes is the summary (`?summary=true`, two counts and no row), and
one at or above it is the full read.
A form's p90 is the value at rank ceil(0.9 n) of its lines' `elapsed_ms` in ascending order, and
the form passes at 200 ms or under.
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
It prints how many lines of the route the log holds in those hours, and how many of them are a
`GET` answered 200.
For each form the three hours hold a read of, `the full read` or `the summary`, it then prints
`<form>: p90 N ms over M reads, at most 200 ms` or `..., over 200 ms`, and
`<form>: smallest S bytes, largest L bytes`.
A form the three hours hold fewer than 200 reads of adds `<form>: M reads, fewer than 200`.
A look that has to wait for the fleet's three hours ends on the line
`production's fleet serves <commit>, and its three hours start at <FLEET_SINCE>: read again at or after <FLEET_SINCE + 3 h> with FLEET_SINCE=<FLEET_SINCE> FLEET_COMMIT=<commit>`,
and one that has to wait for a form's 200 reads on
`read again at or after <time> with FLEET_SINCE=<time> FLEET_COMMIT=<commit>`
(`WINDOW_START=<time>` under `WINDOW_START`).
Each line names the values the next look takes, and the look exits 3.
A look that has to wait for the fleet ends on a line of its own, and exits 3: the fleet serves no
one commit, it does not carry `MERGE_SHA`, GitHub did not answer, or GitHub's compare says neither
way.
That line names no value: the next look takes the inputs this one took.

Its inputs are `DISPATCH_URL`, the deployed Dispatch; `MERGE_SHA`, the merge commit's 40 hex
digits; and `LOGGING_PROJECT`, the Google Cloud project that holds the deployment's container
logs.
This public repository names no such project, so the driver refuses to start without it (exit 2).
It takes no bearer: `/healthz` is the one request it sends to Dispatch.
Each time it takes or prints is UTC to the second, `YYYY-MM-DDTHH:MM:SSZ`.
A later look also takes the values the line of an earlier one names: `FLEET_SINCE`, the start of
the three hours, and `FLEET_COMMIT`, the commit they count for, which the look counts from where
the log does not say when the fleet began to serve its commit, so a deploy in between starts them
over, and where the three hours it names start after that moment.
A look that found fewer than 200 reads of a form names the end of the three hours it read, where
the next three start, and that value stands where it is past the announcement.
`WINDOW_START=<time>` is for the check's negative control alone: the look then reads the three
hours from that time, skips the test of the fleet's commit, and names `WINDOW_START` in the line
it ends on when it waits; it refuses `WINDOW_START` beside `FLEET_SINCE`.
`gh` and `gcloud` run as the accounts they are signed in with.
It exits 0 when both forms are at most 200 ms over at least 200 reads each; 1 when a form's p90 is
over 200 ms; 2 when the look cannot measure (an input unset or malformed, no answer from
`/healthz`, a log read that failed, an announcement of the fleet's commit whose entry holds no
time as Logging writes one, or a line of the route without its `status`, `elapsed_ms` and
`bytes`); and 3 for a look that waits (a fleet that does not carry the merge or serves no one
commit, a compare GitHub does not answer, three hours still to come, or a form with fewer than
200 reads).
A look that finds a failure exits 1 even where it would also wait.
The first look, from the repository root; each later one adds the values the last one named:

```bash
DISPATCH_URL=https://dispatch.internal.example MERGE_SHA=<merge commit> \
  LOGGING_PROJECT=<project> bash packages/dispatch/e2e/acceptance/priorities-production.sh
```

`cd packages/dispatch && bun test e2e/__tests__/priorities-production.test.ts` runs it against
stand-ins of `curl`, `gh`, `gcloud` and `date` that reach nothing past the host.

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

Five drivers source `e2e/acceptance/lib.sh`: the four above, and
`e2e/acceptance/node-projects.sh`, the driver of the check `c-a-node-projects`.
It holds the preamble they share: it refuses an unset input or a missing command with exit 2, and
reads the bearer from `DISPATCH_TOKEN` or `DISPATCH_TOKEN_FILE` without printing it, unsetting
both so no process the script starts inherits it.
It holds the check vocabulary, `pass`, `fail`, `want_status` and `query`.
It also holds the steps the two looks at production share: `cannot_measure`, which ends a look
that cannot measure with exit 2; `stamp` and `epoch`, a time as a look prints one and back again;
`p90`; `fleet_commit`, the commit `/healthz` says the fleet serves; `carries`, GitHub's compare of
`MERGE_SHA` with a commit; `container_log`, the `gcloud logging read` of Dispatch's container logs
with the flags and terms it is given, through which `access_log` reads; `access_log`, the
`gcloud logging read` of the access log's lines; `announcement`, the server's newest announcement
of a build in those logs; `fleet_since`, the start of a look's three hours; and
`fleet_waits`, the line that ends a look still waiting for the fleet's three hours (exit 3).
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
