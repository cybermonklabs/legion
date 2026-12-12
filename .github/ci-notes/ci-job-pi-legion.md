# Notes for the pi-legion job's steps

The derivations and the history of `.github/workflows/ci-job-pi-legion.yaml` whose `# why:` lines
point into this file, each naming the section below that holds the derivation or the record its
step rests on. The workflow's other `# why:` lines name `.github/ci-notes/ci.md`. A value's own
arithmetic stays beside the value.

## Why pi-legion restores go-envoy-test after go-daemon

pi-legion restores go-envoy-test and saves nothing, as the two-builds jobs and the envoy lanes
with a database do (.github/ci-notes/ci.md#why-the-two-builds-jobs-restore-go-envoy-test), for the
suite's builds of the envoy module. The suite is a Bazel test that runs the host go outside the
sandbox (setup-bazel's `export-go-env`), so that go reads the job's restored caches. Its envoy
builds are:

- the Dispatch server of each of controller-start-omp.test.ts's four open-records cases
  (packages/envoy-client/test/dispatch-stack.ts, `go build ./cmd/dispatch`);
- in controller-p0-run.test.ts's rig batches (rows T36 and T37), rig.sh's listener build
  (listener_up), its `go run ./internal/dispatch/store/cmd/connections` (connections_needed), the
  Dispatch server of packages/dispatch/e2e/run-server.sh, and the loopback host of
  packages/envoy/scripts/lib/nats-host.sh.

The job restored go-daemon alone, whose entry holds the daemon module's build, so each of those
compiled the envoy module's packages from nothing. In the scheduled run of 2026-12-12 on main
72f8c297 (run 48952209070, job 150566875388, its Bazel test report), the first open-records case in
file order took 232.9 s and the other three 76.6, 58.1 and 56.9 s; T36 took 233.6 s and T37, which
runs the same builds after it in the same worker on the build cache T36 left, 23.4 s. That the
difference is a cold compile of the envoy module is an inference from those times, not a timed
breakdown: no part of either row was timed on its own.

Each push to main fills go-envoy-test on ubuntu-24.04, this job's runner, with the listener and
natsd and the test binary of every package of the envoy module, built with cgo on and without
`-trimpath` (.github/ci-notes/ci-caches.md#why-go-envoy-test-is-filled-in-a-job-of-its-own), so the
entry holds the packages of the connections program, as the two-builds jobs' section says of their
ceiling step, and of the Dispatch server's cgo build, which took 6.2 s and compiled one package on
a go-envoy-test entry when it was measured for dispatch-browser.yaml's multiprocess job
(.github/ci-notes/dispatch-browser.md#multiprocess-cache). It does not
serve the skill scenarios' parser of Dispatch's blocks (scripts/skill-scenarios/dispatch-blocks.ts),
which builds with `-trimpath`, so that every action ID differs from the fill's. The job sets its Go
up from packages/daemon/go.mod and the key carries that Go's version; packages/envoy/go.mod, which
the fill's Go comes from, names the same Go 1.27.3, so the key names the Go the fill builds with.
The restore reads an entry that already exists, 941,935,009 bytes on 2026-12-12
(`gh api 'repos/cybermonklabs/legion/actions/caches?key=go-envoy-test-Linux-X64'`): it adds no
bytes to the repository's cache, no fill and no job. The job's budget counts it at 22 s, the slowest
of this family's restores on ubuntu-24.04 that these notes record (14 to 22 s in envoy-smoke's
scratch jobs, .github/ci-notes/ci-caches.md#the-envoy-smoke-family, and 22 s for an entry of
677,668,128 bytes in dispatch-browser.yaml's multiprocess job,
.github/ci-notes/dispatch-browser.md#multiprocess-budget), until runs of this job time it;
today's entry is larger, so those runs may read more.

go-envoy-test comes second, after the go-daemon restore, which stays as it was. Go leaves each
module it extracts read-only, its files 0444 and its directories 0555, and the two entries can hold
the same modules, so with nothing between the two restores the second one's tar would log
`Cannot open: File exists` for each file of those modules, exit 2 and read as a miss
(.github/ci-notes/ci.md#a-cache-restore-comes-before-every-step-that-can-write-a-path-it-names).
The step between them, `if [ -d "$HOME/go/pkg/mod" ]; then chmod -R u+w "$HOME/go/pkg/mod"; fi`,
makes the module cache writable, as ci-caches.yaml's envoy fill did when it restored go-envoy and
go-envoy-test in one job, whose go-envoy-test restore then logged no such line (job 138205905583,
run 45323050174); when the go-daemon restore missed and wrote no module cache, the step does
nothing. The build cache needs no such step: it is writable, and tar replaces what the first restore
wrote there. The order changes no module and no build output: a module's tree is the one its version
names, which go.sum pins, and a build cache output file is named by the hash of its content, so a
module or an output file both entries hold is the same in each. A build cache action entry is named
by its action ID instead and carries the time it was written, so the two entries' copies of one can
differ in bytes; either copy serves. Each run's go-envoy-test restore log shows whether that held:
no `Cannot open: File exists` line, and the key it restored.
