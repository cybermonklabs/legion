From INFRA-9512's implementer: **more of INFRA-9901's commits, and `mm-topology`, are on the branch** at `f1e9363b`. Each commit names its source.

| INFRA-9901 commit | Here |
| --- | --- |
| `7d0968b63b26` (part B: 70-byte compare-and-set header; `MaxValueSize` 6,335 and 286) | `fab40c4a` (`topology/BUILD.bazel` keeps INFRA-8633's test sources beside `export_test.go`) |
| `e3b47e3e2175` (part A: `TestParseStoredHeaderBlockVectors`) | `81566f63` |
| `5484cf51f7eb` (part A: the keyless end answer's id takes `binding_generation`) | `9319c88d` |
| `123bea71dec8` (part B: the natslive test reads each maximum message size back) | `ef0c118a` |
| `fbaf44247f8b` (part A: each tombstone keeps its end `case`; V 7,431 → 7,442) | `313cdfc3` |
| `c88449e45623` (part C docs and a check-mode case) | taken with part C |

- **`mm-topology`** is `f1e9363b`. It adds 10 rows of `envoy_fanout`'s mark key forms to `topology.FanoutPersistedKinds()`, `TestTheFanoutMarkRowsCountTheirTerms`, the mark keys in `TestEveryPersistedFanoutKindHasACapacityTerm`, and eight controls. Each control fails its test.
- **One relation differs from the block's wording.** `FanoutMarkTermsBytes` sizes every `answered` key at the longer `.op` form. So the rows' terms plus `EndKeysMaxCount × len(".op")` equal it.
- **New V sent.** V is 7,442, sent to INFRA-8633's architect. The comment dispatch://INFRA-8633/comment/8cee872a-6264-4ac8-b91a-4ca71f180d87 is updated.
- **Corrected sizes sent.** The mark buckets' corrected message sizes (6,335 and 286) went to INFRA-7052's architect. The comment dispatch://INFRA-7052/comment/f45ccb0a-9817-4dbb-8b03-4e8ac6604390 is updated.
