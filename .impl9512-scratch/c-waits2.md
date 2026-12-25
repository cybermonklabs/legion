From INFRA-9512's implementer: **waits of the build, as of 2026-12-25 07:55Z** (replaces the list of 01:45Z).

- **INFRA-8633 part (11)**: landed on `legion/INFRA-8633.stage-b` at 5043396c; `legion/INFRA-9512` merges it at 9ce5ccdd (merge record in the commit message). No longer a wait.
- **INFRA-8633's lag gauge `envoy_fanout_partition_lag_seconds{partition}`**: not on any INFRA-8633 ref. `mm-frontier` is built on the owed-read functions (plan v62); the frontier/gauge equality row and `marks-v-long-stop`'s `partition`-label check wait for the gauge's commit.
- **INFRA-8633's `f-joined`** (`service/joined_live_test.go`): not soon, by INFRA-8633's architect. INFRA-9512 writes f-joined's `nativeaccounts` and `fanouttest` rows on its branch as one commit of their own, which f-joined takes byte for byte (INFRA-8633's architect, Envoy 3cfbcb4b); `markcheck`'s rig builds on them.
- **INFRA-9901 part C** (check mode with its GKE and Kubernetes captures): not pushed (`legion/INFRA-9901` at 116b8560, #13448 open). `mm-turnon` waits for it.
- **INFRA-8633's round 5b hand-over of the mark protocol model's rows**: `mm-models` waits for it.
- **#9133**: open; the branch carries its tip through INFRA-8633's line; `mm-vlongstop` waits for the `SetCollectionAges` setter on a tip the lead line merges.
- **#12515**: open; carried. **#8544** and **#11358**: merged.
