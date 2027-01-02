# Notes of the implementer of `engine`, for a new pod

Restore: `git fetch origin infra-8402/engine-notes`, then copy `.notes-8402/` to `$TMPDIR/engine-probe/`, and `lines2-branch`, `lines-measure` beside it in `$TMPDIR/`.

## State on 2 January, 12:56 UTC

- Final commits for #22439, on `infra-8402/engine-trial-full`: merge 1a749cb01d1f4c64dde4abd5400532b638a92522, B 104b6fe31bd4fc559e0d28948c577e94ef8c176e, places 87a308601ff15057f14d4f977f5f77e44d7541cb, trial f87f9286fea1685fb5f125c945bbc395163d8064. The places commit merges with main f28794fdbb without a conflict. Push it to `legion/INFRA-8402.engine` when the trial is green on both processor types.
- Lines' pull request: commit f6d36bb0bd0535d826ee1e52cdd95a2bcad9cd5b on main f93ce8bcf82d1f9cf26cc48c68de27a303edc8bd, pushed as the parent of `infra-8402/lines-measure` (7120ff15b39e8806c909ec62b86b4f9a2d5f01f1).
- The first version of the sign repair returned a new array and dropped bold, slanted and struck text, because `micromark-util-subtokenize` keeps the array that it gave. The repaired one writes the result back. Runs up to 53298127883 have the fault in their "after" side; 53299359731 and 53299516362 have the repair.
- Large paragraphs, run 53299516362, Node, read + write in ms, marks and signs: before 192 KB 629+134, 260 KB 1418+188, 640 KB 4871+513, 695 KB 5662+568; after 571+134, 786+188, 1941+497, 2109+560. Bold: before 640 KB 3676+535, after 1844+529.
- 24 paragraphs in one request, C3D: commit 1d73cdb679aa8828b4c4638e64a448682efa1f98 on `infra-8402/engine-batch`; `bash c3dbatch.sh <commit>` (several tries: the guard kills its credentials step).
- Kill repeat: branch `infra-8402/engine-kill`, 22993bf541076a7e7072da3c2cfc49c5111220ef.

## The small repository for pushes

`G=/dev/shm/mini-8402/mini.git` (bare). Make it again: `git init --bare`, `remote add origin https://github.com/cybermonklabs/legion`, then for each base `git fetch -q --no-tags --depth=5 --filter=blob:none origin refs/heads/<branch that stands on the base>`. After each such fetch, unset `remote.origin.promisor`, `remote.origin.partialclonefilter` and `extensions.partialclone`, and delete `objects/pack/*.promisor`; export GIT_NO_LAZY_FETCH=1. Then `mini.sh commit <parent> "<message>" <overlay>...` and `mini.sh push <commit> <branch>`.

## Directories

`g` = the whole change over the merge; `gb` = the same without the places; `w` = trial workflow; `kw2` = kill repeat; `sw4` = engine before and after in turns; `sw5` = large paragraphs; `sw6` = 24 paragraphs; `onlypatch2` = the three patches for the measuring base e5a83fddeb955d49647eec8d449d543f4e2ab4b4; `patches/` = the patches alone and `try.mjs`, which compares the old and new resolver.
