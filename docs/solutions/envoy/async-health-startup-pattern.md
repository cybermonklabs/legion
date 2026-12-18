---
title: "Go async health startup: bind HTTP before slow dependencies"
category: envoy
tags:
  - go
  - health-check
  - startup
  - atomic-pointer
  - readiness-gate
  - nats
  - pulumi
  - net-listen
  - servemux
  - gitignore
date: 2026-04-05
status: active
module: envoy
related_issues:
  - "#235"
  - "#1269"
symptoms:
  - "Pulumi deploy timeout waiting for health check"
  - "health endpoint unreachable during NATS connection"
  - "503 from /healthz during startup"
  - "container appears down while connecting to NATS"
  - "new test files in cmd/listener/ not tracked by git"
  - "/v1 answers 503 \"service starting\" right after /healthz returned 200"
---

# Go Async Health Startup: Bind HTTP Before Slow Dependencies

When a Go service depends on slow external resources (NATS, databases, remote APIs), the
health check endpoint must be reachable before those dependencies initialize. Otherwise
orchestrators (Pulumi, Kubernetes) time out and kill the container.

## The Pattern: 7-Phase Startup

```
1. config.Load()           — synchronous, fast
2. net.Listen("tcp", addr) — bind port in main goroutine (deterministic)
3. Build HTTP mux           — /healthz and /livez always available, /v1/* and webhooks each behind a gate
4. go server.Serve(ln)      — HTTP live immediately: /healthz 503 {"status":"starting"}, /livez 204
5. Slow init in main()      — NATS connect, the spent-proof bucket, the durable check, the delivery
                              lease's bucket, the CI store (GitHub route only), the webhook gate
                              opens, then the other stores open and their caches warm (30 s each,
                              fail open); each step NATS refuses or does not answer is tried again
6. role lane, v1Gate.open,  — the role lane subscribes (none on an edge listener), the /v1 gate
   receiver.Start,             opens onto the stores, the lease and the receive loop start (the
   deps.Store                  lease holder receives the durable, every other pod stands by), then
                               the atomic publish lets /healthz answer 200
7. log.Fatal(<-fatal)        — block on HTTP server error channel
```

**Why `net.Listen` + `server.Serve(ln)` instead of `ListenAndServe`**: `ListenAndServe`
binds and accepts atomically — you cannot separate them. `net.Listen` in the main goroutine
guarantees the port is bound before any slow I/O begins. `server.Serve(ln)` in a goroutine
starts accepting connections on the already-bound listener.

## Build Handlers Once, From Complete Dependencies

```go
type listenerDeps struct {
    client   *bus.Client
    registry *store.Registry
    sessions *session.SessionRegistry
    ciStore  *cistore.Store
    // ...
}
```

A step of the start that NATS refuses or does not answer is tried again until it succeeds, and only
the listener's own configuration ends the start (`cmd/listener/README.md`, "Start"), so a
`listenerDeps` exists only with every store open. The `/v1` handlers take it as a plain
`*listenerDeps`, and the webhook handlers take the only two things they use, the NATS client and
the CI store; each is built once, after what it takes is open: no handler loads a pointer on each
request, and none can be constructed over a dependency that is not there.

**Only what answers during startup reads an atomic pointer.** `/healthz` and the metrics
gauges run before NATS is up, so they read `deps atomic.Pointer[listenerDeps]`, nil until the
receive loop starts at the end of phase 6, which is their "starting" sentinel. The NATS consumer
callback captures the initialized locals directly.

## The Starting Gate

```go
type startingGate struct {
    name   string
    logger *logging.Logger
    mux    atomic.Pointer[http.ServeMux]
}

func (g *startingGate) open(mux *http.ServeMux) { g.mux.Store(mux) }

func (g *startingGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
    mux := g.mux.Load()
    if mux == nil {
        g.logger.Warn("request refused while starting", /* gate, method, path */)
        writeJSONError(w, http.StatusServiceUnavailable, "service starting")
        return
    }
    mux.ServeHTTP(w, r)
}
```

main registers two gates before `server.Serve`, one bare on every enabled webhook path and one
ahead of `apiAuth` on `/v1` (`v1API`), so those paths answer 503 while the listener starts, and
each refusal logs `request refused while starting` with the gate, the method and the path: that
line is the listener's only record of a caller it turned away. The `/v1` gate answers before
`apiAuth` judges any credential, so a refusal while starting spends no request's DPoP proof, and
the one retry Google's load balancer sends of a body-less request after that 503, with the same
proof, is not refused as a replay. Once NATS is connected and, on a listener with the GitHub
route, the CI store is open (no other listener opens it), `openWebhooks` builds the webhook
handlers and opens the webhook gate onto them. In phase 6, once the interest and session cache
warm-ups end, each bounded at 30 s and failing open (a warm-up that does not complete logs a
warning, and the listener serves from what its cache holds), the role lane subscribes, except on
an edge listener, which subscribes none, and `openV1Routes` builds the `/v1` routes over the
stores and opens the `/v1` gate onto them, logging `envoy-listener /v1 open`
with `since_listening_ms`. Neither gate waits for the delivery lease: no webhook and no `/v1`
handler reads the durable, and every pod of a machine, the lease holder and each standby alike,
serves them. GitHub does not redeliver a refused delivery, and a refused `/v1` call is a failed
Dispatch delivery or a lost publish. The role lane opening early forwards no role message twice:
every pod of a machine is one core-NATS queue group, and NATS hands each message to one member.

```go
webhookGate, v1Gate := newStartingGate("webhook", logger), newStartingGate("v1", logger)
for _, hook := range hooks {
    mux.Handle(hook.path, webhookGate)
}
v1Handler := v1API(apiAuthConfig, v1Gate) // v1Gate.ahead(apiAuth(apiAuthConfig, v1Gate))
mux.Handle("/v1", v1Handler)
mux.Handle("/v1/", v1Handler)
// ... phase 5, once NATS is connected and, with the GitHub route, the CI store is open (else ciStore is nil):
publisher := ghrename.Publishing(client, renames, logger)
openWebhooks(webhookGate, hooks, publisher, ciStore)
// ... phase 6, once the interest and session cache warm-ups end (30 s each, fail open):
openV1Routes(v1Gate, ready, &v1Deps, cfg.MachineID, logger, listeningAt)
receiver.Start() // the lease and the receive loop: the holder receives, every other pod stands by
// ... then deps.Store(ready)
```

`TestHubListenerIsReadyOnlyOnceItsV1Serves` runs the hub listener's readiness command against a
real listener process and requires it to fail while NATS is away and while the interest copy's
first read is held, and to pass once `/v1` serves.
`TestARoleMessageReachesItsHolderOnceAcrossTwoTasksOfOneMachine` runs two listeners of one machine
id and requires each of 64 role messages to reach its holder once, split across both tasks.

**Publish `deps` last.** Storing `deps` is what lets `/healthz` answer 200, so it comes after both
gates open and after the receive loop has started: `/healthz` is ready only when every route
serves. A standby is ready too, since it serves `/v1`, the webhooks and the role lane, and the pod
that holds the lease but does not receive yet answers 200 `degraded`, naming what it waits for.

## Health States

| Phase | `/healthz` | Body | Meaning |
|-------|-----------|------|---------|
| Starting | 503 | `{"status":"starting"}` | Init in progress, or a step NATS refuses or does not answer is being tried again; `/livez` answers 204, so no probe that reads it restarts the pod |
| Healthy | 200 | `{"status":"healthy","role":"active"}` or `"role":"standby"` | Every route serves; the active pod receives the durable, a standby names the holder |
| Degraded | 200 | `{"status":"degraded","error":"..."}` | A KV dependency failed transiently, or the machine's deliverer does not receive yet |
| Unhealthy | 503 | `{"status":"unhealthy","error":"..."}` | NATS, the subscription, a KV watcher or the durable consumer is gone |

Answering **503 during startup** keeps a starting pod out of service: a readiness probe that runs
`curl -f` against `/healthz` routes nothing to it until it can serve. Liveness is `/livez`, which
answers 204 and touches nothing, so a start that waits for NATS, the grant or the cluster is never
restarted by its probes, and a restart would only drop its warm caches. Startup is not short: the
start tries each step NATS does not answer again every 2 s, and a refusal by the grant, the
account or the cluster's state after a wait that starts at 1 s and doubles to 30 s, for as long
as it lasts; the interest and session cache warm-ups are bounded at 30 s each.

A start ends only on the listener's own configuration, with one line naming it, exit 1: a setting
that is missing or malformed, a credential the server still refuses once the start has waited
180 s, and a durable the listener refuses (an idle heartbeat or an ack policy NATS cannot change in
place), which it checks right after the NATS connect, before the cache warm-ups. With two pods of
one machine, an exit for anything else would send each pod into a crash loop whose backoff delays
the recovery once the cause is fixed.

**A 200 is readiness.** Anything that calls `/v1` after starting the listener — a test harness, an
e2e script — waits for a 200 from `/healthz`, or for a 200 from a `/v1` route; a probe that only
needs to know the process answers reads `/livez`.

## Fatal Error Routing

`log.Fatal` calls `os.Exit(1)`, skipping all defers. Safe from `main()` (process is dying
anyway), dangerous from goroutines (defers in other goroutines won't run).

**Rule**: Keep fatal-error paths in the main goroutine. Background goroutines send errors to
a buffered channel:

```go
fatal := make(chan error, 1)  // buffered: goroutine won't block if main is in slow init
go func() {
    if err := server.Serve(ln); err != http.ErrServerClosed {
        fatal <- err
    }
}()
// ... slow init in main ...
log.Fatal(<-fatal)
```

The buffer size of 1 is important: if the HTTP server dies while main is still in NATS init,
the send must not block or the goroutine leaks.

## Gotchas

### Go `ServeMux` Sub-Mux Routing

When `mux.Handle("/v1/", submux)` delegates to a sub-mux, Go does **NOT** strip the `/v1/`
prefix. The inner mux must register full paths:

```go
v1.HandleFunc("/v1/interests/subscribe", ...)  // ✓ full path
v1.HandleFunc("/interests/subscribe", ...)     // ✗ won't match
```

The trailing slash on `/v1/` is required for prefix matching in `net/http`.

### `.gitignore` Bare-Name Pattern Trap

A bare pattern like `listener` in `.gitignore` matches any file or directory named `listener`
at any depth. This meant `cmd/listener/` was gitignored — new files (like `main_test.go`)
were silently invisible to `git`/`jj`.

**Fix**: Root-anchor binary names with `/listener`. For Go projects, always anchor compiled
binary ignores: `/github`, `/listener`, `/slack` — never bare names.

