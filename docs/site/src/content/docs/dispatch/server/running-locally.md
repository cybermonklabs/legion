---
title: Running locally
---
## Running locally

Run `bun run dispatch:local` at the repository root.
It builds this server from the tree, runs it in cookie identity with the dev sign-in route, on a seeded database, and prints the URL that opens the dashboard signed in;
see [Running it on your machine](/legion/dispatch/running-dispatch/#running-it-on-your-machine).

The default listen address is `:8766`.
Set `DISPATCH_LISTEN_HOST` and `DISPATCH_PORT` to change it; `DISPATCH_LISTEN_HOST` may be an IPv6 literal with or without brackets (`::1` or `[::1]`).
A bad `DISPATCH_PORT` refuses the boot before anything connects, and an address the server cannot bind ends the process with exit status 1.

A test harness that holds the port instead hands the server a listening TCP socket it opened on port 0, so no other program can take the port the kernel chose before the server serves on it:
`DISPATCH_LISTEN_FD` is the descriptor number the server inherits it as.
The server then binds nothing.
It serves on that socket, and `DISPATCH_LISTEN_HOST` and `DISPATCH_PORT`, when set and not empty, must name the socket's address (`DISPATCH_PORT=0` never does).
A descriptor that is not a listening TCP socket, or a setting that names another address, refuses the boot, and nothing is bound in its place.
`DISPATCH_SERVER_URL` is not derived from the socket.
Either way the server logs `{"time":"…","severity":"INFO","message":"dispatch: listening","addr":"<host:port>","since_start_ms":<n>}` once it serves.
Use the milliseconds since the process started to time the [search coverage fill and recount](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/embedqueue/counts.go).

### Profiling

Set `DISPATCH_PPROF_PORT` to a port to serve the Go profiler (`net/http/pprof`) on `127.0.0.1:<port>`, on a mux of its own, apart from the server's routes.
It binds the loopback address only, so nothing outside the pod reaches it; unset or empty, nothing listens.
`0` serves it on a port the kernel chooses, which the server logs as `"message":"dispatch: pprof listening","addr":"127.0.0.1:<port>"`: a test harness asks for that, since a port it picked and let go of is any program's to take before the server binds it.
Any other value that is not a port 1-65535, or a port already taken, refuses startup naming the variable.
The profiler binds after the publisher's notification-stream start check but before database migrations and the rest of boot.
The listener closes at once when the process is told to stop, cutting off a profile in flight, so it never delays the shutdown (and the shutdown's own drain cannot be profiled).
A `gcp:Dispatch` deployment turns it on with the component's `pprofPort` input (`packages/envoy/infra/README.md`), which sets the variable on the `envoy-dispatch` container;
setting it by hand on the Deployment rolls the pods and is reverted by the next update.
To take a 30-second CPU profile of a pod:

```sh
kubectl port-forward <pod> <port>:<port>
go tool pprof -seconds 30 http://127.0.0.1:<port>/debug/pprof/profile
```

`/debug/pprof/` lists the other profiles (`heap`, `goroutine`, `allocs`, `threadcreate`, `trace`).
`mutex` and `block` are listed too but record nothing: Dispatch sets no mutex or block sampling rate.

The same port serves the process's `expvar` variables at `/debug/vars` (Go's `cmdline` and `memstats` among them), and `dispatch_rooms`, the document rooms' figures, computed afresh on each read with no database query (`docs.Service.RoomFigures`):

```sh
curl -s http://127.0.0.1:<port>/debug/vars | jq .dispatch_rooms
```

- `resident_rooms`: the rooms held in memory, which with the rooms sockets being admitted reserved are what `DISPATCH_MAX_LIVE_ROOMS` caps.

- `room_records`: the room records the document service keeps.

- `connections`: the browsers connected to rooms and the sockets being admitted to one, the count `DISPATCH_MAX_DOC_CONNECTIONS` caps.

- `pending_updates`: the browser updates the rooms' persistence has yet to take.

- `pending_update_bytes`: the bytes of the updates the rooms' queues hold.

- `durable_appends`: the updates whose append has not landed.

- `append_batches`: the append transactions of browser updates committed since the process started, an update stored alone included.

- `appended_updates`: the browser updates those transactions stored.

- `append_round_trips`: the round trips those transactions sent from the document's lock to its release, failed ones included.

- `batch_sizes`: how many committed batches stored how many updates, by bucket (`1`, `2`, `3-4`, … `129-256`).

- `pools.room_appends`, `pools.rooms`: each pool's connections held (`acquired`) and idle (`idle`), the acquires that found no idle connection (`empty_acquires`), and the time acquires waited in all (`acquire_duration_ns`); zeros for a pool not opened yet.

- `read_cache`: the cold reads' cache's weight in bytes (`bytes`), its entries (`entries`) and its budget (`budget`).

- `preloads`: the cold sockets' loaded states waiting for their room's load.

- `resident_bytes`: the encoded bytes the resident rooms took, each load and every update since: loaded state only.
  It leaves out the updates a room parks after it loaded, while they wait for an edit it has not received;
  parked rows already stored are part of the history a load decodes, so they count.
  ygo bounds those per room by `MaxPendingItems`, which Dispatch sets to `maxUpdateItems` (1<<20, defined in `internal/dispatch/docs/persistence.go` and set by `New` in `internal/dispatch/docs/service.go`):
  a count of parked items and, separately, of parked delete ranges, not bytes.

- `settlement_wakeups`: the wakes of the waits for a room's appends.

