# Notes for the proof-sdk-offline job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `proof-sdk-offline` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## proof_sdk_offline: The proof-sdk-offline job: a frozen install behind a

The proof-sdk-offline job: a frozen install behind a proxy that answers 504
for every host the proof editor's old `github:sjawhar/proof-sdk` route, pinned to a commit, used.
What can send that install to one of those hosts again is every file the install
reads, which is the shared group bun_install, so the filter names it whole rather than
the four sites of it this job is really about: bun.lock, which a reintroduced
remote dependency necessarily moves, package.json, the root manifest the frozen
install reads, packages/proof-editor/package.json, the manifest that names the
tarball, and packages/proof-editor/proof-sdk-*.tgz, the file itself. Beside it:
.github/scripts/ci-fault-proxy.py, the program that drives the install, and the
two files that hold the job: ci.yaml, which carries its `if:`, and the called
file its steps live in.

## What the proof editor's offline proof shows

The proof that no install of this repository fetches the proof editor's upstream sources over
the network: a frozen install runs behind a proxy that answers HTTP 504 for the hosts of the
old `github:sjawhar/proof-sdk` route, pinned to a commit, and the job fails when the proxy's log holds a
single refusal. The steps, and why those hosts, are in the called file.

