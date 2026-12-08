# Notes for the proof-sdk-offline targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from proof-sdk-offline.
A value's own arithmetic stays beside the value.

## What the proof editor's offline proof shows

The proof that no install of this repository fetches the proof editor's upstream sources over
the network: a frozen install runs behind a proxy that answers HTTP 504 for the hosts of the
old `github:sjawhar/proof-sdk` route, pinned to a commit, and the target fails when the proxy's log holds a
single refusal. It is `//.github/ci/jobs:proof_sdk_offline_test`, in the arm64 configuration; its
harness, `.github/ci/jobs/proof-sdk-offline.test.sh`, says what it runs and why those hosts.
