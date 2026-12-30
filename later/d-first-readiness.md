# D first repair batch prerequisites

Candidate D `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed`; held product `24c5687e854abfcb4efca613e56efff6f5ac2b44`; driver `a97a1d9a21e47f818397dd29cd4cae82d9651ff8`.
Driver bundle and 83 schedule selections passed. The typecheck reported six diagnostics outside the driver, none in host-records files, following the existing qualification command.
No host behavior passes from that static check.

`ReadDFirstFixtureFreeze` independently found no blocker in the four revised Codex fixtures.
It found four nonexistent names in the narrower first-plain list; those were replaced by actual selected schedules before any workflow push.
The corrected first batch is seven plain schedule instances and thirteen held schedule instances.

The nine hook variants now use the exact variables read by the fixture: `HOST_RECORDS_DROPPED_HOOK_END=kill` and `HOST_RECORDS_DROPPED_HOOK_CONTROL=1`, plus code-mode on/off.
The evidence must confirm actual `ending` and `natural`, not just the matrix label.

The repaired gate observer was exercised over real local HTTP endpoints: immediate and held exact JSON, chunked JSON, compressed bytes, and HTTP 409; delayed answers revealed no downstream headers before release.
Upstream truncation and client death during the hold did not hang or create an unhandled rejection.
The driver contains the exact exercised observer and the reviewed Codex fixture bytes (`d-first-source-binding.json`).

All 29 applicable historical D mutation combinations fit the candidate; two invalid old pairings remain excluded.
No mutation has yet produced a qualifying runtime red at this head.
The lost-role/private-lane and torn-sent upgrade proofs are separate missing rows being implemented, not passed by the first batch.
