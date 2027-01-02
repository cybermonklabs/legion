# merge-bot-check

Run from `packages/envoy`.

```sh
go run ./cmd/merge-bot-check staging --repo OWNER/REPO --actions-config actions.json --run "$run" --sha "$staged_sha" \
  --bot-login "$BOT_LOGIN" --bot-user-id "$BOT_USER_ID" [--shared-cache required|none] [--staging-check NAME]... \
  [--check-wait DURATION]
go run ./cmd/merge-bot-check required-set --repo OWNER/REPO --profile cutover \
  --before ruleset-before.json --ci-app-id "$CI_APP_ID" --merge-bot-app-id "$MERGE_BOT_APP_ID" \
  --window-app-id "$WINDOW_APP_ID" --window-check merge-window
git fetch origin && go run ./cmd/merge-bot-check writer --repo OWNER/REPO --day "$day"
go run ./cmd/merge-bot-check goal --repo OWNER/REPO --from "$window_start" --days 7 \
  --actions-config actions.json --main-record-workflow .github/workflows/ci-main-record.yaml \
  --main-cache-workflow trunk-tests.yml --main-cache-job "Verify trunk"
go run ./cmd/merge-bot-check verdict-time --repo OWNER/REPO --day "$day" \
  --source-manifest sources.json --record verdict-time.json
go run ./cmd/merge-bot-check staging --repo OWNER/REPO --actions-config actions.json \
  --bot-login "$BOT_LOGIN" --bot-user-id "$BOT_USER_ID" \
  --ref-prefix "$STAGING_REF_PREFIX" --since "$window_start" --until "$window_end" [--shared-cache required|none] \
  [--staging-check NAME]...
go run ./cmd/merge-bot-check build-shadow --repo OWNER/REPO --group "$group_commit" --planted "$planted_commit" \
  --group-staging "$group_staging" --planted-staging "$planted_staging" \
  --train-run "$train_part_1" --train-run "$train_part_2" --objects "$OBJECTS" --query-dir queries \
  --cluster "$CLUSTER" --project "$PROJECT" --namespace "$NAMESPACE" --principal "$PRINCIPAL"
```

These commands only read. Every live run needs `--repo owner/name`: it has no default, and no
command assumes one deployment's repository, branch, App, bot identity, ruleset or check names.
The Actions names are the merge bot's own (below). `own-jobs` reads only the build manager's
audit log and takes no `--repo`.
GitHub reads use `GH_TOKEN` when set.
`goal` and `verdict-time` send a read that GitHub refuses for a rate limit again at most 3 times; with `--github-token-command`, a 401 adds one more try with a new token.
They send no refused read again more than 30 minutes after the first refusal since GitHub last answered one of the command's reads (a 401 is not an answer), so a limit that lifts later stops the command at once.
The command then stops every read with exit 3 and names the refusal; run it again once the limit lifts.
`--github-api` changes the API base URL, including for local process checks.
Reads of the bot's records use `DISPATCH_URL` and `DISPATCH_TOKEN`.

`github-stack` writes: it opens, approves, posts on and merges pull requests in a scratch
repository, and refuses the repository that `--production-repo` names.

```sh
go run ./cmd/merge-bot-check github-stack --repo OWNER/SCRATCH --profile cutover \
  --production-repo OWNER/REPO --main-ref main \
  --merge-bot-app-id "$MERGE_BOT_APP_ID" --merge-bot-check merge-bot \
  --ci-app-id "$CI_APP_ID" --ci-check ci --window-app-id "$WINDOW_APP_ID" --window-check merge-window \
  --record stack.json
```

It takes the author's, the reviewer's and the bot's tokens from `GH_AUTHOR_TOKEN`,
`GH_REVIEWER_TOKEN` and `GH_TOKEN`. The scratch repository's `main` must require `ci`, the bot's
check and the window's check, each from its App, from rulesets, and its classic branch protection
must require no status check. The run posts only the bot's check, so a workflow must post `ci`
and the window must post its check there: before each merge call the run waits up to 10 minutes
for both, and stops on a head with more than 1,000 check suites, since GitHub lists check runs
from at most 1,000. When GitHub does not merge a call, or the run stops during or after a post, it
posts the bot's check failed on each head it posted on.

Supply `--actions-config` to `staging`, `cause`, `untouched` and `goal` for live reads.
In that JSON, `workflow` is the filename under `.github/workflows/`, such as `ci.yaml`.
The JSON file also takes `verdictJob`, `singleJob`, `exemptJob`, `failedTargetsStep` and `buildStep` as display names, and `skippedJobs`, `setupSteps` and `singleSetupSteps` as arrays of display names.
The merge bot reads fixed names, so each name the file gives must be the bot's own: `workflow` `ci.yaml`, `verdictJob` `ci-ok`, `singleJob` `ci`, `skippedJobs` `prepare-packages` and `package-part`, `failedTargetsStep` `Judge this leg`, `buildStep` `Build and test`, and in `setupSteps` and `singleSetupSteps` only steps the bot reads as setup.
The bot reads no exempt job, so any `exemptJob` is refused. A name left out is not judged.
A live run given another name stops with a usage error (exit 2). A record that names another fails (exit 1): its runs are not runs the bot read.
`skippedJobs` names the jobs that a run may list beside `singleJob`: all of them, each skipped without steps on the same head. The bot reads `ci` alone or beside both.
If a run records exactly one job and it matches `singleJob`, that job is the work job even when its name also matches `verdictJob`.

`staging` judges a GitHub-tested staging as the merge bot does (INFRA-7964 spec R21): by the
checks of its list at the staging commit, not by the run's conclusion or the `ci-ok` job's. The
list is the deployment's own, one `--staging-check` for each name (the repository's list in the
bot's `DISPATCH_MERGE_BOT_STAGING_CHECKS`), or else the checks the default branch's rules require, less
the checks Dispatch posts itself: `merge-window`, `Legion merge order`, Dispatch and Legion
verification, and `merge-bot` unless the rules also take it from an App other than the bot's.
Each listed check is found by name and by the App the rules take it from, with the newest status
of the name beside its runs. A check run whose `head_sha` is another commit, or a status whose
`url` names another commit or none, counts as absent. A check that failed, or ended with no
result, fails the staging, and one listed check must end with success. A check that is absent,
still runs or completed with no conclusion is one the bot waits for: until twice the deployment's
wait for a listed check (`--check-wait`, the bot's `DISPATCH_MERGE_BOT_CHECK_WAIT`, 10 minutes by
default, above zero and under 15 minutes) after the staging run completed, by GitHub's
`updated_at` of the completed run. Read before that end, such a check is UNKNOWN, as the bot still
waits; read at or after it, it fails the staging with no result. Beside a failed listed check the
bot waits for nothing, so such a check gives no line: the failure decides. A record keeps the
list, the wait, the time the checks were read and what it read, so a record taken before this
reading cannot pass; a replay refuses another `--check-wait`, and gives its wait to a record that
holds none.

A staging pushed more than once tests the same commit on each push's branch, and the commit keeps
every push's checks; after a landing, main's runs test it too. The bot counts the push's own: a
check run of GitHub Actions whose check suite ran on the push's branch, by GitHub's list of the
Actions runs at the commit, which each read of the checks records; another App's check run that
GitHub neither started nor completed before the push was intended; and a status that GitHub did
not set before then. A single run counts the Actions checks of its run's branch, the newest of
each name there, so a later push's run or main's does not hide the push's. Its record holds no
time of its push, so for a later push (the last part of the branch is above 1) another App's check
or a status is UNKNOWN; the window reads that time from the journal.

In a window (`--ref-prefix`), the journal's verdict of each staging that a run gives is compared
with this reading at the commit of the run the staging ended on, of
the push that run tested, as the checks stood at the journal's time of the verdict: of the push's
check runs that had started by then, the newest of each name and App, one not completed by then
(with one second for the clocks) still running, and the statuses set by then. The time of a
`passed` or `lands` verdict is the staging's `tested_at`, when the bot stored it; in land mode
the end of the landing sets `ended_at`, so a pass with no `tested_at` is UNKNOWN. The time of any
other verdict is `ended_at`. The checks must have been read after that time, and each check run
of the list must give its start; else the comparison is UNKNOWN. The list is the one the rules in
force at that time give: the window records each ruleset of the repository with the versions of
its history from the one in force at the window's start on, as `verdict-time` reads them. Where
no ruleset changed after the verdict, the rules as read are those rules; else each ruleset's
version in force then counts. Without the rulesets, or where a ruleset that stood then has no
version in force then, the comparison is UNKNOWN. The window reads the repository's rules once.
The bot gives a run's verdict
only once it waits for no listed check, so `passed` needs every listed check to pass, and any
verdict beside an absent or running check fails. `lands`, `leaves`, `splits` and `unknown` need a
listed check that failed: a check that ended with no result, or a list with no success, is no
result for the bot, not a failure. The one exception is a run that ended at a job's time limit
(cancelled, with a job `timed_out`), which the bot takes for the failure.

Where the bot pushed a staging again, the journal records how the earlier push ended: its cancel,
each lost work with the time the bot recorded it, and `completed_at`, when the bot saw the push's
run end. The bot tests the commit again only once it recorded that lost work, so a push that
another push followed and that has no cancel is UNKNOWN. A lost work that is a listed check,
absent or still running at the time the bot recorded it (the push's checks as they stood then,
under the rules in force then), is one the bot waited for, and the bot records it only once that
wait ended: twice the window's wait for a listed check after the run's completion, the earlier of
`completed_at` and GitHub's `updated_at` of the completed run where that is after the send.
Recorded before that end, the push fails; at or after it, it gives no finding. Where the journal
records no completion, the bot ends the wait past its start grace (10 minutes) and twice the wait
after the send, for a run it did not see, or at the push's test limit (30 minutes and 6 hours after
the send): recorded before the first end the push fails, and before the second it is UNKNOWN. Where
GitHub's end of the run is unread (the run has a later attempt, is not completed or is not in the
record), the wait ends no earlier than twice the wait after the send and no later than twice the
wait after `completed_at`. A listed check that had ended, and any other lost work (the run's
start, a job, the run's end or a read that failed), needs no wait. A live window records its wait
(`--check-wait`, 10 minutes by default); a replay gives its `--check-wait` to a window record that
holds none and refuses another, and a window record with no wait leaves such a check UNKNOWN.

New records keep their selectors.
For older records, use the same selector flags with `--from-file`.
In a staging window, `buildStep` supplies the work step. Use `--build-step` for a historical record when neither the record nor the configuration names it.
For `goal`, `--main-record-workflow` identifies the publisher of the main records. It must be the merge bot's `.github/workflows/ci-main-record.yaml`, and a record that names another fails.
`goal` takes the branch from GitHub's default branch of `--repo` when `--branch` is not given, and the merge bot's login from the merges its receipts hold when `--bot-login` is not given.
`--main-cache-workflow` and `--main-cache-job` identify the workflow and job that publish main-branch Bazel evidence for a failed sole staging job.
Pass the sole job's display name if it publishes `bazel-bep`.
For matrix jobs named `<job> (<part>)` that publish `bazel-bep-<part>`, pass the display name before the part suffix.
`writer` reads the merge-bot session's record from Dispatch. The merge train's
session writes it as an uploaded JSON file, artifact `merge-bot-record-json` of issue
`INFRA-7964` (`--record-artifact` and `--record-issue` name another), with one `train_merges`
entry per UTC day. A run reads the newest version:
`GET /api/v2/issues/<issue>` for the artifact's id and newest version,
`GET /api/v2/artifacts/<id>?version=<n>` for that version's SHA-256, then
`GET /api/v2/artifacts/<id>/versions/<n>` for its bytes. `--record` saves the version, the
SHA-256 and the JSON read, so `--from-file` judges the same record. No such artifact, bytes that
differ from the listed SHA-256, JSON that cannot be read, a key outside the shape, an unset
`DISPATCH_URL` or a refused read is UNKNOWN naming the issue and the artifact. `--session FILE` is
a test override, read in place of the artifact. The JSON has one key, which is optional:

```json
{
  "train_merges": {"YYYY-MM-DD": ["<RFC 3339 time>"]}
}
```

`train_merges` gives, for each UTC day, the times of the merge train's merges, from the train's
own log. `writer` judges `train_merges`:
from the cutover's write until a way back the train merges nothing, and a day from the write that
the record does not give is UNKNOWN. `writer` takes the branch, ruleset and App from GitHub where `--branch`,
`--ruleset-id` and `--merge-bot-app-id` are not given. `--query-dir` holds, for each
staging commit, `<commit>.jsonl` from `bazel query --output=streamed_jsonproto //...` at it and
`<commit>.json` with that query's commit, exit and target count. Without `--ref-prefix`, the
test-branch prefix comes from the journal's push refs. Without `--job-prefix`, `own-jobs` and
`build-time` take the build service's Job name prefix from the Job names they read, and Job
names with two prefixes are UNKNOWN.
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
  --before before.json --ci-app-id "$CI_APP_ID" --merge-bot-app-id "$MERGE_BOT_APP_ID" \
  --window-app-id "$WINDOW_APP_ID" --record ruleset.json
go run ./cmd/merge-bot-check required-set --from-file ruleset.json
```

Exit status 0 means PASS, 1 means FAIL, 2 means invalid arguments, and 3 means
UNKNOWN. An unreadable input or an empty population cannot produce PASS.
`go run` reports a child exit status but returns its own nonzero status. Build the
binary when a caller needs to distinguish exit 3 from exit 1. Under `bazel run` the working
directory is the binary's runfiles: goal reads `main`'s history in `BUILD_WORKSPACE_DIRECTORY`,
but give `--record` and `--from-file` as absolute paths.

## Local tests

```sh
go test -tags testhooks -count=1 ./cmd/merge-bot-check/
go test -tags testhooks -race -count=1 ./cmd/merge-bot-check/
go vet -tags testhooks ./cmd/merge-bot-check/
```

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers. They do not write to GitHub.

The reset-wait cases share a test-controlled clock with their GitHub stand-ins so
the early-request assertions do not depend on machine speed.
The command uses the real clock outside those cases.
