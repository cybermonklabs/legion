# merge-bot-check

Run from `packages/envoy`.

```sh
go run ./cmd/merge-bot-check staging --repo OWNER/REPO --actions-config actions.json --run "$run" --sha "$staged_sha" \
  --bot-login "$BOT_LOGIN" --bot-user-id "$BOT_USER_ID"
go run ./cmd/merge-bot-check required-set --repo OWNER/REPO --profile cutover \
  --before ruleset-before.json --workflow .github/workflows/verify.yml \
  --ci-app-id "$CI_APP_ID" --merge-bot-app-id "$MERGE_BOT_APP_ID" \
  --ci-job "$CI_JOB" --ci-check "$CI_CHECK" --merge-bot-check "$MERGE_BOT_CHECK" --ref-prefix "$STAGING_REF_PREFIX"
git fetch origin "$BRANCH" && go run ./cmd/merge-bot-check writer --repo OWNER/REPO --day "$day" \
  --branch "$BRANCH" --ruleset-id "$RULESET_ID" --merge-bot-app-id "$MERGE_BOT_APP_ID" \
  --merge-bot-check "$MERGE_BOT_CHECK" --bot-login "$BOT_LOGIN" --bot-user-id "$BOT_USER_ID"
go run ./cmd/merge-bot-check private-names --repo OWNER/REPO --day "$day" --check-name "$check" --record private-names.json
go run ./cmd/merge-bot-check goal --repo OWNER/REPO --from "$window_start" --days 7 \
  --branch "$BRANCH" --bot-login "$BOT_LOGIN" \
  --actions-config actions.json --main-record-workflow .github/workflows/publish-record.yml \
  --main-cache-workflow trunk-tests.yml --main-cache-job "Verify trunk"
go run ./cmd/merge-bot-check verdict-time --repo OWNER/REPO --day "$day" \
  --branch "$BRANCH" --merge-bot-app-id "$MERGE_BOT_APP_ID" --labels-from "$LABELS_FROM" \
  --source-manifest sources.json --record verdict-time.json
go run ./cmd/merge-bot-check staging --repo OWNER/REPO --actions-config actions.json \
  --bot-login "$BOT_LOGIN" --bot-user-id "$BOT_USER_ID" \
  --ref-prefix "$STAGING_REF_PREFIX" --since "$window_start" --until "$window_end"
```

These commands only read. Every live run needs `--repo owner/name`: it has no default, and no
command assumes one deployment's repository, branch, App, bot identity, ruleset, check names or
workflow. `own-jobs` reads only the build manager's audit log and takes no `--repo`.
GitHub reads use `GH_TOKEN` when set.
`--github-api` changes the API base URL, including for local process checks.
Reads of the bot's records use `DISPATCH_URL` and `DISPATCH_TOKEN`.

Supply `--actions-config` to `staging`, `cause`, `untouched` and `goal` for live reads.
Use the Actions settings in effect for the runs being audited.
In that JSON, `workflow` is the filename under `.github/workflows/`, such as `verify.yml`.
The `--workflow` flag of `required-set` takes the path instead, `.github/workflows/verify.yml`: a bare filename is refused.
The JSON file also takes `verdictJob`, `singleJob`, `exemptJob`, `failedTargetsStep` and `buildStep` as display names, and `skippedJobs`, `setupSteps` and `singleSetupSteps` as arrays of display names.
`skippedJobs` names the jobs that a run may list beside `singleJob`: all of them, each skipped without steps on the same head. Without it, `singleJob` must be the only job.
If a run records exactly one job and it matches `singleJob`, that job is the work job even when its name also matches `verdictJob`.

New records keep their selectors.
For older records, use the same selector flags with `--from-file`.
In a staging window, `buildStep` supplies the work step. Use `--build-step` for a historical record when neither the record nor the configuration names it.
For `goal`, `--main-record-workflow` identifies the publisher of the main records.
`--main-cache-workflow` and `--main-cache-job` identify the workflow and job that publish main-branch Bazel evidence for a failed sole staging job.
Pass the sole job's display name if it publishes `bazel-bep`.
For matrix jobs named `<job> (<part>)` that publish `bazel-bep-<part>`, pass the display name before the part suffix.
For `private-names`, `--check-name` is the exact name used in Dispatch omissions and GitHub check runs.
One replay rule holds for each setting a command takes from the operator: the record's value
wins, a flag naming another value gives UNKNOWN (exit 3) and names the flag, a record written
before a setting was recorded takes it from the flag, and with neither the result is UNKNOWN. No
command falls back to a deployment's value. This holds for every selector, including the run,
day, interval and head a reader names beside `--from-file`, and for the `gs://` bucket and prefix
`build-run` and `group-targets` read their objects from. A flag an old record cannot confirm,
such as `--objects` where the record names no source, is UNKNOWN rather than taken on trust, and
so is a `staging` selector that belongs to the other mode than the record's. A flag a replay
cannot honour at all is refused with exit 2 and says so: `--source-manifest`, whose contents and
SHA-256 the record already holds, the flags that name a live run's own evidence files, `own-jobs
--live`, and a live fault. A supplied value that can never be valid for any record, an empty
name, day, ref, SHA, path or source, or a zero identifier, is refused with exit 2 naming the
flag: it is a reader naming something badly, not a reader naming nothing. Replay also reports
UNKNOWN when necessary evidence is unreadable, and when it cannot enumerate what it must count:
a split staging run identifies its Bazel legs by the jobs that ran the configured work step, so
a record that holds no job steps reports that it cannot enumerate them.

Use `merge-bot-check --help` to list the checks. Use
`merge-bot-check <subcommand> --help` for its purpose, evidence, exits and flags.
Both help forms accept `-h` and exit successfully without reading an API.

## The released writer and its executed inputs

Each Envoy release of the repository this command ships from holds `merge-bot-check-amd64.tar.gz` and
`merge-bot-check-arm64.tar.gz`. Each holds the static binary `merge-bot-check` and its
`THIRD_PARTY_NOTICES`, and the release's `SHA256SUMS` lists its SHA-256. The archive is for
Dispatch's build-service part Jobs to download by that digest and run the writer from, so that a
staging commit that breaks the writer's own build still gets its failed-target file. To check an
archive by hand:

`$RELEASE` below is such an Envoy release; the repository publishes releases of other packages
that carry no checker archive.

```sh
gh release download "$RELEASE" --repo OWNER/REPO \
  --pattern merge-bot-check-amd64.tar.gz --pattern SHA256SUMS
grep ' merge-bot-check-amd64.tar.gz$' SHA256SUMS | sha256sum --check
```

## Record and replay

Every command supports `--record path.json` and `--from-file path.json`:

```sh
go run ./cmd/merge-bot-check required-set --repo OWNER/REPO --profile cutover \
  --before before.json --workflow .github/workflows/verify.yml \
  --ci-app-id "$CI_APP_ID" --merge-bot-app-id "$MERGE_BOT_APP_ID" \
  --ci-job "$CI_JOB" --ci-check "$CI_CHECK" --merge-bot-check "$MERGE_BOT_CHECK" \
  --ref-prefix "$STAGING_REF_PREFIX" --record ruleset.json
go run ./cmd/merge-bot-check required-set --from-file ruleset.json
```

Exit status 0 means PASS, 1 means FAIL, 2 means invalid arguments, and 3 means
UNKNOWN. An unreadable input or an empty population cannot produce PASS.
`go run` reports a child exit status but returns its own nonzero status. Build the
binary when a caller needs to distinguish exit 3 from exit 1. Under `bazel run` the working
directory is the binary's runfiles: goal reads `main`'s history in `BUILD_WORKSPACE_DIRECTORY`,
but give `--record`, `--from-file` and `--job-minutes-file` as absolute paths.

## Local tests

```sh
go test -tags testhooks -count=1 ./cmd/merge-bot-check/
go test -tags testhooks -race -count=1 ./cmd/merge-bot-check/
go vet -tags testhooks ./cmd/merge-bot-check/
```

The job-minutes tests run `job-minutes.sh`, so the tests need `jq` and GNU `date` on `PATH`.

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers. They do not write to GitHub.

The reset-wait cases share a test-controlled clock with their GitHub stand-ins so
the early-request assertions do not depend on machine speed.
The command uses the real clock outside those cases.
