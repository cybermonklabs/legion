"""The one value the repository's Go build stamps as nats-server's `gitCommit`, and the commits of NATS's releases.

`NATS_SERVER_GIT_COMMIT` is the start of the commit that `packages/envoy/go.mod`,
`packages/daemon/go.mod` and `packages/envoy/infra/go.mod` link nats-server at: the commit that the
`replace` of each names or, where none of the three has a `replace`, the commit of the NATS release
that they require. Bazel's go_library of the server takes it through
`//patches:nats-server-stamp.patch`, and every build outside Bazel through
`packages/envoy/scripts/nats-server-stamp.sh`. Each reader takes its line below as it stands, so
keep it one line. `TestTheStampValueIsTheReplacedCommit` (`packages/envoy/internal/testnats`) holds
it to that commit and refuses a `replace` in only some of the three files, and
`//packages/envoy/internal/testnats:testnats_bazel_test` holds the server every `//bazel/nats`
service runs to that commit and release.

`NATS_SERVER_RELEASE_COMMITS` gives the whole commit of each NATS release's tag in
nats-io/nats-server, which no go.mod or go.sum holds. Where no `replace` names a commit, the tests
hold the stamp and each server's announced commit to this record. A move to a release that it lacks
adds that release's row, from the tag and not from the stamp, and the earlier rows stay.
"""

NATS_SERVER_GIT_COMMIT = "9e6ca93"

NATS_SERVER_RELEASE_COMMITS = {
    "v2.15.4": "0045630c9d65e23d6173642b071d4c5d78d0de87",
}
