# Notes for the dispatch-two-builds job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `dispatch-two-builds` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## dispatch_two_builds_go: The two-build job's Go step alone, behind a gate of

The two-build job's Go step alone, behind a gate of its own (dispatch_two_builds_go):
`go test -tags twobuild ./cmd/dispatch`, the same closure as dispatch_multiprocess,
the script its -run comes from, the script that builds the previous build it runs
against, the sizing of its Postgres, and the current build's CLI
twobuild_cli_test.go runs (`bun packages/envoy-client/bin/dispatch.ts`, with the
sources it loads, after a frozen Bun install). TAG_RUNS pairs the step with envoy_go,
whose filter rule 15 holds to all of this, the listed block's files among them, and
to nothing of the browser half, which the dispatch_two_builds filter names.

## dispatch_two_builds: The two-build job: its Go step's reads, named again

The two-build job: its Go step's reads, the dispatch_two_builds_go filter's, named again so the job runs for the
change that starts the step, and the browser half,
`bun run e2e:multiprocess:run -- cross-build.multiprocess` in packages/dispatch: the
harness and spec under e2e/, the two SPA builds (web/, the editor package and the
patches it takes, the notices script the build runs), the Dispatch server
e2e/run-server.sh builds (dispatch_command_tests holds its packages) and the script
that holds each server's socket (`packages/dispatch/e2e/run-server.sh#held_port`, e2e/harness-start.ts). Of
packages/contracts it reads the manifest whose build:dispatch its contracts build runs
(*bun_install holds it) and the modules of the dispatch_two_builds filter's `BEGIN listed` block.

## The router: every check a pull request or the merge queue runs
dispatch-two-builds restores the two
earlier Dispatch builds it runs (ci-job-dispatch-two-builds.yaml) and builds one on a miss;
ci-caches.yaml's dispatch-builds job fills both on main (the two-build section below says why).

## A dispatch that names a previous build runs the two-build job alone

`gh workflow run ci.yaml --ref <tag or branch> -f two-builds-previous=<commit or tag>` runs the
dispatch-two-builds job alone, with that commit as its previous build in place of the newest
legion-envoy-v* release in main's history. release-envoy-listener.yaml's release_publish
dispatches it at each legion-envoy-v* tag it pushes, naming the release before that one
(.github/ci-notes/ci-job-dispatch-two-builds.md#why-release_publish-dispatches-the-two-build-job-at-the-tag-it-pushed),
so every release commit carries a run that paired it with the release before it. The deployment
repository's move of Dispatch from one release to the next reads that run: a ci.yaml run at the
new release's commit that concluded success, whose job dispatch-two-builds passed and whose log
prints the earlier release's commit as PREVIOUS_COMMIT, the env of the step "Build the previous
build".

Without it no run held that proof for most releases. Of the 20 legion-envoy-v* releases from
v35.39.0 to v35.54.0, read 2026-11-28 23:19Z, the merge group's dispatch-two-builds job was skipped
by its filter at 9 release commits, and at 3 more it passed beside an older release than the one
before (its group's base predated that release's tag): legion-envoy-v35.50.0 beside v35.48.1,
v35.51.0 beside v35.49.0, v35.42.0 beside v35.41.0. A dispatch at a release's commit without the
input cannot pair it either: once the release is tagged it is the newest release in its own
history, so `--previous-release`, the resolve the job runs without the input, names the release itself
(workflow_dispatch run 46190613120 at legion-envoy-v35.53.0's commit 66566668d5 named 66566668d5),
and a tag dispatch selects every job, about 100 of them, any of which can fail the run.

The changes job's scope step writes `dispatch_two_builds=true`, `dispatch_two_builds_go=true` and
`two_builds_alone=true` on a `workflow_dispatch` that names `two-builds-previous` and no `job` off
`main`. The filter step and the step "Say what decided each slow suite on this run" are skipped, so
every other flag stays unset and only `dispatch_two_builds` and `dispatch_two_builds_go` read
`'true'` through their own scope flags. `lint`, `priority-conflicts`, `pr-title (dispatch)` and
`ci-ok (dispatch)` run as on a passing release comparison, and the `base` step and filter
generation run too, so the run keeps its `ci-filters` artifact. The step exits 1 on `main`, whose
`ci-ok` is the bypass check's and sets every other `ci-ok` on main's head, and refuses a dispatch
that names both `two-builds-previous` and `job`. `ci-router-outputs.test.sh` and `ci-scope.test.sh`
hold all of this.

ci.yaml hands the input to ci-job-dispatch-two-builds.yaml as `previous`, empty on every other
run, and hands `needs.changes.outputs.requested_jobs` as `request`. Its step "Resolve the previous
build's commit" resolves `previous` with `build-dispatch-build.sh --commit <it> --resolve`, which
refuses a commit outside the history of HEAD or older than legion-envoy-v30.11.0, and prints the
release tags at it. The previous build's cache entry is the one ci-caches.yaml saved in main's scope
when that release was tagged. `dispatch-two-builds-same`'s `if:` admits `merge_group`,
`pull_request_review`, `schedule`, and a request (`inputs.request != ''`), so the release
comparison still skips it while a `job=dispatch-two-builds` request runs it.

## The two-build job builds the previous release and runs both halves against

The two-build job builds the previous release and runs both halves against it (the Go
suite and the cross-build browser spec), which is the longest run of them all, so it is
gated like the other slow suites.

## The two-build job's Go step alone, behind a gate of its own

The two-build job's Go step alone, behind a gate of its own (ci-job-dispatch-two-builds.yaml
says why). The dispatch_two_builds caller selection decides whether the job runs at all, the hold term with
it, so this one carries only its own scope flag.

## The two-build tests (packages/envoy/cmd/dispatch/twobuild_*_test.go): each row starts

The two-build tests (packages/envoy/cmd/dispatch/twobuild_*_test.go): each row starts
an envoy-dispatch of an earlier build and one of this tree against one Postgres and one NATS,
which is what a rolling release runs, and drives each build's CLI, stored documents, document
socket and bus traffic against the other (cmd/dispatch/README.md, "Two builds at once"). They
build only under the `twobuild` tag and are a job of their own for the reason
dispatch-multiprocess is: a row waits out durable hand-overs and settings polls, tens of seconds
each, and the earlier builds are built here first. Most rows run the previous build, the newest
legion-envoy-v* release in the history of origin/main, or the commit a dispatch names
(#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone); build-dispatch-build.sh resolves it,
which needs main's history and the release tags, and builds it from `git archive`. The job checks
out its own commit alone and then fetches main and the release tags with their history but none
of their files (`--filter=blob:none`), which `git archive` fetches for a commit when it builds it:
the whole repository, 3,242 branches and 3,710 tags on 2026-11-23, took the checkout to its
2-minute budget in three merge groups that day (the workflow's comment has the numbers).
The first-rollout row runs the first-rollout build instead, the newest release before the first
that registers its schema numbers: the job pins it by its commit (FIRST_ROLLOUT_COMMIT), the
resolve step fails when its tag, legion-envoy-v30.20.2, names another commit, and the job builds
it the same way.
Each build is cached by its commit and the hash of the script that built it. The script removes
the archive it built in (src/) once it has copied the parts out, since the test reads only those
parts, so the entry holds the build alone. The `!<dir>/src` line the cache steps' path lists
carried before left nothing out: actions/cache resolves its list with @actions/glob and
`implicitDescendants: false`, so `<dir>` yields that one directory and tar archives it whole (a
round trip of a `!` line under a listed directory kept every file it named: run 45722872215, job
139585272669). The job restores each and
saves neither: .github/workflows/ci-caches.yaml's dispatch-builds job builds both on a push to
main, and again when release-envoy-listener.yaml has tagged a release (it dispatches
ci-caches.yaml with `only: dispatch-builds`), and saves them in main's scope, which every pull
request and merge group reads; its dispatch-builds-superseded job then deletes main's older
entries of each build and every entry of it on any other ref. The job saved them itself before,
in the scope of its run's own ref, where a merge group's entry is read by no later run and a pull
request's by that pull request alone: on 2026-11-23 25 such entries held 12.2 GB of the
repository's 25 GB cache and main held none, and on 2026-11-22 308 of 351 successful jobs built
the previous release again (107 s at the median, against 11 s to restore it). A run that resolves
a release main holds no entry of (one tagged minutes ago, or an older one a pull request's merge
base still names) builds it. Each row's NATS runs in its own test process (internal/testnats), so the job
needs no container runtime of its own. Then the browser half
(packages/dispatch/e2e/cross-build.multiprocess.e2e.ts), which runs twice: the browser suite's
two-process mode with Dispatch B run from the previous build's envoy-dispatch and web dist, then
from the first-rollout build's, and each direction's page served by one build against the other
build's server. Playwright installs as it does for dispatch-browser-multiprocess, and the rows
get a database of their own, since they truncate it. The called file's dispatch-two-builds-same
job also runs the Go suite with this tree's own build as the previous build, beside this job and
not after it, on the runs its own `if:` admits (that job's comment says why).

## Why the two-builds jobs restore go-envoy-test

Both jobs of ci-job-dispatch-two-builds.yaml restore go-envoy-test and save nothing, as
envoy-go-claim-model and dispatch-browser.yaml's multiprocess job do. setup-go's own cache is off,
so without a restore their Go steps start on an empty module cache and an empty build cache.
When the two earlier builds come out of their own cache entries, the ceiling step's
`go run ./internal/dispatch/store/cmd/connections` and the twobuild test step are the first
go commands of the job, and they download and compile the set from nothing. In the 10 green
merge groups after 2026-11-24T08:40Z, the ceiling step (then called the sizing step, which
also restarted the service) took 27 s, against 2 s before, when
the previous build's compile had filled the caches first. In the dispatch-two-builds job of run
45360231949, the two steps printed 16 and 67 `go: downloading` lines. Each push to main fills
go-envoy-test with `go test -count=1 -run '^$' ./...` over the envoy module, which builds the
test binary of every package and runs no test, so it holds what both steps build. Measured with
`go list -deps -test -tags twobuild ./cmd/dispatch ./internal/dispatch/store/cmd/connections`
at main 1b636f3193e, the steps need 626 packages of 80 modules, and `go list -deps -test ./...`
holds every one. go-envoy's build of the listener and natsd lacks 485 of the packages and 53
of the modules, so a restore of go-envoy would still download and compile most of the set. The
restore is a read of an entry that already exists: it adds no bytes to the repository's cache.
dispatch-two-builds-same's "Build this tree as the previous build" reads the same caches: the
modules and the compiled dependencies match, while the tree's own packages, built from the
script's `git archive` directory, compile again, since without -trimpath Go keys a package
outside the module cache on its directory.

## Why release_publish dispatches the two-build job at the tag it pushed

The deployment repository moves Dispatch from the release its server runs to the next one only
on a proof that the two builds serve one database and one message bus side by side: a ci.yaml run
at the new release's commit whose dispatch-two-builds job passed with the earlier release as its
previous build. The merge group's run seldom is that proof: its job runs only when its filter
matched the group's change, and it pairs the change with the newest release at the group's base,
which can be older than the release before
(.github/ci-notes/ci-job-dispatch-two-builds.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone has the
counts). So once the release is published, the step reads the release before it, the newest
legion-envoy-v* tag in the history of this commit that does not name this commit, and runs `gh
workflow run ci.yaml --ref <the tag it pushed> -f two-builds-previous=<that release's commit>`. The
run is at the release's own commit, the job runs whatever its filter says, and nothing else of
ci.yaml runs but the jobs every dispatch runs. A workflow_dispatch made with release_publish's
GITHUB_TOKEN creates a run, and actions: write lets the token make it, as for [ci-caches.yaml in
release-envoy-listener.md](release-envoy-listener.md#why-release_publish-dispatches-the-dispatch-builds-of-ci-cachesyaml). It is release_publish's last step and runs once the release step succeeded, also when the
changelog step after that failed: a refused dispatch fails the step, naming the command a person
runs, since no other run will hold the proof for this release, and the release it published stays
whole. The first release has no release before it, so the step only warns there.
