# stores-moved-staging.sh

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
