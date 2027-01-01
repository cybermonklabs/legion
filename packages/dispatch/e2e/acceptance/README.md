# e2e/acceptance

In this file, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.
Where a driver starts an earlier server on a database that this tree has migrated, that server must be `legion-envoy-v51.5.9` or later: every earlier release reads tables that this tree's migrations drop.

## Machines: deployed session grouping and wake

Use a deployed Dispatch that shows suspended sessions. Prepare five disposable sessions visible
to the person who will send the message: three running and one suspended with that person's
machine label, and one running without a machine label. Use real sessions outside tmux.
The unlabeled session must report a different host. Put the observed registry IDs and titles
in `machines.json` in a private directory, with this shape:

```json
{
  "machine": "example-devpods",
  "running": [
    {"id": "first-id", "title": "First"},
    {"id": "second-id", "title": "Second"},
    {"id": "third-id", "title": "Third"}
  ],
  "suspended": {"id": "suspended-id", "title": "Sleeper"},
  "unlabeled": {"id": "control-id", "title": "Unlabeled"}
}
```

From `packages/dispatch`, set `proof_dir` to that private directory and `DISPATCH_URL` to the
deployment's HTTPS origin. In the browser opened by
`bunx playwright codegen --save-storage="$proof_dir/dispatch.json" "$DISPATCH_URL"`, sign in
through Dispatch's sign-in page, then close the browser. Keep the exported state private; it
contains sign-in cookies. Run the check while the five sessions still have the states above:

```bash
DISPATCH_URL="$DISPATCH_URL" \
DISPATCH_BROWSER_STORAGE_STATE="$proof_dir/dispatch.json" \
DISPATCH_MACHINES_FIXTURE="$proof_dir/machines.json" \
  bunx playwright test --config=e2e/acceptance/machines-sessions.config.ts
```

The test checks the unlabeled session under its own host first. It then follows the suspended
session's link from the grouped Machines page, sends one message, and waits for a reply with
that message's unique identifier and for the registry to report the session running. It does
not start a local server or use a test sign-in. If staging does not offer a person sign-in,
run this with the production Dispatch sign-in after the production deployment is ready.

## Acceptance drivers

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

`e2e/acceptance/lib.sh` is the preamble and the check vocabulary the drivers in `e2e/acceptance/`
share: it refuses an unset input or a missing command with exit 2, reads the bearer from
`DISPATCH_TOKEN` or `DISPATCH_TOKEN_FILE` without printing it, unsetting both so no process the
script starts inherits it, and holds the `pass`, `fail`, `skip`, `want_status`, `expect` and
`query` each of them checks with.

`//packages/dispatch:acceptance_access_log_test` exercises the shared access-log reader with JSON
and text entries, quoted user agents, non-request warnings and a missing timing field.
