# Bucket-call latency across a NATS restart, with and without the bus's watch of connection lives

A measurement, kept for its record; nothing here is built into the package or its tests (`go` and Gazelle skip `testdata`).
It was run at cybermonklabs/legion#9755's head `11c51a1f` on 2026-12-16.

## What it measures

One bus client, connected as the listener connects (`ConnectOwningStream`, production reconnect settings), against a real nats-server run in process by `testnats.Start`, with a file-storage bucket.
32 workers loop over three bucket calls (`ReadStreamState`, `GetLatest`, `Put`); a call that fails is sent again once the client reads its connection back, as a caller does after `Reconnected`.
Each trial stops the server and starts it again on its store and port after the outage (1 s or 5 s).

- Lives on: the code as it is.
- Lives off: `reconnecting.go.patch` makes `watchedBy` make every call with no watch, so a bucket call waits for its own bound: the deployed 10 s, or a bound set with `WithRequestWait` and `WithBucketReadTimeout` (`MEASURE_DEADLINE`).
- Without a restart (`MEASURE_OUTAGE=0`): the healthy latency, and how many calls a short bound would send twice.

The cleanest number is "in flight at the drop, answered after the reconnect: time past the reconnect", which leaves out when nats.go's reconnect attempt lands.

## Files

- `measure_reconnect_test.go`: the harness, a test of package `bus` given through `go test -overlay`.
- `reconnecting.go.patch`: the lives-off switch, applied to a copy of `../../reconnecting.go`.
- `run.sh`: builds the overlay and runs the whole matrix; `CPUS` sets the CPUs it pins to.
- `results-1.txt`: the first matrix (restart variants and the runs without a restart).
- `results-2.txt`: the restart variants again, with the time past the reconnect.

## Result

| Variant | 1 s outage, past the reconnect p50 / p99 | 5 s outage |
| --- | --- | --- |
| Lives on, 10 s bounds | 2 ms / 10 ms | 3 ms / 5 ms |
| Lives off, 10 s bounds | 8.954 s / 8.974 s | 4.813 s / 4.815 s |
| Lives off, 2 s bounds | 6 ms / 936 ms | 4 ms / 28 ms |
| Lives off, 1 s bounds | 3 ms / 8 ms | 2 ms / 3 ms |

Without a restart, calls took p50 1 ms and p99 7 to 12 ms; a 250 ms bound sent none of 745,542 calls twice, a 100 ms bound 95 of 512,584.
The lives layer stays: at the deployed bounds it saves about 9 s (1 s outage) or 5 s (5 s outage) per call in flight at a restart, a 1 s bound on every bus call would abandon and resend healthy slow replies, and the layer also decides whether a publish, pull, room request or forward crossed a reconnect.
