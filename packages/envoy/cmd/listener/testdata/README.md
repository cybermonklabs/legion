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
