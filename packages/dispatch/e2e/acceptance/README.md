# e2e/acceptance

In this file, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.
Where a driver starts an earlier server on a database that this tree has migrated, that server must be `legion-envoy-v51.5.9` or later: every earlier release reads tables that this tree's migrations drop.

## Acceptance drivers

`e2e/acceptance/production-delete-check.sh` types in two new documents of a scratch project.
It deletes and restores the first through Chromium and the second using the `dispatch` command line.
The first command records the stored update versions acknowledged on the run's own requests.
The read request publishes one SQL file with three SELECTs: the bounds, the export, and the same bounds again.
Each bound reads the first and last retained versions, row count, and checkpoint ceiling for each document.
The controller checks the file's SHA-256, runs that file once on a read-only PostgreSQL connection, and saves the three results together. Deployment and test-stack output use the same parser.
Only the decoded PostgreSQL read can finish the check.

Run the test stack with `bazel test //packages/dispatch:e2e_production_safe_delete`.
Pass one of `delete_count_fence_off`, `capability_check_off`, `generation_check_off`, `compaction`, `checkpoint`, or `empty` as `--test_arg` to run that case instead.
Each invocation starts its own test stack with `with-harness.sh` and runs the same four commands as the deployed check.
The row passes when each refusal control fails on the corresponding stored text, the compaction run finds one row per document with the right text, or the checkpoint and empty runs leave the result unknown.
A skipped or unrun negative control is `NORESULT`, not `UNKNOWN`. This includes an earlier-page socket that did not open writable and send the update.

For a deployment, use a new private directory as `DISPATCH_CHECK_DIR`.
Set `DISPATCH_URL` to the deployment and `DISPATCH_CHECK_PROJECT` to the scratch project for which the flag is enabled.
Set `DISPATCH_SESSION_ID` to the calling agent's session.
Use the credential broker to pass a short-lived personal bearer with `person` to the first command as `DISPATCH_CHECK_BEARER`.
Revoke the bearer when the check ends.
The first command records the releases named by `DISPATCH_CHECK_S1_TAG`, `DISPATCH_CHECK_S1_DIGEST`, `DISPATCH_CHECK_S2_TAG`, and `DISPATCH_CHECK_S2_DIGEST`.
Set `DISPATCH_CHECK_S2_COMMIT` to the full commit from the same release record as `DISPATCH_CHECK_S2_DIGEST`.
For production, set `DISPATCH_CHECK_S2_MERGE_COMMIT` to the full merge commit on `main`. If production serves a later release, set `DISPATCH_CHECK_SERVED_COMMIT` and `DISPATCH_CHECK_SERVED_DIGEST` from that release's record.
The first command checks that the commit in `/healthz` contains the S2 merge. The server and fleet commits, every pod's commit, and every ready pod's image digest must match the selected release.
Commands 1 and 4 use `gh` to verify the merge commit against the merged pull request. Keep the same release inputs for both commands. [S2 pull request](https://github.com/cybermonklabs/legion/pull/14311)
For production, download the [version 1 route profile](dispatch://INFRA-9179/artifact/i8-production-route-json@v1) for the [approved I8 route](dispatch://INFRA-9179/artifact/plan-md@v98#b-i8-production-read). Preserve its bytes, set its permissions to 600, and set `DISPATCH_CHECK_PRODUCTION_ROUTE_FILE` to its absolute path. Commands 1 through 3 verify its SHA-256 before using the route. `DISPATCH_URL` must match the profile.
Run command 1 from the host named in the profile. It checks the authenticated Kubernetes user with `kubectl auth whoami` before reading pods.
Before the document sockets in steps 1 and 3, command 1 asks the current Envoy holder of the profile's controller role to read the live server registry with the PostgreSQL login in the profile.
The read must return a live row, and every live row must match the schema pair the server serves. A missing, denied or inconsistent read gives `UNKNOWN`.
Command 2 uses the same controller route for the stored document updates.
Production publishes each request and reads its reply only on [INFRA-9179](dispatch://INFRA-9179). Leave `DISPATCH_CHECK_READ_ISSUE` unset or set it to `INFRA-9179`. Controller requests use the operator's Dispatch and Envoy credentials.

From `packages/dispatch`, run the following four commands in order:

```bash
status=0; bash e2e/acceptance/production-delete-check.sh || status=$?
test "$status" -eq 4 && bash e2e/acceptance/production-read-request.sh &&
  bash e2e/acceptance/production-read-wait.sh &&
  bun e2e/acceptance/decode-updates.ts --from-artifact
```

The first command does not run a database query itself.
Exit 4 means the production scenario passed and the PostgreSQL read is pending.
Exit 2 means setup or the scenario failed; do not run the other commands. A completed scenario with a failed check still saves `scenario.json`. When no production pods match, the first command prints `UNKNOWN` and exits 2.
In production, command 3 waits up to 15 minutes without resending. Only after it exits 3 with `UNKNOWN: the controller did not answer`, run this once with the same private directory:

```bash
bash e2e/acceptance/production-read-request.sh --resend "$DISPATCH_CHECK_DIR/scenario.json" &&
  bash e2e/acceptance/production-read-wait.sh &&
  bun e2e/acceptance/decode-updates.ts --from-artifact
```

A nonzero PostgreSQL receipt that reports a connection limit or statement timeout can start a fresh read, up to three retries across the run. A connection-limit retry waits at least 30 seconds. If a receipt arrives too late to retry, or the retry has not had a full wait, rerun command 3 without `--resend`. Command 3 does not extend its 15-minute deadline for a new attempt.
Production read commands and test-stack waits use `flock` so two readers cannot write or clean up the same run at once. An interrupted command releases the lock when its process exits.
If message delivery was not confirmed, run command 3 again. It can recover the reply for that attempt without sending another message. If SQL publication was not confirmed, start a new run directory.

The reader persists each attempt's number, publication and delivery status, verified receipt and whether a retry consumed it. It also records the attempt that received a full wait and whether the run used its one manual resend.

| Event | Condition | Reader action |
| --- | --- | --- |
| Poll | A published attempt has no unconsumed receipt | Check for its reply and keep waiting. An earlier timeout or a used resend does not end polling. |
| Poll | SQL publication was not confirmed | Refuse to poll or send that attempt. |
| Receipt appears | It answers an unconsumed attempt | Save the receipt. A retryable error can start a new attempt and consumes that earlier receipt; otherwise save the output for the decoder. |
| Poll | A prior receipt was consumed by a retry | Do not use it to start another retry or block a resend. |
| Wait expires | Full wait on the same attempt, no reply, no transport failure | Record that the attempt qualifies for one explicit resend if the budget remains. |
| Wait expires | A retry started partway through this wait or absence was not verified | Do not grant resend. Run a fresh wait on a retry. |
| Explicit resend | No qualified wait or the budget was spent | Refuse to send. The next wait may still collect a reply. |
| Explicit resend | A receipt is found in the new lookup of outstanding attempts | Collect it instead of resending. If it reports a retryable error, run command 3 to handle the error. |
| Explicit resend | Qualified wait, no outstanding receipt found, budget unused | Spend the budget and send the same request and attempt ID. A later wait can collect a reply to either delivery. |

The last receipt lookup and the send are separate operations: a receipt that appears after the lookup still answers the same attempt. Start a new private directory when switching from an older driver with a different saved state format.

The request and receipt bind the SHA-256 of the whole SQL file. Only the two run documents are queried.
The production reader syncs each result file before renaming it into place. If saving fails, run command 3 again. It replaces any local copy that does not match the same verified controller receipt. A fresh test-stack read cannot replace an existing result.
Command 3 clears abandoned temporary result files for the current run before it reads. The production reader also clears them after publishing a result file. It leaves symlinks, directories and other filenames alone.
The export reads a checkpoint's position, never its contents.
The decoder requires the complete, consecutive range retained by PostgreSQL between the two bound reads. That range may include a compacted first row.
It must end at the run's last acknowledged write, with no extra versions.
It checks B, D and E after each decoded update and A and C at the end.
It reports unknown if a bound is missing or changes, a row in the retained range is absent from the export, a history is empty, or a checkpoint exists.
The check proves what the database holds in one consistent read. A row missing from PostgreSQL itself, which looks the same as a legitimate fold, is outside what it can see.
A retained fold that contains garbage-collected content gives `UNKNOWN`: PostgreSQL no longer holds the earlier text needed to prove it was never stored.

For a staging smoke, set `DISPATCH_URL` to staging and set `DISPATCH_CHECK_PROJECT` to the selected scratch project.
Set `DISPATCH_CHECK_OTHER_PROJECT` to a different project in which the staging personal bearer can write.
Set `DISPATCH_CHECK_KUBE_CONTEXT=none` to select staging mode. It verifies the release against `/healthz` and the fleet, and records that it did not read Kubernetes.
Staging does not read the production route profile.
Run only `production-delete-check.sh`, once with the staging flag `project:<DISPATCH_CHECK_PROJECT>` and once with `on`, each in a new private directory.
The page delete returns 204; the CLI requests a recipients envelope and gets 200. Each then reads 410, restores with 200, and reads the exact pre-delete text.
The document in the other project must refuse delete and restore with 409 when the flag excludes it. When the flag is `on`, the CLI deletes and restores it and checks the exact text.
The command writes `staging-smoke.json` with `PASS` and exits 0 if all checks hold, or writes `FAIL` and the reasons and exits 1 if a behavior check fails. Setup errors exit 2.
If a selected document's successful initial read reports `document_delete: false`, that is a behavior failure, not a setup error.
Staging makes no database request. Commands 2 through 4 refuse staging mode and staging records.
On the private stack, `//packages/dispatch:e2e_safe_delete_staging_project` and `//packages/dispatch:e2e_safe_delete_staging_on` exercise both settings in Chromium.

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
hit naming the block (A9, skipped with one `SKIP:` line on a server with no embedder).
The server's ask route stores a 1,000-character question and refuses a 2,001-character question.
A document's ask block still stores the full 2,001-character question (A14).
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
    fails. An architecture source is a setting, which needs the `settings` scope, so the person
    `DEV_SIGNIN_LOGIN` signs in adds and removes it: `fixture` without `DEV_SIGNIN_LOGIN` is a
    `FAIL` saying so;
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

`e2e/acceptance/file-views.sh` uploads each file of `e2e/fixtures/file-kinds/` to a new issue of a
running server, as an agent, under the type `e2e/fixtures/file-kinds/types.tsv` declares for it,
reads each one back through its version address byte for byte, and prints `PAGE <name> <address>`
for each file's page, so a person opens on that server each view of an uploaded file
(INFRA-3895). Each check line names the check of INFRA-3895's `verification.md` that `types.tsv`
names for the file. Its inputs are `DISPATCH_URL`, the bearer (`DISPATCH_TOKEN` or
`DISPATCH_TOKEN_FILE`), `PROJECT`, and two optional ones:

- `KEEP=1` leaves the issue, `File views acceptance <UTC minute>`, open for a person to read its
  pages; unset, the script closes it on exit, also when a check fails.
- `RECORDER`, the address written in place of `__RECORDER__` in a fixture that holds it; such a
  fixture with `RECORDER` unset is a `FAIL`.

Against `bun run dispatch:local`:

```bash
DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE KEEP=1 \
  bash packages/dispatch/e2e/acceptance/file-views.sh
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
  seeds a repository of its own, sets it as `PROJECT`'s default and clears that default on exit,
  as the person `DEV_SIGNIN_LOGIN` signs in, since the default is a setting and needs the
  `settings` scope; without `DEV_SIGNIN_LOGIN` the section prints one `SKIP: reading …` line.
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
  ask the fake GitHub for no check runs (`GET /__fixture/requests`), an open head is read before an
  older merged one, an issue with no such check asks for none either, and a summary of 2,500 runes
  is cut to 2,000.
- `k3`: the outcomes of the run, each at a head of its own: success, `neutral`, `skipped`,
  `cancelled`, a run in progress (its check suite has not completed, a gap of Dispatch's CI record,
  so the check is unread for `read_failed`), no run of the name, `timed_out`, a conclusion R3 does
  not name, a head the record holds no row of (unread for `read_failed`), and a re-run in the next
  attempt of the workflow run, which decides in both orders of the two conclusions.
- `k4`: a tester's and an implementer's result for a check CI proves are refused `409
  CHECK_PROVED_BY_CI`, naming the block and the run; the same call against an ordinary check is
  recorded and `dispatch results` shows it.
- `k5`: the whole line the reviewer's gate reads (verdict, commit, role and where the commit
  stands), then a failed re-run, a head moved to a commit no CI delivery reached yet (unread for
  `read_failed`, never the old head's pass), and a head the fake GitHub serves that Dispatch's own
  head record does not hold yet.

When Dispatch serves event evidence, it reads a check CI proves from its own CI record, which its
CI intake fills from the listener's copies of GitHub CI deliveries. The script
builds this checkout's listener and `fixturebuckets`, starts the listener on the server's bus with
the copies on (`e2e/run-github-listener.sh`, `ENVOY_GITHUB_CI_COPIES=on`) and a webhook secret of
the run's own, and posts each head whole, signed: each run's `check_run`, its check suite's
`workflow_run` and, once its runs completed, the suite's completed `check_suite`. Each `check_run`
and `check_suite` carries the suite's `created_at`, the start of its workflow run's first attempt,
as GitHub's do. A re-run adds the next attempt's `workflow_run` and each run's `workflow_job`. It
waits until the server's CI intake has recorded its position `dispatch-ci-copies` in
`ci_event_positions` before the first post, and after each head until the intake has applied each
delivery (`applied_deliveries`).

Before the first post, the script seeds an already-serving generation in a test database with no
CI lane controls. It sets the activation before the recorded GitHub times in the fixtures. This
sets up a results-read test; it does not exercise the operator command or full backfill. If a
control already exists, the script leaves it unchanged and fails unless it selects event evidence
and predates the earliest GitHub fixture by more than five minutes.

Its inputs are all required: `DISPATCH_URL`, the bearer, `PROJECT`, `FAKE_GITHUB_PORT` (the fake
GitHub the server reads), `DATABASE_URL` (the server's disposable test database),
`DEV_SIGNIN_LOGIN` (a document socket admits a person alone, so the sockets of `k1` sign that person
in) and `DISPATCH_E2E_NATS_URLS` (the bus the server runs with). No `pull_request` delivery reaches the
server, so the script stages each head with `psql` as one `pull_request_heads` row attributed to
its issue, and gives the fake one repository holding the same pull requests and each fed head as a
commit, replacing every repository the fake served. That repository is `PROJECT`'s default where
it has one, and otherwise one of the run's own, which is no project's default. Before its first
result, the run gives its own session the tester role of `k1`'s issue, as `verification.sh` does,
since `k4` reads the tester's pass back by the role Dispatch stores. It writes nine issues in
`PROJECT` and closes every one of them, also when a check fails; on exit it deletes the rows it
staged, empties the fake and stops its listener. The CI record's rows and the lane's activation
stay, and a later run records no second activation. Start a JetStream NATS of your own and provision
`ENVOY_NOTIFICATIONS` with `natsd -envoy-stream`, as `e2e/README.md` says, then `bun run
dispatch:local` on that bus, with the URL, the fake GitHub's port and the database it prints:

```bash
DISPATCH_E2E_NATS_URLS=nats://127.0.0.1:<port> bun run dispatch:local
DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
  FAKE_GITHUB_PORT=9022 DATABASE_URL=<the database it prints> DEV_SIGNIN_LOGIN=alice \
  DISPATCH_E2E_NATS_URLS=nats://127.0.0.1:<port> bash packages/dispatch/e2e/acceptance/ci-check.sh
```

`e2e/acceptance/results-commit-pulls.sh` drives the GitHub reads of the results read as an operator reads them: the commit-pulls requests (`GET /repos/{o}/{r}/commits/{sha}/pulls`) that real `envoy-dispatch` processes send for each result commit, across two processes over one database and a restart, while a real signed `pull_request` delivery moves a head, and the commit reads of a repeated deploy record.
It starts the two fakes `e2e/run-server.sh` needs, `packages/envoy`'s `natsd` (`lib-processes.sh`'s `start_nats`) and the real `envoy-listener` over it (`start_ci_listener`), seeds the fake GitHub with `acme/widgets` and `acme/forked`, a fork, and boots process A over the run's empty database.
Through A it writes two projects, an issue in each whose `verification.md` holds one `before_merge` check, and passes of that check at ten commits.
It then posts a signed `pull_request` delivery through the listener (`post_github_webhook`) and waits until the intake has written the head and recorded its effect in `applied_deliveries`, the fact by which a server knows it hears GitHub's `pull_request` events.
It makes one result commit a commit GitHub no longer holds, clears the fake's counts and boots process B.
Its header names each pull request, commit and row.
Its inputs are `DATABASE_URL` (an empty database on this machine that the run created and may drop), and optionally `DISPATCH_E2E_SERVER_BIN` (the `dispatchd-test` every process serves, default `$TMPDIR/bin/dispatchd-test`; the fakes, `natsd` and the listener are always this tree's), `DEV_SIGNIN_LOGIN` (the projects' default assignee, default `alice`) and `RESULTS_COMMIT_PULLS_EVIDENCE_DIR`.
From the repository root:

```bash
go -C packages/envoy build -tags testhooks -o "$TMPDIR/bin/dispatchd-test" ./cmd/dispatch
createdb -h 127.0.0.1 -U postgres results_commit_pulls
DATABASE_URL=postgres://postgres@127.0.0.1:5432/results_commit_pulls?sslmode=disable \
  RESULTS_COMMIT_PULLS_EVIDENCE_DIR="$TMPDIR/results-commit-pulls" \
  bash packages/dispatch/e2e/acceptance/results-commit-pulls.sh
```

Its rows are:

- `first-read-holds`: process A's first reads ask GitHub once for each result commit; an answer that names no pull request headed at its commit is held for 36 to 72 hours where it hears head changes (the row reads a span of 35 h 50 min to 72 h). The fork's retained pull request keeps the one-hour settlement; an unrelated repository's pull request writes no head and leaves only the five-minute claim. Every result stands `other_commit`.

- `other-process-asks-nothing`: process B's read asks nothing.

- `no-pull-request-past-the-claim`: past the claim's five minutes, neither process asks again about the commit GitHub named no pull request for, nor about the one it no longer holds, whose result still stands `other_commit`.

- `fork-keeps-the-span`: the fork's commit that GitHub named no pull request for is asked again once its five minutes end, the control that the counts see a read asked again.

- `head-write-ends-the-hold`: a signed delivery that writes a closed head at a held commit deletes its hold, the next read asks once, and its answer is held again.

- `head-at-commit-is-a-basis`: a signed delivery that writes the issue's open head at a held commit deletes its hold, and the result stands `at_basis` with no ask.

- `restart-asks-nothing`: once both processes stop, process C asks nothing about the held commits.

- `deploy-repeat`: a repeated deploy record, with no generation and with one, answers `200` and reads its commit from GitHub once in all.

Each row prints `== <row>`, then `ok <row>` or `FAIL <row> at <assertion>`, with a line for each assertion that failed.
Every row runs, whatever an earlier row did, and the driver exits 1 after the last row where any failed.
The evidence directory gets `commits.txt` (each commit's name and sha), `requests-<row>.json` (the fake's `GET /__fixture/requests` after each row), `holds-<row>.txt` (the `commit_pull_reads` rows with each span, after each row), `metrics-<process>-<row>.txt` (each live process's `envoy_dispatch_github_requests_total` lines, the counter an operator reads, which no row asserts), and `process-a.log`, `process-b.log`, `process-c.log`, `listener.log` and `nats.log`.

Four negative controls show what the rows can and cannot see:

1. ME1: `DISPATCH_E2E_SERVER_BIN` set to an `envoy-dispatch` built from a commit before the held answers, the driver and the rig this tree's.
   It fails at `first-read-holds` (`held`: that build keeps an hour and five minutes), `no-pull-request-past-the-claim`, `head-write-ends-the-hold` (`ended` and `asked-once-more`: that build deletes no hold, and its hour still holds), `head-at-commit-is-a-basis` (`ended`) and `deploy-repeat`.
   It is `ok` at `other-process-asks-nothing`, `fork-keeps-the-span` and `restart-asks-nothing`; the last passes within that build's hour, so it guards and does not discriminate.

2. ME2: this tree's server with no `endCommitPullReads` call in `upsertPullRequestHeadInTx`.
   It fails at `head-write-ends-the-hold` and `head-at-commit-is-a-basis` (`ended`).

3. ME3: this tree's server with `holdsUntilHeadMoves` taking `PullRequestEventsArrive` as false.
   It fails at `first-read-holds`, `no-pull-request-past-the-claim` and `head-write-ends-the-hold` (`held-again`: the new answer keeps the hour).

4. ME4: this tree's server with `CommitPullHeldUntil` taking the hash as nanoseconds (`time.Duration(h) % (CommitPullHeldMost/2)`), which ends every hold within about 4 s of 36 hours.
   It is `ok` at every row: a held span of 35 h 50 min to 72 h cannot tell one end from another, so the driver does not check how the ends spread, nor that a commit held again draws a new length.
   `TestAHeldAnswerEndsAtItsBackstop` and `TestDailySweepsKeepTheHeldCommitsSpread` in the delivery package do.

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
It reads each line by its members' names in either form a build writes: the JSON object of
`logging.NewCloudHandler`, which Logging keeps as the entry's `jsonPayload`, or the text line of
slog's text handler, which an older build writes, as after a rollback, kept as the entry's
`textPayload`.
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
in the page's order, with the headers the web app sends, `Dispatch-Trees: 1` and
`Dispatch-Web-Capabilities: document-delete`, as the fixture beside
it, `priority-page-request.json`, holds them: its rows per page, its path and query with
`{priority}` and `{rows}` in place, and its headers. This directory imports nothing of the web
package; `packages/dispatch/web/src/api/issue-pages.test.ts` holds the fixture equal to
`ISSUE_PAGE_ROWS` and to the request `advancesIssuePage` sends. It sends that request 200 times, one
at a time, each with the User-Agent `priority-page-production/<probe id>`, and reads back from the
container logs the `elapsed_ms` of each read. It opens no browser. It uses the same inputs and
resume values as `priority-list-production.sh`. It stops after 21 reads took more than 1,000 ms
by curl's clock (`PROBE_STOPPED=reads:<n>`). It prints `the first rows: p90 N ms over M reads,
at most 200 ms` or `…, over 200 ms`. It uses the same exit codes, including 2 if the fixture
does not describe a first-page
request. `BEFORE_DEPLOY=1` sends in place of the fixture's path the one `main`'s page sends first,
the unpaged `GET /api/v1/issues?advances=<id>&open=true`, with the fixture's headers.

`e2e/acceptance/priorities-production.sh` is the driver of the check `c-both-forms-production`: it
measures how long production's server takes to answer the priorities read in each of its two
forms, as the p90 of the access log's `elapsed_ms`: for the full read over three hours of people's
own reads of `GET /api/v1/priorities`, and for the summary over a probe of 200 reads of
`GET /api/v1/priorities?summary=true` that the script sends itself.
It reads the lines of the route in those three hours back from the deployment's container logs
with `gcloud logging read`, each by its members' names in either form, as the look above reads
its lines, and keeps those whose `method` is `GET`, whose `status` is 200 and whose `user_agent`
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
route without its `status`, `elapsed_ms` and `bytes`, no line of the probe in the log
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

`e2e/acceptance/model-aid-timing.sh` reads in production how soon Rewrite and Define showed people their words, by build, for each aid a file of `e2e/acceptance/model-aid-timing.d/` names (`<aid>.env`: the aid's value in the page's RUM action and in the server's run record, the run record's outcome of a run whose words were stored, and how many shown presses make an after window ready, 10 for Rewrite and 5 for Define).
Its mode `visible` reads the page's RUM action `dispatch.model-aid` with `pup rum events` in the RUM environment `RUM_ENV`, split by its `web_build`; its mode `server` reads the run records, the lines `msg="dispatch: model aid run"` of Dispatch's container logs, with `gcloud logging read` in `LOGGING_PROJECT`, split by their `build`.
`AFTER_BUILD` names the after window's builds and `BEFORE_BUILD` the before window's, each one build or several split by commas, and `BEFORE_BUILD` may be `none`; each read covers the last `DAYS` days (30 unless set), and `AID` reads one aid alone.
For each aid and window it prints one line with the count of each outcome, the failed share and the p50 and p90 of each time, a p90 being the value at rank ceil(0.9 n), the largest where there are fewer than 10 values, and the line says so; a failed or abandoned press enters no time.
It exits 0 when every after window it read is ready, 3 when one is not, with when to read again, and 2 with `UNKNOWN` and what it could not read when an input is unset, a read fails or the RUM answer is cut short.
From the repository root:

```bash
RUM_ENV=<RUM environment> AFTER_BUILD=<entry chunk path> BEFORE_BUILD=none AID=rewrite \
  bash packages/dispatch/e2e/acceptance/model-aid-timing.sh visible
LOGGING_PROJECT=<project> AFTER_BUILD=<server commit> BEFORE_BUILD=none AID=rewrite \
  bash packages/dispatch/e2e/acceptance/model-aid-timing.sh server
```

`FIXTURE`, where set, names a directory of saved answers it reads in place of the network.

`e2e/acceptance/page-weight-rum.sh` reads in production on which pages people's browsers fetched a JavaScript file whose name matches `FILES`, for each view path group of `VIEWS`, with `pup rum aggregate` over `FROM` to `TO`; `packages/dispatch/README.md`, "Page weight", gives its inputs and exit codes.
From the repository root:

```bash
DISPATCH_RUM_APPLICATION_ID=<the deployment's setting> FILES='^(Margin|ThreadCard)-' VIEWS='/settings,/agents' \
  bash packages/dispatch/e2e/acceptance/page-weight-rum.sh --expect-none
```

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

`e2e/acceptance/parent-pull-requests.sh` drives the pull request of a fork's parent through one
whole Dispatch process (dispatch://INFRA-3663, W2-F): a real `envoy-dispatch` learns the parent's
pull request from the fork's commit, keeps it under the parent's own repository with the fork it
was read through (`read_via`), shows a pass recorded at the fork's commit standing at it, reads it
on a timer with the fork's installation token, closes it once GitHub says it merged, and moves a
row stored under the fork, as the release before stored such rows, to the parent's key. As
`lens-schema.sh` does, it starts its own server over an empty database of the run's own and the two
fakes `run-server.sh` needs (`lib-processes.sh`), here with
`DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=3s` and `DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY=10s`,
which `run-server.sh` passes on: a reconcile pass every 3 s, which reads an open parent's pull
request once 10 s have passed since its last read. The fake GitHub serves `acme/fork`, installed
(installation 1) and public, which the issue resolves to and which holds the commit `H1`, and its
parent `acme-upstream/widgets`, public and with no installation of the App, whose pull request #7
has its head at `H1` on a branch of the fork; the fork's commit read names that pull request
(`commit_pulls: {H1: ["acme-upstream/widgets#7"]}`), as GitHub names a fork's parent's pull
request. The setup makes the project `PPR`, the issue `PPR-1` resolving to `acme/fork`, its
`verification.md` holding one `before_merge` check `c1`, and the tester role of `PPR-1` for the
run's session. Each row runs whatever the rows before it showed:

- `read-through-keys-parent`: `dispatch result` records a pass of `c1` at `H1`, and `psql` reads
  pull request 7 under `acme-upstream/widgets` alone, read via `acme/fork`, open and attributed to
  `PPR-1`.
- `pass-stands-at-parent`: `dispatch api --path /api/v1/issues/PPR-1/results` compares `c1` with
  `{kind: "pull_request", repo: "acme-upstream/widgets", pull_request: 7, commit: H1}` and answers
  `pass_stands.answer` `yes`, and `dispatch results --issue PPR-1` names `acme-upstream/widgets#7`
  on the line of that head.
- `timer-reads-with-fork-token`: within 30 s the fake serves `pull` `acme-upstream/widgets#7` at
  least once, and each such request carries installation 1's token, the fork's; this is also the
  control that the request log sees a read.
- `metrics-caller`: `GET /metrics` counts at least one `envoy_dispatch_github_requests_total` call
  under `caller="parent_pull_requests"`, `installation="1"`.
- `merged-upstream-closes`: the fake answers pull request 7 merged at `M1`; within 30 s its row is
  merged at `M1`, still read via `acme/fork` and attributed to `PPR-1`, `branch_commits` holds `M1`
  on `acme-upstream/widgets`'s `main`, and the results read names the head merged.
- `no-read-after-close`: the fake served pull request 7 once since it merged, the read that closed
  it, and still once 30 s, three periods, later.
- `move-of-a-stored-fork-row`: `psql` stores pull request 8 under `acme/fork`, open, its `url` the
  parent's, read two days ago, at the attribution rule this checkout's `AttributionRuleVersion`
  names, so the head pass leaves it to the step under test, and the fake answers it merged with its
  head on the fork; within 30 s no row is under `acme/fork`, the one under `acme-upstream/widgets`
  is merged and read via `acme/fork`, and the server's log holds `a parent's pull request moved to
  its own repository` with `number=8`.

Its inputs are `DATABASE_URL` (an empty database on this machine that the run created and may
drop) and optionally `DISPATCH_E2E_SERVER_BIN` (the binary it serves, default
`$TMPDIR/bin/dispatchd-test`, this head's build with `-tags testhooks`), `DEV_SIGNIN_LOGIN` (the
project's owner, default `alice`) and `PARENT_PULL_REQUESTS_EVIDENCE_DIR`, a directory it writes
its evidence to: the server's log (`server.log`), each answer of `GET /__fixture/requests` it read
with the row that read it (`fixture-requests.jsonl`), each `psql` answer with its SQL
(`psql-answers.txt`), the scrape of
`/metrics` (`metrics.txt`) and each results read. Each passing check prints `PASS: <row> <what>`;
a row's first failing check prints `FAIL: <row> <what>: <observed>` and ends that row, and the run
exits 1 after the last row where any failed. Its negative control is a server built from
`70d2847f`, which keys the parent's pull request under the fork it was read through and has no
`read_via`, no timer and no move: there every row fails, `read-through-keys-parent` reading
`acme/fork#7 read_via= state=open`, `pass-stands-at-parent` a head that names no repository and
`no-read-after-close` no read that closed the row.

```bash
createdb -h 127.0.0.1 -p 5433 -U legion_test parent_pull_requests
DATABASE_URL=postgres://legion_test@127.0.0.1:5433/parent_pull_requests?sslmode=disable \
  PARENT_PULL_REQUESTS_EVIDENCE_DIR="$(mktemp -d)" \
  bash packages/dispatch/e2e/acceptance/parent-pull-requests.sh
```

`e2e/acceptance/parent-pull-requests-roll.sh` drives the same move through a roll: two real
`envoy-dispatch` processes of two builds over one database of the run's own, each built with its
own commit stamped (`-X main.buildCommit=<sha>`), as the image build stamps it, and one dev
sign-in key between them, as `lib-baseline.sh`'s upgrade checks boot an old and a new server. The
new server (`NEW_SERVER_BIN`) learns `acme-upstream/widgets#7` read via `acme/fork`; the old server
(`OLD_SERVER_BIN`, the release before) starts beside it; `psql` stores pull request 8 under
`acme/fork` as the release before stores such a row. Row `guard`: for 15 s the row stays under the
fork and the new server logs `the parent pull requests move waits for the fleet to serve one
build`. Row `control`: once the old server stops, the row moves to `acme-upstream/widgets` within
90 s, read via `acme/fork`. It checks the startup's wiring of the fleet rule as well as the rule
(`processes.EveryLiveServes`, `delivery.Reconcile.ServesBuild`), which no Go test of the delivery
package can: its negative control, a new server built from this head with
`cmd/dispatch/startup_delivery.go`'s `.ServesBuild(buildCommit)` dropped, compares an empty commit
with its own stamped process, never moves the row, and fails row `control`. Its inputs are
`DATABASE_URL`, `NEW_SERVER_BIN`,
`OLD_SERVER_BIN` and optionally `ROLL_EVIDENCE_DIR`.

```bash
(cd packages/envoy && go build -tags testhooks -ldflags "-X main.buildCommit=$(git rev-parse HEAD)" -o "$TMPDIR/new" ./cmd/dispatch)
# OLD: the same build of the release before, from its own checkout, stamped with its commit.
createdb -h 127.0.0.1 -p 5433 -U legion_test parent_pull_requests_roll
DATABASE_URL=postgres://legion_test@127.0.0.1:5433/parent_pull_requests_roll?sslmode=disable \
  NEW_SERVER_BIN="$TMPDIR/new" OLD_SERVER_BIN="$TMPDIR/old" \
  bash packages/dispatch/e2e/acceptance/parent-pull-requests-roll.sh
```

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

`e2e/acceptance/release-smoke.sh` runs selected browser rows against an Envoy release.
For `--earlier`, pass the selected server release's full commit in `RELEASE_SMOKE_EXPECTED_SERVER_COMMIT`.
For `--earlier-page`, pass the earlier page release's full commit in `RELEASE_SMOKE_EXPECTED_PAGE_COMMIT` as well.
Supply both commits from the release selection record. The smoke checks them against each directory's `COMMIT` file.
Include the schema manifest from the server commit in the build directory. The released image omits that file, so the smoke checks its bytes against the manifest at that commit in the checkout.
With `--earlier`, the registry must contain exactly the two running processes that the smoke checked.
The smoke matches each registry instance to the process that logged it and checks its schema numbers against its build's manifest.
The earlier page must match its build and send no capability.
Both writable and read-only readings can reach the selected row.
The `schema_pair` entry records the precondition's live numbers. For safe-delete smoke rows, `socket_schema` records the live readings and expected outcome at the socket's phase.
A missing or inconsistent required reading gives `UNKNOWN`.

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
`gcloud logging read` of the access log's entries, each holding its line as a JSON object
or as a text line; `access_fields`, the members a step names
of each of those lines, read by name in either form; `request_numbers`, the status and the elapsed
time of such a line as numbers; `announcement`, the server's newest announcement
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

`//packages/dispatch:acceptance_access_log_test` exercises the shared access-log reader with JSON
and text entries, quoted user agents, non-request warnings and a missing timing field.

Every driver sources it, most of them directly, except those the list after "These drivers source
none of it" names.
`answer-attribute-removal.sh`, `answered-decisions.sh`, `decision-nodes.sh` and
`restore-redirects.sh` source `lib-baseline.sh` beside it, and `lens-schema.sh`,
`node-visibility-census.sh`, `parent-pull-requests.sh`,
`parent-pull-requests-roll.sh` and `results-commit-pulls.sh` source it through `lib-processes.sh`,
which sources `lib-baseline.sh`, which sources `lib.sh`.
These drivers source none of it:
`document-roundtrip.sh` and `omp-roundtrip.sh` check with functions of their own,
`outside-path-reach.sh` is handed to a person as one file (below), `outside-edge-refusals.sh`
is one file that sources nothing (below), and the outside agent's legs, `outside-agent-public.sh`,
`outside-agent-tailnet.sh` and `outside-agent-codex.sh`, source `outside-agent-lib.sh`, since
`outside-agent-lib.sh` is written for bash 3.2, as the public leg is, and `lib.sh` is not (it runs
`declare -A` and `mapfile`); `outside-agent-codex.sh` sources `outside-agent-codex-install.sh`
too, the Codex release it pins and its install, which `scripts/e2e/envoy-session-delivery.sh`
shares.
`with-harness.sh` is no driver and sources none of it, and a file another script of the directory
sources, such as `lib-baseline.sh`, `lib-processes.sh`, `seed-decisions.sh`,
`node-visibility-census-lib.sh`, `outside-agent-lib.sh` or `outside-agent-codex-install.sh`, is a
file a driver sources, not a driver.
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
7.40 or later on a libcurl of 7.40 or later, and sleep, all three on a stock macOS or Linux;
curl's own `--connect-timeout` and `--max-time` bound every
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

Two settings bound each read of the origin, its probe in each round included, each as curl's
`--connect-timeout` and `--max-time`: `OUTSIDE_PATH_ORIGIN_CONNECT_SECONDS` (3 s when unset or
empty) and `OUTSIDE_PATH_ORIGIN_READ_SECONDS` (10 s). Each must be a whole number of seconds from 2
to 999999, in digits; any other value refuses the run, naming the setting. A curl built with the
synchronous resolver (neither threaded nor c-ares) gives up before it resolves a name, 127.0.0.1
included, with under 1000 ms of the bound left, which a 1 s bound reaches once 1 ms has passed;
curl reads 0 as no bound; and curl 7.55 and later refuse a bound past 2147483 s where a long has 32
bits. A target's probes keep 3 s to connect and 5 s in all, which the classifier's rules count on.
The script's tests set both to twice their longest row's timeout, so a fake Dispatch that a loaded
host keeps off the CPU makes a read or a probe of the origin late, never a verdict wrong.

```bash
OUTSIDE_ORIGIN=https://dispatch-outside.example OUTSIDE_PATH_TARGETS=targets.txt \
  bash outside-path-reach.sh
```

It asks the origin for `/healthz` (200) and for `/api/v1/projects` with no credential (401, with
Dispatch's own `NO_IDENTITY` refusal), then probes the origin and every target in five rounds
started 6 s apart (0, 6, 12, 18 and 24 s), every host of a round at once. The origin's probe is
another read of `/healthz`, which ends when the answer comes, where a TCP connect to an HTTP server
is held until curl's `--max-time`; a target's probe is a TCP connect to its host and port. The
origin's connect bound covers TLS too, and curl 7.88 and later print `time_connect` 0.000000 for a
TCP connect whose handshake was still running when that bound ended, so where curl runs on a
libcurl of 7.70 or later the probe also asks for `num_connects`, the TCP connects it completed
(before 7.70 libcurl counts a connect as it starts, and the count is the library's whatever version
the curl tool was built at; the script's `count_connects` names curl's source). The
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
| a completed connect (`time_connect` above zero, or a `num_connects` of 1 or more), whatever the exit | `REACHED` |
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
`OUTSIDE_PATH_CLASSIFY="<exit> <namelookup> <connect> [<num_connects>]"`, classifies one recorded
probe, and five of them separated by `;` are judged as one target's rounds in order; that mode
exits 4, never `PASS`'s 0. The script's own header has every rule. A path that puts a sign-in of
its own in front of Dispatch, such as an identity-aware proxy, answers a request with no credential
with that sign-in, not Dispatch's, so the run reads `UNKNOWN` there.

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
inputs are, how it reads an answer and when a signal ends it.

`e2e/acceptance/outside-agent-tailnet.sh` and `e2e/acceptance/outside-agent-public.sh` are the two
legs of the outside agent's acceptance: what a person from outside the sign-in domain gets when
their agents, on their own machine and on the public internet, work with ours through the edge
origins, and the gate both legs make before a real person from outside is named on an access
list. The tailnet leg is the one command and runs on a developer box; it starts the public leg
on a runner on the public internet. `e2e/acceptance/outside-agent-acceptance.md` says how to run
them, what each row reads, and the controls.
