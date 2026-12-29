# merge-bot-check

Run from `packages/envoy`.

```sh
go run ./cmd/merge-bot-check staging --repo OWNER/REPO --actions-config actions.json --run "$run" --sha "$staged_sha"
go run ./cmd/merge-bot-check required-set --repo OWNER/REPO --profile cutover \
  --before ruleset-before.json --workflow .github/workflows/verify.yml \
  --ci-app-id CI_APP_ID --merge-bot-app-id MERGE_BOT_APP_ID
git fetch origin main && go run ./cmd/merge-bot-check writer --day YYYY-MM-DD
go run ./cmd/merge-bot-check private-names --repo OWNER/REPO --day "$day" --check-name "$check" --record private-names.json
go run ./cmd/merge-bot-check goal --repo OWNER/REPO --from "$cutover" --days 7 \
  --actions-config actions.json --main-record-workflow .github/workflows/publish-record.yml \
  --main-cache-workflow trunk-tests.yml --main-cache-job "Verify trunk"
go run ./cmd/merge-bot-check verdict-time --day YYYY-MM-DD --source-manifest sources.json --record verdict-time.json
go run ./cmd/merge-bot-check staging --repo OWNER/REPO --actions-config actions.json \
  --ref-prefix automation/merge-bot/ --since "$window_start" --until "$window_end"
```

These commands only read. `required-set` requires `--repo owner/name` for a live read.
The other commands default to `cybermonklabs/legion` and accept `--repo` to select another repository.
GitHub reads use `GH_TOKEN` when set.
`--github-api` changes the API base URL, including for local process checks.
Reads of the bot's records use `DISPATCH_URL` and `DISPATCH_TOKEN`.

Supply `--actions-config` to `staging`, `cause`, `untouched` and `goal` for live reads.
Use the Actions settings in effect for the runs being audited.
`workflow` is the filename under `.github/workflows/`, such as `verify.yml`.
The JSON file also takes `verdictJob`, `singleJob`, `exemptJob`, `reportJob`, `failedTargetsStep` and `buildStep` as display names, and `setupSteps` and `singleSetupSteps` as arrays of display names.
A run that lists the job named `singleJob` exactly once and no job named `verdictJob` is a one-job run, and that job is its work job. `reportJob` is the one job the pull-request workflow may hold beside it, which a staging run may list once and which gives no verdict: it publishes the run's results and tests nothing of the group, so a run that failed in that job alone lands the staging on the work job's own result, while a failure of any other job beside the work job fails the run, and its evidence is missing. When `singleJob` and `verdictJob` name the same job, a run that lists that job alone is a one-job run, and a run that lists other jobs too is a split run.

New records keep their selectors.
For older records, use the same selector flags with `--from-file`.
In a staging window, `buildStep` supplies the work step. Use `--build-step` for a historical record when neither the record nor the configuration names it.
For `goal`, `--main-record-workflow` identifies the publisher of the main records.
`--main-cache-workflow` and `--main-cache-job` identify the workflow and job that publish main-branch Bazel evidence for a failed single staging job.
Pass the single job's display name if it publishes `bazel-bep`; main's run must list that job once, and other jobs beside it publish no evidence.
For matrix jobs named `<job> (<part>)` that publish `bazel-bep-<part>`, pass the display name before the part suffix.
For `private-names`, `--check-name` is the exact name used in Dispatch omissions and GitHub check runs.
Replay reports UNKNOWN when a supplied selector conflicts with the recording or necessary evidence is unreadable.

Use `merge-bot-check --help` to list the checks. Use
`merge-bot-check <subcommand> --help` for its purpose, evidence, exits and flags.
Both help forms accept `-h` and exit successfully without reading an API.

## The released writer and its executed inputs

Each `legion-envoy-vX.Y.Z` release holds `merge-bot-check-amd64.tar.gz` and
`merge-bot-check-arm64.tar.gz`. Each holds the static binary `merge-bot-check` and its
`THIRD_PARTY_NOTICES`, and the release's `SHA256SUMS` lists its SHA-256. The archive is for
Dispatch's build-service part Jobs to download by that digest and run the writer from, so that a
staging commit that breaks the writer's own build still gets its failed-target file. To check an
archive by hand:

```sh
gh release download legion-envoy-vX.Y.Z --repo cybermonklabs/legion \
  --pattern merge-bot-check-amd64.tar.gz --pattern SHA256SUMS
grep ' merge-bot-check-amd64.tar.gz$' SHA256SUMS | sha256sum --check
```

## Record and replay

Every command supports `--record path.json` and `--from-file path.json`:

```sh
go run ./cmd/merge-bot-check required-set --repo OWNER/REPO --profile cutover \
  --before before.json --workflow .github/workflows/verify.yml \
  --ci-app-id CI_APP_ID --merge-bot-app-id MERGE_BOT_APP_ID --record ruleset.json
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
