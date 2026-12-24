"""The one value the repository's Go build stamps as nats-server's `gitCommit`.

Bazel's go_library of the server takes it through `//patches:nats-server-stamp.patch`, every build
outside Bazel through `packages/envoy/scripts/nats-server-stamp.sh`, and
`TestTheStampValueIsTheRowsCommit` (`packages/envoy/internal/testnats`) holds it to the start of
the commit that `packages/envoy/go.mod` replaces nats-server with. Each reader takes the line below
as it stands, so keep it one line.
"""

NATS_SERVER_GIT_COMMIT = "9e6ca93"
