## Codex `dec5ec71`: completed first-head runs, no carry to repaired D

[Plain run 52489874714](https://github.com/cybermonklabs/legion/actions/runs/52489874714) contains 46 selected schedules: 38 observed `PASS` outputs, four correctly refused for a missing proof adapter, one runtime failure at the unload boundary, and three expiry setups that never reached a host. This is a finite count of the captured outputs, not a pass-rate estimate.

- Four fixture prerequisites: `handled/shared-server`, `custom-endpoint`, `pod-thread-archived`, `pod-thread-unreadable` require the proof adapter and move to the held matrix on repaired D.
- `handled/pod-thread-unloaded-queued-shared` timed out after 120 seconds waiting for Codex to unload the older thread. Its loop had sent 395 real queue calls. The fixture uses the pinned Codex logs database's shutdown entry and `thread_unload_delay_secs=5`; no logs-database capture survives, so whether this is a host defect or observation mismatch is unknown. The implementer's fixture author is reading the pin; no rerun at this head.
- Expiry used a wrong named-listener/prebuilt setup, then the separate corrected-subset run found missing `calloutd`. Both setups are unqualified, not plugin failures or passes. The launcher now builds the exact seven binaries, including `calloutd`, and the named source supplies both listener and Legion. No repeat at old D is started.

[Negative-control run 52490447544](https://github.com/cybermonklabs/legion/actions/runs/52490447544) contains 29 matching complete report/result/verdict sets: 22 intended property rejections, two wrongly green controls, five setup-unqualified. Raw verdicts are 25 failures, two refusals and two passes; raw failures alone are not qualification.

- Wrongly green: `interrupted-stays` / `pod-new-thread-interrupted` and `not-asked-outside-interrupted` / `new-thread-interrupted`. The first permits the alternative unloaded/gone route while waiting; the second tests different-session isolation, not a repeated input already owned within the same session. Neither proves its removed property. Repair the fixtures or pair a real distinguishing case, not the assertion.
- Setup-unqualified rows 7, 13, 14: matching proof events omit `sender` and `wordsDigest`, so the unchanged exact identity matcher cannot reach the boundary. Preserve those fields in the proof projection; do not weaken matching.
- Setup-unqualified rows 19, 20: archive/unreadable mutations were not composed with the proof adapter. Compose it on repaired D.
- Two older control pairings, rows 30 and 31, were excluded before execution because their scenarios save completion before the supposed recovery. Their two positive scenarios remain selected.

Per-row classifications, exact errors, immutable mutant commits and evidence digests are in `later/d-controls-live.json` and `later/d-controls-live.md` on the preserved tester-files branch. None is a carry to repaired D. The next D gets the complete closed list again, plus the reviewer/architect's newly identified causal cases and the unchanged MAIN Claude compatibility suites.
