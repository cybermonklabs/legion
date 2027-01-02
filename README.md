# Scratch of implementer-4, task check-journal

Not for merging. Everything here supports two changes: the move of the merge window's journal (pull request 20257)
and the later deletion of its old tables.

- The head of the pull request: `ed48b3d291cd446442bca16518c937e836cdbf44`.
- The deletion on that head: `a349032bf22aab6af7a5e8f38d3082d3cdb03cfd`, branch `scratch/INFRA-10507-w2-journal-3`.
- The deletion with the lock-form test of `floor-drops`: `17add193f1647ca5e5e285e8cac7ff9538d9c4c5`, branch `scratch/INFRA-10507-w2-journal-trial-2`.

`tools/` applies the deletion to another commit:

1. `fetch.py <repository> <commit> <directory>` takes the files that it changes.
2. Make `<directory>/packages/envoy/.changes/unreleased`.
3. `drop.py <directory>` changes them. Each replacement must match once, so it stops where the base changed.
4. `commit.py <repository> <directory> <commit> notes/w2.message <file for the new commit's id>`.

`droptrial.py` runs both migrations on a PostgreSQL 18 server of its own; `results/drop.out` is its output.
`names.py <repository> <commit> <paths>` lists each file that still names the old tables.
`decls.py <repository> <base> <ours> <theirs> <merged> <package>` compares each declaration of a Go package with both sides of a merge; `join.py` puts a merge together by declaration.
`body2.py`, `body3.py` and `body4.py` wrote the pull request's text, which is `notes/body.m5.md`.
