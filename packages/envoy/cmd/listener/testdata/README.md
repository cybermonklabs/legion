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

### The baseline's cost

`BenchmarkRecipientCountsOnBroadTopics` (`recipients_bench_test.go`) at the same baseline, with the benchmark file copied in, from `packages/envoy`:

```sh
go test -run '^$' -bench '^BenchmarkRecipientCountsOnBroadTopics$' -benchmem -count=5 ./cmd/listener/
```

It ran in a Kubernetes Job of 4 CPUs (request equal to limit) under gVisor, `Intel(R) Xeon(R) CPU @ 2.20GHz`.
Each line is one sub-benchmark's five `ns/op` readings and their median; every run made 230,8xx B/op in 3,154 allocations.

| Sub-benchmark | ns/op, five runs | Median |
| --- | --- | --- |
| `remembered=20000/machines=1` | 603326, 704161, 674111, 597205, 565289 | 603326 |
| `remembered=20000/machines=50` | 627453, 656737, 639008, 643178, 659882 | 643178 |
| `remembered=200000/machines=1` | 529424, 1058924, 959567, 813314, 714297 | 813314 |
| `remembered=200000/machines=50` | 765880, 886993, 723184, 945615, 801014 | 801014 |
