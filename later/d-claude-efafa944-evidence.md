# Claude Code evidence at D efafa944

Product: `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed`.
These are observed schedule and package-test results, not Verification check passes or a verdict on D.

## Real packed-host first halves

[Run 52558899325](https://github.com/cybermonklabs/legion/actions/runs/52558899325), workflow `03c12f9c226ede803a4933b5070cdf60c112cd3f`, tested commit `af6dbb6ff97c208f53bac557a52de7106fc41d63`, driver `a97a1d9a21e47f818397dd29cd4cae82d9651ff8`, executed the first halves of `upgrade/legacy-takeover`, `upgrade/return-and-back`, `upgrade/cut-command`, and `upgrade/pasted-card` on Claude Code 2.1.311 and 2.1.358.

All eight `first-half.json` files have `complete: true`, `setupComplete: true`, `endsHere: true`, and `base` equal to the product above.
Each session reports `recordFiles: []`; the captured `*-records.jsonl` files are empty.
The evidence records one counted row per expected message (the plugin's prompt quoting unread notes is excluded), `done` without `nak`, and the real legacy file naming each message.
`pasted-card` includes both writer and reader sessions.
The first-half helper asserts these facts before writing `complete: true` (`host-records-upgrade-boundary.ts:169-190`).

Raw evidence: `/legion/scratch/tmp/tester/later/ev-d-boundary-efafa944`.
No upgrade to E is claimed.
The `records-on` negative control qualified on both versions for local `return-and-back` with one session (run 52566286199; `d-records-on-evidence-append.md`). The separate main `reference` baseline qualified all eight first halves in run 52567952525 on the reviewed D runtime; source binding is in `reference-source-binding.json`. The row, `done` and own-file naming rules have no negative control here.
These first halves prove no restart/redelivery recovery, kill between take and record, person's command execution, follow recovery or side-question handling.
`d-first-half-source-binding.json` records that tested commit's sole parent is D, product packages are unchanged, and all copied `host-records` files match the driver; unused standalone auxiliary files are absent because `sched.sh` copies only `host-records` paths.

## Eleven unchanged main suites

[Run 52562391000](https://github.com/cybermonklabs/legion/actions/runs/52562391000), workflow `a872e43b8f5a6c8eeb195233807facbe855f2c88`, ran the eleven unchanged main suites from `0d96bd3e0125782a022e0cae9ad1ede678e35a84` against the product above.
`result.log`: 112 pass, 0 fail, 316 expect calls; 112 tests across 11 files, 12.92 seconds on the GitHub runner.
The manifest binds product tree `9cafdc72cc5e3aa8cb29b0bcfd6a28e7b49f1888`; product source and production daemon-contract fixtures remain the product's bytes.
This package-test result is compatibility evidence, not real-host evidence.

Raw evidence: `/legion/scratch/tmp/tester/later/ev-d-claude-compat-fixed/tester-main-claude-compatibility`.

The earlier run 52559196522 failed with 0 pass, 11 fail and 11 errors because the tester's preparer removed production `packages/contracts/fixtures/daemon-api/` together with a test fixture.
Under `packages/contracts/fixtures/` the preparer now replaces only `envelope-without-role.json`; the separate test-directory overlays remain, and production contract data stays intact.
That earlier run is not a product failure.

## Carry decision still required

The architect's recorded order, dispatch://INFRA-8612/comment/67c06297-3bb1-4e34-94a8-91050379d5a5, permits these Claude observations to carry only after the final D diff is checked for effects on Claude's running code, including shared files.
No carry to the repaired D head is recorded yet.
