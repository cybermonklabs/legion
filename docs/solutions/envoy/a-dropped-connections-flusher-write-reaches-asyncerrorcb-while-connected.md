---
title: "A dropped connection's flusher write reaches AsyncErrorCB while the connection is still connected"
category: envoy
tags:
  - nats
  - nats-go
  - reconnect
  - logging
  - flaky-tests
date: 2026-12-14
status: active
module: packages/envoy
related_issues:
  - "INFRA-9096"
---

# A dropped connection's flusher write reaches AsyncErrorCB while the connection is still connected

Extends docs/solutions/envoy/a-reconnect-handshake-the-server-closes-reaches-only-asyncerrorcb-pr2446.md.

- In nats.go v1.55.0, the flusher goroutine writes what the client buffered. When the peer has
  closed or reset the connection, that write fails with `EPIPE` ("broken pipe") or `ECONNRESET`,
  and the flusher gives the error to `AsyncErrorCB` with no subscription. The read loop sees the
  same close and reports it as a disconnect. The two goroutines race.
- When the callback runs after the read loop has moved the connection to `RECONNECTING`, the
  handshake guard (`handshaking`, `handshakeReadFailed`, which takes any `*net.OpError`) logs it as
  a failed reconnect attempt at WARN. When it runs first, the connection is still `CONNECTED`, and
  the error was logged at ERROR. One drop logged an ERROR or a WARN by goroutine timing.
- Classify the write by what failed it: a `*net.OpError` with `Op == "write"` that wraps `EPIPE` or
  `ECONNRESET`, with no subscription, is a WARN. A write that failed otherwise, such as its
  deadline, stays an ERROR.
- To prove it, read the errors from writes to a real loopback socket whose peer reset it (the
  kernel answers `ECONNRESET`, then `EPIPE`), and send one through nats.go's own flusher with a
  custom dialer whose connection fails its writes while its reads go on, so the flusher reports
  before the read loop does. Check the client is still `CONNECTED` when the line is written.

## Evidence

- `TestListenerReconnectWithBindInFlightShutsDownAfterForwardingRoles` failed once in 192 `-race`
  runs at main `e8f2b35d` (32 processes on 2 CPUs) at its deliberate relay drop:
  `ERROR envoy nats async error name="envoy-listener …" error="broken pipe"`.
- The source read: nats.go v1.55.0 `nats.go:4255-4262` (the flusher pushes its write error to the
  async callback) and `:4263` (`ReconnectOnFlusherError`, false by default and unset in the bus,
  so the flusher itself does not reconnect).
- `TestAWriteThePeersCloseFailedIsAWarning` (`internal/bus/async_error_test.go`) fails without the
  classification: `the flusher's failed write was logged "ERROR broken pipe", want "WARN broken pipe"`.
