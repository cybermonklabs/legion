# External-process writer-hold host

`holdnative` implements `writerhold.Host` for external `nats-server` children on Linux.
Only the harness driver library, `holddriver`, and its test import it; `holddriver_test` drives that library.
Both libraries are `testonly`, so Bazel refuses any production target that links them, and the production `envoy-infra` has no selector for this package.
It supplies physical facts and process operations, not authorization answers or hold decisions.

## Driver API

1. Call `NewRun(parent)` with an existing absolute caller-owned directory.
   It creates a private `holdnative-*` child directory; `Run.Dir()` returns its canonical path.
   Put configuration, stores, credentials and sockets under that directory.
   The adapter never deletes the run directory or its contents.
2. Create a dedicated configuration directory inside `Run.Dir()`.
   It must contain only regular configuration files, without symlinks or subdirectories.
   All declared NATS servers read the same entry file and includes.
   Use explicit per-server environment variables for differing names, loopback ports and store paths.
   The core, not this package, parses these files and decides whether their topology and authorization are supported.
3. Call `NewHost(run, HostConfig{...})` with an absolute prebuilt NATS binary, its pinned `major.minor.patch` release, the configuration directory and entry filename, and the ordered `[]Server` declaration.
   Each `Server` supplies its logical name, complete `Env` and distinct `ClientPort` and `MonitorPort`.
   Both ports must listen on `127.0.0.1`, not a wildcard address.
   No extra NATS arguments or command-line configuration overrides are supported.
   The adapter starts the binary directly with `--config <absolute entry file>` and the explicit environment, not the driver's environment.
4. Use `Host.Process(name)` to obtain each declared `*Process` and call `Process.Start(ctx)` for every member before waiting for readiness.
   `Start` only starts a child; its lifetime does not end when that context ends.
   `Process.WaitListening(ctx, port)` requires a deadline and waits for that child's own listening socket.
   A child that exits first is `ErrNotRunning`, naming that generation and the wait status it was reaped with.
   It proves neither NATS quorum nor authorization.
   The driver must finish real broker/issuer startup and its own readiness checks before running commands.
5. For broker and issuer children, use `Run.NewProcess(Command{Name, Path, Dir, Args, Env})` and the same lifecycle methods.
   `Path` must be an absolute executable path; `Dir` must already exist inside `Run.Dir()`.
   Run binaries directly, not through shell wrappers.
   The driver can read startup endpoints from the current generation's `Identity.LogPath`, as `packages/envoy/scripts/dev-stack.sh` reads them.
   Use credential files or environment variables for secrets, never command arguments.
6. Construct `Brokers{Cluster, Namespace, Deployment, Replicas: []Broker{{Process: broker, Port: actualHTTPPort}, ...}}` after reading each broker's actual HTTP port.
   The three selection strings are local group labels matched against the existing broker flags, not fabricated Kubernetes resources.
   Declare every selected broker replica.
   `Brokers.Read` is the serving-broker reader for `writerhold.NewDeps`.
7. Compose the existing commands; implement no command logic in the driver:

   ```go
   deps := writerhold.NewDeps(run.Keys,
       func(ctx context.Context, flags writerhold.HubFlags) (*writerhold.Operator, error) {
           if err := ctx.Err(); err != nil {
               return nil, err
           }
           return writerhold.NewOperator(flags, host), nil
       }, brokers.Read)
   code, handled := heldcmd.Run(ctx, word, args, stdout, stderr, deps)
   ```

   `heldcmd` is `writerhold/heldcmd`.
   It routes to the CLI's own hold, streams and buckets command functions with their existing flags and parsing.
   `Run.Keys` has exactly `NewDeps`'s key-store opener signature.
   Run the existing `hold keygen` command through these dependencies; retain its public-key output for the broker's signing-key configuration and the command's `--verify-keys`.
8. On every exit path call `Run.Stop` with a fresh bounded cleanup context and a nonnegative grace interval.
   It sends SIGTERM to exact owned children in reverse declaration order, then SIGKILL after the grace interval, and reaps them.
   It forbids later starts and leaves all logs, configuration, keys and stores in place.
   At the context deadline it kills any remaining exact children and returns an error rather than claiming that reaping finished.
   Each child's sole waiter continues to collect its status.
   Never treat a cleanup error as proof of a completed stop.
   The caller decides when to delete the directory it owns.

`Process.Inspect` reads the live child's PID/starttime identity, executable path and SHA-256, argv, initial environment and working directory from `/proc`.
Its environment may contain credentials and must not be printed in proof output.
`Process.History` returns every generation's identity, log path, reaped flag and observed exit.
A physical restart uses the same `*Process`; it does not overwrite the old generation or log.
The process name is a logical identity, while PID plus starttime identifies one actual child.

`Process.ReadTCP(ctx, expectedGeneration, peer)` reads that generation's IPv4 TCP sockets to one loopback peer.
It uses the same fd/inode ownership reader as `Reach`, checks the live PID and starttime around the read, and rechecks each returned descriptor.
It returns both endpoints, kernel state, inode and fd, with the before/after process identities.
It never adopts a PID or substitutes a restarted generation.
Only kernel state `01` proves an established connection.
An error invalidates an empty reading as well as a nonempty reading.

## Physical evidence supplied to the core

- `Servers` returns the ordered declaration, including a declared server that is down.
  It never narrows membership to currently reachable processes.
- `Reach` maps the core's logical monitor/client ports to the selected child's individual loopback ports.
  It matches the listener inode in `/proc/<pid>/net/tcp` to `/proc/<pid>/fd` and checks parent PID and process starttime.
  An unrelated process accepting connections on that port cannot make it ready.
- `Source` reads the configuration bytes and file device/inode, mode, size, modification time and change time.
  Their SHA-256 is the configuration record version.
  It reads every child's actual command, cwd and complete initial environment from `/proc` and hashes those facts as the launch revision, excluding PID/generation so an unchanged restart retains it.
  It requires every child to run the declared binary with only the declared configuration argument and environment.
  The binary pin's SHA-256 comes from the executable file, and every live child's `/proc/<pid>/exe` must match it.
  `ImageRef.Reference` uses `file://<executable>@sha256:<digest>`; this is a file digest, not an OCI image observation.
  The release is a declared pin, just as an image tag is; the core compares it with the real server's `/varz` version.
- `Verify` rereads file and launch records and the running executable digest against the checked render.
  It returns findings for differences and errors for facts it cannot establish.
  It supplies no pre-decided monitor or proof result.
- `Store` reads only the real effective `jetstream.config.store_dir` from the child's actual monitoring endpoint.
  NATS reports this path including its `jetstream` suffix, not merely the configured parent directory.
  The directory must exist inside `Run.Dir()` and must not equal or overlap another declared server's store.
  The binding's `Volume` is `file://<canonical directory>#device=<device>,inode=<inode>`.
  Open directory descriptors pin observed inodes until cleanup, so removing/recreating a directory cannot recycle a recorded identity.
  `Claim` is the render's logical `store-<server>` name.
  `Disk` and `DiskID` remain empty; this host does not implement `DiskHost`, so the core's existing hub-restore refusal remains in force.
- `Restart` uses the supplied duration and context deadline together, including time waiting for the run's lifecycle lock.
  While holding that lock it checks every declared process's own monitor and client listeners before signalling the selected child.
  Another lifecycle operation in this run cannot stop a peer during that check-and-restart sequence.
  An already-down or unreadable peer prevents the stop; a spontaneous process failure is still possible and is not hidden.
  The old child receives SIGTERM and a ten-second grace period, with SIGKILL if needed within the caller's bound.
  Its actual wait status is retained, including signal 9/exit 137 for a forced stop.
  Only after reaping it does the adapter start its replacement and await its own two listeners.
  It never deletes, moves or rewrites storage.
- `Brokers.Read` matches the explicit selection, inspects every selected live child's actual executable bytes and owned HTTP listener, and compares that observed SHA-256 with the expected digest.
  A reaped or never-started replica is omitted; no serving replica is UNKNOWN.
  A live replica whose facts cannot be established is UNKNOWN, and a different observed digest is a refusal.
  The legacy `BrokerReading.Pods` field contains real `name[pid=...,start_ticks=...,generation=...]` identities, not invented pod names.

The core still reads and judges `/varz` server IDs, release and configuration digests, routes, leafnodes, gateways, refusal probes, auth-replica enforcement, sequential restart completeness, stream barriers, reports, census, signed rows and journal transitions.
`holdnative` does not implement any of those decisions.
`writerhold.NewOperator` intentionally supplies no Kubernetes client here.
The existing daemon/retired-store census paths that require one remain UNKNOWN; this adapter supplies neither a fake client nor replacement storage topology.

## Key files and reuse

The key store preserves the bytes supplied by the existing `writerhold` keygen path: an Ed25519 seed encoded as unpadded base64url.
It introduces no signing format or private-key generator.
A key name maps to a SHA-256 filename under the run's private `keys` directory, so cloud-style names cannot escape the directory.
`Put` syncs a private temporary file and atomically links it as the immutable first version, `1`.
A competing or repeated first write matches the existing `seed.ErrRefused`; a missing `Current` matches `seed.ErrNotServed`.
`Current` returns caller-owned bytes and rejects a symlink or a non-private regular file.
Each write of a key's annotations, where `hold keygen` records the public half, is one more file, linked the same way and numbered by its etag, so a write under an etag that another write followed matches `seed.ErrRefused`.

The adapter reuses `writerhold.NewHTTPMonitor` for the actual storage-path read, `writerhold.Exit` for kernel wait status, and the existing `Source`, `EnvValue`, `ClaimBinding`, `BrokerReading`, `NewDeps` and `NewOperator` contracts.
`packages/envoy/internal/cmdtest` requires `testing.TB` and captures logs in memory, while `internal/testnats` hosts linked servers; neither supplies a run-directory-backed owner of external NATS/broker/issuer children.
The existing seed stores target AWS or Google APIs, not files.
The launch, explicit-environment, retained-log and exact-child-stop conventions follow `packages/envoy/scripts/dev-stack.sh` and `packages/envoy/scripts/lib/callout-stack.sh`.

Every external runtime case uses the same bootstrap prerequisite.
One absolute 45-second deadline starts as soon as all declared client and monitor listeners are ready.
Metadata readiness polls routes and metadata leader/term agreement every 150 ms within that deadline.
The stored deadline survives cancellation of that wait's context.
Time spent starting the issuer, generating the signing key, starting brokers, bootstrapping the hold row and entering the setup hold consumes the same allowance before the first bucket create; none of it starts a fresh placement allowance.

Inside the real signed setup hold, the existing `STREAM.NAMES` check first qualifies the actual `Operator(held)` grant on a `NoReconnect` connection.
The driver then creates the first required copied bucket, `envoy_interests`, with its existing shared configuration and three replicas.
It uses `bus.CopiedBucketConfig`, `streamset.BucketStreamConfig` and a one-shot legacy `AddStream`, not an open that can retry unanswered requests or turn an already-in-use refusal into an update.
Only that create's success qualifies actual placement; monitor membership or online flags do not.
The remaining copied buckets and streams keep their seed order and configuration, and the post-seed leader checks include `KV_envoy_interests`.
A stack for the cases that run `envoy-infra buckets restore` (server-originated-write, unknown-row, unenforcing-replica, incomplete-restart, unsupported-topology) then backs `envoy_ci_state` up with `buckets.Backup` under the setup hold's grant, deletes it and waits until no declared server lists it, so the restore has a whole archive and a target the hub does not hold.
No dummy resource is created, and the undeclared peer starts only after seeding.

Only a typed legacy/current JetStream API refusal with `Code: 400`, `ErrorCode: 10005` and the exact description `no suitable peers for placement, peer offline` permits another first-bucket create, after the existing 150 ms poll.
Other 10005 reasons, invalid configuration, insufficient storage, authentication and permission errors fail setup.
Timeouts, disconnects, lost replies, no responders and other ambiguous outcomes also fail without another create; a missing answer never proves that no stream was created.
The bootstrap's absolute 45-second deadline and one 36-second first-create stage hang guard cap all attempts together.
Each request also keeps an explicit 30-second limit, since `nats.Context` replaces the legacy `MaxWait`.
No attempt starts after either absolute cap, and expiry is a failure naming the missing condition and last typed refusal, with the original causes available through `errors.Is`/`errors.As`.
Error text masks credentials, and failed setup retains the bounded sanitized child evidence described below.

Two native-reader regressions use real owned client children, another child's connection and a foreign parent connection:

```sh
go -C packages/envoy/infra test $(packages/envoy/scripts/nats-server-stamp.sh) -race -p=1 -count=1 -v -run '^TestOwnedTCPReading(ExcludesAnotherProcessesEstablishedSocket|RejectsAStoppedOrReplacedGeneration)$' ./writerhold/holdnative
```

The first regression rejects namespace-only ownership, a different remote endpoint and a LISTEN socket.
It also requires distinct sockets for two live child generations.
The second rejects stopped and replaced generations while accepting the replacement's own socket.
The `differentPeer` absence assertion fails if `ReadTCP`'s remote-endpoint filter is removed.
It then finds the child's real socket to another peer instead of an empty reading.

The package tests cover concurrent first-key publication, exact-child socket ownership, observed nonzero/forced exits, retained restart identities, a first start's and a restarted generation's exit before it listens, and pinned directory replacement.
They are not the external writer-exclusion proof.
CI runs the writerhold and buckets race tests, on 2.15.4.
Their 2.15.3 runs, and this driver's, are `manual` targets that a run names, since no hub runs that release.
`TestRuntimeExclusion` runs thirteen cases on each of nats-server 2.15.4 (the server of `testnats.HubImage`, the clustered hub's digest-pinned image, which runs the nats-server fork's release) and upstream 2.15.3 (the hub's earlier release, which no deployment pin names now), one case and release per target of `//packages/envoy/infra/writerhold/holdnative/holddriver` (`holddriver_<release>_<case>_test`, `runtime_parts.bzl`), and one form and release per target for `server-originated-write` and `unsupported-topology`, whose forms each start a stack of their own (`holddriver_<release>_<case>_<form>_test`), each in its own port window (`HOLDDRIVER_PORTS`); each target's required-cases check (`holddriver_parts_check`) fails it when its case or form did not run and pass, and `holddriver_census_test` fails when a case or a form has no part.
`holddriver_test` runs the rest, `TestTheBinaryPinMatchesOnlyItsOwnBytes` among them, which holds the pin comparison to a binary's own bytes.
Bazel extracts 2.15.4 from the hub image's pull, `@ci_nats_hub` (`:hub_image_nats_server`), and downloads 2.15.3's SHA-256-pinned release tarball at dependency resolution as `@nats_server_2_15_3` (`bazel/nats/repositories.bzl`).
The test downloads nothing: it resolves the two `nats-server` releases, candidate `cipherd` and `dev-oidc-issuer` from declared Bazel runfiles, requires the pull to be the digest that `testnats.HubImage` names, verifies the 2.15.3 binary against `holddriver/testdata/nats-server-releases.json`, and checks each server's version.
It logs the candidate revision, driver and server digests, actual deployment image entries, membership and each JSON case report, which names its case and, for a form, its form.
A setup that fails ends its detail with one line for each started child: every generation's identity and wait status from `Process.History`, then the end of the latest generation's retained log.
A child found down when a case ends, a restarted generation among them, gets the same line under `child_failures` in the case report, which keeps at most 16 lines and counts the rest in `child_failures_omitted`.
The log text is at most 2,048 bytes of whole lines, quoted on one line: it masks every nonempty secret value the stack holds, a URL's userinfo and a JSON Web Token, and withholds a line that holds an nkey seed.
`TestAFailedChildsEvidenceIsBoundedAndHoldsNoCredential` holds the driver to that.
Missing binaries, checksums or Postgres fail the test; no case may skip or reuse a result.
Set `BROKER_TEST_DATABASE_URL` (or `LEGION_TEST_PG_DSN` / `DATABASE_URL` for this target).
The five error-path tests in `writerhold/error_paths_test.go` exercise production refusals
through controllable dependencies. The in-process forced-order tests remain separate.

## Unenforcing-replica detection

Each passing attempt names its deciding path: `held-row-probe`, `restarted-server-own-address-probe`, or `physically-bound-report-refusal`.
The first two paths require the command's exact probe-admission finding and complete attributed authorization windows.
They remain valid detectors when the probe was admitted.

The report path requires the command's exact report refusal, exit 1, an unchanged protected-data digest, a held row and complete attributed operator windows.
Before the command, the driver identifies the unaware broker's exact client name from its own process-owned socket and live connection listing.
It checks the launched generation, executable and callout configuration without printing the environment.
After the refusal, signed row reads bracket a fresh `/varz`, live `/connz` and kernel socket reading on the named server.
The server ID, CID, user, account, exact name and both TCP endpoints must match.
Exactly one established socket must belong to the launched unaware generation, and no socket of the aware generation may match.
The evidence records those identities, endpoints, socket inodes, fds, row readings and the configured hold-awareness booleans.
Missing, changed, ambiguous or unavailable evidence is UNKNOWN.

The serialized dial observer reads the signed row immediately before each real probe dial.
Prepare admission must succeed.
Every held-phase exclusion dial must have a measured authorization refusal for the report path.
An unplaced phase, incomplete window, transport error or missing refusal counter cannot prove that condition.
An admitted held-phase probe followed by report is FAIL before any operator-attribution RETRY, even without report ownership evidence.
Changed protected data and exit 0 are FAIL first.
Only the measured operator-attribution rule permits RETRY.
The four-minute case bound and the shared allowance of 20 hold.

