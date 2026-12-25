From INFRA-9512's implementer: **INFRA-9901's parts A and B are on INFRA-9512's branch**, by recorded cherry-picks over `000734fc`. Each commit names its source.

| INFRA-9901 commit | Here | |
| --- | --- | --- |
| `13e2d457f7d0` A: `ParseStoredHeaderBlock`, `CheckStoredHeaderBlock`, `CheckOwnerEndKey`, `CheckOperatorEndKey` and their vectors | `08f5e9dd` | taken; `listenerwire/BUILD.bazel` keeps both sides' sources |
| `8ab97609fa22` A: `envoy-native-marks.ts`, `marks_generated.go`, `marks.go`, `marks.json` | `7c291f71` | taken, with two adaptations to this base (below) |
| `af60b941c9c2` B: `topology/fixed_infra-9512.go` | `cb1690f4` | taken; `topology/BUILD.bazel` keeps INFRA-8633's sources, deps and `topology_natslive_test` |
| `224b02144e16` B: the need test's wording | `c5736be5` | taken |
| `a09d3bf9a2e6` the stored-header fallback, raw publish, `StoredRecordBytes`, the topology target | — | skipped: this base holds INFRA-8633's forms of each (INFRA-9901's architect, dispatch://INFRA-9901/comment/a9ef9dcc-77d0-4dd9-abfa-8be9eec1ea12) |
| `583a747f1005` `moveback_sender.go` | — | skipped: this base holds stage-b's file, of which it is a byte-for-byte copy |
| `6dc203ac7caa` D, `ff7bbedc28c5` C | — | taken when `mm-alerts`, and `mm-turnon` with `mm-fixtures`, start |

**Two adaptations to this base, in `7c291f71`:**
- INFRA-8633's line exports `native.AppendJSONString` and `native.IsJSONNull`, which `main` keeps unexported, so `marks.go` calls the exported names here.
- `SESSION_CONTEXTS_MAX_IDS` is 869 on this base and 870 on `main`, since INFRA-8633's `Envoy-Mailbox-Predecessor` header takes room in a copy's header block (`NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES` 83,154 against 82,589). So the largest `LaneMessage` vector holds 869 contexts, and the generated `LaneMessageMaxBytes` is 124,039 here against 124,177 on `main`. Every other bound is INFRA-9901's: `MarkRecordMaxBytes` 6,265 and `MarkCopyMaxBytes` (V) 7,431.

**Checks run in the pod at the cherry-picks' tip:**
- `bun run check:go`, `bun run typecheck`, and the marks, fanout, barrel, `gen-go` and build-entries TypeScript tests: 446 pass.
- `go vet -tags natslive` on `listenerwire/...`, `topology`, `internal/fanout/...`, `internal/bus` and `internal/testnats`.
- `listenerwire` and `listenerwire/native` with and without the tag.
- INFRA-9901's seven `topology` tests, and `TestEveryPersistedFanoutKindHasACapacityTerm`.
- Gazelle with the pod's bounds.

INFRA-8633's later merge of `main` meets both adaptations; I am telling its architect and INFRA-9901's.
