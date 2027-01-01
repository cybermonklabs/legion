# Legion connection generator

From this directory, run the generator with Go 1.27.3 or later, a C compiler, Git, and tar. Use `GOWORK=off` because this module has its own dependencies.

```sh
GOWORK=off go run ./cmd/arch-connect --repo <checkout> --out <file>
```

The generator reads the Envoy and daemon Go modules at the checkout's `HEAD`. Pass `--revision <commit>` to select a different commit. It loads non-test packages for the current Go build configuration and writes `legion-connections/1` JSON with source positions, expressions, and counts.

Each endpoint's `callers` lists direct static Go call sites for the function containing that endpoint, sorted by source location. The list holds at most 20 sites. When more exist, `callersMore` gives the number omitted. Interface dispatch and indirect calls through function values contribute no sites.

NATS rows use typed publish, subscribe, and consumer calls. A resolved subject can join to a resolved filter and handler. HTTP rows use mux registrations and route tables. A request joins only if it and the route share a Go path constant. GitHub webhook rows include branches that read `X-GitHub-Event`. The PostgreSQL parser extracts the tables named by resolved SQL statements.

Pass `--omp-repo <Oh My Pi clone> --ts-dependencies <node_modules with typescript>` to read the schema of Oh My Pi's session store: the generator takes the release that Legion's `.omp-pin` names (tag `v<version>`), has the TypeScript compiler (run with `bun`) resolve the strings of its `sql-session-storage.ts`, and gives every PostgreSQL via to a table created there, in the store whose socket Legion hands Oh My Pi, the owner `Oh My Pi's session store`. The `sql` kind's `how` says whether the schema was read. The fixture test of this reader runs when `ARCH_CONNECT_TS_DEPENDENCIES` names such a `node_modules` directory.

Unresolved NATS subjects and SQL statements use `(runtime subject)` and `(runtime statement)` as their names. The `call` field identifies the Go method. NATS rows include registrations and network pulls. Local queue reads such as `Subscription.NextMsg` and `Subscription.NextMsgWithContext` are outside that crossing.

An open row records a missing receiver, a runtime value, or an unsupported path through the code. Subject matching establishes compatibility with a filter. Deployment-specific account and stream bindings can still affect delivery.

Run the fixture tests with `GOWORK=off go test ./...`. The `--archive-base <full-sha>` option accepts unpacked modules for before-and-after checks. In this mode the SHA identifies the archive's base and the generator reads the files as supplied, including any edits.
