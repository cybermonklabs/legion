# Legion on Kubernetes

Operational runbooks are in [`docs/kubernetes/`](kubernetes/), and each new topic adds only its own page there.

Start with the [Agent Sandbox runtime](kubernetes/kubernetes-runtime-the-go-daemon-on-agent-sandbox.md) to run Legion on Kubernetes.
Each migration carries its rollback SQL in its own header; see [The ways back a rollback runs](kubernetes/the-ways-back-a-rollback-runs.md) for the order and [Rollback files](rollbacks/README.md) for instructions that do not belong in a migration header.

## The daemon's series and profiler

The daemon serves Prometheus metrics without credentials at `GET /metrics` on its API port.
Limit access to that port using the deployment's network controls.
The API request counter's `code` label is the HTTP status class; the duration and response size histograms use the route pattern, not the status class.
Database connection use and waits have a `class` label, such as `facts`, `outbox`, or `api`.
`legion_outbox_unreadable_rows` reports counts by `kind`. It groups kinds this build does not recognize under `unknown`.
Kubernetes requests keep `200`, `201`, `204`, `409`, `500` and `error`; GitHub requests keep `200`, `201`, `304`, `403`, `429` and `error`.
Other request codes use `other`.
The first four GitHub installation IDs observed in one daemon run keep their own labels; later IDs use `other`, and requests without an installation use `none`.
Metrics keep at most eight role names, including built-in and configured roles; the daemon logs each additional dropped name.
Rate gauges omit installations labelled `other`, while request counters still include them.

The profiler listens only on `127.0.0.1`, on `profiler_port` (the API `port` plus 2 by default).
An explicitly configured profiler port must be in the TCP port range and differ from the API and worker-stream ports.
If the default port is invalid or matches the worker-stream port, or the profiler cannot bind, the daemon logs one error and continues without the profiler.
To reach it on a daemon pod, forward the configured port, then open `http://127.0.0.1:13372/debug/pprof/`:

```sh
kubectl -n <namespace> port-forward pod/<daemon-pod> 13372:13372
```

Replace both port numbers with `profiler_port` if it is not 13372.
For example, run `go tool pprof http://127.0.0.1:13372/debug/pprof/heap` to inspect a heap profile.
