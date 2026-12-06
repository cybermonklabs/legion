# Notes for the envoy-go-race job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)
[Source context for “The envoy race lane's family” copied from ci-caches.md](ci-caches.md#the-envoy-race-lanes-family)
[Source context for “Why envoy's Go tests run in legs” copied from ci.md](ci.md#why-envoys-go-tests-run-in-legs)
[Source context for “The race lane: what it runs, why it is three jobs, and what is not in it” copied from ci.md](ci.md#the-race-lane-what-it-runs-why-it-is-three-jobs-and-what-is-not-in-it)

The derivations and the history of the `envoy-go-race` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## The envoy race lane's family
forced-order.sh's builds (envoy-go-race's last three steps) compile a hooked copy of nats-server
under the odatrace tag; this entry gives them the race standard library and the modules below
nats-server, and they compile the hooked copy and what imports it as before.

## envoy_go_race: The shared race job: the closure of `go test -race`

The shared race job: the closure of `go test -race` over delivery, the Dispatch
store, the bus, the listener, the registry store, the session cache, kvwatch, natscred,
the NATS auth service, the sign-in code flow and the test NATS servers (`go list -deps -test -race` in
packages/envoy). The hand-held `packages/envoy/**` read leaves out Markdown and Go test
files. The job still selects Markdown its other reads name: tests' `//ci:reads` lines
(such as the store's search corpus and `packages/envoy/cmd/dispatch/README.md`, read by
the store's and delivery's `counts_in_documents_test.go`), its steps' scripts, and the
files `check-ci-filters.sh`'s rule 15 holds the job to.
`.github/scripts/ci_filter_coverage.py#directory_reads` also selects files beside the sources of
every package the job compiles, including non-Go files such as `internal/dispatch/store/README.md` and
`internal/dispatch/outbox/THROUGHPUT.md`. A change to only a Markdown file that none of these
reads names does not start the shared race job.

The computed filter includes the Go test files the job compiles and the tagged
`listener_server_change` soak test that rule 15 holds it to. No bun_install anchor:
no test of these packages runs bun.

## envoy_go_race: listener-server-change takes its -run from this script

listener-server-change takes its -run from this script, and this is the job that
runs cmd/listener's untagged tests, so it must run whenever the script changes -
and whenever that job's own definition does, for the same reason
(check-ci-filters.sh's rule 15).

## Why envoy's Go tests run in legs
The Dispatch store and delivery then shared a leg, and the store set the job's time: in the 12
green merge groups of 2026-11-27 10:48Z-16:49Z that leg was the longest of the five every time,
639-715 s as a job, the store's package 583-654 s and delivery's 511-537 s beside it. Both
packages spend most of that in their serial tests, which wait rather than compute: in throwaway
run 46045787549 (main 45c293ad, vmstat every 2 s and each test process's CPU time) the store's
serial tests took 362 s of its 630 s with its process using 0.38 of a core, and delivery's 459 s
of its 530 s at 0.09 of a core; the listener's legs and the bus's are the same shape, their
serial tests at 0.03-0.11 of a core. Serial tests of one package cannot run beside each other, so
the store's are split in two groups, each a leg of its own, and delivery moves beside the NATS
auth service, whose leg was idle as well.

## The race lane: what it runs, why it is three jobs, and what is not in it
The packages left in envoy-go-race shared one runner until their sum, about 4,000 s
of package time over four slots, set that job's 20 minutes; they now run in six legs, a runner
each, the listener's tests split over two of them ([why](ci.md#why-envoys-go-tests-run-in-legs)) and
the Dispatch store's over two more ([why](ci-job-envoy-go-race.md#why-envoys-go-tests-run-in-legs)). Running a heavy package apart also reads its seconds
as its own job's, and leaves the others' numbers standing when one is red.

Delivery, the Dispatch store, the bus, the listener, the registry store, the session cache,
kvwatch, natscred, the NATS auth service, the sign-in code flow and the test NATS servers share
this runner. The
Dispatch store's tests take their databases from
`packages/envoy/internal/dispatch/store/store_test.go#testDatabaseURL` and delivery's from storetest.Open
(`packages/envoy/internal/dispatch/store/storetest/storetest.go#Open`), each of which reads
DISPATCH_TEST_DATABASE_URL and skips without it, and
`packages/envoy/cmd/listener/dispatch_resolution_test.go#migratedDispatchDatabase` gets its database through internal/testpg, so the
job carries the lane's Postgres service; the registry store itself is the NATS KV view, and
natscred's, the auth service's, the code flow's and the test NATS servers' tests open no store,
so they need none.

