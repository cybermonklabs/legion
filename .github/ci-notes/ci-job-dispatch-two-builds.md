# Notes for the dispatch-two-builds jobs' steps

The derivations and the history of `.github/workflows/ci-job-dispatch-two-builds.yaml`, which
points into this file. Each `# why:` line of that workflow names the section below, or the
section of `.github/ci-notes/ci.md`, that holds the derivation or the record its job or step rests
on. A value's own arithmetic stays beside the value.

## The earlier builds and the dashboard build at once

dispatch-two-builds builds the previous build, the first-rollout build and the dashboard of its
browser steps in one step, all three at once, rather than in three steps one after the other.
None of the three reads another: each earlier build is a `git archive` of its own commit in a
directory of its own (build-dispatch-build.sh's archive mode), and the dashboard is the
checkout's `build:web`, which only the browser steps after the Go step read. A restored earlier
build is complete, so the script leaves it as it is, and the step then takes about the time of
the dashboard alone. The keys of the two earlier builds' cache entries hash
build-dispatch-build.sh, and only ci-caches.yaml's dispatch-builds job fills them, on a push to
main, so each run of a pull request that edits the script misses both entries and builds both
before the Go step. In pull-request run 47416283082 (job 145352056766, at d891c765, before this
step), the two builds took 85 s and 75 s one after the other and the dashboard 43 s after the Go
step: 203 s of the job's 515 s. Each of the three writes a log of its own, which the step prints
in a group once all three end, so their lines do not interleave, and the step fails when any of
them failed, naming each.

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
