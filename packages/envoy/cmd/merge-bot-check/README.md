# merge-bot-check

Run from `packages/envoy`.

```sh
go run ./cmd/merge-bot-check staging --repo OWNER/REPO --actions-config actions.json --run "$run" --sha "$staged_sha" \
  --bot-login "$BOT_LOGIN" --bot-user-id "$BOT_USER_ID" [--shared-cache required|none]
go run ./cmd/merge-bot-check required-set --repo OWNER/REPO --profile cutover \
  --before ruleset-before.json --ci-app-id "$CI_APP_ID" --merge-bot-app-id "$MERGE_BOT_APP_ID"
git fetch origin && go run ./cmd/merge-bot-check writer --repo OWNER/REPO --day "$day"
go run ./cmd/merge-bot-check goal --repo OWNER/REPO --from "$window_start" --days 7 \
  --actions-config actions.json --main-record-workflow .github/workflows/ci-main-record.yaml \
  --main-cache-workflow trunk-tests.yml --main-cache-job "Verify trunk"
go run ./cmd/merge-bot-check verdict-time --repo OWNER/REPO --day "$day" \
  --source-manifest sources.json --record verdict-time.json
go run ./cmd/merge-bot-check staging --repo OWNER/REPO --actions-config actions.json \
  --bot-login "$BOT_LOGIN" --bot-user-id "$BOT_USER_ID" \
  --ref-prefix "$STAGING_REF_PREFIX" --since "$window_start" --until "$window_end" [--shared-cache required|none]
go build -o "$TMPDIR/merge-bot-check" ./cmd/merge-bot-check && "$TMPDIR/merge-bot-check" rehearsal --repo OWNER/REPO \
  --since "$window_start" --until "$window_end" --log-project "$LOG_PROJECT" --log-cluster "$LOG_CLUSTER" \
  --log-namespace "$LOG_NAMESPACE" --log-container "$LOG_CONTAINER" --log-app "$LOG_APP" --log-replicas "$LOG_REPLICAS" --record rehearsal.json
go run ./cmd/merge-bot-check build-shadow --repo OWNER/REPO --since "$first_stage_group" --until "$cutover" \
  --objects "$OBJECTS" --query-dir queries \
  --cluster "$CLUSTER" --project "$PROJECT" --namespace "$NAMESPACE" --principal "$PRINCIPAL"
```

These commands only read. Every live run needs `--repo owner/name`: it has no default, and no
command assumes one deployment's repository, branch, App, bot identity, ruleset or check names.
The Actions names are the merge bot's own (below). `own-jobs` reads only the build manager's
audit log and takes no `--repo`.
`rehearsal` also reads the bot's log from Cloud Logging, and its pages: the alert policies and the alerts from Cloud Monitoring,
and Cloud Monitoring's log of failed notification deliveries (`notification_channel_events`, which logs no delivery that succeeds),
with the token that `--google-token-command` prints (default `gcloud auth print-access-token`).
The record of the alerts holds the time the check asked for them (`read_at`): an alert can open up to 5 minutes after its line, and an alert that opens later, up to the read, reads UNKNOWN, as the check text gives a page no time limit, also where another line of the pod came before it.
The check reads the alerts in three lists: those that opened from 12 minutes before `--since` to the time of the read, those that opened before and are still open, and those that opened before and closed after that start.
An alert of the policy that was open at the line reads UNKNOWN, as Cloud Monitoring can notify again for an open alert and the check reads no notification.
An alert that names the repository from a policy whose condition does not match the line now also reads UNKNOWN, as the policy can have changed since the line.
The check finds a line has no page only where no alert opened for it from the line to `read_at`, and `read_at` is 10 minutes or more after the line.
From the bot's log it reads each process's start, its `dispatch: merge window on` and `dispatch: shutting down` lines, the lines of each try at the merge window's lease, the two lines that page, and each member's departure line.
Each worker process with the merge window on tries the merge-window lease at least every 5 minutes (at once after a longer pass, and 2 seconds after a try that did not run a pass), and logs with `lease=merge-window` when each try ends: a pass it runs or skips (`dispatch duty: leased pass ran` or `leased pass skipped`), or an ERROR line where the try fails (`dispatch duty: take the lease`, `read the loop's last pass` or `advance the lease's generation`).
A try that finds the process's own pass running logs nothing, and a pass logs only when it ends, so a pass that runs long, or a process that is killed before it logs its shutdown, can leave a process with no line in the window.
So the check also counts pods: a rollout replaces each pod, and where more pods start during a landing than the log shows pods that ran when it began, a pod may be missing from the log, and the restart reads UNKNOWN.
Where a process that ran when the landing began stopped, the count runs to the window's end, as a rollout can start its last pod after the landing.
A pod that logs no line in the whole window is not in the log at all, so where a process that ran when a landing began stopped, the log must show as many pods that ran when it began as `--log-replicas` gives, or the restart reads UNKNOWN; a record with no count reads it UNKNOWN too.
A process runs the merge window only after it logs `dispatch: merge window on`: a process that started before the landing began and logged that line after it began counts as a process that started after it, and a process whose start the log holds and that never logged the line for the repository ran no landing.
A replay reads only the lines of the bot's log that the live read returns: the bot's container in its project, cluster and namespace (resource type `k8s_container`), in the window, with the messages above.
It checks each entry's source before it reads the entry: an entry that names a resource type, project, cluster, namespace or container other than the bot's is skipped, as the live read does not return it, and an entry that names none of one of them, where the others are the bot's, makes the log unread.
An alert that opened after the read (`read_at`) is skipped, as the live read asks only for alerts up to the read.
The API pods share the bot's container: a process whose lines carry a pod label `app` (`k8s-pod/app` in Cloud Logging) other than the worker pods' `app` (`--log-app`) is not one of the bot's, and a process whose lines carry no `app` counts as the bot's.
A journal row that two days give differently, or a staging that two of its lists give differently (two start days, two end days, or its start day and its end day), is left out, and the steps read UNKNOWN for it.
A staging's receipts and merge calls are judged where the journal of each day from its start to its end was read and no journal row of the staging is left out: an unread journal day or a disputed row of another staging does not hide them.
A staging that started before the window's first day reads UNKNOWN, as the check reads the journal from that day only, and Dispatch lists a row only on the days it is open.
A merge call posted in the window and answered after it reads UNKNOWN: the call came between the two, so whether it came in the window is unknown.
A refused call whose row names no refusal time was answered by its failure post; a row that names neither reads UNKNOWN.
A departure comment must be on the Dispatch issue that the staging names for the member (a comment on another issue FAILs), and must give the bot's words for the reason its staging records: the words of another reason FAIL, and words the bot writes for no reason read UNKNOWN.
A receipt found_done, where the bot found the merge done and made no call, does not show that the bot merged the member: `land`, `restart`, and the members that merged in `planted` and `silent` read it UNKNOWN.
GitHub gives merge times in whole seconds: a merge in the second where the window starts or ends, or in the second of the restart, reads UNKNOWN.
The repository is read without case, as GitHub and Dispatch read it.
From Dispatch it reads the stagings by the day each started, from the day before the window, and by the day each ended (`by=ended`).
From GitHub it reads each staging's chain of commits and their trees for the planted file, and each pull request's issue events (base branch changes) and comments.
`--log-project`, `--log-cluster`, `--log-namespace` and `--log-container` name the bot's log, `--log-app` the `app` label of its worker pods, and `--log-replicas` the number of its worker pods: a live run needs each of them, and none has a default.
The record holds them with `--repo`, `--since` and `--until`, and the replay rule below holds for each.
Run `rehearsal` as a built binary: `go run` exits 1 where the binary exits 3, so it cannot tell UNKNOWN from FAIL.
Where a live read stops before the steps ask for nothing new (its context ended, or after 64 rounds), `rehearsal` records the error (`read_error`) and still judges the reads it made: a FAIL exits 1, and otherwise the command exits 3.
A replay takes a setting the record lacks from its flag, and `--record` writes the record's own settings, not the flag's.
GitHub reads use `GH_TOKEN` when set.
`goal` and `verdict-time` send a read that GitHub refuses for a rate limit again at most 3 times; with `--github-token-command`, a 401 adds one more try with a new token.
They send no refused read again more than 30 minutes after the first refusal since GitHub last answered one of the command's reads (a 401 is not an answer), so a limit that lifts later stops the command at once.
The command then stops every read with exit 3 and names the refusal; run it again once the limit lifts.
`--github-api` changes the API base URL, including for local process checks.
Reads of the bot's records use `DISPATCH_URL` and `DISPATCH_TOKEN`.

Supply `--actions-config` to `staging`, `cause`, `untouched` and `goal` for live reads.
In that JSON, `workflow` is the filename under `.github/workflows/`, such as `ci.yaml`.
The JSON file also takes `verdictJob`, `singleJob`, `exemptJob`, `failedTargetsStep` and `buildStep` as display names, and `skippedJobs`, `setupSteps` and `singleSetupSteps` as arrays of display names.
The merge bot reads fixed names, so each name the file gives must be the bot's own: `workflow` `ci.yaml`, `verdictJob` `ci-ok`, `singleJob` `ci`, `skippedJobs` `prepare-packages` and `package-part`, `failedTargetsStep` `Judge this leg`, `buildStep` `Build and test`, and in `setupSteps` and `singleSetupSteps` only steps the bot reads as setup.
The bot reads no exempt job, so any `exemptJob` is refused. A name left out is not judged.
A live run given another name stops with a usage error (exit 2). A record that names another fails (exit 1): its runs are not runs the bot read.
`skippedJobs` names the jobs that a run may list beside `singleJob`: all of them, each skipped without steps on the same head. The bot reads `ci` alone or beside both.
If a run records exactly one job and it matches `singleJob`, that job is the work job even when its name also matches `verdictJob`.

New records keep their selectors.
For older records, use the same selector flags with `--from-file`.
In a staging window, `buildStep` supplies the work step. Use `--build-step` for a historical record when neither the record nor the configuration names it.
For `goal`, `--main-record-workflow` identifies the publisher of the main records. It must be the merge bot's `.github/workflows/ci-main-record.yaml`, and a record that names another fails.
`goal` takes the branch from GitHub's default branch of `--repo` when `--branch` is not given, and the merge bot's login from the merges its receipts hold when `--bot-login` is not given.
`--main-cache-workflow` and `--main-cache-job` identify the workflow and job that publish main-branch Bazel evidence for a failed sole staging job.
Pass the sole job's display name if it publishes `bazel-bep`.
For matrix jobs named `<job> (<part>)` that publish `bazel-bep-<part>`, pass the display name before the part suffix.
`build-shadow` and `writer` read the merge-bot session's record from Dispatch. The merge train's
session writes it as an uploaded JSON file, artifact `merge-bot-record-json` of issue
`INFRA-7964` (`--record-artifact` and `--record-issue` name another), with one `train_merges`
entry per UTC day. A run reads the newest version as `dispatch doc-read` does:
`GET /api/v1/issues/<issue>` for the artifact's newest version and its SHA-256, then
`GET /api/v1/artifacts/<id>/versions/<n>` for its bytes. `--record` saves the version, the
SHA-256 and the JSON read, so `--from-file` judges the same record. No such artifact, bytes that
differ from the listed SHA-256, JSON that cannot be read, a key outside the shape, an unset
`DISPATCH_URL` or a refused read is UNKNOWN naming the issue and the artifact. `--session FILE` is
a test override, read in place of the artifact. The JSON has these keys, each optional:

```json
{
  "passed": ["<staging id>"],
  "failed": [{"staging": "<staging id>", "cause": "<verdict>", "members": [101]}],
  "merged_stack": "https://github.com/<owner>/<repo>/pull/<number>",
  "train_merges": {"YYYY-MM-DD": ["<RFC 3339 time>"]}
}
```

`passed` names the groups that passed; `failed` gives each failed group's `staging`, its judged
`cause` as the journal's verdict, and the `members` that cause names; `merged_stack` links a pull
request of the stack the bot merged in a test repository; `train_merges` gives, for each UTC day,
the times of the merge train's merges, from the train's own log. `writer` judges `train_merges`:
from the cutover's write until a way back the train merges nothing, and a day from the write that
the record does not give is UNKNOWN. `writer` takes the branch, ruleset and App from GitHub where `--branch`,
`--ruleset-id` and `--merge-bot-app-id` are not given. `--query-dir` holds, for each
staging commit, `<commit>.jsonl` from `bazel query --output=streamed_jsonproto //...` at it and
`<commit>.json` with that query's commit, exit and target count. Without `--ref-prefix`, the
test-branch prefix comes from the journal's push refs.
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
  --record ruleset.json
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
