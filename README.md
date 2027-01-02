# Scratch of implementer-4, task check-journal

Not for merging. Everything here supports two changes: the move of the merge window's journal (pull request 20257)
and the later deletion of its old tables.

- The head of the pull request, which lands: `4c1ec4f8028b55e7bec0210ad3302390b2928fe6`. Every target of its runs passed (`20270102T061252Z-4c1ec4f8028b-beb9`, and four targets that had run out of time in `20270102T070544Z-4c1ec4f8028b-0ea3`).
- Its control, with the lock triggers of `ed48b3d2`: `5419d0b336f9a5c73dc236079b02ae4a8475c201`, run `20270102T065248Z-5419d0b336f9-001d`. The stall tests fail there, as they have to.
- The App id change, a pull request of its own once 20257 is on `main`: `5b5ab250bd1eb9507f3baa32f4eaec2e9a463208`, branch `scratch/INFRA-10507-app-id`. Put the difference from `4c1ec4f8` on the new `main`.
- Its control, the new tests on the code of `4c1ec4f8`: `eef58cb53b55e3cb8762ae807b0f42d4696000ec`, branch `scratch/INFRA-10507-app-id-control`. Two tests have to fail there: `TestARunHasTheAppThatTheSnapshotNames` and `TestAConfirmedRunOfTheReleaseBeforeGetsItsApp`.
- The deletion, on top of the App id change and `main` at `973174ff`: `6c3cc16191bf7b09e783cb91676062963d72c0cd`, branch `scratch/INFRA-10507-w2-journal-6`. `notes/w5.comment.md` is the comment for the builder of `second-wave`, with the result of its run still open.

Runs, one at a time: `tools/last7.sh <work directory> app|control|deletion`.
To put the deletion on another head: `tools/w5.sh <work directory> <repository> <head>`. It needs `tools/resolve5.py`, `tools/commit.py` and `notes/w2.message` under the work directory. It stops where a conflict marker is left.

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
