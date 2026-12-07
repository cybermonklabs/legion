# Notes for the envoy-go-race targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from envoy-go-race.
A value's own arithmetic stays beside the value.

[Source context for “The race lane: what it runs, why it is three jobs, and what is not in it” copied from ci.md](ci.md#the-race-lane-what-it-runs-why-it-is-three-jobs-and-what-is-not-in-it)

## The race lane: what it runs, why it is three jobs, and what is not in it

The packages left in envoy-go-race shared one runner until their sum, about 4,000 s
of package time over four slots, set that job's 20 minutes; they then ran in six legs, a runner
each, the listener's tests split over two of them and the Dispatch store's over two more. Their
targets now run in the arm64 shard entries, which the plan makes with `--shards-arm64 5`.
Running a heavy package apart also read its seconds as its own job's, and left the others'
numbers standing when one was red.

Delivery, the Dispatch store, the bus, the listener, the registry store, the session cache,
kvwatch, natscred, the NATS auth service, the sign-in code flow and the test NATS servers share
this runner. The
Dispatch store's tests take their databases from
`packages/envoy/internal/dispatch/store/store_test.go#testDatabaseURL` and delivery's from storetest.Open
(`packages/envoy/internal/dispatch/store/storetest/storetest.go#Open`), each of which reads
DISPATCH_TEST_DATABASE_URL and skips without it, and
`packages/envoy/cmd/listener/dispatch_resolution_test.go#migratedDispatchDatabase` gets its database through internal/testpg, so the
job carries the lane's Postgres service; the registry store itself is the NATS KV view, and
natscred's, the auth service's, the code flow's and the test NATS servers' tests open no store,
so they need none.

## envoy-go-race/store

### The race lane: what it runs, why it is three jobs, and what is not in it

`packages/envoy/internal/dispatch/store/search_text_test.go#TestSearchTextKeepsEveryLexeme` reads
a fixed corpus, testdata/search-corpus, which the store's test target names in its data.
A change to Markdown elsewhere in packages/envoy does not reach the store's tests through it.
