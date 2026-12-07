# Notes for the envoy-session-stall targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from envoy-session-stall.
A value's own arithmetic stays beside the value.

## The session stall suites, the session state rig and the live Dispatch stack

The session stall suites (INFRA-548): each freezes a session's NATS path behind
envoy-client's stall proxy (test/stall-proxy.ts) on a real natsd and listener, which
test/envoy-stack.ts starts (this job links both once, below), and holds the client to a
reconnect within 60 s: envoy-client's shared connection options on their own, then the real
pi-envoy extension and the real claude-envoy channel server on consumer delivery, each
subscribing its relay subject again on the new connection, registering a new epoch, and showing
the message sent while it was cut off once. They run only with LEGION_E2E_ENVOY_STACK=1,
which only this job sets, so the envoy-client, pi-envoy and claude-envoy jobs, which set up no
Go, skip them.

The session state rig (dispatch://INFRA-392) runs on the same stack and needs no agent: it
SIGSTOPs a child process carrying envoy-client's own registration and heartbeat and holds the
listener to `unresponsive` — the role claim kept, the send stored — until the gone horizon.
Its longest property waits out that horizon and one reaper pass: the role claim reaper runs
at ENVOY_ROLE_CLAIM_REAP_INTERVAL, which the rig sets to two seconds, so the suite costs the
horizon rather than the five minutes that reaper's own default would cost it.
The live Dispatch-stack suite rides this job too (dispatch://INFRA-1727). It builds
packages/envoy's ./cmd/dispatch, makes a database of its own on DISPATCH_TEST_DATABASE_URL and
runs the real `dispatch` CLI against that server (packages/envoy-client/test/dispatch-stack.ts),
so it needs a PostgreSQL and a Go, which this job is the only envoy-client lane to have: the
envoy-client job sets up neither, so a suite gated on LEGION_E2E_DISPATCH_STACK would skip
there for ever. The suite's Bazel target declares what it builds and reads, so a change to any
of it starts this job.

Each of these suites, the role topics and CI-result suites and the role takeover smoke beside
them starts a stack of its own (test/envoy-stack.ts, test/dispatch-stack.ts,
test/ci-results-stack.ts, packages/pi-envoy/scripts/smoke-role-takeover.sh): its binaries built
into a scratch directory of its own that also keeps its servers' state (natsd and the listener
for the Envoy stacks and the role takeover smoke aside, below), its servers on ports the kernel
chose for them, and each Dispatch server and the CI-result stack's brokers on a database of
their own. They share the checkout, the Postgres service and the Go module and build caches.
Most of each suite's time is a real window or timer it is about (nats.js's ping and dial timers,
the listener's live window, gone horizon and reap interval): as one step after another the
thirteen were 628 s of the job's 673 s median (31 green merge-group jobs, runs 46065919629 to
46103162044, 2026-11-27 and 28), and over the ten of them that ran on 2026-11-27 the runner's
four cores were 9.6 to 10.5 % busy (vmstat every 5 s, four jobs of probe run 46024057392). So
each suite is a Bazel target of the job's one unit (`envoy-session-stall/envoy-session-stall`), and
its step "Run the reached session-stall suites with Bazel" runs the reached ones beside each other
and is their verdict.

The go-envoy entry holds no objects of ./cmd/dispatch, of the NATS auth service or of the four
commands the CI-result stack builds (./cmd/cipherd, ./cmd/dev-oidc-issuer, ./cmd/dev-proxy-stands
and ./cmd/cipher), and each suite that runs one builds its own, so the first build of each in a
run compiles it. One step after another, only the first suite that built each paid that compile:
22.6 s to the first Dispatch suite's first row against 5.9 s for the next (job 140522567454), and
49.5 s to the first CI-result suite's first row against 11.3 s for the second (job 140850240061).
Run beside each other with nothing built first, each Dispatch suite would compile ./cmd/dispatch
again, and a compile beside the suites shares the processors with rows that read
real clocks. So the job
compiles each command once, before any suite starts, ./cmd/ci-report and ./cmd/spec-check
among them, which the fixture CI job's suite builds beside the CI-result stack's four.

natsd and the listener are linked once as well: the step "Build natsd and the listener the
Envoy stacks start" links both into the directory LEGION_ENVOY_STACK_BIN names. The step "Run the
reached session-stall suites with Bazel" passes that directory to the targets of the four stall
suites, the newer-subject delivery suite and the role topics (test/envoy-stack.ts) and of the role
takeover smoke (`--test_env=LEGION_ENVOY_STACK_BIN`), so each starts the two binaries and builds
nothing. A link in each suite would share the processors with rows that read real clocks, as a
compile does.
