# merge-bot-check

Run from `packages/envoy`:

```sh
go run ./cmd/merge-bot-check staging --run 123 --sha <staging-commit> [--shared-cache required|none]
go run ./cmd/merge-bot-check required-set --repo OWNER/REPO --profile cutover \
  --before ruleset-before.json --workflow .github/workflows/verify.yml \
  --ci-app-id CI_APP_ID --merge-bot-app-id MERGE_BOT_APP_ID
git fetch origin main && go run ./cmd/merge-bot-check writer --day YYYY-MM-DD
go run ./cmd/merge-bot-check goal --from <the cutover time, RFC 3339> --days 7
go run ./cmd/merge-bot-check verdict-time --day YYYY-MM-DD --source-manifest sources.json --record verdict-time.json
go run ./cmd/merge-bot-check staging --ref-prefix automation/merge-bot/ --since <RFC 3339> --until <RFC 3339> [--shared-cache required|none]
go build -o "$TMPDIR/merge-bot-check" ./cmd/merge-bot-check && "$TMPDIR/merge-bot-check" rehearsal --repo <the proof repository> --since <RFC 3339> --until <RFC 3339> --record rehearsal.json
```

These commands only read. `required-set` and `rehearsal` require `--repo owner/name` for a live read.
The other commands default to `cybermonklabs/legion` and accept `--repo` to select another repository.
`rehearsal` also reads the bot's log from Cloud Logging, and its pages: the alert policies and the alerts from Cloud Monitoring,
and Cloud Monitoring's log of failed notification deliveries (`notification_channel_events`, which logs no delivery that succeeds),
with the token that `--google-token-command` prints (default `gcloud auth print-access-token`).
The record of the alerts holds the time the check asked for them (`read_at`): an alert can open up to 5 minutes after its line, an alert that opens 5 to 10 minutes after it reads UNKNOWN, and a later one is not the line's page.
The check reads the alerts in three lists: those that opened from 12 minutes before `--since` to 10 minutes after `--until`, those that opened before and are still open, and those that opened before and closed after that start.
An alert of the policy that was open at the line reads UNKNOWN, as Cloud Monitoring can notify again for an open alert and the check reads no notification.
An alert that names the repository from a policy whose condition does not match the line now also reads UNKNOWN, as the policy can have changed since the line.
The check finds a line has no page only where `read_at` is 10 minutes or more after the line.
From the bot's log it reads each process's start, its `dispatch: merge window on` and `dispatch: shutting down` lines, the merge window's pass lines, the two lines that page, and each member's departure line.
The API pods share the bot's container: a process whose lines carry a pod label `app` (`k8s-pod/app` in Cloud Logging) other than `--log-app` (default `dispatch-worker`) is not one of the bot's, and a process whose lines carry no `app` counts as the bot's.
A journal row that two days give differently, or a staging that the lists by start day and by end day give differently, is left out, and the steps read UNKNOWN for it.
From Dispatch it reads the stagings by the day each started, from the day before the window, and by the day each ended (`by=ended`).
From GitHub it reads each staging's chain of commits and their trees for the planted file, and each pull request's issue events (base branch changes) and comments.
`--log-project`, `--log-cluster`, `--log-namespace` and `--log-container` name the bot's log (defaults `theorem-agent-infra`, `dispatch`, `dispatch`, `envoy-dispatch`), and `--log-app` its worker pods.
Run `rehearsal` as a built binary: `go run` exits 1 where the binary exits 3, so it cannot tell UNKNOWN from FAIL.
Where a live read stops on an error, `rehearsal` records the error (`read_error`) and still judges the reads it made: a FAIL exits 1, and otherwise the command exits 3.
GitHub reads use `GH_TOKEN` when set.
`goal` and `verdict-time` send a read that GitHub refuses for a rate limit again at most 3 times; with `--github-token-command`, a 401 adds one more try with a new token.
They send no refused read again more than 30 minutes after the first refusal since GitHub last answered one of the command's reads (a 401 is not an answer), so a limit that lifts later stops the command at once.
The command then stops every read with exit 3 and names the refusal; run it again once the limit lifts.
`--github-api` changes the API base URL, including for local process checks.
Reads of the bot's records use `DISPATCH_URL` and `DISPATCH_TOKEN`.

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
