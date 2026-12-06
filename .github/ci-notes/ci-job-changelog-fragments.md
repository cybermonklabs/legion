# Notes for the changelog-fragments job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `changelog-fragments` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## The jobs outside ci-ok's accounting
`changelog-fragments` gives pull request authors warnings and never gates a merge.
It checks out the pull request's merge commit and checks only fragments added relative to its first parent.
Use `--custom Issue=pr<number>` for the filename's issue part and the `Issue` field.
The checker finds deployment project prefixes in the repository's `legion/<KEY>-<number>` branches.
In other fields and the body, it warns only for keys with one of those prefixes, apart from `LEGION` and the placeholder `ACME`.
The step log lists every finding, including findings past GitHub's annotation limit.
