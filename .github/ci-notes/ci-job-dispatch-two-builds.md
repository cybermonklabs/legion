# Notes for the dispatch-two-builds jobs' steps

The derivations and the history of `.github/workflows/ci-job-dispatch-two-builds.yaml`, which
points into this file. Each `# why:` line of that workflow names the section below, or the
section of `.github/ci-notes/ci.md`, that holds the derivation or the record its job or step rests
on. A value's own arithmetic stays beside the value.

## The earlier builds, the test compile and Chromium at once, and the dashboard beside the Go step

dispatch-two-builds builds the previous build and the first-rollout build, compiles the Go step's
test binary and installs Chromium in one step, all four at once, rather than in steps one after the
other, and that step first starts the build of its browser steps' dashboard, which it does not wait
for. None of them reads another. Each earlier build uses a directory of its own (the script's
archive mode) even when its commit is HEAD, as it is when a dispatch names HEAD as the previous
build or a scheduled run at a tagged tip of main resolves the previous release to HEAD: the script
builds in the checkout (its checkout mode) only with --checkout, which only dispatch-two-builds-same
passes. There its `build:web` empties and rewrites the web/dist the dashboard writes, and its
codegen rewrites Go files the test compile reads. The compile writes Go's build cache and a binary
the step removes, Chromium goes to Playwright's own directory, and the dashboard is the checkout's
`build:web`, which only the browser steps after the Go step read. A restored earlier build is
complete, so the script leaves it as it is and prints its ORIGIN. The keys of the two earlier
builds' cache entries hash build-dispatch-build.sh, and only ci-caches.yaml's dispatch-builds job
fills them, on a push to main, so each run of a pull request that edits the script misses both
entries and builds both before the Go step. In pull-request run 47416283082 (job 145352056766, at
d891c765, before this step), the two builds took 85 s and 75 s one after the other and the
dashboard 43 s after the Go step: 203 s of the job's 515 s. Each lane the step waits for writes a
log of its own. The step waits for those lanes in the order it started them, and prints each lane's
log in a group once it has waited for that lane. So a group prints only after its lane and every
lane started before it have ended, and the lines of two lanes do not interleave. The step fails
when any of them failed, naming each.

On such a miss each earlier build first tries the server and web app from the image its release
published, `ghcr.io/cybermonklabs/legion/envoy:<sha>` (the name derived by
`.github/scripts/repo-paths.sh envoy_image`), rather than rebuilding them from its `git archive`.
The cache key's hash of the script makes every pull request that edits the script build both
earlier builds, and the release already built both parts, the two slowest source-build steps
(`bun run build:web` and `go build ./cmd/dispatch`). Docker pulls the Linux image for the Go
architecture, the script reads the digest its registry gave it (`docker image inspect`), and
Docker creates a container without starting it, copies the two parts, and removes only that
container. Docker verifies layer digests and applies layer deletions. Each operation is
bounded; the script's header states those bounds. The archive still makes the install, the
contracts, the `dispatch` command and the copies of the test data. Docker and `timeout` are
optional: without either, on a non-Linux host, or when the image cannot be pulled or copied, the
script builds from the archive in full and prints the reason. An image whose server's
`-X main.buildCommit` names another commit is refused the same way, with the refusal in the log.
Checkout mode stays source-only. Source web builds set `DISPATCH_BUILD=<sha>`; image copies retain
the image build's stamp. Each build writes `ORIGIN` before `COMMIT`, `source <sha>` or the image's
`<image>@sha256:<digest>` and platform, and prints it as `ORIGIN <dir>: <origin>` when it builds
the directory and when it reuses a restored one, so a timing reading names which source each
earlier build of the run came from.

In pull-request run 47623071304 (job 146000545506), which built both from source, the step took
161 s (previous 161 s, first-rollout 150 s, dashboard 88 s) and the job 576 s, above its bar of
480 s. A worker measurement in a two-CPU pod on 2026-12-06, with bun's cache warm from earlier
builds, used the earlier direct-registry implementation, not Docker: legion-envoy-v35.126.2
built from its image in 29 s (11 s reading the image) and legion-envoy-v30.20.2 in 23 s (10 s),
against 207 s for cde9f205, a commit with no image, built in full. Those are pod-only observations,
not measurements of the Docker path or a new CI result.

Until the step left the dashboard to run beside the Go step, it waited for all three builds. In
pull-request run 47632321798 (job 146044096162, at 0c5c1bd1), both earlier builds took 20 s and the
dashboard 60 s, so the dashboard alone held the step's 60 s; the Go step took 305 s, and its first
test started 29 s after the step did; the job took 523 s, above its bar of 480 s. Each of the three
paragraphs below moves work off that path, beside steps that do not need it.

The dashboard is read by the two browser steps alone, after the Go step; the Go step's rows read
each earlier build's own web/. So the step starts its build first, detached in a session of its
own (`setsid`), so that no signal to the step's process group reaches it, and at the lowest CPU
priority (`nice -n 19`), so that it takes little of the CPU the other lanes and the Go step's tests
ask for, and goes on without it. "Wait for the dashboard build", the step after the Go step, waits
for the build, prints its log in a group, and fails, naming the build and its status, when the
status is not 0 or the build left none. The wait is a lock, not a poll. The step takes an exclusive
`flock` on a file of the dashboard's directory under $RUNNER_TEMP, on a descriptor of its shell;
the wrapper that runs the build inherits that descriptor and holds the lock until it exits, after
it has written the build's status; the wait step's `flock` on the same file returns then. The
build itself runs with that descriptor closed, so no process it leaves behind holds the lock once
the wrapper ends, and the step's shell closes its own copy before it starts any lane, so no lane
holds it either. The wrapper's input is /dev/null and its output and errors go to its log, so it
holds none of the step's own descriptors open once the step's shell exits.

The Go step's first 29 s compiled its test binary before any test ran. Where the Go step runs (the
job's input dispatch_two_builds_go), the `tests` lane compiles that binary beside the earlier
builds, `go test -tags twobuild -c` of ./cmd/dispatch in packages/envoy, into the build cache the
job restored, and the step removes the binary once every lane ends. The Go step's go test then
finds each package it compiles and vets in the cache, and links. One compile is left to it, the
test main: `-c` compiles it with DWARF and a go test that runs its binary compiles it without, so
the two are different entries of the build cache
(.github/ci-notes/ci-caches.md#why-the-go-envoy-test-fill-starts-each-test-binary). The
compile's -c and -o are outside the form check-ci-filters.sh reduces, so
.github/ci-gates/dispatch-two-builds.py pins the step's whole run text, with that one go
command, whose closure is the Go step's own.

Chromium downloads in a lane too. The step "Install Playwright Chromium", which this one replaces,
downloaded it after the Go step in about 8 s of that run. The lane runs the same command under
`timeout 240`, that step's 4-minute budget, and with no apt, for the reasons
.github/ci-notes/dispatch-browser.md#why-the-chromium-install-takes-no-apt-and-no-cache-and-what-its-budget-is
gives.

## The same-build job admits dispatches only on main

`dispatch-two-builds-same` admits `merge_group`, `pull_request_review` and `schedule`.
It also admits `workflow_dispatch` only when `inputs.ref_is_main == 'true'`.
Every admitted event requires `inputs.dispatch_two_builds_go == 'true'`.
Pull-request runs and dispatches on other refs skip the job.

ci.yaml passes `.github/workflows/ci.yaml#needs.changes.outputs.ref_is_main` verbatim as the dedicated string input `ref_is_main`.
The changes job reads the ref once with the shell's case-sensitive `=` test.
It writes `true` only for `refs/heads/main` and `false` for all other refs, including `refs/heads/Main` and tags.
GitHub's expression comparisons ignore case, so this job uses that output instead of comparing `github.ref` directly.
The optional input defaults to the string `'false'`, so a caller that omits it cannot admit a dispatch.
`ci-ok-changes` remains the reporting payload and is not read by this condition.

## The same-build job builds in its checkout

dispatch-two-builds-same's "Build this tree as the previous build" runs build-dispatch-build.sh
with --checkout in the job's checkout (the script's checkout mode), after the job's `bun install`,
with no `git archive` copy and no second install, so the twobuild step's go test, in that checkout,
reuses the build's compile of the module's packages the server imports. The compile of a build in
the script's `git archive` directory could not be reused: without -trimpath Go keys the compile of
a package outside the module cache on its directory, and the archive is another directory. Nor
would -trimpath help, since it adds itself to every compile's key and go test compiles without it.
Measured in a builds Job at ac7b8d263cff on 2026-12-04, each from an empty build cache: the build
in the checkout compiled 123 of the module's packages, and the `go test -x -tags twobuild -run '^$'`
after it compiled none of them, only the 30 its test build adds; after a build in the archive
copy, the same go test compiled all 123 again (153 in all). The builds Jobs at e520f2f45951 and
24c24b6137a7 on 2026-12-05 read the same 123, with 32 compiled by the test alone. In dispatched
runs of the same-build pairing at ac7b8d263cff, the twobuild step's first test started 8 s after
the step did, against 27 to 32 s in the release pairing, whose step then compiled this tree's
changed packages itself.
