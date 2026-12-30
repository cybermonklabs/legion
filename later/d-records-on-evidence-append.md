## Claude first-half no-records control

The [`records-on` negative control, run 52566286199](https://github.com/cybermonklabs/legion/actions/runs/52566286199), failed for the intended reason on both Claude Code 2.1.311 and 2.1.358.
Its packed base is `ca10871684dcb8448c7228ff380c0e92161795f7`, tested driver commit `a80b5f8c8fb55e271040a0939a51e038d1f6a8cd` (single parent exactly that base), workflow `0f50682f47d283b2e4d7f569660f4cfd404a9662`.
Both `upgrade/return-and-back` first halves completed ordinary setup before the assertion `The base release kept host records for Claude Code` failed with actual nonempty record-file lists; stack exit was 0, `setupComplete: true`, `complete: false` and no schedule was omitted.
The tester ran `d-upgrade-boundary.py read-control` on these artifacts: exit 0, both expected failures qualified.
The same reader with the wrong rig parent exited 1 at its immutable-parent guard.

This qualifies only the local `return-and-back` first-half absence-of-host-records oracle with one session. Both messages had `named: false`; the separate own-file naming assertion was never reached.
It passes no D behavior or Verification check and does not control row counts, acknowledgements or legacy-file naming.
The separate main `reference` baseline qualified all eight first halves in run 52567952525 on the reviewed D runtime; `reference-source-binding.json` binds the exact source. It is not a negative control.
The redundant corrected records-on run 52568324349 was cancelled after the original artifacts proved the intended failure; it contributes no result.
