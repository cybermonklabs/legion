# Controlled pre-deletion collector output

This directory is controlled collector test data, not a recorded week, real GitHub traffic, an API42 export or a capacity result.

The source was commit `7a5585a2ace9ebc268188dbcfa068dfcecd2393c`, exported with `git archive` into an isolated directory.
The existing `collect()` test helper ran the actual built `legion-sim collect`, `build` and `capacity inputs` commands against its controlled HTTP servers, including the shared captured hold-job pages.
The helper built the simulator with `-X main.linkedSimulatorCommit=fixture`; that label is not a release identity.

For this one run, the helper's existing `kept := filepath.Join(buildDirectory, "collected-raw")` destination was changed to a scratch directory outside `buildDirectory`, so `TestMain` would not remove the copied output.
No collector, builder, capacity-input writer or independent-reader implementation changed.
The destination-only instrumentation was removed after the run.
The retained collector bytes were not rewritten.

The command was run from the issue workspace, against the isolated source tree:

```sh
GOWORK=/legion/scratch/tmp/capacity-cutover-capture.RJiKqv/go.work \
GOMAXPROCS=2 GOFLAGS=-p=1 GOCACHE="$TMPDIR/go-cache-rs-lists" \
go -C /legion/scratch/tmp/capacity-cutover-capture.RJiKqv/packages/daemon \
  test -count=1 -v -run '^TestTheReaderReadsTheRawDirectoryAsCollected$' \
  ./cmd/legion-sim-events/
```

The named test and its `fresh_actual_binary_collection` and `committed_collector_capture` subtests passed.
The fresh-directory path checked source job `81101` at `10:02:15Z`–`10:03:15Z`, the competing repository's `10:00Z`–`11:00Z` reach, and five independently accounted requests.
Those five are four replayed trace requests plus one background observation, not the number of HTTP requests made by collection.
The independent reader returned its expected incomplete-accounting integration status; this capture is not a complete passing capacity/accounting proof.

The raw manifest has SHA-256 `718176d07b7e2ac60e64cb1a6370a77ac7ebdfc90d822b54cd28c9e5d79f5bfd`.
All twelve input-file digests named by `raw.json` were checked against the retained bytes at `2026-12-09T20:00:51Z`.
The existing harness also copied `collect.json`; it remains unchanged as collector state, not as a raw manifest input or a resume command to run.
No controlled token value was found in the retained files.
This provenance file is not a collector input.
