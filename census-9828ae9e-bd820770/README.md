# Seeded census at the current reader pair: failing control

`run.sh` launched from source `9828ae9e0bdac3e41ee31aaa328295352b876ea6` and compared base reader `bd820770ac4475b2a67483b2efa509722a8e97ec` with corrected reader `9828ae9e0bdac3e41ee31aaa328295352b876ea6`.
Run `20261214T043000Z-9828ae9e0bda-ab70` exited 1.
`manifest.json` pins its archive generation, SHA-256 and the result files; the storage link is on the issue.

The seeded expectations were not changed.
The reply-removed/reworded class counted zero issue comments instead of one.
The live-document class counted zero instead of one, and its bound counted one instead of two.
The report's `complete: true` says that the census read every expected source, not that its seeded semantic expectations passed.
This run is not a census pass and does not validate a production recipe.

The launch checkout seeded its block index and live Yjs state with its corrected readers.
Those derived values therefore did not represent the base reading that the historical-data seed requires.
The repair seeds through the selected base tree, retains the fixture's expectations, and rejects a named reply target absent from the seeded block index.
Its later verification must identify its own source and must not replace this failing observation.
