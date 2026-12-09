# The listener's test data

## recipient-counts-at-main.json

`TestRecipientCountsEqualMainsOverOneThousandPublishes` (`recipients_main_counts_test.go`) holds the listener's recipient counts to this file.
It holds the counts that main's `recipientCounts` answered for the test's 1,000 seeded publishes over the test's seeded records.
Each line is one publish: its topic, its sender, whether the send takes JetStream, and its two counts, `recipients` and `recipients_connected`.
A count that the listener left out is left out of the line too.

The file was written at main `e1406d7c2db599fec9c590e69fcacfdd88fc0b37`, with `recipients_main_counts_test.go` and `recipients_bench_test.go` copied into `packages/envoy/cmd/listener/`.
The test fills its stores with the fill in `recipients_bench_test.go` (`openFilledStores`), so it needs both files.
The command, from `packages/envoy`:

```sh
go test -count=1 -run '^TestRecipientCountsEqualMainsOverOneThousandPublishes$' ./cmd/listener/ -update
```
