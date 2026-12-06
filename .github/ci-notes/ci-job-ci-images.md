# Notes for the ci-images job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `ci-images` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## ci_images: ci.yaml's ci-images job: the image copy (.github/scripts/mirror-ci-images.sh

ci.yaml's ci-images job: the image copy (.github/scripts/mirror-ci-images.sh,
through the crane .github/actions/install-crane installs), the package mode of
.github/scripts/check-ci-images.sh, which reads ghcr.io, and the tool copy
(.github/scripts/mirror-ci-tools.sh), which fills the second source of every tool
install. These files are what decides what those three steps do, the built row's
whole build recipe among them: the package mode hashes the recipe - the browser
Dockerfile's own path, every file of .github/docker and
.github/workflows/browser-image.yaml, folded by the recipe_sha256 of
.github/scripts/ci_images.py - and holds the built row's published image to that
hash. The gate's other half reads the whole tree and is a step of lint, which
runs on every change.
It names what this job reads and nothing else, the tool_fallback filter
included: rule 9's second direction refuses a pattern of a gate's filter that
matches no file its job reads, so this list cannot name that filter whole to be a
superset of it by construction. ci.yaml's tool-fallback job therefore carries
`!cancelled()` rather than leaning on that: its `needs: ci-images` is for order,
since a run that selects both must fill the copy before the proof reads it, and
the one file that can bring a new row in, .github/ci-tools.yaml, is in both
filters, so every change that adds a row runs the fill first.

## ci_images: The job reads no Markdown file: its steps read the image

The job reads no Markdown file: its steps read the image rows, the two scripts
that copy and check them, the tool rows and the filler beside them, and the
crane the action installs, so a guide written under one of those directories
would start it for nothing.

## What the ci-images job copies, and why the order is the point

Copies every row .github/ci-images.yaml names into ghcr.io/cybermonklabs/legion/ci, then reads the
package to check that it holds every row. The order is the point: the read fails a row the
package does not hold, so the copy for this change runs first. The ci_images filter selects
this job, and names the files that decide what its steps do: the rows, the scripts, the
module every reader of an image row goes through, the actions and this file. The gate's
other half reads the whole tree, and is a step of lint, which runs on every change: a file
that names a third-party registry again can be any file, and this filter names few of them.
This job is the one copy path: it runs on a pull request and on a merge group, which is every
event that can bring a new row in, and a failed copy is re-run with `gh run rerun`.
The copy of every tool asset is filled here too, in the step after the image half
(.github/scripts/mirror-ci-tools.sh): it is the same package, under the same login, and the
tool-fallback and tool-fallback-arm jobs read what this step filled, so that copy must
land before them.

## Why the ci-images job holds packages write

packages: write is the ghcr.io push, which is `crane copy` for an image row and the
registry API call .github/scripts/mirror-ci-tools.sh makes for a tool row; actions: read
and checks: write are the ci-ok-report step's.

