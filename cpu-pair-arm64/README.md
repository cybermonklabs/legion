# Paired native ARM64 CPU leaves: predecessor and candidate

The method is the architect's narrowed one ([dispatch://LINUX-3830/comment/b4986fef-cbc7-4719-b684-07591df753a0](dispatch://LINUX-3830/comment/b4986fef-cbc7-4719-b684-07591df753a0)): the two leaves left unresolved in CI, one execution per leaf per tree, in one pod, with the harness, its bounds and its internal samples unchanged.

Run `20261214T053823Z-9828ae9e0bda-bc0d` ran on `build-arm-spot` in one pod attempt, on an `aarch64` Neoverse-V2 with 8 CPUs visible and a cgroup CPU limit of 2.
Its archive is `gs://theorem-build-io/out/legion/20261214T053823Z-9828ae9e0bda-bc0d/artifacts.tar.gz`, generation `1797227013100213`, SHA-256 `d8932fe4fce84b994e0444ab3c85ded07bea92bdd3689b2608c82a8cfcb56bb2`, copied here as `measured-artifacts.tar.gz`.
The base is `bd820770ac4475b2a67483b2efa509722a8e97ec` (tree `381573d7a3ecb10132d1936e653ce318dd7196ce`).
The head is `9828ae9e0bdac3e41ee31aaa328295352b876ea6` (tree `bd35191b9b46f9186006f6eb4bda3f1d9dd11c74`).
The commit `8443166b` that follows the head changes only the census, its seed test, module metadata and documents, so no file of these leaves differs.

| Order | Tree | Leaf | Harness verdict |
| --- | --- | --- | --- |
| 1 | base | `*~a…~*…/Parse` | grew 2.94 times, 108.73 ms at 13104 units to 319.22 ms at 26208 units, bound 2.5 |
| 2 | head | `*~a…~*…/Parse` | grew 3.05 times, 106.00 ms at 13104 units to 323.30 ms at 26208 units, bound 2.5 |
| 3 | base | `a table of \| cells/ParseRendering` | grew 2.62 times, 301.72 ms at 6544 units to 789.20 ms at 13088 units, bound 2.5 |
| 4 | head | `a table of \| cells/ParseRendering` | grew 2.59 times, 304.60 ms at 6544 units to 788.50 ms at 13088 units, bound 2.5 |

On this machine, the predecessor fails both leaves with the same check as the candidate, at the same doubling.
Every CPU time the harness reports for the head, including each failure line's remeasured smaller size, is within 2.5% of the base's; at the largest difference (106.00 ms against 108.73 ms) the head is the faster tree.
The failure is not new with the correction.
This record is not CI evidence, and it is not identical-runner evidence: CI leg 4 ran on a Neoverse-N2.
It is not a pass of either leaf.

`record.json` holds the identities and the four verdicts.
The archive holds each run's raw output, its JSON conversion, toolchain and binary hashes, and the hardware reads.

## The setup attempt before it

Run `20261214T052922Z-9828ae9e0bda-a6f1` stopped while it recorded the toolchain, before any build or leaf.
The image's Go root has no prebuilt `test2json`.
Its archive, SHA-256 `9939cac6e14627bc01b1fd045bd59d51042c990ab2a91d423be4c9cc92ee84d2`, and its client log are in `setup-attempt/`.
The collector now builds `cmd/test2json` with the pinned Go and hashes it; the leaves, the order and the bounds did not change.
That attempt measured nothing, so the run above is the first execution of each leaf on each tree.
