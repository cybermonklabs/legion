# Brief: block mm-topology (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then your block `blocks/mm-topology.md`, `blocks/_global-constraints.md`, `blocks/_how-confirm.md`, `blocks/rows-header.md` and `blocks/rows-mm-topology.md`.

Goal: `envoy_fanout`'s mark key forms as rows of `topology.FanoutPersistedKinds()` (INFRA-8633's function in `packages/envoy/topology/fixed_infra-8633.go:261`), in a new file `packages/envoy/topology/fanout_marks_infra-9512.go` (`fanoutMarkPersistedKinds() []FanoutPersistedKind`), joined into `FanoutPersistedKinds()` by the smallest edit there; with `TestTheFanoutMarkRowsCountTheirTerms` (plain) and the new keys in INFRA-8633's `TestEveryPersistedFanoutKindHasACapacityTerm` (`fixed_infra-8633_live_test.go`, natslive), and the block's controls. Each row's `MaxBytes` comes from INFRA-9901's `native.…MaxBytes` constants (`listenerwire/native/marks_generated.go`) and each `Count`/`Counts` from INFRA-9901's functions in `topology/fixed_infra-9512.go` (`MarkRecordsMaxCount`, `MarkTombstonesMaxCount`, `EndKeysMaxCount`, …). INFRA-9901's architect notes that `FanoutMarkTermsBytes` holds no purge-marker term: the purge markers of the purged mark keys are counted by your rows, as the block says.

Writable paths: `packages/envoy/topology/fanout_marks_infra-9512.go` (new), `packages/envoy/topology/fanout_marks_infra-9512_test.go` (new, for `TestTheFanoutMarkRowsCountTheirTerms`), `packages/envoy/topology/fixed_infra-8633.go` (only the join into `FanoutPersistedKinds()`), `packages/envoy/topology/fixed_infra-8633_live_test.go` (only the built keys), and new `packages/envoy/internal/fanout/controls/mm-topology-*.patch` / the control names the block gives. Do not edit `fixed_infra-9512.go` or its tests (INFRA-9901's). Do not touch BUILD files (Gazelle runs after you).

Checks: the block's fast loop, with `-parallel 1 -count=1`; plus `go -C /legion/workspaces/cybermonklabs/legion/infra-9512/packages/envoy vet -tags natslive ./topology/` and `gofmt -l` on your files.

Report path: `/legion/scratch/tmp/impl9512/report-mm-topology.md`.
