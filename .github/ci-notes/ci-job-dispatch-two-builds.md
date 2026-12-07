# Notes for the dispatch-two-builds targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from dispatch-two-builds.
A value's own arithmetic stays beside the value.

[Source context for “The two-build tests (packages/envoy/cmd/dispatch/twobuild_*_test.go): each row starts” copied from ci.md](ci.md#the-two-build-tests-packagesenvoycmddispatchtwobuild__testgo-each-row-starts)
[Source context for “What a browser target runs” copied from dispatch-browser.md](dispatch-browser.md#what-a-browser-target-runs)

## dispatch-two-builds/browser

### The two-build tests (packages/envoy/cmd/dispatch/twobuild_*_test.go): each row starts

The browser half of the two-build tests
(packages/dispatch/e2e/cross-build.multiprocess.e2e.ts) runs twice: the browser suite's
two-process mode with Dispatch B run from the previous build's envoy-dispatch and web dist, and
from the first-rollout build's, and each direction's page served by one build against the other
build's server. The two runs are two targets, so each writes under a directory of its own
beneath e2e/test-results, which a run empties when it starts (packages/dispatch/BUILD.bazel).

### What a browser target runs

The two cross-build targets of the two-build tests (`e2e_cross_build_previous`, `e2e_cross_build_first_rollout`) place this tree's binaries, dashboard and contracts' dist through the same wrapper and run on the runner as the multiprocess leg does.

## dispatch-two-builds/dispatch-two-builds-go

### The two-build tests (packages/envoy/cmd/dispatch/twobuild_*_test.go): each row starts

The two-build tests (packages/envoy/cmd/dispatch/twobuild_*_test.go): each row starts
an envoy-dispatch of an earlier build and one of this tree against one Postgres and one NATS,
which is what a rolling release runs, and drives each build's CLI, stored documents, document
socket and bus traffic against the other (cmd/dispatch/README.md, "Two builds at once"). They
build only under the `twobuild` tag, a configuration of their own. Most rows run the previous
build, the release packages/envoy/scripts/dispatch-previous-build-commit.txt pins, or the commit
a dispatch names (.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build); the first-rollout row
runs the first-rollout build instead, the newest release before the first that registers its
schema numbers, which packages/envoy/scripts/dispatch-first-rollout-commit.txt pins.

Each row's NATS runs in its own test process (internal/testnats), so the tests
need no container runtime of their own.

## dispatch-two-builds/same

### The two-build tests (packages/envoy/cmd/dispatch/twobuild_*_test.go): each row starts

The Go suite runs once more with this tree's own build as the previous build, under
--config=twobuild-same, whose dispatch_test holds //packages/envoy/scripts:dispatch_head_build,
the same rule's build of this tree's own files in place of a release's archive.
