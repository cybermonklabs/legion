# Notes for the Dispatch grant backfill workflow

The derivations of `.github/workflows/dispatch-grant-backfill.yaml`, which points into this file.
Each `# why:` line of that workflow names the section below that holds the derivation its trigger,
its concurrency, its job or its step rests on, and the sections stand in the order their comment
blocks stand in the workflow file. A comment block of at most two lines stays where it is, beside
the value or the step it is about. In the text here, "this workflow" refers to
`.github/workflows/dispatch-grant-backfill.yaml`.

## What this workflow fills, and why a person runs it

Every legion-envoy-v* release that release-envoy-listener.yaml publishes since its dispatch_grant
job carries dispatch-grant.json, the NATS grant of Dispatch's user at the release's commit
(.github/ci-notes/release-envoy-listener.md#what-dispatch_grant-renders-and-why-it-is-a-build-job-of-its-own).
The releases before that carry none, and the deployment repository reads the document before it
moves Dispatch to a release. This workflow gives those releases theirs: a person runs it on main,
naming the oldest release to fill (`first`, a legion-envoy-vX.Y.Z tag), and each published release
from that one to the newest that lacks the document gets it, rendered at the release's own commit,
so each document says what that release's code grants, not what main's does.

It runs by hand because which releases can be filled is a person's choice: the renderer
(packages/envoy/cmd/dispatch-grant/main.go) compiles against a release whose natsgrant exports
Dispatch and Permissions as main's does, and natsgrant's sources other than its tests are the same
from legion-envoy-v35.123.0 through v35.126.0, while v35.130.0 only adds the OSS Verify find-index
grants, which Dispatch's grant does not hold. A release whose natsgrant does not compile with it
fails its render, naming the release, and the run puts nothing on any release. A run that finds
every release filled renders and uploads nothing, so a second run is harmless.

## Why one run at a time

One run at a time, and a running one is never cancelled (`cancel-in-progress: false`): two runs at
once would list the same releases, and each would try to put its document on them. A run that
waits starts once the one before it has ended, and its list step then passes over every release
the earlier run filled. GitHub keeps one run waiting: a newer dispatch replaces it, and the
replaced run ends cancelled, having started no job, on the page of the person who dispatched it.

## Why the workflow level permissions are empty, and the two kinds of job

Every job declares its own permissions (ref, render, upload), so nothing runs under the
workflow-level default, and the jobs take the shape of release-envoy-listener.yaml's
(.github/ci-notes/release-envoy-listener.md#why-the-workflow-level-permissions-are-empty-and-the-three-kinds-of-job).
render runs the module's code, each release's natsgrant and every module it links, so it holds
contents: read alone and no secret, and ends in the tripwire (`release-push.sh no-credential`).
upload holds contents: write, the one scope a release asset needs, and runs no dependency code:
only release-push.sh, gh, jq, cmp, the runner's coreutils and the pinned checkout and
download-artifact actions, with no cache restored (`cache-mode: none`). ref holds nothing.
.github/scripts/check-release-credentials.sh reads this workflow as it reads the release
workflows, so it refuses this shape's undoing.

## What render renders, and why each release at its own commit

For each release the list step names (below), render checks the release's commit out in a worktree
of its own: the commit its tag names, since the release's target_commitish names main. It renders
the document there with `go run ./cmd/dispatch-grant`, in packages/envoy, whose own go.work uses
that module alone. A release made before packages/envoy/cmd/dispatch-grant/main.go existed gets
main's copy of that file put beside its natsgrant, and a release that holds the file renders with
its own. The renderer reads nothing of the module but natsgrant.Dispatch and natsgrant.Permissions,
so main's copy compiles against those releases, and the grant it writes is the release's own: the
subjects come from the release's natsgrant and from the names that natsgrant imports from
internal/bus, internal/contracts and legiontasks. Rendered so on 2026-12-06, legion-envoy-v35.123.0,
v35.126.0, v35.128.0 and v35.131.0 each wrote the same 6,024 bytes (sha256
6a35724116f2546eeffbfd4993a9559e0a64f016d0559610319fd4da3f950dee), as main at 5106334ce2 does.

setup-go installs the Go version main's packages/envoy/go.mod names, which those releases' go.mod
files name too: go 1.27.3 at every legion-envoy-v* tag from v35.123.0 through v35.131.0, as at main
(2026-12-06). It keeps no module cache (`cache: false`): each release's go.sum would save an Actions
cache entry of its own that nothing restores again. The documents are a build job's output, so
render hands them over as the artifact `dispatch-grants`, a directory per release named for its tag
that holds the one file, and upload checks them before it acts on them.

## Which releases render lists, and its bound

The list step runs first, before setup-go, so no dependency code has run when the releases are
read. It takes every legion-envoy-vX.Y.Z tag of the checkout, which fetches every tag, from `first`
to the newest by version (`sort -V`), and asks GitHub for each tag's release
(`GET /repos/{owner}/{repo}/releases/tags/{tag}`), which answers a published release alone and 404
for a draft or for no release, as `.github/scripts/release-push.sh#release` relies on too. A tag
whose release lacks dispatch-grant.json is listed. One whose release carries it is passed over, so
a run renders no document a release already has, and so is a tag with no published release, with a
line saying so. Any other refusal ends the step. It asks once a tag rather than listing every
release: that list was 51 pages of 100 on 2026-12-06, while the tags from legion-envoy-v35.126.0 on
were 9.

A run renders at most 50 releases. On a dev box each render took 11 to 13 s once the first had
filled the build cache, and the first two took 52 s from a cold one (2026-12-06), so 50 take about
11 minutes, less than half of the job's 30. A list of more than 50 ends the step, naming the count:
the person runs the workflow again naming a later first release, then the earlier one, whose list
then passes over the releases the first run filled.

## What upload checks and writes

render ran the module's code, so upload acts on nothing render handed over before it has checked
all of it. The artifact must hold at least one directory, and each must be named for a
legion-envoy-vX.Y.Z tag from `first` on and hold one regular file, dispatch-grant.json, whose JSON
has the document's shape: publish and subscribe, each with allow and deny lists of strings (the
step's SHAPE). One entry that is not so refuses the whole hand-over, and nothing is put on any
release. render chooses the documents' bytes, as release-envoy-listener.yaml's build jobs choose
the archives' bytes.

For each release, upload then asks GitHub's tag route again, since a release can have changed after
render listed it. A release that is no longer published gets nothing and fails the step. A release
that now carries dispatch-grant.json has that file compared with the rendered one byte for byte
(`gh release download`, `cmp`): the same bytes are passed over, and other bytes fail the step and are
left as they are, never overwritten. A release that lacks it gets it through `release-push.sh
release --upload-to-published`, which puts it on the published release once the leak guard has
checked its bytes against this repository's private-name rules, as every asset a release workflow
writes is checked. That upload replaces an asset of the same name (`--clobber`), so the comparison
just before it is what keeps a differing document in place. A release refused for either reason
holds back no other release's document, and the step fails once every release has been tried; a
failed upload ends the step at once.

An asset can be added to a published release because this repository's releases are not immutable
(`immutable: false` on each of the 9 from legion-envoy-v35.126.0 through v35.131.0, read on
2026-12-06); were immutable releases turned on, each upload would be refused, and the step would
fail naming the release.

upload leaves each release's SHA256SUMS as it is. That file sums the files the release was published
with, and a consumer may have read or pinned it, so a backfilled release's dispatch-grant.json is in
no SHA256SUMS, where a release published since dispatch_grant has its document summed there.

Its `if:` calls `always()` and tests ref's and render's results, as
.github/scripts/check-release-credentials.sh's rule 5 holds a job below a job that can be skipped:
render skips off main.
