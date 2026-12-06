# Notes for the envoy-session-stall job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)
[Source context for “The harness pool” copied from ci.md](ci.md#the-harness-pool)

The derivations and the history of the `envoy-session-stall` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## The harness pool
envoy-session-stall queues its
fourteen stack suites the same way, after the contracts build they all import and the build of the
Go commands they build that the go-envoy entry does not hold
(#the-session-stall-suites-the-session-state-rig-and-the-live-dispatch-stack).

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
there for ever. The filter envoy_session_stall already selects packages/envoy/** and
packages/envoy-client/**, so the suite brings no new path into this job's closure.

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
the job queues them through the harness pool (ci.md#the-harness-pool), and its wait step is their
verdict.

The go-envoy entry holds no objects of ./cmd/dispatch, of the NATS auth service or of the four
commands the CI-result stack builds (./cmd/cipherd, ./cmd/dev-oidc-issuer, ./cmd/dev-proxy-stands
and ./cmd/cipher), and each suite that runs one builds its own, so the first build of each in a
run compiles it. One step after another, only the first suite that built each paid that compile:
22.6 s to the first Dispatch suite's first row against 5.9 s for the next (job 140522567454), and
49.5 s to the first CI-result suite's first row against 11.3 s for the second (job 140850240061).
Queued in the pool, the four Dispatch suites of 2026-11-27 started within 16 s of each other and
each compiled ./cmd/dispatch again (66.8, 31.2, 16.3 and 16.6 s of CPU, job 140590752284), and a
compile beside the suites shares the processors with rows that read real clocks. So the job
compiles each command once, before the pool starts any suite, ./cmd/ci-report and ./cmd/spec-check
among them, which the fixture CI job's suite builds beside the CI-result stack's four.

natsd and the listener are linked once as well: the step "Build natsd and the listener the
Envoy stacks start" links both into the directory LEGION_ENVOY_STACK_BIN names. The steps for the
four stall suites, the newer-subject delivery suite and the role topics (test/envoy-stack.ts) and
the step "Role takeover smoke" name the same directory, so each starts the two binaries and builds
nothing. A link in each suite would share the processors with rows that read real clocks, as a
compile does.

The suites are queued longest first by each suite's wall in the pool after that build, so that
the shorter ones fill the other cores around the longest. For ten of them that wall is the
median of six jobs of probe run 46030395172: the smoke 117 s, envoy-client's NATS stall 107 s,
the session state rig 88 s, claude-envoy's stall 77 s, the broker credential tests 30 s (27.5 to
49.9 s, queued ahead of pi-envoy for that longest reading), pi-envoy's stall 32 s, the comment
mention 17 s, the design-gate advice 9 s, the keyed resend 8 s and the moved-approval advice 7 s.
The three that joined the job after that probe are placed by their walls in job 140859710731:
the CI-result suite 56.3 s, queued after claude-envoy's stall, and the role topics 16.4 s and the
refused result 17.0 s, queued after the comment mention. The result-role suite joined the job
after that job and has no wall measured in the pool yet; it is queued last, after the
moved-approval advice, the suite whose rows it is built like. The fixture CI job's suite
(ci-report.live.test.ts and ci-report-long-output.live.test.ts in one bun test) took 30 s as a
step after the CI-result suite in run 46101801634, and is queued after the broker credential
tests.

