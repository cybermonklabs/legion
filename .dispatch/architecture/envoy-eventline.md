---
title: Envoy event lines
parent: envoy
depends_on: [envoy]
paths: [packages/envoy/eventline, packages/envoy/docs/queries, packages/envoy/internal/linequery, .dispatch/architecture/envoy-eventline.md]
---

`eventline` writes one structured line to standard error for each measured event of the listener, Dispatch, the webhook intake receiver and the daemon: a delivery outcome, an acknowledgement on a service durable, a webhook, a deregistration, a session's start and end, a role send and a JetStream API error.

Each kind of line has one event name and a fixed set of keys, held by one Go type whose constructors build only the states its keys allow, and a test pins each set.

Every line carries the process's stamp: the program, the replica, the lifetime id and start that `Start` makes once in a process, and the next number of the one line sequence that every kind and every mark shares.

Every 60 seconds a mark line takes the next number and names the number issued before it, so a reader of the lines finds a lost line as a gap in one lifetime's sequence.

The listener's marks also carry the count of roles it holds, so its first mark waits until the listener registers that count.

Every line goes through the package's own JSON handler, in the form `internal/logging`'s `NewCloudHandler` writes, whatever handler the program writes its other logs with, and a test in `internal/logging` holds the two to the same output.

Before `Start`, and in a program that never calls it, every write does nothing.

The package imports no package of this module, since the daemon, a Go module of its own, imports it.

So it keeps its own copy of the subject family table, and a test in `internal/bus` holds that copy to the subjects the stream stores and to the constants that own their prefixes.

A JetStream API error is written through one helper, and only for an error code a server sent: a direct get's not-found, whose code nats.go makes itself, and a transport error write none.

`eventline/eventlinetest` installs a Log for a test and puts the previous one back when the test ends, so `eventline`'s own files import no `testing`.

The component also owns the measurement's DuckDB query files over these lines and the listener's census records (`docs/queries`), and `internal/linequery`, the test helper that runs each file with the pinned DuckDB over a test's kept lines; that helper imports test packages of `envoy`, hence its `depends_on`.
