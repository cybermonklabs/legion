# The listener's test data

## recipient-counts-at-main.json

`TestRecipientCountsEqualMainsOverOneThousandPublishes` (`recipients_main_counts_test.go`) holds the listener's recipient counts to this file.
It holds the counts that main's `recipientCounts` answered for the test's 1,000 seeded publishes over the test's seeded records.
Each line is one publish: its topic, its sender, whether the send takes JetStream, and its two counts, `recipients` and `recipients_connected`.
A count that the listener left out is left out of the line too.

The baseline is main at `6ca92815b54f911aedaa2c14521377f41a752a48`.
The file was written there, with `recipients_main_counts_test.go` and `recipients_bench_test.go` copied into `packages/envoy/cmd/listener/`.
The test fills its stores with the fill in `recipients_bench_test.go` (`openFilledStores`), so it needs both files.
The command, from `packages/envoy`:

```sh
go test -count=1 -run '^TestRecipientCountsEqualMainsOverOneThousandPublishes$' ./cmd/listener/ -update
```

Two runs of that command at the baseline wrote byte-identical files, and so did a run at main `e1406d7c2db599fec9c590e69fcacfdd88fc0b37`.
Run that command only at the baseline, since the file holds main's counts: at a later tree it writes that tree's counts.
The command names its test with `-run` because the package's one `-update` flag, which `recipients_main_counts_test.go` declares, also has `TestTheProjectWakeFixtureIsTheListenersEnvelope` write `packages/contracts/fixtures/legion-wake-envelopes.json`, which `packages/contracts/fixtures/legion-wake-envelopes.README.md` describes.

### The baseline's cost

`BenchmarkRecipientCountsOnBroadTopics` (`recipients_bench_test.go`) at the same baseline, with the benchmark file copied in, from `packages/envoy`:

```sh
go test -run '^$' -bench '^BenchmarkRecipientCountsOnBroadTopics$' -benchmem -count=5 ./cmd/listener/
```

It ran in a Kubernetes Job of 4 CPUs (request equal to limit) under gVisor, `AMD EPYC 7B12`, with the benchmark file as this tree holds it, which collects the fill's garbage before it times the counts.
Each line is one sub-benchmark's five `ns/op` readings and their median; every run made 230,8xx B/op in 3,154 allocations.

| Sub-benchmark | ns/op, five runs | Median |
| --- | --- | --- |
| `remembered=20000/machines=1` | 407925, 411342, 423306, 430764, 411405 | 411405 |
| `remembered=20000/machines=50` | 435158, 479906, 458036, 448701, 433282 | 448701 |
| `remembered=200000/machines=1` | 616590, 613157, 649400, 455876, 423349 | 613157 |
| `remembered=200000/machines=50` | 537339, 641652, 630326, 648861, 704175 | 641652 |

### The changed count and the baseline in one run

The same command measured the baseline above and the changed count at `898614bd8cfe0747cb69c25794704fcb52bf98ae` in one Kubernetes Job.
Both ran on Linux/amd64, `AMD EPYC 7B12`; the sub-benchmarks' suffix was `-4`.
The baseline used the changed tree's benchmark file.
Each row gives all five `ns/op` readings and their median:

| Run | Sub-benchmark | ns/op, five runs | Median |
| --- | --- | --- | --- |
| Baseline | `remembered=20000/machines=1` | 421342, 430058, 466681, 420111, 461381 | 430058 |
| Baseline | `remembered=20000/machines=50` | 427661, 466685, 452336, 473461, 494237 | 466685 |
| Baseline | `remembered=200000/machines=1` | 506001, 390314, 401710, 374196, 399520 | 399520 |
| Baseline | `remembered=200000/machines=50` | 462796, 401903, 419514, 405692, 445446 | 419514 |
| Changed count | `remembered=20000/machines=1` | 132888, 138078, 145568, 130083, 162506 | 138078 |
| Changed count | `remembered=20000/machines=50` | 128431, 154209, 138555, 139913, 132974 | 138555 |
| Changed count | `remembered=200000/machines=1` | 175882, 118076, 115548, 122015, 122331 | 122015 |
| Changed count | `remembered=200000/machines=50` | 148023, 125262, 128163, 115544, 125777 | 125777 |

The ratios below divide medians.
The changed count's four ratios are at most 1.25.
The baseline is a reading, not a pass condition.
The same Job measured each control from a separate copy of the changed tree:

| Run | 200000 / 20000, 1 machine | 200000 / 20000, 50 machines | 50 / 1 machines, 20000 sessions | 50 / 1 machines, 200000 sessions |
| --- | --- | --- | --- | --- |
| Baseline | 0.929 | 0.899 | 1.085 | 1.050 |
| Changed count | 0.884 | 0.908 | 1.003 | 1.031 |
| Walk every known-session record | 21.099 | 14.242 | 1.079 | 0.728 |
| Walk each machine's tree | 0.894 | 0.951 | 1.204 | 1.281 |

The whole-known-copy control grows by more than 5 at both machine counts.
The per-machine-tree control exceeds 1.25 at 200000 sessions, though not at 20000.
Each therefore fails the bound it is meant to test.
The baseline fixture rewritten in that Job equals the committed fixture byte for byte; changing one committed count makes the comparison fail.
