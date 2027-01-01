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

`e2e/acceptance/graph-sizing.sh` reads five declarations from the Go source its check C10 measures, each with a `sed` pattern of its own, and fails C10 when one matches nothing: `deferBlockIndexBlocks` in `packages/envoy/internal/dispatch/docs/reference_excerpts.go`, `blockIndexDocumentBatch`, `BlockIndexReconcileInterval` and `BlockIndexLease` in `packages/envoy/internal/dispatch/docs/block_index.go`, and `LeaseNamespace`, the first key of a loop's lease, in the advisory lock registry's `packages/envoy/internal/dispatch/store/advisorystore/rows.go`.
A change that moves or reshapes one of those declarations changes the driver's path or pattern with it.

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
