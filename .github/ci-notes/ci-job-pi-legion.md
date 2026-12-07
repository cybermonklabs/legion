# Notes for the pi-legion job's steps

The derivations and the history of `.github/workflows/ci-job-pi-legion.yaml` whose `# why:` lines
point into this file, each naming the section below that holds the derivation or the record its
step rests on. The workflow's other `# why:` lines name `.github/ci-notes/ci.md`. A value's own
arithmetic stays beside the value.

## Why pi-legion restores go-envoy-test after go-daemon

pi-legion restores go-envoy-test and saves nothing, as the two-builds jobs and the envoy lanes
with a database do, for packages/pi-legion/scripts/skill-scenarios/controller-p0-run.test.ts,
which came to main with #6762 on 2026-12-04. Its row "controller-p0 T36" builds the Envoy
listener (rig.sh's listener_up), runs `go run ./internal/dispatch/store/cmd/connections`
(connections_needed) and builds the Dispatch server (packages/dispatch/e2e/run-server.sh), all of
the envoy module, while the job restored go-daemon alone, whose entry holds the daemon module's
build. In the two merge-group reports that hold the file, T36 took 252.5 s and 291.7 s and the
file 273.3 s and 315.0 s (run 47351551676, job 145117360191; run 47351560625, job 145116560280);
T37, which runs after T36 in the same worker, took 20.0 s and 18.6 s. That T36's time is a cold
compile of the envoy module is an inference from T37's time on the warm build cache T36 left, not
a timed breakdown: no part of T36 was timed on its own. The one batch of
packages/pi-legion/scripts/skill-scenarios/rig.test.ts's row "a kept notice" builds the same
three programs, rig.sh's listener_up and connections_needed once and run-server.sh's Dispatch
build for each of its two runs, as .github/ci-gates/pi-legion.py records, so the restore serves
that row too; the figures above are T36's alone.

Each push to main fills go-envoy-test on ubuntu-24.04, this job's runner, with the listener and
natsd and the test binary of every package of the envoy module, built with cgo on
(.github/ci-notes/ci-caches.md#why-go-envoy-test-is-filled-in-a-job-of-its-own), so the entry
holds the packages of the connection sizing program, as the two-builds jobs' section
(.github/ci-notes/ci.md#why-the-two-builds-jobs-restore-go-envoy-test) says of their ceiling step,
and of the Dispatch server's cgo build, which compiled one package on a
go-envoy-test entry when it was measured for dispatch-browser.yaml's two-process job
(.github/ci-notes/dispatch-browser.md#why-the-two-process-job-restores-go-envoy-test). The job
sets its Go up from packages/daemon/go.mod and the key carries that Go's version;
packages/envoy/go.mod, which the fill's Go comes from, names the same Go 1.27.3, so the key names
the Go the fill builds with. The restore reads an entry that already exists, 818 MB on 2026-12-04
(`gh api repos/cybermonklabs/legion/actions/caches?key=go-envoy-test-Linux-X64`): it adds no
bytes to the repository's cache, no fill and no job. The job's budget counts it at 22 s, the
slowest of this family's restores on ubuntu-24.04 that these notes record (14 to 22 s in
envoy-smoke's scratch jobs, .github/ci-notes/ci-caches.md#the-envoy-smoke-family, and 22 s for an
entry of 677,668,128 bytes in dispatch-browser.yaml's two-process job), until runs of this job
time it; today's entry is larger, so those runs may read more.

go-envoy-test comes second, after the go-daemon restore, which stays as it was. Go leaves each
module it extracts read-only, its files 0444 and its directories 0555, and the two entries can
hold the same modules (both go.mod files require 110 of the same module versions on
2026-12-05), so with nothing between the two restores the second one's tar would log
`Cannot open: File exists` for each file of those modules, exit 2 and read as a miss
(.github/ci-notes/ci.md#a-cache-restore-comes-before-every-step-that-can-write-a-path-it-names).
The step between them, `if [ -d "$HOME/go/pkg/mod" ]; then chmod -R u+w "$HOME/go/pkg/mod"; fi`,
makes the module cache writable, as ci-caches.yaml's envoy fill did when it restored go-envoy and
go-envoy-test in one job, whose go-envoy-test restore then logged no such line (job 138205905583,
run 45323050174); when the go-daemon restore missed and wrote no module cache, the step does
nothing. The build cache needs no such step: it is writable, and tar replaces what the first
restore wrote there. The order changes no module and no build output: a module's tree is the one
its version names, which go.sum pins, and a build cache output file is named by the hash of its
content, so a module or an output file both entries hold is the same in each. A build cache
action entry is named by its action ID instead and carries the time it was written, so the two
entries' copies of one can differ in bytes; either copy serves. So go-daemon's restore keeps its
place, and the step and the go-envoy-test restore follow it. Each run's go-envoy-test restore log
shows whether that held: no `Cannot open: File exists` line, and the key it restored.
