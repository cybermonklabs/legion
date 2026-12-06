# Notes for the browser-image job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)
[Source context for “The daily run: every job a merge group can run, at main's tip” copied from ci.md](ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip)
[Source context for “A request runs in a concurrency group of its own” copied from ci.md](ci.md#a-request-runs-in-a-concurrency-group-of-its-own)

The derivations and the history of the `browser-image` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## browser_image: Every file the browser image's build reads, for the browser-image

Every file the browser image's build reads, for the browser-image job
(.github/workflows/browser-image.yaml, which the build reads too): that build's
context is .github/docker, so every file under it reaches the build, and the
Dockerfile it builds is the only file there today.
.github/ci-images.yaml is deliberately not named. The build does read that file:
its `row` step reads the registry and the digest of the row built from that
Dockerfile out of it at run time, and its publish decision is that digest and the
label the image at it carries. But .github/scripts/check-image-trigger-paths.sh
reads what a build reads from its context and its Dockerfile alone, and it
refuses a path matched by a filter that decides nothing but an image build and
that no build reads by that reading: "browser_image matches
.github/ci-images.yaml, which no image build reads, so a pull request touching
only that builds an image for nothing; narrow the filter". The worker_image filter
leaves .github/scripts/repo-paths.sh out for that same reason, though its build
job runs that script. That refusal does not reach this filter today: the steps of
browser-image.yaml's build job are in no BUILD_PLUMBING_STEPS entry of that check
and its `attest` job is in none either, so the check reads the browser-image job
as doing more than build an image and leaves this filter's breadth unjudged
("not checked for files no image build reads"). The file stays out all the same:
the argument below is why, and a filter narrowed by hand needs no refusal to
keep it narrow.
Nothing is lost by leaving it out. A change to the row alone builds nothing, and
the digest a row names is one the package already holds: the ci-images job, whose
filter does name that file, is what reads whether it does
(.github/scripts/check-ci-images.sh package), and the push that writes the row
needs no build of its own: the image that row names was built and pushed by the
earlier push, the one that changed the Dockerfile under .github/docker, which
this filter does name. The `container:` jobs that run the image are in
.github/workflows/dispatch-browser.yaml, and this file declares no `container:`.
That check also fails the build when this list misses a file the image build reads;
it reads this filter only as a flat list, so the one anchor it names is ci_router,
which stands for a single glob and leaves the list flat.
.github/scripts/ci_images.py is named, and is the one file here the build does
not read as a file: the build's `labels:` is
legion.browser-image.source-sha256=<the row step's source output>, and that step
computes the output with that file's recipe_sha256, so the file's own bytes
decide a label of the image this build pushes. Without it a change to the rule
that defines the hash selected the ci-images job, whose rule 10 then refused the
published image for carrying a hash this tree no longer computes, while no build
ran and no row could move. check-image-trigger-paths.sh reads it as an input of
this build for that reason, from the COMPUTED_BUILD_INPUTS entry that writes the
argument down, and that entry is what refuses this filter if it stops naming it.

## The daily run: every job a merge group can run, at main's tip
browser-image.yaml's build job keys a scheduled run on
its run id the same way (`browser-image-schedule-<run id>`), and a dispatch naming `job` on
`browser-image-dispatch-job-<run id>`, since a called workflow's `github` context is its caller's.

## A request runs in a concurrency group of its own
On a dispatch without a request key,
`.github/workflows/browser-image.yaml#build` keys on `github.sha`, so three accepted requests of
`browser-image` at one commit would share that group and GitHub would drop the second waiting build
when the third arrived. `.github/workflows/ci.yaml#browser-image` therefore passes
`dispatch-job: ${{ github.event_name == 'workflow_dispatch' && inputs.job || '' }}`, and
`.github/workflows/browser-image.yaml#build` keys its group on
`browser-image-dispatch-job-<run id>` whenever `inputs.dispatch-job` is non-empty, leaving every
other event's group unchanged.

## Why the browser image's build carries no hold term

The browser image's build. No hold term, and none is wanted: the image is what the
shard and alone jobs of .github/workflows/dispatch-browser.yaml pin, so holding its build back on
a pull request would leave a pull request that edits the Dockerfile writing a row whose digest the
package does not hold, which the ci-images job then refuses.

## Why the browser image's build runs on a merge group too

The browser image's build: browser-image.yaml builds .github/docker/browser.Dockerfile and
pushes it when the package does not already hold an image built from it. Unlike the worker-image
job, this job has no `pull_request` term: it runs on a merge group too, so the image a
merged head's `container:` jobs pin — the shard and alone jobs of
.github/workflows/dispatch-browser.yaml — is built from that head.

## Why the browser-image job grants every scope the called workflow declares

GitHub refuses a run whose calling job grants less than the called workflow's jobs declare,
whatever their `if:`: its workflow-level block (the build's packages: write, and the
actions: read and checks: write of its ci-ok-report step) and its `attest` job's id-token
and attestations: write. That `attest` job runs whenever the build pushed, whatever the
event, a pull request's run included, because the two-push order .github/ci-images.yaml's
header describes has a pull request's run push the image the rows then pin
(`.github/workflows/browser-image.yaml#attest` job says why).

