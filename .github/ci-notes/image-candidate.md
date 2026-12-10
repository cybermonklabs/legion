# Notes for the image candidate workflow

The derivations of `.github/workflows/image-candidate.yaml`, which points into this file. Each
`# why:` line of that workflow names the section below that holds what its step or its job rests
on, in the order the lines stand in the workflow file. In the text here, "this workflow" refers to
`.github/workflows/image-candidate.yaml`.

## What this workflow pushes, and why on workflow_run

A job that runs dependency code holds no write scope (.github/scripts/check-release-credentials.sh),
so release-envoy-listener.yaml's image legs, docker and merge_window_docker, push nothing: each
hands its image over as an OCI archive, and on main docker_push and merge_window_push push it
(.github/ci-notes/release-envoy-listener.md#why-the-image-is-pushed-by-a-job-of-its-own-and-only-on-main).
A branch still needs its image: the load test pulls `envoy:<full sha>` of a branch head
(packages/envoy/loadtest/README.md, "An image for a commit"), and 96 of the 100 dispatches of
release-envoy-listener.yaml from 2026-11-07T06:08Z to 2026-11-27T18:33Z were from branches (read
with `gh run list --workflow release-envoy-listener.yaml --event workflow_dispatch --limit 100` at
2026-11-30T09:05Z).

This workflow pushes such a branch's images once its run has ended. It also pushes the branch's
loadtest image, `loadtest:<full sha>`, which the load test's checks pull (dispatch://INFRA-7159),
when the run built it. It is GitHub's split of an unprivileged build from a privileged follow-up
([`workflow_run`](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#workflow_run),
[preventing pwn requests](https://securitylab.github.com/resources/github-actions-preventing-pwn-requests/)):
GitHub runs the default branch's copy of this file whatever the branch's copy says, so a branch
cannot change what the job holding packages: write does. The job checks out nothing and runs no code
of the run it reads; it reads the archives as data, with tar and jq, and pushes their bytes with
skopeo. The images it pushes carry no attestation: a consumer that verifies one, as
.github/ci-notes/release-envoy-listener.md#what-the-image-attestation-proves-and-why-attest-stays-in-this-file
says, refuses a candidate.

## Which runs it admits

The job's `if:` admits a run of Release Envoy Listener that concluded `success`, so every leg
passed its smoke test and its tripwire, and that is a run of this repository's own code
(`head_repository.full_name == github.repository`), of a branch other than the default one (main
publishes through its own push jobs, and its images are attested), from a dispatch. Only a
dispatch's run builds the branch head its tag names: a pull request's run builds the merge ref
`refs/pull/<n>/merge`, not its head, and release-envoy-listener.yaml has no `pull_request` trigger,
so such a run would come only from an edited copy; no merge group's or push's run is a candidate
either. The last three terms and the absence of any checkout are rule 9 of
.github/scripts/check-release-credentials.sh, so dropping one fails the
lint job. A branch whose head is a commit main has published, such as a branch made at main's tip,
is admitted too: its candidate then moves `envoy:<that commit>` to an unattested index of the same
source, which a consumer that verifies the attestation refuses. A dispatch from such a branch did
the same before this workflow existed, through its own image_index.

An image built in the same Release Envoy Listener run joins as another `include` entry of this
job's matrix, named by its own artifact: the loadtest image (dispatch://INFRA-7159) does, pushed
as `loadtest:<sha>` beside the two listener images. An image built in a workflow of its own joins
as a job of its own instead: its workflow's name under `workflow_run.workflows`, and an `if:` that
names that workflow and holds the same terms, the dispatch-only one among them.

## How a leg reads the run's archives

The job holds `packages: write` and checks out nothing, so the recorder of the other jobs, `.github/actions/api-record`, cannot run in it (.github/ci-notes/api-record.md).
This job keeps its `permissions:`, and rule 9 of .github/scripts/check-release-credentials.sh and that script's list of the actions a credentialed job may use stay as they were for it.
Its step "Fetch the run's archives" makes the job's GitHub requests in its own `run:` body instead, and prints a line for each in the job's log, from which the reading counts them:

- the run's artifact list, with `gh api -i`, a page of 100 at a time until a page holds fewer;

- for the newest artifact of each name the row's pattern `<artifact>-*` matches, its archive's API address with `curl -D <file> --max-redirs 0`, the token's header read from a file in a mode-0700 directory and never on a command line, which answers a 302 carrying the rate headers; then the blob at the 302's address with no token, which is no API request; the blob's SHA-256 against the digest the list gives it; and `unzip` into `$RUNNER_TEMP/oci/<name>`, where the push step reads.

Each request goes through the step's one function `call`, which takes the request's number and prints `api-inline: ` and the request's start before it is sent, and its response once its body has ended, with the time its headers came.
A request that ends with no answer or a 5xx is sent again, three tries at most with sleeps of 1 and 2 seconds, each try a request of its own.
The step's line function builds each line from a variable, `marker=api-inline`, never from a literal `api-inline: `.
GitHub prints a step's `run:` text in its log, and the reading takes the first `api-inline: ` or `api-record: ` on a log line for a record, so a literal one in that text made each listener job of run 47710403333 unreadable.
Rule 20 of .github/scripts/check-workflow-files.sh refuses either literal in the `run:` text of any job the census records (.github/scripts/api_caller_steps.py, case g).
Each line holds one logical observation of the recorder's schema, every column of `.github/actions/api-record/recorder.cjs#COLUMNS` but `written_at` (.github/ci-notes/api-record.md#what-a-record-contains): the job's context as the recorder reads it; INT64 columns as decimal strings and times in UTC with six fractional digits; the status and the five `x-ratelimit-*` headers, null where absent.
The job has no clock anchor (.github/ci-notes/api-record.md#the-shared-clock), so its `job_open` holds no summary, every offset is null and so is the job's start, which the reading fills from its inventory.
The step reads `/proc/sys/kernel/random/uuid` only for its job-instance id, not a process start or a clock anchor.
No line holds another header, a body or the token, and nothing of the list is printed but the names of the artifacts the leg reads.
The step writes `job_open` first, and from its EXIT trap, so on a failure too, `job_close`, whose summary holds the number of requests, of responses, the last number, the digest of the lines it printed and the ids of those it did not.

A response's `response_at` is the UTC time its header block arrived, floored to the microsecond, not the end of its body, and the step reads it with no second request.
For a list page, gh writes the status line and the headers to its standard output before it copies the body, so the step reads gh's output through a pipe and takes bash's `$EPOCHREALTIME` (microseconds, with no fork) when it has read the blank line that ends the header block; the body then goes on, unread, into the file in the mode-0700 directory.
That time is later than the headers' arrival by gh's write and the pipe's delivery.
For an archive read, the step reads `$EPOCHREALTIME` just before curl starts and adds curl's `%{time_starttransfer}`, its time in microseconds from its own start to the first byte of the answer, which begins the header block.
That time is earlier than the arrival by curl's start-up before its timer runs, a few milliseconds.
Neither bias is measured or bounded here, and neither time is accurate beyond the runner's own wall clock.
The request's start is the step's `$EPOCHREALTIME` just before the call.
.github/scripts/image-candidate-listener.test.sh holds each answer's body 2 s behind its headers, through gh and through curl, and requires each `response_at` less than 1 s after its start and each response line after its body; a variant of the step that takes `response_at` when the call returns fails it.

Each line is written whole, by one printf, to a descriptor the step opens on its standard output at its start, so a `$(…)` around a call never captures one.
Each line is below 4,096 bytes, the pipe's PIPE_BUF, so no other write splits it.
An observation whose line would be longer is not printed: a `collection_error` (`record_too_long`, the id it stands for and that line's length) takes its place and the close lists the id, so the reading reads the job incomplete, as it does for the recorder's own records (.github/ci-notes/api-record.md#the-job-log-the-only-transport).

jq writes each line (`jq -cnS`) and the digest's input (`jq -sjcS` over the printed lines, each id once and in order, then `sha256sum`).
For what the lines hold, strings of printable ASCII but DEL, null, booleans and the matrix's small integers, jq's compact output with sorted keys is RFC 8785's: keys sort by code point, which is RFC 8785's order for ASCII; a string of printable ASCII is escaped at its `"` and `\` alone in both; an integer below 2^53 is its decimal digits in both.
.github/scripts/image-candidate-listener.test.sh holds the step's digest to the fixed vectors of .github/actions/api-record/testdata/canonical that lie in that range, which proves the digest for that range alone, and holds the step's close to Python's json over its own lines.
Outside that range jq's bytes can still be RFC 8785's; where they are not, the close's digest differs from the one the reading computes over the printed lines, so the reading reads the job's coverage incomplete.
A run from before this step, with no `api-inline: ` line, reads as unmeasured.

## Which leg may find no archive

Only the loadtest row of the matrix carries `optional: true`. A run holds the loadtest archives only
when its branch holds the Dockerfile's loadtest stage and the loadtest legs of
release-envoy-listener.yaml (pull request #6800, dispatch://INFRA-7159). A branch that does not
hold them, such as one made from main before they reached it, builds no loadtest image, so its
runs hold no loadtest archive, and a loadtest leg that counted its archives as the other legs do
would fail on each of them. When no name in the run's artifact list starts with the marked row's
artifact and a hyphen, the pattern its archives are read by, the leg writes to the run summary that
the run held no archive of that artifact, sets the step's `absent` output, which skips the login and
the push, and ends `success`. The skip hides no lost loadtest archive of a branch that holds the
legs: they run on every run, with no `if:`, and the upload of each leg's archive sets
`if-no-files-found: error`, so a run of such a branch that ended `success` holds both archives. A
run that holds some of the row's archives but not `legs` of them is read as any other row's and
still fails at the push's count. No listener row carries the mark: a listener row that finds no
archive reads none and fails at the push's count, since skipping it would hide a run that lost its
envoy archive.

## What the push checks

The run's head commit must be a full SHA, since it becomes the tag.
The run must supply one archive per platform for each image whose leg pushes (both listener images, and the loadtest image when the run built it), and each archive's `index.json` must name one manifest with a SHA-256 digest.
The job copies each archive by that digest, retries the copy up to twice, and reads the manifest back with up to two retries.
A failed manifest read does not cause a second copy.
It refuses a digest that does not match the read-back bytes.
The [main release push](release-envoy-listener.md#why-the-image-is-pushed-by-a-job-of-its-own-and-only-on-main) uses the same copy and digest check.
After both platform copies pass, `docker buildx imagetools create` writes their index under `<image>:<full head sha>`, the tag that the load test reads.
The job checks the index's digest and writes `<image>:<sha> is <image>@<digest>` to the run summary.
