# Scratch of implementer-4, task check-journal

Not for merging. Everything here supports two changes: the move of the merge window's journal (pull request 20257)
and the later deletion of its old tables.

- The candidate for the head of the pull request: `4c1ec4f8028b55e7bec0210ad3302390b2928fe6`, branch `scratch/INFRA-10507-journal-answer-2`. Its parent merges `main` at `7d673cb7` into `ed48b3d2`.
- Its control, with the lock triggers of `ed48b3d2`: `5419d0b336f9a5c73dc236079b02ae4a8475c201`, branch `scratch/INFRA-10507-journal-answer-2-control`. The two stall tests have to fail there.
- The deletion: `13cdc1edc4bdd8f08c3fb51f9b3bcfd2775b29ad`, branch `scratch/INFRA-10507-w2-journal-5`. Its parent `48255c99335587b37ebd6eb7b85f9df256497f12` merges the candidate with `main` at `008a9629`, which has the lock rule of #22176. So it needs no trial commit.

To put the deletion on another head: `tools/w4.sh <work directory> <repository> <head>`. It needs `tools/resolve3.py`, `tools/commit.py` and `notes/w2.message` under the work directory.

`trial/` holds the measurements of the lock's rule on a PostgreSQL 18 server of its own: `stress.sh` counts transactions and deadlocks, `run2.sh` plays a stall between the two statements of a confirmation.

The steps below made the first version of the deletion, before the lock changed.

`tools/` applies the deletion to another commit:

1. `fetch.py <repository> <commit> <directory>` takes the files that it changes.
2. Make `<directory>/packages/envoy/.changes/unreleased`.
3. `drop.py <directory>` changes them. Each replacement must match once, so it stops where the base changed.
4. `commit.py <repository> <directory> <commit> notes/w2.message <file for the new commit's id>`.

`droptrial.py` runs both migrations on a PostgreSQL 18 server of its own; `results/drop.out` is its output.
`names.py <repository> <commit> <paths>` lists each file that still names the old tables.
`decls.py <repository> <base> <ours> <theirs> <merged> <package>` compares each declaration of a Go package with both sides of a merge; `join.py` puts a merge together by declaration.
`body2.py`, `body3.py` and `body4.py` wrote the pull request's text, which is `notes/body.m5.md`.
