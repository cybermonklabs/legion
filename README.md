# Scratch of implementer-4, task check-journal

Not for merging. Everything here supports two changes: the move of the merge window's journal (pull request 20257)
and the later deletion of its old tables.

- The head of the pull request: `c6726dfa0ea303c5b6a6ada06785879c6e6855a5`.
- The deletion on that head: `8edf84010ceadf3f4203d8b842b16f4f719f2413`, branch `scratch/INFRA-10507-w2-journal-2`.
- The deletion under the lock-form test of `floor-drops`: `122a7f10a64ba458aa77c626bda65301c4b3c390`, branch `scratch/INFRA-10507-w2-journal-trial`.

`tools/` applies the deletion to another commit:

1. `fetch.py <repository> <commit> <directory>` takes the files that it changes.
2. Make `<directory>/packages/envoy/.changes/unreleased`.
3. `drop.py <directory>` changes them. Each replacement must match once, so it stops where the base changed.
4. `commit.py <repository> <directory> <commit> notes/w2.message <file for the new commit's id>`.

`droptrial.py` runs both migrations on a PostgreSQL 18 server of its own; `results/drop.out` is its output.
`names.py <repository> <commit> <paths>` lists each file that still names the old tables.
`body2.py` and `body3.py` wrote the pull request's text, which is `notes/body.final.md`.
