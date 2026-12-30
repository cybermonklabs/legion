# C first-head runs

Product `a284c746e1291d489bf8e5fdcd6be17253790366`, tree `cb3e2ca4270e25e962755ae9967336e0239e1241`.
Driver `2db90ff56c5c887a3846e0de8e73a95dc6b73960`; held product `79f4b32c611801805b4b56e441d1d2467eb83dd4` used proof patch SHA-256 `ff79f48612807aa176edc6d8faaa63560c76bc3e24337070c319aab4b931fd1f`.
All three launched lists ended; no additional list starts on this product.

| List | Real-host run | Observed schedule results |
| --- | --- | --- |
| File/plain | [52517042835](https://github.com/cybermonklabs/legion/actions/runs/52517042835) | 36 pass, 7 fail, 43 total |
| SQL/plain | [52517701110](https://github.com/cybermonklabs/legion/actions/runs/52517701110) | 37 pass, 13 fail, 50 total |
| File/held | [52518113771](https://github.com/cybermonklabs/legion/actions/runs/52518113771) | 9 pass, 4 fail, 13 total |
| SQL/held | Not launched | No result |

The raw per-schedule outcomes are in `c-a284-results.json`, extracted from the downloaded `report.json` files.
Those reports are under `/legion/scratch/tmp/tester/ev-c-a284c746-{file-plain,sql-plain,file-held}`.
The numbers above report schedule outcomes, not passed Verification checks or controls.

## Product failure

`handled/late-while-dispatch-is-away` failed in both stores: a late command that Dispatch never accepted got a `refused`, `shown:false` completion and no card.
Neither command ran; Dispatch's outcome was `not_known`, with one false reply that the session closed.
The ordinary late message in that outage became one card.
[The finding](dispatch://INFRA-8612/comment/c1f3cf96-7f26-4c5a-af66-0ab6801b16ce) records both message ids and the actual evidence.
[The architect's decision](dispatch://INFRA-8612/comment/2210f96f-e3f3-45c2-b19b-f1e616669419) puts it in C's repair: an attempt alone is no acceptance; once Dispatch answers, ask again and use its answer.
The late `/compact`, 503, silence and replay assertions were not reached.
No old-head rerun confirmed this finding.

## Invalid fixture results

| Failing schedules | Stores | Cause established by source and captured evidence | Required new evidence |
| --- | --- | --- | --- |
| `handled/record-before-answer`, `handled/message-kinds`, `outage/after-exposure`, `stop/stop-not-known-retry` | File/held | Wrong hand-over/completion hold or proof-boundary identity. DueProofs repair 2 corrects these. | Corrected held driver on repaired product |
| `follows/role-moved`, `role-released`, `role-claim-refused` | File and SQL | Waits for an ended role's topic to leave registration, although owed mail still drains. | Corrected role-end oracle |
| `handled/burst-admission` | File and SQL | Waits for `findRow` proof events on the plain product; all 16 real hand-overs were saved. | Held product, explicit capability guard |
| `expiry/two-losses-quiet-control`, `expiry/reconnect-losses` | File and SQL | No handled message separates the two named losses. Listener `2241f3a0` intentionally latches its notice until the next take or recorded stop; rapid SIGKILL is not a recorded stop. | Handle a real message between losses; keep quiet-session assertions |
| `handled/over-20000-records`, `upgrade/legacy-takeover` | SQL | Equal-byte-length in-place journal rewrite used for length-changing transforms. The retention load was not inserted. | SQL-capable transactional stopped-journal rewrite |
| `outage/database-answers-again` | SQL | Incorrectly demands `progress` for a person's still-pending first handling. Two ordinary session messages did send `progress`; the person's frame was retained and resent without acknowledgement, as the protocol requires. | Keep ordinary progress checks; prove pending Send retained/unshown, then recovery after release |
| `outage/killed-in-the-save`, `handled/corrected-words`, `handled/retry-killed-at-the-row` | SQL | None of the attempted kills reached the requested boundary. No target behavior result. | Reliable real SQL cut at that boundary |

The expiry and SQL classifications were independently source-read by `ClassifyCExpiryReds` and `ClassifyCSQLReds`; neither ran the schedules again.
`expiry/unread-losses` passed in both stores; the revised no-restart hold oracle still needs its own new run.
Recovery after the SQL stall was not proved: its bad progress assertion ended the run before release assertions.

## New-head obligations

C also needs [the architect's four repairs](dispatch://INFRA-8612/comment/2d69c414-1703-437a-91c8-ffa772fadd0b) and [review 6544791907's findings](https://github.com/cybermonklabs/legion/pull/16358#pullrequestreview-6544791907).
Compare the immutable repair diff with each qualifying earlier result, then have an independent reader assess the explicit per-check run/carry list.
A fixture-invalid result cannot carry.

Separate required evidence: fork/file and SQL with copied-record control; independent-container old-Pi lease fence and control; actual kind pods; measured receipt workload/file and SQL on the private heavy runner; candidate-matched real-host controls; child-save and ended-child recovery; command deadline edges; source takeover regressions; Stop during the person's own returned-card picture.
No source review, fixture preparation or type check passes a runtime requirement.

Prepared receipt fixtures `1b2b2e6d253b51e9a1aca9b3ef062afbb21c8b7a` must not launch: their proof patch serializes confirmations.
Build the repaired head's own proof patch and use a new suffix.
DueProofs repair 2 and the tester overlay must be composed without restoring frozen copies of the repaired answer, gate, Retry, role-end, unread-loss or proof-save code.
