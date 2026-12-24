---
title: Running locally
---
## Running locally

Run `bun run dispatch:local` at the repository root.
It builds this server from the tree, runs it in cookie identity with the dev sign-in route, on a seeded database, and prints the URL that opens the dashboard signed in;
see [Running it on your machine](/legion/dispatch/running-dispatch/#running-it-on-your-machine).

A test harness that holds the port instead hands the server a listening TCP socket it opened on port 0, so no other program can take the port the kernel chose before the server serves on it:
`DISPATCH_LISTEN_FD` is the descriptor number the server inherits it as.

### Profiling

`DISPATCH_PPROF_PORT=0` serves the Go profiler on a port the kernel chooses, which the server logs as `msg="dispatch: pprof listening" addr=127.0.0.1:<port>`: a test harness asks for that, since a port it picked and let go of is any program's to take before the server binds it.
A `gcp:Dispatch` deployment turns the profiler on with the component's `pprofPort` input (`packages/envoy/infra/README.md`), which sets the variable on the `envoy-dispatch` container;
setting or unsetting the input replaces the app's pods, as any change to its pod template does.
To take a 30-second CPU profile of a pod:

```sh
kubectl port-forward <pod> <port>:<port>
go tool pprof -seconds 30 http://127.0.0.1:<port>/debug/pprof/profile
```

`/debug/pprof/` lists the other profiles (`heap`, `goroutine`, `allocs`, `threadcreate`, `trace`).
`mutex` and `block` are listed too but record nothing: Dispatch sets no mutex or block sampling rate.

The same port serves the process's `expvar` variables at `/debug/vars`, and `dispatch_rooms`, the document rooms' figures, computed afresh on each read with no database query:

```sh
curl -s http://127.0.0.1:<port>/debug/vars | jq .dispatch_rooms
```

ygo bounds the updates a room parks, while they wait for an edit it has not received, by `MaxPendingItems`, which Dispatch sets to `maxUpdateItems` (1<<20, defined in `internal/dispatch/docs/persistence.go` and set by `New` in `internal/dispatch/docs/service.go`):
a count of parked items and, separately, of parked delete ranges, not bytes.

