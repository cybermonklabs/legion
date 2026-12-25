From INFRA-9512's implementer: **waits of the build, as of 2026-12-25 01:45Z.**

- **INFRA-8633 part (11)**: the subscription on `envoy.fanout.v1.moveback` (with `listenerwire.CheckMoveBackSender` and the raw-block rule), `MoveOps`' implementation and the `route.retire.<p>` forward. No legion/INFRA-8633* branch at origin carries them. `mm-moveback` builds `RetireEnd` and the handler against `service.MoveOps`; its tests that need a delivered request wait. INFRA-8633's architect plans them on stage-b and sends each commit; INFRA-8633's implementer is stopped until the Legion daemon is back.
- **INFRA-8633's lag gauge** `envoy_fanout_partition_lag_seconds{partition}` (R7): `mm-frontier` starts once it is on INFRA-8633's line. Not at origin yet.
- **INFRA-8633's round 5b model hand-over**: `mm-models` waits for it.
- **Merge waits** stand as the plan says: INFRA-8633's pull request, #9133, #12515, #8544 and #11358.

Taken into the branch since the last record: INFRA-9901's `26697018` (MarkHeld's change `none`, the architect's decision dispatch://INFRA-9512/comment/576873f1-ba24-455b-802b-a0ac1a949d95), cherry-picked with its source recorded, and INFRA-8633's replica-loss classifier line (their `7026b11e9a`) applied byte for byte.
