---
title: Running locally
---
## Running locally

Run `bun run dispatch:local` at the repository root.
This command empties and reseeds `dispatch_local`, or, where `DATABASE_URL` names a loopback address or a Unix socket, the database behind it, even a remote one through a tunnel.
To keep your data between runs, use [Running it on your machine](/legion/dispatch/running-dispatch/#running-it-on-your-machine).

A test harness that holds the port instead hands the server a listening TCP socket it opened on port 0, so no other program can take the port the kernel chose before the server serves on it:
`DISPATCH_LISTEN_FD` is the descriptor number the server inherits it as.

### Profiling

`DISPATCH_PPROF_PORT=0` serves the Go profiler on a port the kernel chooses, which the server logs as `msg="dispatch: pprof listening" addr=127.0.0.1:<port>`: a test harness asks for that, since a port it picked and let go of is any program's to take before the server binds it.
For a `gcp:Dispatch` deployment, set the component's `pprofPort` input in [`gcp-dispatch-inputs.md`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/gcp-dispatch-inputs.md).
Changing this input replaces the app's pods.
To take a 30-second CPU profile of a pod:

```sh
kubectl port-forward <pod> <port>:<port> &
# once it prints "Forwarding from":
go tool pprof -seconds 30 http://127.0.0.1:<port>/debug/pprof/profile
```

Stopping the process cuts off a profile in flight, so the shutdown drain cannot be profiled.
Dispatch enables neither mutex nor block sampling, so those profiles record nothing.

Read the document-room figures through the same forwarded port:

```sh
curl -s http://127.0.0.1:<port>/debug/vars | jq .dispatch_rooms
```

Do not use `resident_bytes` as a measure of all room memory: it counts encoded state, not the Go heap, and excludes updates parked after a room loads while they wait for missing edits.
For a room loaded from stored history, that estimate already includes updates parked in the decoded history; it leaves out the parts of that history that the load holds back (`guardedCuts`) and the updates parked after the room loaded.
ygo bounds those per room by `MaxPendingItems`, a count of items and, separately, of delete ranges, not bytes.

`charged_bytes` is the heap the process counts its open documents to take, with those that pages it is admitting are about to load, and `limit_bytes` is the limit on it: a quarter of the process's memory limit, or 1 GiB where it has none.
No setting changes that limit.
`refused_pages` counts the document sockets closed with 4503 `DOC_BUSY`, for that limit or for the cap on connections, and `limit_closes` the unused documents closed to stay within the limit.

## Tests

Use the tagged memory, multi-process and two-build suites for resident-memory, multi-process and two-build compatibility claims; the ordinary server target does not run them.
[Testing Dispatch across builds](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/compatibility-testing.md) gives the commands; `dispatch_memory_test` skips the memory tests that have targets of their own.
Pin the first-rollout build by commit rather than its lightweight tag, which can move.

