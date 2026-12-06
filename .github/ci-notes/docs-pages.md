# Notes for the docs-pages.yaml workflow

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of `.github/workflows/docs-pages.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## The router: every check a pull request or the merge queue runs
The docs site's build on a push to main, and its GitHub Pages
deploy, are docs-pages.yaml's, a workflow of its own whose header says why. Its paths are the
docs filter the changes job computes, which `check-ci-filters.sh write` writes and rule 8 holds.

