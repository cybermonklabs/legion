# Notes for the image candidate workflow

The derivations of `.github/workflows/image-candidate.yaml`, which points into this file. Each
`# why:` line of that workflow names the section below that holds what its step or its job rests
on, in the order the lines stand in the workflow file. In the text here, "this workflow" refers to
`.github/workflows/image-candidate.yaml`.

## What this workflow pushes, and why on workflow_run

A job that runs dependency code holds no write scope (.github/scripts/check-release-credentials.sh),
so release-envoy-listener.yaml's image legs, docker and merge_window_docker, push nothing: each
hands its image over as an OCI archive, and on main docker_push and merge_window_push push it
(.github/ci-notes/release-envoy-listener.md#why-the-image-is-pushed-by-a-job-of-its-own-and-only-on-main).
A branch still needs its image: the load test pulls `envoy:<full sha>` of a branch head
(packages/envoy/loadtest/README.md, "An image for a commit"), and 96 of the 100 dispatches of
release-envoy-listener.yaml from 2026-11-07T06:08Z to 2026-11-27T18:33Z were from branches (read
with `gh run list --workflow release-envoy-listener.yaml --event workflow_dispatch --limit 100` at
2026-11-30T09:05Z).

This workflow pushes such a branch's images once its run has ended. It also pushes the branch's
loadtest image, `loadtest:<full sha>`, which the load test's checks pull (dispatch://INFRA-7159),
when the run built it. It is GitHub's split of an unprivileged build from a privileged follow-up
([`workflow_run`](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#workflow_run),
[preventing pwn requests](https://securitylab.github.com/resources/github-actions-preventing-pwn-requests/)):
GitHub runs the default branch's copy of this file whatever the branch's copy says, so a branch
cannot change what the job holding packages: write does. The job checks out nothing and runs no code
of the run it reads; it reads the archives as data, with tar and jq, and pushes their bytes with
skopeo. The images it pushes carry no attestation: a consumer that verifies one, as
.github/ci-notes/release-envoy-listener.md#what-the-image-attestation-proves-and-why-attest-stays-in-this-file
says, refuses a candidate.

## Which runs it admits

The job's `if:` admits a run of Release Envoy Listener that concluded `success`, so every leg
passed its smoke test and its tripwire, and that is a run of this repository's own code
(`head_repository.full_name == github.repository`), of a branch other than the default one (main
publishes through its own push jobs, and its images are attested), from a dispatch. Only a
dispatch's run builds the branch head its tag names: a pull request's run builds the merge ref
`refs/pull/<n>/merge`, not its head, and release-envoy-listener.yaml has no `pull_request` trigger,
so such a run would come only from an edited copy; no merge group's or push's run is a candidate
either. The last three terms and the absence of any checkout are rule 9 of
.github/scripts/check-release-credentials.sh, so dropping one fails the
lint job. A branch whose head is a commit main has published, such as a branch made at main's tip,
is admitted too: its candidate then moves `envoy:<that commit>` to an unattested index of the same
source, which a consumer that verifies the attestation refuses. A dispatch from such a branch did
the same before this workflow existed, through its own image_index.

An image built in the same Release Envoy Listener run joins as another `include` entry of this
job's matrix, named by its own artifact: the loadtest image (dispatch://INFRA-7159) does, pushed
as `loadtest:<sha>` beside the two listener images. An image built in a workflow of its own joins
as a job of its own instead: its workflow's name under `workflow_run.workflows`, and an `if:` that
names that workflow and holds the same terms, the dispatch-only one among them.

## Which leg may find no archive

Only the loadtest row of the matrix carries `optional: true`. A run holds the loadtest archives only
when its branch holds the Dockerfile's loadtest stage and the loadtest legs of
release-envoy-listener.yaml (pull request #6800, dispatch://INFRA-7159). A branch that does not
hold them, such as one made from main before they reached it, builds no loadtest image, so its
runs hold no loadtest archive, and a loadtest leg that downloaded and counted its archives as the
other legs do would fail on each of them. Before its download, the marked leg reads the names of
the run's artifacts through the API, with the job's `actions: read`. When no name starts with the
row's artifact and a hyphen, the pattern its download reads, the leg writes to the run summary that
the run held no archive of that artifact, skips the download, the login and the push, and ends
`success`. The skip hides no lost loadtest archive of a branch that holds the legs: they run on
every run, with no `if:`, and the upload of each leg's archive sets `if-no-files-found: error`, so
a run of such a branch that ended `success` holds both archives.
The download sets `merge-multiple`, so a leg's archives land in one directory however many the run holds: v8.0.1's src/download-artifact.ts, at the pinned 3e5f45b2, writes into `path` when `merge-multiple` is set or when `artifacts.length === 1`, and into a directory named for each artifact otherwise ([the blob report's download](dispatch-browser.md#why-every-legs-blob-report-is-downloaded-without-merge-multiple-and-the-two-layouts-it-lands-in) reads both layouts).
Each leg's archive is `<archive>-<arch>.oci.tar`, so no leg's file overwrites another's.
A run that holds some of the row's archives but not `legs` of them downloads them into that directory and fails at the push's count, which names how many archives it found.
Before [pull request #7157](https://github.com/cybermonklabs/legion/pull/7157) the download merged nothing and the count read only the directories named for each artifact, so the leg of a run that held one of the row's two archives found 0 of them (Image Candidate run 47569596022, its `listener candidate (loadtest)` job).
No listener row carries the mark: skipping any leg that finds no archive would hide a run that lost its envoy archive.

## What the push checks

The run's head commit must be a full SHA, since it becomes the tag.
The run must supply one archive per platform for each image whose leg pushes (both listener images, and the loadtest image when the run built it), and each archive's `index.json` must name one manifest with a SHA-256 digest.
The job copies each archive by that digest, retries the copy up to twice, and reads the manifest back.
Skopeo can report `manifest unknown` immediately after a successful copy ([the main release push](release-envoy-listener.md#why-the-image-is-pushed-by-a-job-of-its-own-and-only-on-main) says so), so that read, which follows the job's own write, reads again on `manifest unknown`, a `not found` or a 404 as on a 5xx, a timeout or a dropped connection, after 5, 10, 20 and 40 s and then 40 s again, until 120 s have passed since its first read; a denial, an unauthorized answer, a refused credential, a name or blob the registry does not know (`NAME_UNKNOWN`, `BLOB_UNKNOWN`, `name unknown`, `blob unknown`), the message Skopeo prints alone for a `NAME_UNKNOWN`, `UNAUTHORIZED` or `DENIED` answer that carries its code's default message (`repository name not known to registry`, `authentication required`, `requested access to the resource is denied`) or a digest that does not match (`does not match requested digest`, `verification failed for digest`) stops the job at its first read.
A failed manifest read does not cause a second copy.
It refuses a digest that does not match the read-back bytes.
The [main release push](release-envoy-listener.md#why-the-image-is-pushed-by-a-job-of-its-own-and-only-on-main) uses the same copy and digest check.
After both platform copies pass, `docker buildx imagetools create` writes their index under `<image>:<full head sha>`, the tag that the load test reads.
The job checks the index's digest and writes `<image>:<sha> is <image>@<digest>` to the run summary.
