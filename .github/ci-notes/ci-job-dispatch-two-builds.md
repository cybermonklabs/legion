# Notes for the dispatch-two-builds jobs' steps

The derivations and the history of `.github/workflows/ci-job-dispatch-two-builds.yaml`, which
points into this file. Each `# why:` line of that workflow names the section below, or the
section of `.github/ci-notes/ci.md`, that holds the derivation or the record its job or step rests
on. A value's own arithmetic stays beside the value.

## The earlier builds and the dashboard build at once

dispatch-two-builds builds the previous build, the first-rollout build and the dashboard of its
browser steps in one step, all three at once, rather than in three steps one after the other.
None of the three reads another: each earlier build uses a directory of its own
(build-dispatch-build.sh's archive mode), and the dashboard is the checkout's `build:web`, which
only the browser steps after the Go step read. A restored earlier
build is complete, so the script leaves it as it is and prints its ORIGIN, and the step then
takes about the time of the dashboard alone. The keys of the two earlier builds' cache entries hash
build-dispatch-build.sh, and only ci-caches.yaml's dispatch-builds job fills them, on a push to
main, so each run of a pull request that edits the script misses both entries and builds both
before the Go step. In pull-request run 47416283082 (job 145352056766, at d891c765, before this
step), the two builds took 85 s and 75 s one after the other and the dashboard 43 s after the Go
step: 203 s of the job's 515 s. Each of the three writes a log of its own, which the step prints
in a group once all three end, so their lines do not interleave, and the step fails when any of
them failed, naming each.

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
`-X main.buildCommit` names another commit is refused the same way, with the refusal in the log;
a server built from source that names another commit fails the script. Checkout mode stays
source-only. Source web builds set `DISPATCH_BUILD=<sha>`; image copies retain the image build's
stamp. Each build writes `ORIGIN` before `COMMIT`, `source <sha>` or the image's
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

## The same-build job builds in its checkout

dispatch-two-builds-same's "Build this tree as the previous build" runs build-dispatch-build.sh
in the job's checkout (the script's checkout mode), after the job's `bun install`, with no
`git archive` copy and no second install, so the twobuild step's go test, in the same checkout,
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
the step did, against 27 to 32 s in the release pairing, whose step compiles this tree's changed
packages itself.
