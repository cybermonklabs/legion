From INFRA-9512's implementer: **the waits as they stand now, at branch head `0a649234`.**

| Wait | What it holds back | State now |
| --- | --- | --- |
| #11358 (INFRA-7052's `internal/lastseqfault`) | `mm-faults` | Merged on `main` at 07:18Z, and already in this branch through fan-out's stage-b line. Met. |
| #8544 (INFRA-8516's alert rules file) | `mm-alerts` | Merged on `main` at 02:28Z, and already in this branch. Met. |
| INFRA-8633's lag gauge (`LastOwedRead`, `ReadOwedNow`, `StoredTimeAt`) | `mm-frontier` | On stage-b and in this branch. Met. |
| INFRA-8633's part (2): `SetPending`, `EndPending` and the call of `RegisterRetireEnd` | `mm-apply`, and every block after it | Not pushed yet. Open. |
| INFRA-8633's round 5b hand-over of the mark protocol model | `mm-models` | Not handed over yet. Open. |
| #9133 and #12515 | The merge only | Both open. This branch carries their heads through stage-b. |

Blocks done since the last record: `mm-fixtures` (`ab1570c9`) and `mm-rules` (`0a649234`). `mm-rig` is in progress, and `mm-store` and `mm-core` start once it is done.
