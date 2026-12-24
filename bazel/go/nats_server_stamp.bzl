"""The one value the repository's Go build stamps as nats-server's `gitCommit`.

Bazel's go_library of the server takes it through `//patches:nats-server-stamp.patch`, every build
outside Bazel through `packages/envoy/scripts/nats-server-stamp.sh`, and
`TestTheStampValueIsTheRowsCommit` (`packages/envoy/internal/testnats`) holds it to the
`git_commit` of `testnats.HubImage`'s row in `.github/ci-images.yaml`. Each reader takes the line
below as it stands, so keep it one line.
"""

NATS_SERVER_GIT_COMMIT = "9e6ca93"
