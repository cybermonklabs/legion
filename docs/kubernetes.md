# Legion on Kubernetes

Operational runbooks are in [`docs/kubernetes/`](kubernetes/), and each new topic adds only its own page there.

Start with the [Agent Sandbox runtime](kubernetes/kubernetes-runtime-the-go-daemon-on-agent-sandbox.md) to run Legion on Kubernetes.
Each migration carries its rollback SQL in its own header; see [The ways back a rollback runs](kubernetes/the-ways-back-a-rollback-runs.md) for the order and [Rollback files](rollbacks/README.md) for instructions that do not belong in a migration header.

To move the pods of a running project, see [Releasing a project's pods](kubernetes/releasing-a-projects-pods.md) and [Moving a project's pods to another cluster](kubernetes/moving-a-projects-pods-to-another-cluster.md).
Before rolling back a daemon that has released a project, see [Rolling back below the project release](rollbacks/20261221094715_project_release.md).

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

The profiler listens only on `127.0.0.1`. By default, the kernel chooses its port after the daemon binds its API and worker listeners.
Set `profiler_port` to use a fixed port from 1 to 65535 that differs from `port` and `worker_stream_port`.
If the profiler cannot bind, the daemon logs an error and continues without it.

Find the port in the `profiler: listening` boot log or in the `profiler` field of the `legion daemon started` log.
Forward that port from the daemon pod. For example, use local port 13372 and replace `<profiler-port>` with the port from the log:

```sh
kubectl -n <namespace> port-forward pod/<daemon-pod> 13372:<profiler-port>
```

Open `http://127.0.0.1:13372/debug/pprof/`. Check the log again after a restart if the port is not fixed.
For example, run `go tool pprof http://127.0.0.1:13372/debug/pprof/heap` to inspect a heap profile.
