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
| `c-long-suspended` | A session suspended more than 1 hour ago, after its Envoy presence ended, is still listed as suspended with the link recorded at its suspend, and a message wakes it and is answered. The case needs the two records that the person makes after the restore (`mark_after_restore` and `presence_gone_at`, below). Without them, or where the owner's mark no longer stands at the recorded time, the case is `UNKNOWN`: the prepared session did not stay suspended. With them, a session that Dispatch does not list, lists in another state or lists as suspended since another time fails. | `@suspended` | task 4 |
| `d-turned-private` | A suspended session whose token named a project that then turned private shows to the person, who can read the project, and the second viewer, who cannot read it, sees no entry (no registry row, no row under the host). The person records the suspend, a read of the project as public after it, and the change to private (below); without those three times in that order, or where the registry reads another suspend time, the case is `UNKNOWN`. | `@suspended` | task 4 |
| `e-unreadable-projects` | A suspended session whose owner's record names no project Dispatch can read shows to its own person, and the second viewer sees no entry. `GET /auth/whoami` must read the first sign-in as the session's person (`unreadable_projects.owner`) and the second as another person, or the case is `UNKNOWN`. | `@suspended` | task 4 |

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
    "mark_after_restore": {
      "state": "stands",
      "id": "0123456789abcdef0123456789abcdef",
      "at": "2027-01-01T00:00:00.000000000Z",
      "host": "example-devpods",
      "title": "Prepared"
    },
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
  `suspended_since` that `GET /api/v1/agents` read for it then. The test cannot read the owner's
  marks or Envoy's presence, so after the restore of `main`, just before the run, the person adds
  two records:
  - `mark_after_restore`: the owner's mark of the session, as
    `nats kv get envoy_session_marks mark.<owner>.<id> --raw` prints it, where `<owner>` is the mark
    owner that Dispatch's `ENVOY_MARK_OWNERS` names. It must read `"state": "stands"` with the
    recorded `suspended_since` as its `at`.
  - `presence_gone_at`: the time at which `nats kv ls envoy_presence` listed no key that starts
    with `<id>.`. Envoy removes a session's presence one hour after its last report.
- `turned_private.project` is the project key the session's token names. The person must be able
  to read it and the second viewer must not, or the case is `UNKNOWN`. Make the case in this order
  and record each time: create the project as public; start the session with a token that names
  the project; suspend the session, and set `suspended_since` to the value that `GET
  /api/v1/agents` reads for it; read `GET /api/v1/projects/<project>/access` as `"visibility":
  "public"`, and set `read_public_at` to the time of that read; then make the project private, and
  set `made_private_at` to the time of that change.
- `unreadable_projects.owner` is the login of the session's own person: their lowercase email, as
  `GET /auth/whoami` answers for their sign-in.
- `second_viewer_storage_state` is a saved sign-in of a second person, made as below. Cases (d) and
  (e) need it.
- The test cannot read which projects the owner's record names. Keep a copy of the owner's record
  of the (d) and (e) sessions with the run's evidence
  (`nats kv get envoy_fanout projects.<owner>.<id> --raw`, read for (d) when you read the project
  as public): it shows that the (d) session's token names `turned_private.project`, and that the
  (e) session's record names no project Dispatch can read. Without that copy, a pass of (d) or (e)
  does not show its case.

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
session would (`POST /api/v1/messages/{id}/reply`). The suspended cases need a Dispatch that lists
suspended sessions and a fake Envoy that serves them.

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
