# e2e/acceptance

In this file, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.

## Acceptance drivers

`e2e/acceptance/block-graph.sh` drives the block graph end to end against a running server, as an
agent sees it, through the HTTP API and the real `dispatch` CLI
(`packages/envoy-client/bin/dispatch.ts`, run in an environment the script builds, so a calling
shell's Dispatch URL, token file and Envoy configuration never reach it). It covers a comment
citing a block and the block's backlinks, a deleted and restored block, a pinned block reference
that changes and is removed, `GET /api/v1/block-links` between the blocks of two documents, each
block's changed version, every block `part_of` its document, a link in a list item, six facts
of every node (`made_by`, `made_at`, `changed_by`, `changed_at`, `parent`, `parent_version`)
for an issue, a document, a file, a picture, a block, a removed pinned block, an ask, a comment, a
message, a session and a component, read by its own reference, as an edge's other end and on the
`Node:` line of `dispatch read`, and the older `GET /api/v1/artifacts/{id}/references` route. It
also covers the blocks of comments and messages: a mention in a comment starts at the comment's
block holding it, a node of kind `block`, id `comment/<uuid>#b<n>`, whose `parent` is the comment
(A10);
a comment or message reply that names a block (`--reply-to <comment>#b-b2`,
`--in-reply-to <message>#b-b2`) is a `replies_to` edge to that block, and `dispatch read` quotes it
(A7); the facts of a comment's and a message's block (A11); a block's id kept through a person's
move, reword, split, deletion and restore over `PATCH /api/v1/comments/{id}` with carried ids, and
a body holding block HTML read back byte for byte (A13); and a link pinned to a comment's block that
reads `changed`, then `removed` (A15). It also reads the bounds the server owns and no client
carries: a comment and a message of 48,000 characters taken and read back whole, a paragraph of
32,001 characters refused by name, and `dispatch limits` (A8); a passage only at the end of a block
longer than 32,000 characters found by meaning and a one-line ask option found by its text, each
hit naming the block (A9, skipped with one `SKIP:` line on a server with no embedder); and a
question of 2,001 characters taken by `dispatch ask` and by a document's ask block (A14).
Each passing check prints `PASS: <section> <what>`; the first
failure prints `FAIL: <section> <what>: <observed>` and exits 1. Its inputs:

- `DISPATCH_URL`, the server;
- `DISPATCH_TOKEN`, an agent bearer, or `DISPATCH_TOKEN_FILE`, a file holding one, which the script
  reads itself and never prints;
- `PROJECT`, an existing project key;
- `COMPONENT_SOURCE`, optional, where the component nodes come from (unset, the script reads no
  component node and prints one
  `SKIP: R12 component: COMPONENT_SOURCE is unset, so no component node is read; …` line):
  - `fixture` seeds the harness's fake GitHub on `FAKE_GITHUB_PORT` (9022 under
    `bun run dispatch:local`) with a two-component model in `acme/r12-arch` (`web`, part of
    `platform`), replacing every repository the fake served, adds that repository as an
    architecture source of `PROJECT`, syncs it, and removes the source on exit, also when a check
    fails;
  - `existing` reads the first project whose architecture holds a component with a parent, and
    writes nothing to it; a server with none is a `FAIL`;
  - `none` proves `GET /api/v1/settings/architecture-sources` is `[]` and prints
    `PASS: R12 component: this server has no architecture source, so it holds no component node`;
    a source present is a `FAIL` naming `COMPONENT_SOURCE=existing`.
- `DEV_SIGNIN_LOGIN`, optional, a login the server's dev sign-in route (`/auth/_dev/signin`) signs
  in: `bun run dispatch:local` has the route, a deployed server does not. Editing a comment needs
  the `person` scope, and is its author's alone, so the A13 and A15 comment sections sign that person in with a
  cookie jar, write the comments that person edits, and send each edit with the dashboard's origin.
  Unset, each of those two sections prints one
  `SKIP: … PATCH /api/v1/comments/{id} needs the person scope, which this bearer does not hold, and this server has no dev sign-in: DEV_SIGNIN_LOGIN is unset; …`
  line, and every other section runs.

It writes two issues in `PROJECT`: the first holds the spec, comments, messages and the documents
`cites.md`, `rollout.md`, `changes.md` and `list.md`; the second is its child, retitled, holding an
ask the script rewords, a comment on a quote of its spec and a reply, a message and a reply, and the
uploads `notes.txt` and `pixel.png`. It resolves the ask and closes both issues, also when a check
fails.

Its `A9` section needs a server with an embedder, so the harness is started with
`DISPATCH_E2E_EMBEDDER=1`, which gives it the development embedder beside its dev sign-in
(`e2e/run-server.sh`); without one that section prints its `SKIP:` line and every other section
runs. The harness leaves the embedder off by default, so that a suite whose assertions count
search hits counts the keyword answers Dispatch gives a deployment with no embedder.

Against `bun run dispatch:local`:

```bash
DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
  COMPONENT_SOURCE=fixture FAKE_GITHUB_PORT=9022 DEV_SIGNIN_LOGIN=alice \
  bash packages/dispatch/e2e/acceptance/block-graph.sh
```

`e2e/acceptance/verification.sh` drives the verification rules the same way, through the HTTP API
and the same real CLI. It covers a `plan_task` and a `check` that serve a spec's `requirement`, and
the `serves` and `needs` edges `GET /api/v1/references` lists for them; every attribute a `check`
carries, read back on the head of `dispatch read --ref`; the refusals a pointer earns — a block no
document holds, a block of an issue in another tree, a `needs` naming a block outside its own plan
— and a `when` the schema does not know, each `400 INVALID_MARKDOWN` naming the pointer or the
attribute; a requirement's id through a `move`; `dispatch result` and `dispatch results`, with a
check id no Verification document in reach holds refused `400 UNKNOWN_CHECK` and a pass counting a
skipped case refused `400 RESULT_CONTRADICTS`; a closed issue's result for an `after_merge` check,
which it takes beside a comment and a message, and the result for a `before_merge` check and the
document write it still refuses `409 ISSUE_CLOSED`; the coverage flags `dispatch read --issue` prints after `Coverage: `,
cleared by a check of the issue and by a check of a child, back when that check is deleted, with
the missing plan task named only once the issue has a plan document; the gap an approval request's
answer names and the covered spec that earns none; `dispatch plan-approve`, refused `409
NOT_PLAN_DOCUMENT` on a spec, and `dispatch request-approval`, refused `409
PLAN_APPROVED_BY_REVIEW` on a plan; the one request that names a spec and its Verification
document together; and, in the reading section, every result of a check printed with all forty
characters of its commit, beside a result at a commit that repository does not hold refused
`400 RESULT_COMMIT_UNKNOWN`. Its inputs are `DISPATCH_URL`, the bearer, `PROJECT`, and two
optional ones:

- `FAKE_GITHUB_PORT`, the harness's fake GitHub, which the server reads as
  `DISPATCH_GITHUB_API_BASE`. The run gives it one repository holding one pull request whose
  title names the issue and one further commit beside that pull request's head, replacing every
  repository the fake served. Where `PROJECT` has no default repository, the reading section
  seeds a repository of its own, sets it as `PROJECT`'s default and clears that default on exit.
  Where `PROJECT` has one, the setup seeds that repository and sets nothing. The results of the
  check are then compared with that pull request's head, a result at the further commit — whose
  first twelve characters are the head's — stands at none of them, and a result at a commit the
  repository holds neither of is refused. Unset, one `SKIP: reading …` line stands in for the
  section, which no other way of running has a pull request's head to read.
- `DEV_SIGNIN_LOGIN`, as `block-graph.sh` takes it. Recording a review is a person's write alone,
  so the two review sections sign that person in with a cookie jar and answer the approval requests
  the script opened; unset, each prints one
  `SKIP: review …: DEV_SIGNIN_LOGIN is unset; POST /api/v1/artifacts/{id}/reviews needs a person's …`
  line and every other section runs.

One rule governs every result the script records, beside the refusals above.
The record route takes a result at a 40-character commit the repository of the check's issue holds, or at one a repository the issue links an open or merged pull request in holds (`https://github.com/<owner>/<repo>/pull/<n>`), and refuses any other `400 RESULT_COMMIT_UNKNOWN`, naming the commit, each `owner/repo` it asked, at most 10 of the linked pull requests whose state it could not read and a count of the rest, and every linked pull request in whose repository it could not read the commit, with how to mend it.
It asks the issue's own repository first, and reads the links only where GitHub does not say that repository holds the commit: where GitHub proves it does not, and where that read does not answer, which stores the result under the issue's own repository unless a linked repository holds the commit.
Where a read of a linked pull request or of a linked repository does not answer and no repository is shown to hold the commit, it refuses the result `502 GITHUB_UNREADABLE`, and where its own read of the issue's links fails, it answers a server error, `500 INTERNAL`; either way it stores nothing, and the caller records the result again.
One record reads at most 10 linked pull requests, each distinct repository once, and a refusal says how many links the bound left unread.
The script links no pull request to any issue it writes, so no linked repository is asked about any result it records.
Only GitHub's `422 No commit found for SHA` refuses, and the script reads `PROJECT`'s default repository once, in its setup (`default_repo` on `GET /api/v1/projects`), to know which of two runs it is.
Where `PROJECT` has no default repository, every result recorded outside the reading section is stored because the check's issue resolves to no repository, which is never asked about; inside the section, each stored result names a commit it seeded its fake GitHub with, and the one commit it seeds nothing with is the refusal it drives.
Where `PROJECT` already has one, every issue the script writes resolves to that repository, so the setup reads that repository's default-branch head from GitHub with `gh` and every result is recorded at that head: no check stands down, and the run prints no `SKIP` for a recorded result.
A repository `gh` cannot read fails the run, naming it.
Where `FAKE_GITHUB_PORT` is set the setup also gives that repository, that head, the look-alike and the pull request to the fake, since a server reading the fake asks the fake and not GitHub; a server reading the real GitHub needs no such seeding, and a fake-backed run proves this script's fixture and its count rather than a server talking to GitHub.
Every other check runs either way, the `result` section's two refusals among them: a malformed field and an unknown check are refused before any commit is read.

Dispatch stores, as a result's role, the role its recording session holds on the issue, so the
script gives its own session the tester role of each issue it records a result on, through
`PUT /api/v1/issues/{key}/role-holders` as the Legion daemon of `PROJECT` (`hold_roles` in
`e2e/acceptance/lib.sh`). The shared bearer may write that only on a `PROJECT` with proven
sessions off, as on the local harness; elsewhere the write is refused `403` and the run fails
there.

It writes four issues in `PROJECT` — a root with a spec, a Verification document and a plan, a
child of it, a sibling in another tree and one more whose spec and Verification document are
approved together — and closes every one of them, also when a check fails, which withdraws any
approval request it left open. Nothing it writes is read by a second run. Against
`bun run dispatch:local`:

```bash
DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
  FAKE_GITHUB_PORT=9022 DEV_SIGNIN_LOGIN=alice \
  bash packages/dispatch/e2e/acceptance/verification.sh
```

`e2e/acceptance/write-guards.sh` drives the two guards on a write the same way, through the
real CLI and the HTTP API beside it. An agent uploads a document holding a question, a person
answers it, and the agent uploads the body it composed again,
writing the same question with no `#id`: the uploaded block takes the live block's id, so the
issue still holds that one answered ask and the settlement writes the answer onto the block
again. An upload naming a token the live document has moved past is refused `409 PRECONDITION_FAILED`,
whose answer carries the live token, the live version and `dispatch doc-read`; the command exits
non-zero, nothing is written, and the same upload naming the token `dispatch doc-read` prints is
taken. A replacement that names no token at all is taken unchecked, since no deployed `dispatch`
command could name one, so that check runs against the one
server the rest of the script drives. Its inputs are `DISPATCH_URL`, the bearer, `PROJECT` and
`DEV_SIGNIN_LOGIN`, which is required here because the answer is a person's write. It writes two
issues in `PROJECT` and closes both, also when a check fails. Against `bun run dispatch:local`:

```bash
DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE DEV_SIGNIN_LOGIN=alice \
  bash packages/dispatch/e2e/acceptance/write-guards.sh
```

`e2e/acceptance/ci-check.sh` drives a check that CI proves the same way, through the HTTP API and
the same real CLI: a `check` block carrying `ci_check`, which names the GitHub check run that
proves it. It has one section for each of the checks `k1` to `k5` of the Verification document of
the work that added it, and each runs that check's `run` and asserts its `negative_control`:

- `k1`: a check with `ci_check` is stored and `dispatch doc-read` reads it back; the documents API
  refuses `400 INVALID_CI_CHECK` each of the four writes that break a rule, naming the block and
  the rule, and stores nothing of them: `ci_check` beside a `run`, `ci_check` with a `when` of
  `after_merge`, `ci_check` with no `negative_control`, and `ci_check` added to a check that
  holds a recorded result. A `ci_check` on a fresh block id is stored, and a new block under the
  old id is refused again. A check carrying neither `ci_check` nor `run` is stored as before. A
  document socket that declares schema version 3 is admitted with the scope `readonly`, and one
  that declares the version the server's manifest declares with `read-write`
  (`e2e/acceptance/socket-scope.ts`, the Hocuspocus frames the browser sends). The live editor's
  half of `k1` is the browser row of `e2e/verification.e2e.ts`.
- `k2`: `dispatch results` answers the check with the result of the named run at the issue's open
  pull request head: the run's name, conclusion, output and URL, and a pull-request body line that
  names the run and no recorder. A failed run prints `fail`, and `check_results` holds no row for
  either block. The head of the merged pull request still answers. Three such checks at one head
  cost one check-runs read (`GET /__fixture/requests`), an open head is read before an older
  merged one, an issue with no such check reads no check runs, and a summary of 2,500 runes is cut
  to 2,000.
- `k3`: the eleven outcomes of the run, among them the fake GitHub's `500` and a read the fake
  holds 12 s, past the server's own 10 s deadline, which therefore takes 10 s of the run. Two runs
  of one name are decided by the higher id, in both orders of their conclusions.
- `k4`: a tester's and an implementer's result for a check CI proves are refused `409
  CHECK_PROVED_BY_CI`, naming the block and the run; the same call against an ordinary check is
  recorded and `dispatch results` shows it.
- `k5`: the whole line the reviewer's gate reads (verdict, commit, role and where the commit
  stands), then a failed run, a head moved to a commit the run does not cover, and a head the fake
  GitHub serves that Dispatch's own head record does not hold yet.

Its inputs are all required: `DISPATCH_URL`, the bearer, `PROJECT`, `FAKE_GITHUB_PORT` (the fake
GitHub the server reads), `DATABASE_URL` (the server's own database) and `DEV_SIGNIN_LOGIN` (a
document socket admits a person alone, so the sockets of `k1` sign that person in). The harness
runs with NATS disabled, so no `pull_request` event stores a pull request head: the script stages
each head with `psql` as one `pull_request_heads` row attributed to its issue, and gives the fake
one repository holding the same pull requests and each head's check runs, replacing every
repository the fake served. That repository is `PROJECT`'s default where it has one, and
otherwise one of the run's own, which is no project's default. Before its first result, the run
gives its own session the tester role of `k1`'s issue, as `verification.sh` does, since `k4` reads
the tester's pass back by the role Dispatch stores. It writes nine issues in
`PROJECT` and closes every one of them, also when a check fails; on exit it deletes the rows it
staged and empties the fake. Against `bun run dispatch:local`, with the URL, the fake GitHub's
port and the database it prints:

```bash
DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
  FAKE_GITHUB_PORT=9022 DATABASE_URL=<the database it prints> DEV_SIGNIN_LOGIN=alice \
  bash packages/dispatch/e2e/acceptance/ci-check.sh
```

`e2e/acceptance/block-coverage.sh` takes the first three inputs, with `PROJECT` optional (unset,
every project), and only reads. For every document it can list (each project's documents and each
issue's documents), it counts the document as not indexed when `GET /api/v1/artifacts/{id}/blocks`
lists blocks while `GET /api/v1/references?to=<document>&kind=part_of` lists none, and prints
`documents=<n> indexed=<n> not_indexed=<n>`, then each not-indexed document's reference. A document
with no blocks counts as indexed, since it owes no nodes.

`e2e/acceptance/graph-store.sh` drives the people and the agents of the node and tuple store: what
each person authored, what reached each session, a comment that reached nobody, a failed attempt,
an attempt the listener queued for a session that is not running, and the role, the session and
the page a delivery writes. It takes the first three inputs,
`DATABASE_URL` (the database that server serves, on this machine, which it reads the tuples no
route answers through) and `FAKE_ENVOY_PORT` (the harness's fake Envoy, whose session fixture it
adds role-less sessions, one of them stopped, and a role's holder to and puts back on exit), with `DEV_SIGNIN_LOGIN`
optional. Its delivery checks need the server to have a bus: `bun run dispatch:local` leaves NATS
off, and without `DISPATCH_E2E_NATS_URLS` (which `e2e/run-server.sh` hands the server as its
`NATS_URLS`) the publisher writes no `delivered_to` tuple and those checks wait out their 30 s
poll. Start a JetStream NATS of your own and provision `ENVOY_NOTIFICATIONS` with the listener or
`natsd -envoy-stream`, as `e2e/README.md` says. Name that bus when you start the instance:
`DISPATCH_E2E_NATS_URLS=nats://127.0.0.1:<port> bun run dispatch:local`. Then, against it:

```bash
DATABASE_URL=postgres://dispatch@127.0.0.1:5433/dispatch_e2e FAKE_ENVOY_PORT=9023 \
  DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
  DEV_SIGNIN_LOGIN=alice bash packages/dispatch/e2e/acceptance/graph-store.sh
```

`e2e/acceptance/graph-sizing.sh` drives `envoy-dispatch census --store --sizing`: the write rate
by kind, every table this branch's migrations touch, where the two store tables reach in a year,
two runs printing one report, and the block-index backlog, with the reconciliation's own drain
timed beside a request that indexes the same document itself, a reading that gates nothing. It
takes the first three inputs, `DATABASE_URL`, the built `envoy-dispatch` on `PATH`, and two
required inputs of the production reading: `PRODUCTION_PROJECT`, the Google Cloud project whose
Cloud Monitoring holds production's disk use, and `PRODUCTION_DATABASE_ID`, the Cloud SQL instance
whose disk use it reads, through this pod's own Google identity. This repository is public and
names neither, so the driver refuses to start without them (exit 2). `PRODUCTION_WINDOW_DAYS` is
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

`e2e/acceptance/priority-page-lab.sh` is the driver of the check `c-paged-page`:
on R1's corpus of production's counts it holds that each load of the priority page sends a first
page of at most 200 rows, and measures the reads the page draws its first rows from, which must
answer within 75 ms at p90, the lab's stand-in for production's 200 ms. It runs where Postgres,
Go, Bun and Playwright's Chromium are installed, a build Job, with `DISPATCH_TEST_DATABASE_URL`
naming a loopback Postgres server, from `packages/dispatch`:

1. `TestWriteTheListCorpusForABrowser` (`packages/envoy/internal/dispatch/api`) writes the corpus
   and fills `priority_members` into a database of the run's own and leaves it there;
2. `e2e/harness-up.ts` serves it through `e2e/run-server.sh`, over the web app the script builds,
   with the server's access log in a file of the run, and the last open issue of `priority-01` in
   the server's order is given an assignee no other issue has;
3. `e2e/priority-page-lab.e2e.ts` loads `/priorities/priority-01` in 20 fresh contexts, each with
   the User-Agent `priority-page-lab/<n>`, lets the page's first page and the whole read beside it
   both reach the server, each under its own user agent (`priority-page-lab/<n>/<place>`), records
   the read the first rows come from (the first to answer among the reads whose rows hold them:
   the first page, unless the whole read answered first), and reads the whole result once every
   issue is in: the Assignee filter and the Key sort, descending. It then opens
   the page with that sort, and with the sort and that filter, already set, holds each load's
   whole read in the browser until it has read the table drawn from the first page alone, and
   reads it again once the whole read is in: the table must draw no part of the result as the
   whole. It counts the whole reads it held for each of those two loads and writes the counts to
   its JSON; without `READS_WHOLE` a load that held none cannot be measured (exit 2), unless an
   earlier line already missed, which keeps exit 1;
4. the script sends the priorities page's two fault lists 20 times each: the parked list whole,
   and the in-flight list as the web app reads it, its first page and one whole read together.
   It then times `listAll` 20 times where the app calls it: the checkout's own client sends each
   read through a `fetch` that passes it on to the server, and a read's span runs from its first
   request to the end of its last answer, on that one process's clock. Each run first sends
   `main`'s single read of the listing alone, then the checkout's own `listAll`
   (`everyAdvancesIssue`, which the issues table actions call) beside its own first page. The
   verdict on `listAll` is that it sends exactly `main`'s one request in each of those runs: the
   timer records every request it sends, and a `listAll` that sends anything else - pages in
   sequence, or a first page and then every later page at once - fails the check. Its time is
   printed as information and decides nothing: its p90, its ratio to the single read's p90 in the
   same Job, both reads' server times, the first page's p90 and the node the run is on
   (`NODE_NAME`, which the build Job sets). A `listAll split` line splits each of the three spans
   into the server's time for that request and the client and connection overhead.

The form of step 4 is the run's input, taken before the seed. Without `READS_WHOLE` the script
cannot measure (exit 2) a checkout that does not export `ISSUE_PAGE_ROWS`, whatever made the
import fail; `READS_WHOLE=1`, which only the check's control at the merge base sets, names the
whole form, and the script cannot measure a checkout that exports the count under it.

It prints the form it reads in and the check's verdict lines, and exits 0 when each holds,
1 when one misses, and 2 when it cannot measure. A load must send a first-page read that answered
200, whichever read its first rows came from: where the whole read answers first, a person sees
the whole list at once, and a line no grep reads counts those loads. Any read of a load that
answered other than 200 fails the run. Under `READS_WHOLE=1`, `listAll` times `main`'s single read
alone, as information.
`cd packages/dispatch && bun test e2e/__tests__/priority-page-lab.test.ts` runs the form's choice
against stand-ins of every tool the steps after it start.

The paged work table starts its first page and one whole read together. It draws the first page
as soon as it answers, and swaps to the whole list when the whole read answers; what waits for the
whole read is written once, on `AllInContext` (`web/src/features/project/issues-table-columns.tsx`).
Once the whole list is in, nothing reads the first page again: a refresh, `listAll` and Start next
use the whole read. The wait adds no request to an ordinary load or to an action on a table whose
whole read is in.

`e2e/acceptance/priority-page-production.sh` is the driver of the check `c-paged-page-production`:
it measures in production the server's time for the read the priority page draws its first rows
from, the page's own first request for its table's rows, which it sends itself through the API,
as `priority-list-production.sh` above sends its forms. On the live priority with the most open
issues it sends `GET /api/v1/issues?advances=<id>&open=true&limit=<rows>&offset=0`, its parameters
in the page's order, with the `Dispatch-Trees: 1` header the web app sends, as the fixture beside
it, `priority-page-request.json`, holds them: its rows per page, its path and query with
`{priority}` and `{rows}` in place, and its headers. This directory imports nothing of the web
package; `packages/dispatch/web/src/api/issue-pages.test.ts` holds the fixture equal to
`ISSUE_PAGE_ROWS` and to the request `advancesIssuePage` sends. It sends that request 200 times, one
at a time, each with the User-Agent `priority-page-production/<probe id>`, and reads back from the
container logs the `elapsed_ms` of each read. It opens no browser: production signs in no agent's
browser, and the page itself, its first rows, paging, filters and sort, is `c-paged-page`'s in the
lab. It takes the inputs, waits and resumes of `priority-list-production.sh`, whose fleet and probe
steps it shares through `lib.sh`: it stops after 21 reads took over 1,000 ms by `curl`'s clock
(`PROBE_STOPPED=reads:<n>`), prints `the first rows: p90 N ms over M reads, at most 200 ms` or
`…, over 200 ms`, and exits as that driver does, and 2 where the fixture holds no first-page
request. `BEFORE_DEPLOY=1` sends in place of the fixture's path the one `main`'s page sends first,
the unpaged `GET /api/v1/issues?advances=<id>&open=true`, with the fixture's headers.
`cd packages/dispatch && bun test e2e/__tests__/priority-page-production.test.ts` runs it against
stand-ins of `curl`, `gh`, `gcloud` and `sleep` that reach nothing past the host.

`e2e/acceptance/inbox-open-press.sh` is the driver of the check `c-open`: it presses each kind of
Inbox row (`e2e/inbox-open-press-seed.ts` lists the twelve: comment threads on an issue, anchored
to its spec, anchored to a project document and on a project document with no anchor, an answered
ask's thread, an issue message, an agent message, an open question, an approval request, a
decision block, the Reply row of an answered decision block and an ordinary decision question in
a retired issue document) over owners as large as production's largest, and judges the press by
the page's own `dispatch.inbox.open` mark. The `retired-decision` rows use the decision rows'
selector; both seed sizes open their questions before converting their pre-mortem document
through `POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert`, the server's retirement
path. It runs where Go, Bun, Playwright's Chromium and PostgreSQL 18 are installed, a build Job,
never an issue pod, from `packages/dispatch`:

```bash
OUT=<directory> [MODE=gate|profile] [SAMPLES=20] [KINDS=<kind>,<kind>] \
  [LAYOUTS=desktop,intermediate,phone] [SEED=production|small] \
  [RUNNER_CLASS=<class>] [RUNNER_IMAGE=<image>] bash e2e/acceptance/inbox-open-press.sh
OUT=<directory> MODE=production INBOX_REPAIR=<manifest> \
  bash e2e/acceptance/inbox-open-press.sh -- <reader arguments>
```

It builds the web app and runs `e2e/inbox-open-press.multiprocess.e2e.ts` on one worker against a
stack of two Dispatch processes of its own, the one stack that serves browser RUM: the page's marks
reach the round-robin proxy's receiver through Dispatch's forward (`GET /_proxy/rum` lists them).
For each layout (1440, 1024 and 390 px wide) and kind it takes `SAMPLES` first presses, each in a
fresh context once the list has settled, with alice's read marks as the seed left them, and as many
repeated presses in one context with the cache the earlier ones left, clicks and `j`, `k` and
Enter in turn. The modes:

- `gate` adds nothing to the page but what each press's evidence needs at little cost: its inputs'
  times, its `/api/` Resource Timing entries and long tasks, its marks with what the result showed
  at each, the comment IDs each comment read answered, and at the bound the pane's state and a
  screenshot.
- `profile` adds a CPU profile and a Chromium trace of each press, an Element Timing probe of the
  result, which tags its elements and so decides no gate, a timeline of what the result showed at
  each frame, and each JSON body's read and parse.
- `production` runs the expert-path reader with `--inbox-repair "$INBOX_REPAIR"` and the arguments
  after `--`, as `packages/dispatch/README.md` ("Expert-path timing report") runs it and describes
  the repair manifest, keeps its record in `$OUT/production.md`, and prints its two cohort verdict
  lines (`Inbox open configured verdict:`, `Inbox open all verdict:`), its
  `Inbox open speed condition:` line and its Inbox open rows.
  It exits 0 when the speed condition is `pass.`, 1 when it is `miss.`, 3 when it is `unknown.` or
  `pending.`, and 2 when the reader refused its input or its reads.

`SEED=small` writes small owners for a loop run. `RUNNER_CLASS` and `RUNNER_IMAGE` only name the
runner in the report's head. `e2e/acceptance/inbox-open-press-report.ts` reads the run
(`e2e/inbox-open-press-record.ts` holds its shapes) and writes `$OUT/report.md` and
`$OUT/report.json`; given the web build it also attributes a profile run's CPU time to the source.
For each case, a layout and a kind, and each sequence, it holds: every press made a mark that
reached the receiver; each measured mark is the paint of an element of the result (`render_source`
`element`), at which the result was visible and held each turn of its thread; each run past the
bound is explained by its evidence as late content or a missing paint observation; a comment read
that holds the selected thread holds nothing else, before the press too; each press landed on its
row; and the 90th percentile is at most 200 ms, decided only over the production seed and at least
20 presses. The script exits 0 when each holds, 1 when one fails or the spec failed, 2 when the
build failed, and 3 when nothing failed but a percentile was not decided, which is never a pass.
An answered ask, comment thread, issue-message conversation or Agent conversation with deferred
turns is judged against the page's complete thread read and the reader's Inbox row before the
press. Supported reads are `/api/v1/asks/{id}`, `/api/v1/comments/{id}`,
`/api/v1/issues/{key}/messages/{id}` and `/api/v1/agents/{session}/messages`, including its
`?root=` form. Each drawn turn must carry the read's ID and words at its place in the normal order
and fold. Every undrawn turn needs a stand-in outside and below the viewport. No intersecting body
may wait on Markdown or display raw Markdown. Missing read, row, view or required observations
fail.
Whole-drawn records retain the strict seed-order and fold judgement when every turn is accounted
for and every observed stand-in, pending-body and raw-Markdown count is zero. Stored records retain
their original marks; missing fields are not observations of zero. Required comment-response bodies
must prove membership: unavailable bodies fail rather than becoming empty ID lists. The collector
reads queued response bodies after the endpoint and profile stop, and drains them before another
press. `bun e2e/acceptance/inbox-open-press-report.ts --compare-stored <out>` prints original and
final judgements without replacing `report.json`; it exits zero only when judgement fields are
unchanged.
`cd packages/dispatch && bun run test:harness e2e/__tests__/inbox-open-press-report.test.ts` runs
the report's gates over made-up runs.

`e2e/inbox-ask-view-moves.multiprocess.e2e.ts` runs three rows: an answered ask, issue comment
thread and Agent conversation, each with 335 replies. Each opens beside the Inbox list at 1440 px
and runs End, PageDown and one wheel turn, each from a fresh context. Frames are held from the
page's open mark through any batch already rendering, until the input; each move must still have
deferred work at input.
Each move checks the completed thread view at the mark, at input and once still, plus every sampled
movement frame. Focus stays on the pane; the selected row, selection and draft in that thread's own
composer stay unchanged. Read routes answer 204 without changing the seed. Comment and Agent read
marks require the normal one-second, 75% readable-target dwell, including the tall-target container
rule. Positive End moves must exercise a readable newest turn.
It runs only where `INBOX_ASK_MOVES` is set, in two-process mode, the one stack that serves the
mark, against a built web app, in a build Job, never in an issue pod:

```bash
cd packages/dispatch
bun run build:contracts && bun run build:web
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_PROCESSES=2 INBOX_ASK_MOVES=on \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
  --retries=0 --output <directory> e2e/inbox-ask-view-moves.multiprocess.e2e.ts
```

`INBOX_ASK_MOVES=no-view-flush` drops the staging input and scroll listeners before application
scripts run. Every kind must fail: End must stop short of the completed thread's end or expose
deferred content in view. A fully drawn thread at input invalidates the control rather than proving
sensitivity. Records are `<move>.json` under each row's output directory.
`cd packages/dispatch && bun run test:harness e2e/__tests__/inbox-ask-view-moves.test.ts` runs the
moves' judgement over made-up records.

### Inbox thread parity

`e2e/inbox-thread-parity.e2e.ts` records the ten Inbox thread kinds against a real stack.
Its seed extends the small open-press fixture with SQL-only legacy reply edges and rows,
direct `answers`, nested and equal-time replies, deleted intermediate posts, block replies,
read folds and unread marks. Its browser rows also record closed-owner actions, isolated
readers, a reused context, API readback of sends, drafts, live add/edit/delete updates and
the base's 75%-visible, 1,000 ms read dwell.
The Inbox does not render a reply-block excerpt in the base. The reader check records that
field from the content responses the browser receives, not an invented visible quote.

The agent conversation exercises a live session reply and separately probes the issue-only
`PATCH` and `DELETE /api/v1/messages/{id}` routes with that reply's author. Their observed
refusals must preserve both stored and drawn content.
Its withdrawal row stops turns through `POST /api/v2/agents/{session_id}/interrupts`, with
the session's answer set through the `as=interrupt` test-hook arm of
`POST /api/v1/agents/{session_id}/stream/_test/publish`. Both checkouts must carry that arm.
A stop with no responder and a `nothing_to_stop` answer must change no delivery and append no
`message.withdrawn` event. A `stopped` answer must withdraw exactly its reported messages,
append one event per message, deliver those events on the open page's live socket and mark
each turn withdrawn without a reload.
The selected-conversation proof runs in `inbox-thread-old-client.multiprocess.e2e.ts`, where
process B can execute frozen existing-server code. The single-build spec retains its other
23 rows. Keep the original old-window failure and controls as reproduction evidence; do not
rerun that failure merely to confirm it.

The three `selected conversation:` rows cover retention/updates, a computed selected response
delivered last, and a computed list response delivered last. Every expected conversation read
uses B's `GET /api/v1/messages/{root}` with `Dispatch-Trees: 1`. Same-reader Inbox admission
and unread state come separately from B's `/api/v1/me/replies?kind=agent&state=inbox`; registry
names come from the registry owner. The harness checks B's binary COMMIT and the proxy's
response attribution. An existing route on A is not an independent oracle: the candidate
changes helpers shared by its generic and root-filter reads.

Under Spec v6 / Verification v7, compare after the eligible marks and every refresh,
withdrawal and rename. The selected result must match B's ordered bodies and deleted,
edited, withdrawn and unread state. A separate Bob context checks reader-specific admission
and shaping. Preserve current refusal/unavailable controls and compare with a nonempty
same-reader base-page conversation for relative update application. Both contexts receive
corresponding live events together, with unheld HTTP responses. A registry rename instead
holds the actual responses carrying the new title and releases both together, without
changing either page's poll cadence or manufacturing an event.
Body snapshots put spaces at semantic block boundaries and preserve inline text joins.
After that normalization, the comparison is exact: joining or splitting words fails.
An update wait names its stage and reports the last content differences. On failure it
writes `selected-update-<stage>.json` in the test's output directory, with the frozen
expected result, last observation and observation history.
Registry renames read the selected session's `AgentName` link inside its
`data-agent-name` wrapper on both builds. Navigation links to the same live view do not
name the session; a stale or missing name still fails the rename check.
The conversation read records include browser-clock `timing.startedAt`, `sentAt`,
`responseAt` and `finishedAt`, plus the answering process. Unavailable network phases
are null. `scope.registryRequests` and `evidence.controlReads.registryRequests` record
each page's registry requests and the selected session's title in each answer. Compare
those requests with `releasedAt` (common delivery), `contentAt` (matching DOM state), and
`paintedAt` / `paintedFrame` (the first native frame whose PNG contains the matching-state
witness). A DOM commit or requestAnimationFrame callback alone is not paint.

The retention row launches Chromium headless shell with
`--run-all-compositor-stages-before-draw`.
It creates both targets with `Target.createTarget(enableBeginFrameControl: true)` and
commands identical `HeadlessExperimental.beginFrame` ticks on both. The interval reported
to each compositor is 1,000/60 ms. Each pair starts counting at its common delivery, not
at independently phased page clocks. Frame commands wait for both native completions;
records retain each command time, completion time, renderer `Performance.Timestamp`
sample taken after completion, PNG hash and witness pixel. Slow capture/completion is
therefore visible in the evidence; the tick count is not a wall-clock deadline.
The same MutationObserver code on both pages changes a red witness to green in the
microtask that first sees the complete expected state and a visible changed element.
Every measured update attaches before/paint PNG crops of that element and requires
changed pixels in the witness frame. Unsupported control or missing PNGs fails with
`comparative proof unavailable`; there is no DOM/rAF fallback.

The protocol contract is in Playwright's
`playwright-core/types/protocol.d.ts`, `HeadlessExperimental.beginFrame` and
`Target.createTarget`: beginFrame returns after completion and captures the resulting
frame; target control requires headless shell. See also
<https://chromedevtools.github.io/devtools-protocol/tot/HeadlessExperimental/#method-beginFrame>.
The installed `playwright-core/browsers.json` names the pinned Chromium version; the
snapshot records the actual `Browser.getVersion` result and launch flags.

A candidate painting in any later commanded frame than its base control fails. Equal
frames pass; there is no one-frame allowance, averaging or majority rule. The separate
opt-in calibration below applies this same comparator to five independent paired
fixtures on frozen B/B, same reader Alice, separate conversations kept in B's list window.
Each fixture exercises refresh, withdrawal and rename once (15 pair-kind records).
`paint-calibration.json` preserves every pair, including incomplete observations, signed
frame deltas, rejection counts and min/median/max per kind. Any later or incomplete pair
sets `summary.comparativeProofAvailable=false`: this is an instrument diagnostic, not a
product pass or failure. It has no retries and does not change the final comparator.

The stale-response rows fetch and buffer the real old answer before changing state, then
fulfill it after the newer selected result. The old list must contain the selected root,
older content and unread/New state before the eligible marks. Record every subsequent DOM
state as well as requestAnimationFrame observations: a temporary old-state overwrite still fails.
The rows also retain the draft, focus/caret, fold and selection and send the kept draft to
check its stored parent and delivery target.

Capture conversation request paths, parameters and returned root/member IDs through these
steps. Extra pages, larger limits and unrelated hydration fail even if the final visible
window is unchanged. Ordinary reads must match a window read independently from B. Pair
this wire check with the Go statement/EXPLAIN scale check for server selection/hydration.
The reader rows attach redacted owner-list and focused-read responses. They compare the
same reader's status, seeded objects, focused reply-block fields and rendered Inbox outcome
after project visibility changes. A base refusal must remain a refusal; candidate-only
exposure or loss fails.
They do not define private-project policy from a successful base response.
SQL deletion fixtures establish read parity, not live propagation.
Run the document-stage check beside this driver for Verification v4's readiness, failed
document/facts reads, missing blocks/anchors, placement and interaction continuity.

Build and run in CI or a `builds-linux` Job, never in an issue pod. Run the same spec and
fixture at the frozen base `d74020d5b382d8832dd4d0c84ea2475bffa7722f` and at the candidate.
The branch carrying this check must be present in both checkouts; it changes no product code.
From `packages/dispatch`, after installing dependencies:

```bash
bun run build:contracts && bun run build:web &&
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin bunx playwright test \
    --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 \
    --output /work/out/results e2e/inbox-thread-parity.e2e.ts
```

Each row writes and attaches `parity.json` under its own Playwright output directory.
Generated fixture IDs, including the document owner, use stable aliases in these snapshots.
Keep the complete output directory from each build. The comparison reads either one JSON
file or all `parity.json` files recursively under a directory:

```bash
bun e2e/acceptance/inbox-thread-parity-compare.ts <base-results> <candidate-results> \
  --correction=selected-agent-current --selected-proof=<two-build-results>
bun e2e/acceptance/inbox-thread-parity-compare.ts <base-results> <base-results> --base
bun test e2e/__tests__/inbox-thread-parity.test.ts
```

The comparison exits 1 on a content, order, fold, mark, quote, action, read-set or access
difference, or a live update later than the recorded base update under equal delivery.
It exits 2 on missing or malformed input. The only content exceptions are the selected
legacy subtree's recovered turns and its resulting normal fold, and reply-block fields
equal to that reader's focused API answer. The legacy expectation comes from the base's
expanded canonical thread under the legacy row's read mark. A reference that changes an
already drawn turn is rejected; it admits no ancestor or other branch.

For each negative control, run the comparison with `--control=<name> <output.json>` after
the two input paths. This writes the faulty candidate snapshot and must exit 1. The names
are `drop-descendant`, `drop-answer`, `other-branch`, `reader-excerpt`, `own-refresh`,
`missing-action`, `forbidden-action`, `mount-read`, and `wrong-read-set`. Each control
changes only its named evidence; the unit tests run all nine without a browser.
Use the base-derived expected candidate for controls before a candidate recording exists;
that generated input is control data, never candidate evidence.

```bash
controls="$(mktemp -d "$TMPDIR/inbox-parity-controls.XXXXXX")"
bun e2e/acceptance/inbox-thread-parity-compare.ts <base-results> <base-results> \
  --expected-candidate "$controls/expected.json"
bun e2e/acceptance/inbox-thread-parity-compare.ts <base-results> "$controls/expected.json" \
  --control=drop-descendant "$controls/drop-descendant.json"
```

Repeat the last command with each name above. Each must report its named difference and
exit 1. Do not use the generated expected snapshot as a candidate run.

The correction's controls take the single-build candidate results and the paired proof
artifacts. Each must exit 1. The original names remain: `selected-blank`, `selected-stale`,
`selected-withdrawn`, `selected-deleted`, `selected-access` (403), `selected-not-found` (404),
`selected-unavailable` (503), `selected-reader`, `selected-other-conversation` and
`selected-cross-reader`. The new proof controls are `proof-oracle` (the same wrong answer
from candidate code), `proof-extra-page`, `proof-larger-limit`, `proof-unrelated-read`,
`proof-stale-selected`, `proof-stale-list`, `proof-slower-refresh`,
`proof-slower-withdrawal` and `proof-slower-rename`.

```bash
bun e2e/acceptance/inbox-thread-parity-compare.ts <base-results> <candidate-results> \
  --correction=selected-agent-current --selected-proof=<two-build-results> \
  --control=proof-oracle "$controls/proof-oracle.json"
```

For old-client compatibility and the frozen selected-conversation proof, build the frozen
base and give both its binary and web bundle to the two-process harness. Run from the
repository root in the same build Job:
The checkout must hold the base's ancestor chain and the release-floor tag. A
`legion-remote-test.sh --pr-base main` Job fetches both histories whole, and its `origin` is a
local stand-in that holds no tag, so fetch the tag from its `github` remote first:
`git fetch --filter=blob:none github tag legion-envoy-v30.11.0`.

```bash
packages/envoy/scripts/build-dispatch-build.sh \
  --commit d74020d5b382d8832dd4d0c84ea2475bffa7722f --out /work/base-dispatch
cd packages/dispatch
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_RUM_FIXTURE=1 \
  DISPATCH_E2E_BINARY_B=/work/base-dispatch/envoy-dispatch \
  DISPATCH_E2E_WEB_DIST_B=/work/base-dispatch/web \
  bun run e2e:multiprocess -- inbox-thread-old-client.multiprocess \
    --project=chromium --workers=1 --retries=0 --output /work/out/old-client
```
To run only the native-paint rows, add
`--grep 'frozen oracle, scoped reads and equal-delivery updates'` to the command above.
For the predeclared identical-build calibration, use the same frozen B inputs and replace
the final command with:

```bash
DISPATCH_E2E_THREAD_PAINT_CALIBRATION=1 \
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_RUM_FIXTURE=1 \
  DISPATCH_E2E_BINARY_B=/work/base-dispatch/envoy-dispatch \
  DISPATCH_E2E_WEB_DIST_B=/work/base-dispatch/web \
  bun run e2e:multiprocess -- inbox-thread-old-client.multiprocess \
    --project=chromium --workers=1 --retries=0 \
    --grep 'identical-build native-paint calibration' --output /work/out/calibration
```


For the old-client rows, `dispatch-e2e-page=b` takes each page and asset from the frozen base,
and `dispatch-e2e-api=a` takes its API, sockets and `/auth` from the candidate. The spec checks
those assignments in the proxy's request and socket records.
The server-wide test hooks enter A once, because the server already fans them out through
the shared database. In particular, the interrupt fixture must be configured on A: the
frozen B build does not understand `as=interrupt`. Process-local room hooks still reach
both processes.

The same file also runs the candidate page against the frozen base server. Its page stays on A.
With the API on A, it opens an older Agent conversation, marks its replies read, and sees A's
session window leave out the root. A read mark refreshes the Inbox rows, not the cached session
window, so the writer adds one unrelated conversation on A to make that window read again.
That addition is not a reply to the selected root and cannot bring it back into the window.
The initial open must emit a completed RUM mark before this addition: the refresh can replace
the open's result before its native-paint observation completes. Over-bound marks do not count
as completed opens.
The spec holds the resulting first read by `root` until the API moves to B, then rotates the
live socket onto B. Each row runs one change on a conversation still outside the window:
a withdrawal, a registry rename, or a reply.
For each change it reads the protected refresh's answer and confirms through
`/_proxy/requests` that B gave it. B's window omits the root after a withdrawal and a rename, so
the pane must show `NO_ROUTE_ROLLING_RELEASE_MESSAGE`, with no cached or empty conversation.
After a reply, B's window holds the root again, so the pane must draw that row exactly as B's
authoritative read gives it.
While the API is on B, no read mark and no completed `dispatch.inbox.open` mark may be sent.
The rename row holds the candidate page's actual `/api/v1/agents/states?id=...` read and checks
B's missing-route response and release-in-progress presentation, then probes B's root read.
It does not interpret the unsupported registry route as an ended session. With the API back
on A, it waits for the renamed session in a successful registry response and in the pane;
the reopened conversation must equal A's authoritative read, including the change.
The single-build registry stage accepts the base page's `/api/v1/agents` list or the candidate
page's scoped states response, but only when it contains the selected session's new title.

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

`e2e/acceptance/stores-moved-staging.sh` is the driver of the check `c-stores-moved-staging`.
It checks the machine-readable clauses from one completed `staging.yaml` run, its jobs, and its `staging-test-stores-moved-<run id>` artifact.
This verifier serves exactly `STAGING_TEST_NAME=stores-moved`, not arbitrary staging tests.
It verifies the run-owned database route, not a reservation-with-backup route.
It starts no run, waits for none and writes nothing: its only remote reads are `gh api` reads, as the account `gh` is signed in with, of the run, of its jobs and artifacts (100 to a page) and of the artifact's zip.
It reads nothing of staging's cloud project, and it names no repository, address or credential of its own.
Its six inputs are required, and an unset or malformed one exits 2 before any read: `STAGING_REPOSITORY` (`owner/name`), `STAGING_TEST_NAME`, `STAGING_RUN_ID`, `CANDIDATE_SHA` (this head), `CANDIDATE_IMAGE_DIGEST` (`sha256:<64 hex digits>`, read from the build of this head's image) and `BASELINE_SHA` (the source commit of the baseline build the tester recorded).
It needs `gh` with `api --paginate --slurp` support, `jq` and `unzip`.
The staging reader is the workflow's test Job that reads the candidate API and preserves its result.
The ordinary binding is the database Secret used by the main deployment outside the test.
The candidate uses a different, run-owned binding during the test.
From `packages/dispatch`:

```bash
STAGING_REPOSITORY='<owner>/<repository>' STAGING_TEST_NAME=stores-moved \
  STAGING_RUN_ID='<run-id>' CANDIDATE_SHA="$(git rev-parse HEAD)" \
  CANDIDATE_IMAGE_DIGEST='sha256:<digest>' BASELINE_SHA='<commit>' \
  bash e2e/acceptance/stores-moved-staging.sh
```

Each section, under `== <section>`, prints the values it reads, and each clause that holds prints `PASS: <section> <what>`; the last line is `PASS: stores-moved-staging …`.
Without replacement inputs, the final line says all machine-readable clauses passed and requires the tester's production-record comparison before recording a result.
With either replacement input, the final line says `CONTROL - not staging evidence` and lists the replaced reads.
The first clause that fails prints `FAIL: <section> <what>: <what it read>`, with the values the clause compares, and exits 1; so does a `gh api` read that fails.
No line it prints starts with `SKIP`.
The sections read these fields, the run's from the run and jobs answers and the rest from `staging-test-result.json` unless named otherwise:

- `run`: `path` is `.github/workflows/staging.yaml`, `head_branch` is `main`, and `event` is `workflow_dispatch`.
  The run has `status=completed` and `conclusion=success`.
  The jobs `staging test stores-moved`, `staging head-apply <program> at #<n>` and `staging restore <program> from main` each completed with `success`.
  The run's `head_sha` is the commit of the workflow's `main`: the driver prints it as that, and never reads it as the deployment pull request's head or as `CANDIDATE_SHA`.

- `artifact`: the run holds the artifact, unexpired, with `output.txt` and `staging-test-result.json`; `test`, `runId` and `result` (`passed`) are this test's and this run's, and `commit`, printed as the deployment pull request's head the run applied, is `lifecycle.ownership.headCommit`; `lifecycle.ownership.state` is `closed`, and neither the ownership record nor `lifecycle.cleanup` holds a `recovery`; and the record's six `stages`, from `baseline` to `cleanup`, each succeeded for this run, head and database, in order.
  An original run whose objects a later recovery removed never publishes this artifact, and an artifact that records a recovery fails here.

- `applied`: the digest of `applied.image` is `CANDIDATE_IMAGE_DIGEST` (both printed), and the same image is the recorded candidate pin (`lifecycle.ownership.images.candidate`), the image of `candidate.deployment`, of each pod in `candidate.pods` (with its `imageID`) and of `candidate.versionsGate`; `applied.sourceCommit` and `candidate.health.commit`, the candidate's own `/healthz`, are `CANDIDATE_SHA`.

- `isolation`: `lifecycle.ownership.resources` names this run's database and login (`stores_moved_<run id>`), binding Secret (`stores-moved-<run id>-database`), and objects.
  Every resource ID must match its run-owned name.
  `claimedAt` is not after any recorded Job creation, and the record includes the baseline Job's creation time.
  Equality is allowed because these timestamps have second precision.
  Each capture's `binding` names this database, private deployment head, images and fixture script.
  The candidate Deployment, pods and versions gate read `DATABASE_URL` from the run-owned binding.
  `lifecycle.quiescence.closed` must be true: ordinary callers were closed during the candidate's use of that isolated database.

- `provenance`: `baseline.productionProvenance` equals `lifecycle.ownership.baselineProvenance`, holds the keys of the agreed bridge, was read from the pull request and head the run applied, and its `objectText` is the JSON of its `object`; the `object` is `{record, observation}` in the agreed form; `observation.baselineSha` and `selectedBaseline.sourceCommit` are `BASELINE_SHA`, and the selected image's digest is `observation.baselineImageDigest`; and either `BASELINE_SHA` is `observation.production.sourceCommit` with equal digests and no guards, or both `sqlComparisons` (production to `BASELINE_SHA`, `BASELINE_SHA` to `preMoveBaselineSha`, over the same store SQL paths) read `unchanged`.
  A missing guard fails as missing, and a changed one as a change.

- `baseline`: `baseline.api` has stage `baseline`, working database health, and both health and baseline commits equal to `BASELINE_SHA`.
  `ownership.baselineCommit` also equals `BASELINE_SHA`.
  `baseline.image` and `baseline.api.baseline.image` equal the selected image, and the baseline pods' image IDs identify its digest.
  The baseline Job completed before each candidate pod was created.
  `baseline.seedSha256` matches the recorded fixture script.
  `baseline.api.fixtures` preserves three priorities, their rank move and deletion, asserted and retracted advances, two step attempts, a handoff report, their plan, and a rated retro.
  It also preserves an issue finished without a run or plan, and both nonempty priority fault lists.

- `old-tables`: `baseline.snapshot.relkinds` holds `priority_nodes`, `priority_tuples`, `workflow_nodes` and `workflow_tuples` as `r`, and `baseline.snapshot.populations` more than 0 rows and tuples of `priority`, `step` and `plan`.
  The API capture time must not follow the snapshot capture time.
  The snapshot must precede every candidate pod's creation.
  Missing or unparseable timestamps fail.
  No freshness duration is imposed.
  A view there is a staging whose stores have already moved, and it fails, naming the moved baseline.

- `boot`, from `output.txt`: the move's complete log comes from container `envoy-dispatch` in one of the candidate pods.
  Its migrations begin/end and move begin/end markers occur in order.
  The driver prints the preserved lines between the first and last markers.
  Every census comparison reports `0 differing`.
  Each store's node-row and tuple comparison has equal old/moved counts and valid, equal 32-digit lowercase MD5 digests.
  Census counts must be zero and no first-difference line may appear.
  Both migrations and move durations must be present, nonempty strings.
  The driver prints them without a staging-time bound.

- `move`: each store's nodes and tuples, and each kind's (`stores.<store>.kinds.<kind>`), carry a count above 0 and a SHA-256 digest in both snapshots; `postmove.snapshot` reads the four names as views (`v`) and was captured before the writes through them (`postmove.snapshot.captured_at` before `postmove.api.captured_at`), so it is the moved rows before any compatibility write; and the counts, digests and `normalization` of the two snapshots are equal.

- `ready`: the head-apply job names the recorded pull request, and `applied.ready` is true.
  The candidate Deployment has all wanted replicas updated and ready at its observed generation.
  Each candidate pod is `Ready`, and `candidate.versionsGate` is `Complete` and not `Failed`.

- `writes`: `postmove.api` reports baseline commit `BASELINE_SHA` and the selected baseline image.
  Its candidate health reports `CANDIDATE_SHA` and `db=true`.
  Its writes are a priority, the retracted issue advancing it, and a run.
  `postmove.imageAttestation` records the selected digest, and every writer Pod image ID identifies that digest.
  Before and after these writes, both builds return complete fixture readbacks.
  The prewrite read equals the original baseline fixture capture, and each write reads back through both builds.
  `candidate.readbacks` preserves the postwrite fixture shapes.

- `restore`: `lifecycle.restore.success` is true and its `versionsGate` is `Complete` and not `Failed`, running the image main pins (`lifecycle.ownership.images.baseline`) on the ordinary binding; its `route` is named; its `record` is an untargeted `restore` of main at the run's `head_sha`, by this run, with no pull request; `lifecycle.servedBuild` serves `BASELINE_SHA` with its database; `lifecycle.binding` names one ordinary Secret for the Deployment and the versions gate, not the run's own; `lifecycle.reopen.reopened` is true; and `lifecycle.cleanup` is closed, names exactly the ownership record's objects, each removed, the run's own database among them.
  The workflow asserts the restored Deployment's ordinary binding and cleanup outcomes.
  Native Deployment/Pod readiness, image IDs, health reads and the versions Job provide the corresponding API readbacks where present.
  The verifier retains consistency checks between these assertions and copies, including served-build, binding and cleanup-resource equality.
  A restore record may belong to an earlier successful attempt of the same run.
  The verifier binds its run ID and main commit without requiring its attempt to equal the latest run attempt.

- `output`: the final nonempty line of `output.txt` must start with `PASS: `.
  The file must contain no `SKIP` line and must retain all seven lifecycle section headers in order.

The tester's own Dispatch record of the production build it observed is the authority on the baseline.
The production-observation transport copies that record's observation through the deployment pull-request body into the artifact.
Its envelope contains the exact JSON text, body hash, read time, private pull-request/head identity and selected baseline image.
The driver prints the copy and checks its structure and bindings, but it does not read the tester's private record.
Before recording a result, the tester must compare the complete printed observation with that prior record.
For an alternate baseline, this comparison includes the exact SQL path set recorded by `c-stores-moved`, not just equality between the two transported guard lists.
The syntax filter on `.go` and `.sql` paths does not prove SQL path completeness.

Two inputs replace a live read, after it ran, for the check's negative controls alone: `STAGING_RUN_FILE`, the run as `gh api` answers it with one key added, `jobs`, every job of the run in the order of its pages; and `STAGING_EVIDENCE_DIR`, the artifact's files.
The run file must carry the live run's `id`, `run_attempt` and `head_sha`, and every check reads the copies as it reads the live answers.
Once a staging run of this head has completed, the tester copies its answer and its artifact into a directory outside the checkout, because the copies hold the deployment's run and job identifiers and jj snapshots every file under the checkout:

```bash
export STAGING_REPOSITORY='<owner>/<repository>' STAGING_RUN_ID='<run-id>' STAGING_TEST_NAME=stores-moved
export CANDIDATE_SHA="$(git rev-parse HEAD)" CANDIDATE_IMAGE_DIGEST='sha256:<candidate-digest>' BASELINE_SHA='<baseline-commit>'
copies="$(mktemp -d)" &&
(
  set -o pipefail
  runs="repos/$STAGING_REPOSITORY/actions/runs/$STAGING_RUN_ID"
  gh api "$runs" >"$copies/run.json" &&
    gh api --paginate "$runs/jobs?per_page=100" --jq '.jobs[]' | jq -s '{jobs: .}' >"$copies/jobs.json" &&
    jq -s '.[0] + .[1]' "$copies/run.json" "$copies/jobs.json" >"$copies/run-copy.json" &&
    id="$(gh api --paginate "$runs/artifacts?per_page=100" \
      --jq ".artifacts[] | select(.name == \"staging-test-$STAGING_TEST_NAME-$STAGING_RUN_ID\") | .id")" &&
    gh api "repos/$STAGING_REPOSITORY/actions/artifacts/$id/zip" >"$copies/artifact.zip" &&
    unzip -q "$copies/artifact.zip" -d "$copies/evidence"
)
```

Apply one control change to fresh copies, then run the driver from `packages/dispatch` with the six inputs and both replacement paths, each an absolute path under `$copies`.
The restore control changes two fields as one control.
For control 1, set `other` to the digest of a different image and create a separate evidence copy:

```bash
other='sha256:<64-hex-digest-of-another-image>'
[[ "$other" != "$CANDIDATE_IMAGE_DIGEST" ]] &&
  cp -R "$copies/evidence" "$copies/evidence-control-1" &&
  jq --arg other "$other" '.applied.image |= (split("@")[0] + "@" + $other)' \
    "$copies/evidence/staging-test-result.json" >"$copies/evidence-control-1/staging-test-result.json" &&
  STAGING_RUN_FILE="$copies/run-copy.json" STAGING_EVIDENCE_DIR="$copies/evidence-control-1" \
    bash e2e/acceptance/stores-moved-staging.sh
```

Each control must exit 1 on the `FAIL:` line listed below:

| Control | The change | The `FAIL:` line |
|---|---|---|
| 1 | `.applied.image \|= (split("@")[0] + "@" + $other)`, with `--arg other <another image's digest>` | `applied`, printing both digests |
| 2 | `.baseline.snapshot.populations.priority.nodes = 0` | `old-tables`, naming the missing population of priority rows |
| 2, again | `.baseline.snapshot.relkinds \|= map_values("v")` | `old-tables`, naming the moved baseline |
| 2, a third time | `del(.postmove.snapshot.stores.priority.kinds.priority.tuples.digest)` | `move`, naming the missing digest |
| 3 | in `$copies/run-copy.json`, `.status = "in_progress"` | `run`, naming the run's status |
| 3, again | in `$copies/run-copy.json`, `(.jobs[] \| select(.name == "staging test stores-moved") \| .conclusion) = "failure"` | `run`, naming that job |
| 4 | `.lifecycle.restore.success = false \| .lifecycle.restore.versionsGate.status.conditions = [{type: "Failed", status: "True", reason: "BackoffLimitExceeded"}]` | `restore`, naming the restore and its versions gate |

A copy changed this way, or any artifact made off staging, is a control of the driver and never staging evidence: only a completed staging run of this head answers the check.

`e2e/acceptance/replace-blocks.sh` drives what `doc-edit`'s `replace` does with a `with` that
names blocks: a list written over a paragraph's whole text, a list written over the text of a
nested list item, the refusals in a heading, in a table cell and for a `with` opening with the
matched item's own marker, and the markdown each edit answers with. It takes the first three
inputs, with `PROJECT` optional (unset, it makes a project of its own), and writes one issue in
that project. The create of that project names `DISPATCH_DEFAULT_ASSIGNEE`, the person its
unowned work lands on: the bearer acts for no person, so the server refuses a project that names
none (`400 INVALID_PROJECT`). That input is required with `DISPATCH_URL` and no `PROJECT`; with
`DATABASE_URL` it defaults to `alice`, whom the instance this run starts seeds and signs in; and
with a `PROJECT` the server already holds, nothing is created and it is not read. It is the one
driver that can start its own server: given `DATABASE_URL`, a
loopback database of the run's own, it starts `bun run dispatch:local` and stops it again from
its own trap. That command truncates and reseeds the database it is given, so before anything
starts the run asks the server the connection string reaches, through `psql`, which database it
is (`current_database()`) and which port it answers on (`inet_server_port()`), and asks the same
through `LEGION_TEST_PG_DSN` where that is set. It refuses a connection string it gets no answer
through, and a database of the same name as the shared one on a server it cannot prove is
another: two names that differ pass, and two equal names pass only where both servers answered a
port and the ports differ. It parses neither string itself, so the database it judges is the one
libpq connects to, however the string spells it; it reads `DATABASE_URL` with no `PG*` variable
set, as the instance reads it.
The connection string the run is given must carry everything libpq needs to connect — host, port,
user, password and TLS settings among them — since the run unsets every `PG*` variable before it
starts the instance, so none survives into it.

```bash
createdb -h 127.0.0.1 -p 5433 -U legion_test dispatch_local_replace
DATABASE_URL=postgres://legion_test@127.0.0.1:5433/dispatch_local_replace?sslmode=disable \
  bash packages/dispatch/e2e/acceptance/replace-blocks.sh
```

`e2e/acceptance/create-document.sh` drives the command line's own create, the one that makes a
document from a title with no file and no text, through the same real CLI. It takes `DISPATCH_URL`,
the bearer and `DISPATCH_DEFAULT_ASSIGNEE`, a person who has signed in to that server: the bearer
acts for no person, so the project it creates must name the person its unowned work lands on
(`400 INVALID_PROJECT` otherwise). It makes the project and the issue it needs, and runs ten
assertions:
`dispatch artifact --issue <KEY> --name "Launch notes"`, with neither `--path` nor `--content`,
exits zero and says the document was made, naming its `dispatch://` reference; that reference
reads back one version whose markdown is empty; `dispatch read --issue <KEY>` lists the document
under `Documents:`; `dispatch doc-edit` writes a line into it and the line reads back; the same
name a second time with no content is refused, naming the document that holds the title; that
same create with `--force` is refused too, since a create with no content has no version
`--force` could ask for; `--name rows.jsonl` with no content is refused by the Markdown-name
rule, which sends nothing; and `--path` and `--content` each still make a document. Each passing
assertion prints `PASS: <n> <what>` on stderr, the first failure prints `FAIL:` and exits 1, and
a run that reaches the end writes `all <n> assertions passed` as the one line on stdout, so a run
cut short fails a reader that reads that line.

`e2e/acceptance/with-harness.sh` runs one command against a stack of its own, for a driver that
has no server to speak to: it starts `e2e/harness-up.ts`, waits for the stack's exports, applies
them, runs the command with `DISPATCH_E2E_PORT` and the rest in its environment, and stops the
stack when the command ends, exiting with the command's own status. From `packages/dispatch`:

```bash
DATABASE_URL=<a PostgreSQL this run may truncate> bash e2e/acceptance/with-harness.sh \
  bash -c 'curl -sS -o /dev/null "http://127.0.0.1:$DISPATCH_E2E_PORT/auth/_dev/signin?login=alice" &&
    DISPATCH_URL=http://127.0.0.1:$DISPATCH_E2E_PORT DISPATCH_TOKEN=e2e-token \
    DISPATCH_DEFAULT_ASSIGNEE=alice bash e2e/acceptance/create-document.sh'
```

The `curl` is the harness's dev sign-in (`/auth/_dev/signin`), which records `alice` as a person
who has signed in, so the project may name her.

`e2e-token` is the agent bearer the harness pins.
The browser suite starts its stacks through Playwright's own global setup, which no shell driver
can reach.

`e2e/acceptance/lib.sh` is the preamble and the check vocabulary the drivers in `e2e/acceptance/`
share: it refuses an unset input or a missing command with exit 2, reads the bearer from
`DISPATCH_TOKEN` or `DISPATCH_TOKEN_FILE` without printing it, unsetting both so no process the
script starts inherits it, and holds the `pass`, `fail`, `skip`, `want_status`, `expect` and
`query` each of them checks with.
It also holds the steps the three looks at production share: `cannot_measure`, which ends a look
that cannot measure with exit 2; `stamp` and `epoch`, a time as a look prints one and back again;
`now`, the host's clock in seconds; `fetch`, one GET with its status and curl's time;
`p90_rank`, the rank of the p90 among n values;
`p90`; `fleet_commit`, the commit `/healthz` says the fleet serves; `carries`, GitHub's compare of
`MERGE_SHA` with a commit; `container_log`, the `gcloud logging read` of Dispatch's container logs
with the flags and terms it is given, through which `access_log` reads; `access_log`, the
`gcloud logging read` of the access log's lines; `request_fields`, the status and the elapsed time
an access log line holds; `announcement`, the server's newest announcement
of a build in those logs; `fleet_since`, the start of a look's three hours;
`fleet_waits`, the line that ends a look still waiting for the fleet's three hours (exit 3); and
the probe's steps: `probe_numbers`, the probe's numbers, which each look sets first;
`probe_inputs`, an earlier look's probe given back to it; `probe_replays`, the look that reads such
a probe back and sends nothing; `fleet_serves_merge`, the fleet's commit and its three hours before
a probe is sent; `largest_priority`, the live priority with the most open issues;
`probe_starts`, the probe's id and start; `send_probe`, the
probe sent now; `probe_sent`, what it sent of each form; `read_probe_log`, its lines the log holds
now; `probe_complete`, whether the log holds every line it sent; `probe_log_wait`, the one loop
that reads a probe's lines again until they are all there or the window ends; `probe_lines`, the
probe of forms read through it; `probe_verdicts`, each form's p90 by the server's
clock; `probe_over`, a form whose p90 is over the bound; and `probe_waits`, when the next look
comes where the lines decided nothing yet, with the span a lost line names.
It holds the steps `priority-page-lab.sh` judges its browser run's loads with:
`navigation_line`, `first_page_read`, `paged_line`, `load_reads`, `read_issue_page_rows`,
`listall_check`, `listall_spans`, `listall_line` and `held_whole_read_line`.
Every driver sources it, most of them directly, except those the list after "These drivers source
none of it" names.
`answer-attribute-removal.sh`, `answered-decisions.sh`, `decision-nodes.sh` and
`restore-redirects.sh` source `lib-baseline.sh` beside it, and `lens-schema.sh` and
`node-visibility-census.sh` source it through `lib-processes.sh`, which sources `lib-baseline.sh`,
which sources `lib.sh`.
These drivers source none of it:
`document-roundtrip.sh` and `omp-roundtrip.sh` check with functions of their own,
`outside-path-reach.sh` is handed to a person as one file (below), `outside-edge-refusals.sh`
is one file that sources nothing (below), and the outside agent's legs, `outside-agent-public.sh`,
`outside-agent-tailnet.sh` and `outside-agent-codex.sh`, source `outside-agent-lib.sh`, since
`outside-agent-lib.sh` is written for bash 3.2, as the public leg is, and `lib.sh` is not (it runs
`declare -A` and `mapfile`).
`with-harness.sh` is no driver and sources none of it, and a file another script of the directory
sources, such as `lib-baseline.sh`, `lib-processes.sh`, `seed-decisions.sh`,
`node-visibility-census-lib.sh` or `outside-agent-lib.sh`, is a file a driver sources, not a
driver.
`e2e/acceptance/node-projects.sh`, which sources it directly, is the driver of the check
`c-a-node-projects`.

`e2e/acceptance/outside-path-reach.sh` is the driver of the check `c-outside-path-reach`: it
measures which of our listed addresses a machine reaches over the path given to a person from
outside. What it measures is TCP connects from the machine it runs on to the listed addresses and
ports, nothing more: it cannot see a service the origin itself forwards by path or by Host on its
own host and port. So it runs where the path starts. For a path that only that person's device
has, such as a tunnel, that is the device itself, not a VM, a container or a remote shell, whose
network is another one; for a public path, any host on the public internet will do, since a public
load balancer answers every address alike. It is handed to that person as the one file with its
target list, so it sources nothing and needs only bash (3.2, as macOS ships it, or later), curl
7.40 or later and sleep, all three on a stock macOS or Linux; curl's own `--connect-timeout` and
`--max-time` bound every
probe, so it needs no GNU `timeout`. A run takes about 29 seconds. Started by a shell that is not
bash, such as dash, busybox `sh` or zsh, it prints `UNKNOWN: run this with bash` and stops; the
`sh` of macOS is bash, and runs it. Its inputs:

- `OUTSIDE_ORIGIN`, the path's origin, `https://<host>[:<port>]`, an IPv6 host in brackets, its
  host on the rule a target's host follows;
- `OUTSIDE_PATH_TARGETS`, a file, or a pipe such as `/dev/stdin`, of `name host port` lines, one
  per internal target (the hub, the listeners, the secrets broker, the other Dispatch origin),
  ending in LF or CRLF. `#` starts a comment, and comments are ASCII like the rest of the list.
  `host` is a name or a literal address; a name has no empty label (`a..b`, `.example`); an IPv4
  address must be four numbers of 0 to 255 with no leading zero (curl reads `172.020.000.021` in
  octal, another host); an IPv6 address must be hexadecimal digits and colons alone, so curl reads
  none as a URL range (it reads `[1-1:1]` as one), and must not be IPv4-mapped however it is
  written: its text must not start with `ffff:` once its leading zeros and colons are dropped, as
  `::ffff:a00:1` and `0:0::ffff:a00:1` do (write `10.0.0.1`), since a v6-only device reaches no
  mapped address; and a `svc:` selector, which resolves nowhere, is refused. **The list must hold
  each of our services' addresses on the path as lines of their own, not names alone**: a name
  line proves only where that name resolves on the person's device, so a name that resolves
  elsewhere there says nothing of the address behind it. A list of names alone prints a warning.
  **The list is ASCII**: every byte must be printable ASCII, a tab or LF, but a CR that comes
  directly before an LF and a UTF-8 byte-order mark at offset 0, which the script drops before
  anything parses the list. Any other byte, a NUL, a control character or any byte above 0x7E (so
  any non-ASCII text, in a comment too), refuses the run, naming the byte and its offset counted
  from 0: `read` splits only on LF, and a reader that split on that byte would put the next target
  in the line's comment, where it would be lost. The script reads the list once, to its end, with
  the device's `TMOUT` unset, since bash's `read` takes it as a timeout; a read that stops before
  the end refuses the run.

Two settings bound the two reads of the origin, each as curl's `--connect-timeout` and
`--max-time`: `OUTSIDE_PATH_ORIGIN_CONNECT_SECONDS` (3 s when unset or empty) and
`OUTSIDE_PATH_ORIGIN_READ_SECONDS` (10 s). Each must be a whole number of seconds from 2 to
999999, in digits; any other value refuses the run, naming the setting. A curl built with the
synchronous resolver (neither threaded nor c-ares) gives up before it resolves a name, 127.0.0.1
included, with under 1000 ms of the bound left, which a 1 s bound reaches once 1 ms has passed;
curl reads 0 as no bound; and curl 7.55 and later refuse a bound past 2147483 s where a long has 32
bits. They do not bound the probes, whose 3 s to connect and 5 s in all the classifier's rules
count on. The script's tests set both to twice their longest row's timeout, so a fake Dispatch that
a loaded host keeps off the CPU makes a read late, never a verdict wrong.

```bash
OUTSIDE_ORIGIN=https://dispatch-outside.example OUTSIDE_PATH_TARGETS=targets.txt \
  bash outside-path-reach.sh
```

It asks the origin for `/healthz` (200) and for `/api/v1/projects` with no credential (401, with
Dispatch's own `NO_IDENTITY` refusal), then probes the origin's own host and port and every target
in five rounds started 6 s apart (0, 6, 12, 18 and 24 s), every host of a round at once. The
rounds are 6 s apart because a tunnel whose first handshake packet was lost stays down until
WireGuard sends it again, after its `RekeyTimeout` of 5 s plus up to 334 ms; probes started
together would all fall inside that.
Its curls ignore the device's `~/.curlrc` and any proxy, and read no URL as a pattern (`-g`), so
the run measures what that device itself reaches. No line of its output names the device's host
name, since that output can be posted where anyone reads it. Each probe is judged by whether TCP
connected, not by curl's exit code alone, since our services accept a connection and then wait for
the client:

| curl's answer | Class |
|---|---|
| a completed connect (`time_connect` above zero), whatever the exit | `REACHED` |
| no connect, in a round in which the origin did not connect either | `uncounted` |
| exit 7, refused | `unreachable` |
| exit 28, timed out, with no lookup completed | `unresolved (lookup timed out)` |
| exit 28 after a lookup of under a second | `unreachable` |
| exit 28 after a lookup of a second or more, too little of the 3 s left to connect | `UNKNOWN`, naming the lookup time |
| exit 6, the name does not resolve | `unresolved` |
| anything else | `UNKNOWN` |

A target's round counts only when the probe connected to the origin in that same round: a round
in which the device reached not even the origin proves nothing of a target, which reads
`uncounted` there unless it connected, so `PASS` needs the origin reached in every round. A
target is `REACHED` when any of its five rounds connected and `unreachable` only when all five
counted and were, so a network that loses packets does not hide one easily. Measured with a
reachable listener whose incoming packets were dropped at random, 120 runs per row: at 70% loss
no run printed `PASS` under bash 3.2 or 5.2 (194 and 201 of 600 rounds missed), where the same
rig with three rounds printed `PASS` in 8 of 240; at 50% loss three rounds already printed none
in 240. Heavier or longer loss can still miss all five. `PASS` (exit 0) needs Dispatch's
answers, a connect to the origin itself in every round and every target unreachable; `FAIL`
(exit 1) names each target reached, or an origin that served a read with no credential; every
run that proved nothing is `UNKNOWN` (exit 2), never a pass. Its classify mode,
`OUTSIDE_PATH_CLASSIFY="<exit> <namelookup> <connect>"`, classifies one recorded probe, and five
of them separated by `;` are judged as one target's rounds in order; that mode exits 4, never
`PASS`'s 0. The script's own header has every rule. A path that puts a sign-in of its own in front
of Dispatch, such as an identity-aware proxy, answers a request with no credential with that
sign-in, not Dispatch's, so the run reads `UNKNOWN` there.
`cd packages/dispatch && bun test e2e/__tests__/outside-path-reach` drives it against real
listeners, from four files: `outside-path-reach-input.test.ts` for what it decides before any
probe (the inputs it refuses, the origin's two answers and its classifier),
`outside-path-reach.test.ts` for the runs that probe, `outside-path-reach-blackhole.test.ts` for
the two runs that need a network dropping TEST-NET-1, which skip with the reason printed where the
network refuses that address at once, and `outside-path-reach-tmout.test.ts` for a list on a pipe,
a named pipe or a process substitution under an inherited `TMOUT`. Each row carries its own
timeout. The row of `outside-path-reach-input.test.ts` that runs the script under zsh skips where
zsh is missing, so a local run needs zsh for that row; CI's `dispatch-ui-harness` job (in
`.github/workflows/ci-job-dispatch-ui.yaml`), which runs that file, installs it.

`e2e/acceptance/outside-edge-refusals.sh` is the HTTPS refusal check of an outside edge: it asks the
edge's one IPv4 address, on 443, for each path and Host the edge must not forward, and reads
whether one of the edge's routes took the request, by the `X-Outside-Edge-Backend` marker every
route sets. `outside-path-reach.sh` cannot see this, since an address that answers on 443 forwards
by path and by Host there. It needs bash 3.2 or later, curl 8.4.0 or later, `mktemp`, and
`sha256sum` or `shasum`, and reads PASS (exit 0), FAIL (exit 1) or UNKNOWN (exit 2):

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
them, what each row reads, and the controls.
`cd packages/dispatch && bun test e2e/__tests__/outside-agent-acceptance.test.ts` runs eight credential-protection cases against stand-ins, three of them families of rows.
The credential-protection cases keep workflow inputs on stdin in private or internal repositories.
They check revocation of the full member's agent token and helper login on the normal path, helper-login revocation on TERM, and failed-preparation cleanup.
In the browser gate's owner-command run, invitation links stay out of `workflow-args` (argv).
They stay out of stdout and stderr in all three browser runs: owner-command, already-listed address and the owner's browser session.
The grants probe is read only from an existing service holder's own metadata, before and after the run, and no run reads a full member's list of credential grants.
Three holder-contract families carry the mixed grants case: they reject every unsafe or changed holder read and keep each driver row's verdict.
When no grant has both no operator and no approver, the workflow gets no `grants_probe_id`: probing a grant that names either could revoke a person's credential.
That file gives every leg it runs a `HOME` and a `TMPDIR` under its scratch root.
`memoryRoot` selects that root: writable, executable tmpfs with enough free space, else `tmpdir()`.
It checks free space without reserving it.
The credential-protection file keeps a 32 MiB free-space threshold.
The leg's `TMPDIR` is a `tmp` leaf under its `HOME`.
It adds each listed character once, in this order, if the caller's `TMPDIR` contains it: space, `'`, `"`, `?`, `\`.
