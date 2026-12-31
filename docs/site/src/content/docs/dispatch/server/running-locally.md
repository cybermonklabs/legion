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

`DISPATCH_PPROF_PORT=0` serves the Go profiler on a port the kernel chooses, which the server logs in `addr` (`127.0.0.1:<port>`) of its `dispatch: pprof listening` line: a test harness asks for that, since a port it picked and let go of is any program's to take before the server binds it.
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

## Tests

Use the tagged memory, multi-process and two-build suites for resident-memory, multi-process and two-build compatibility claims: `//packages/envoy/cmd/dispatch:dispatch_memory_test`, `dispatch_multiprocess_test`, `dispatch_twobuild_previous_test` and `dispatch_twobuild_same_test`; the ordinary server target does not run them.
`dispatch_memory_test` skips the memory tests that have targets of their own.
Each shard of `dispatch_test` reserves two CPUs of the machine that runs Bazel, since most of its tests run a built Dispatch beside the shard's PostgreSQL server.
The targets that take `dispatch_test`'s tags and give none of their own reserve the same: its shared parts, `dispatch_openapi_document_test` and the `dispatch_production_build_test` part of it, and the 16 shards of `dispatch_multiprocess_test`.
A target that lists its own tags reserves what they say.

