# e2e/acceptance

In this file, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.
Where a driver starts an earlier server on a database that this tree has migrated, that server must be `legion-envoy-v51.5.9` or later: every earlier release reads tables that this tree's migrations drop.

## Machines: the deployed Machines test

`e2e/acceptance/machines-sessions.spec.ts` checks Dispatch's Machines page on a deployed Dispatch,
in a person's own browser sign-in: INFRA-9380's `v-access` case (a) and `v-access-suspended` cases
(b) to (e). It starts no server, intercepts no request and uses no test sign-in. No staging route
runs a browser sign-in, so a person signed in on a tailnet device runs it against the deployment.

Each case is one test, named by its case, and reports on its own. A case whose input the fixture
does not name, or whose session is not in the state the case needs, is skipped with a reason that
starts with `UNKNOWN:`; a skipped case has not passed. The test prints each reason on a line above
the skipped case. A run with skipped cases still exits with 0, so read the reasons and the summary,
not the exit code.

A failed case saves the page's text in `e2e/test-results/`. On a deployment that text can hold the
titles of real sessions, and the conversation if a message case fails. git ignores that directory;
keep it private and delete it after the run.

| Test | What it checks | Tag | Run in |
| --- | --- | --- | --- |
| `a-control` | Run first. A session restarted with its machine label set to `control-devpods` shows under that host and not under `<owner>-devpods`. The test then prints `a-control: step 1 passed. Restart …` and waits (`control.wait_minutes`, 20 by default) for the person to restart it with its default label; it then shows under `<owner>-devpods` again and not under `control-devpods`. A control session that the registry does not read as `live` is `UNKNOWN`. | `@running` | task 3 |
| `a-grouping` | One host, `<owner>-devpods`, lists the three running sessions, each with its title, a running state and its link `/agents/<id>/live`, and no other host lists any of the three. A session that the registry does not read as `live` is `UNKNOWN`. | `@running` | task 3 |
| `a-message` | A message sent from the first running session's page is answered: an assistant turn or a reply through Dispatch carries the message's identifier. | `@running` | task 3 |
| `b-suspended` | A suspended session is listed as suspended (`Suspended since`), and a message wakes it (the registry reads it `live`) and is answered. | `@suspended` | task 4 |
| `c-long-suspended` | A session suspended more than 1 hour ago, after its Envoy presence ended, is still listed as suspended with the link recorded at its suspend, and a message wakes it and is answered. The case is `UNKNOWN` for as long as the test cannot read the owner's record of the session. It is also `UNKNOWN` without the record that the person makes after the restore (`presence_gone_at`, below). With both records, a session that Dispatch does not list, lists in another state or lists as suspended since another time fails. | `@suspended` | task 4 |
| `d-turned-private` | A suspended session whose token named a project that then turned private shows to the person, who can read the project, and the second viewer, who cannot read it, sees no entry (no registry row, no row under the host). The case is `UNKNOWN` for as long as the test cannot read the owner's record of the session. The person records the suspend, a read of the project as public after it, and the change to private (below); without those three times in that order, or where the registry reads another suspend time, the case is also `UNKNOWN`. | `@suspended` | task 4 |
| `e-unreadable-projects` | A suspended session whose owner's record names no project Dispatch can read shows to its own person, and the second viewer sees no entry. The case is `UNKNOWN` for as long as the test cannot read the owner's record of the session. `GET /auth/whoami` must read the first sign-in as the session's person (`unreadable_projects.owner`) and the second as another person, or the case is also `UNKNOWN`. | `@suspended` | task 4 |

Task 3 runs `--grep @running` against agent-infra #21272's staging deployment. Task 4 runs
`--grep @suspended` with the Dispatch build of legion `INFRA-9380/s2-dispatch-suspended` deployed;
case (c) uses the session that an earlier run suspended and recorded.

### The fixture

Use real sessions outside tmux that the person can see. Put their registry IDs and titles in
`machines.json` in a private directory. Only `machine` is required; each other key feeds the cases
that the table names, and a case whose key is absent is `UNKNOWN`:

```json
{
  "machine": "example-devpods",
  "running": [
    {"id": "first-id", "title": "First"},
    {"id": "second-id", "title": "Second"},
    {"id": "third-id", "title": "Third"}
  ],
  "control": {"id": "control-id", "title": "Control", "wait_minutes": 20},
  "suspended": {"id": "suspended-id", "title": "Sleeper"},
  "long_suspended": {
    "id": "prepared-id",
    "title": "Prepared",
    "link": "/agents/prepared-id/live",
    "suspended_since": "2027-01-01T00:00:00.000000000Z",
    "presence_gone_at": "2027-01-01T03:00:00Z"
  },
  "turned_private": {
    "id": "private-id",
    "title": "Private",
    "project": "PRIV",
    "suspended_since": "2027-01-01T04:00:00.000000000Z",
    "read_public_at": "2027-01-01T04:01:00Z",
    "made_private_at": "2027-01-01T04:02:00Z"
  },
  "unreadable_projects": {"id": "unreadable-id", "title": "Unreadable", "owner": "person@example.com"},
  "second_viewer_storage_state": "/private/dir/second-viewer.json"
}
```

- `machine` is the person's `<owner>-devpods`; `running` names three running sessions that report
  it as their machine label.
- `control` is a fourth running session, restarted with its machine label set to `control-devpods`
  before the run.
- `long_suspended` records the prepared session when the earlier run suspended it: its link and the
  `suspended_since` that `GET /api/v1/agents` read for it then. The test cannot read Envoy's
  presence, so after the restore of `main`, just before the run, the person adds
  `presence_gone_at`: the time at which `nats kv ls envoy_presence` listed no key that starts with
  `<id>.`. Envoy removes a session's presence one hour after its last report.
- `turned_private.project` is the project key the session's token names. The person must be able
  to read it and the second viewer must not, or the case is `UNKNOWN`. Make the case in this order
  and record each time: create the project as public; start the session with a token that names
  the project; suspend the session, and set `suspended_since` to the value that `GET
  /api/v1/agents` reads for it; read `GET /api/v2/projects/<project>/access` as `"visibility":
  "public"`, and set `read_public_at` to the time of that read; then make the project private, and
  set `made_private_at` to the time of that change.
- `unreadable_projects.owner` is the login of the session's own person: their lowercase email, as
  `GET /auth/whoami` answers for their sign-in.
- `second_viewer_storage_state` is a saved sign-in of a second person, made as below. Cases (d) and
  (e) need it.
- The test cannot read the owner's record of a session. Without it, the test cannot tell whether
  the session of (c) stayed suspended, or which projects the records of the (d) and (e) sessions
  name. So these three cases are `UNKNOWN` whatever the fixture holds.

### The person step

From `packages/dispatch`, set `proof_dir` to the private directory and `DISPATCH_MACHINES_URL` to
the deployment's HTTPS origin (the test refuses an `http` origin). Save each sign-in: in the browser
that this command opens, sign in through Dispatch's sign-in page, then close the browser. Keep each
file private; it holds sign-in cookies.

```bash
bunx playwright codegen --save-storage="$proof_dir/dispatch.json" "$DISPATCH_MACHINES_URL"
bunx playwright codegen --save-storage="$proof_dir/second-viewer.json" "$DISPATCH_MACHINES_URL"
```

Then run one case with its name, or a task's cases with its tag:

```bash
export DISPATCH_MACHINES_URL
export DISPATCH_MACHINES_STORAGE_STATE="$proof_dir/dispatch.json"
export DISPATCH_MACHINES_FIXTURE="$proof_dir/machines.json"
bunx playwright test --config=e2e/acceptance/machines-sessions.config.ts --list
bunx playwright test --config=e2e/acceptance/machines-sessions.config.ts --grep a-control
bunx playwright test --config=e2e/acceptance/machines-sessions.config.ts --grep a-grouping
bunx playwright test --config=e2e/acceptance/machines-sessions.config.ts --grep a-message
bunx playwright test --config=e2e/acceptance/machines-sessions.config.ts --grep @running
bunx playwright test --config=e2e/acceptance/machines-sessions.config.ts --grep @suspended
```

`--grep b-suspended`, `c-long-suspended`, `d-turned-private` and `e-unreadable-projects` run one
suspended case each. `--list` needs none of the variables.

### Against a local Dispatch

`DISPATCH_MACHINES_LOCAL_HARNESS=1` is a test-only route for a local Dispatch (`bun run
dispatch:local`): with it, `DISPATCH_MACHINES_URL` must be `http://127.0.0.1:<port>`, and any other
origin is refused. Without it, an `http` origin is refused. Seed the fake Envoy with the fixture's
sessions (`PUT /__fixture/sessions`), save the sign-ins from the dev sign-in route
(`/auth/_dev/signin?login=alice`, then `bob` for the second viewer), and answer each message as the
session would (`POST /api/v1/comments/{id}/direct-replies`). The suspended cases need a Dispatch that lists
suspended sessions and a fake Envoy that serves them.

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

`e2e/acceptance/stores-moved-staging.sh` is the driver of the check `c-stores-moved-staging`.
Its six inputs are required, and an unset or malformed one exits 2 before any read: `STAGING_REPOSITORY` (`owner/name`), `STAGING_TEST_NAME`, `STAGING_RUN_ID`, `CANDIDATE_SHA` (this head), `CANDIDATE_IMAGE_DIGEST` (`sha256:<64 hex digits>`, read from the build of this head's image) and `BASELINE_SHA` (the source commit of the baseline build the tester recorded).
It needs `gh` with `api --paginate --slurp` support, `jq` and `unzip`.
From `packages/dispatch`:

```bash
STAGING_REPOSITORY='<owner>/<repository>' STAGING_TEST_NAME=stores-moved \
  STAGING_RUN_ID='<run-id>' CANDIDATE_SHA="$(git rev-parse HEAD)" \
  CANDIDATE_IMAGE_DIGEST='sha256:<digest>' BASELINE_SHA='<commit>' \
  bash e2e/acceptance/stores-moved-staging.sh
```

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

`//packages/dispatch:acceptance_access_log_test` exercises the shared access-log reader with JSON
and text entries, quoted user agents, non-request warnings and a missing timing field.
