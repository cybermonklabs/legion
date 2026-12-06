# Notes for the docs job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `docs` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## docs: docs/site's typecheck, screenshots and build, with the sources its reference

docs/site's typecheck, screenshots and build, with the sources its reference
generators and its screenshot harness read. docs-site.yaml holds those steps, and
both the docs job here and docs-pages.yaml's build job call it. docs-pages.yaml
builds and publishes main's site on the pushes this same list selects: its
on.push.paths, which check-ci-filters.sh holds equal to this filter, so the list
names all three workflow files. The docs job is selected like any other job: no run of ci.yaml
is a push to main.

## Why the docs output is selected like any other

Selected like any other job now that no run of this workflow is a push to main.
docs-pages.yaml still builds and deploys main's site, on a push trigger of its own.

## What the docs job builds, and why it declares no timeout-minutes

Builds the documentation site (docs/site) on every pull request and merge group that could
change it. No run of this workflow is a push to main: docs-pages.yaml builds and publishes
main's site to GitHub Pages, at the address .github/scripts/repo-paths.sh derives from the
repository it runs in (https://cybermonklabs.github.io/legion/ today), one push at a time in push
order. Both callers run the steps of docs-site.yaml, which holds them once. The site's
reference pages are generated from packages/ and skills/ at build time,
scripts/third-party-notices.ts writes the THIRD_PARTY_NOTICES.txt it publishes, and the built
site is checked with the private-name guard; the docs filter names all of them, docs-site.yaml
among them.

No timeout-minutes: GitHub's keywords for a job that calls a reusable workflow leave it out.
docs-site.yaml's own job carries the limit.

## Why the docs job declares the scopes the called workflow needs

A calling job that declares no `permissions:` hands the called workflow the default
GITHUB_TOKEN permissions, not this file's block (GitHub's reusable-workflow reference,
"Supported keywords for jobs that call a reusable workflow"), so the scopes docs-site.yaml
needs are declared here. `contents: read` is its checkout's; `actions: read` and
`checks: write` are its last step's, the ci-ok report this call turns on.

