# Controlled writer and collector captures

These fixtures are controlled test data, not a recorded-week capacity result or a real API-log export.
No new producer wire format is defined here.

`inputs/`, `simulated.jsonl`, `recorded.jsonl`, their `.request.json` sidecars and `.report.json` mode reports were captured on 2026-12-07 from the writer at commit `662926969537ea19f9edad0c3f719c4f7364b2e0`.
A temporary test in `cmd/legion-sim` called the committed `buildStreamFixture`, `fixtureRequiredCheckCourse`, `streamFixturePaths.flags` and `capacityRunFlags.play` helpers.
It supplied the hand-written required-check course that the existing writer tests derive from the committed ruleset capture.
It ran seed 1, scenario `fitted`, multiplicity `one`, under `recorded_schedule` and `simulated_historical`, with every request input and `--report` supplied.
The capture commands were:

```sh
GOMAXPROCS=2 GOFLAGS=-p=1 go test -p=1 -count=1 -run '^TestZZCaptureValidatorFixture$' ./cmd/legion-sim/
GOMAXPROCS=2 GOFLAGS=-p=1 go test -p=1 -count=1 -run '^TestZZCaptureValidatorProofs$' ./cmd/legion-sim
```

The second temporary test also called the committed `addRecordedProofs` helper.
`proof-records.json` retains the complete emitted `workflow_created` records for its controlled one-input `content_proven` and two-input/equal-selection `selection_determined` proofs.
They are not measured proofs for any public GitHub run.
Both temporary capture tests were removed after capture.
No simulator or writer implementation was changed.
The stream headers retain the binary digests of those test executables.

`measured-proof-records.json` holds the two `workflow_created` records the committed recorded player and stream writer emit for runs 45724786186 and 45766172009, captured on 2026-12-07 at checkpoint `c08865f28255e72a5d15684d06d696f2c6617540`, whose simulator, writer and selection code is that of `662926969537ea19f9edad0c3f719c4f7364b2e0`.
A temporary test in `internal/sim/capacity/compare` built each run's provenance as `TestASelectionDeterminedRunCountsInBothHistoricalModes` does: `provenOver` runs `selection.ProveBound` over cr-select's captured `bound-<run>.json`, `run-<run>.json` and `jobs-<run>.json` (`internal/sim/capacity/selection/testdata/provenance/CAPTURED.md`).
It played those runs through `jobs.NewRecorded` on a clock that stamps each record at its run's creation, into `events.NewWriter` with `recorded.jsonl`'s header inputs, and kept the stream's `workflow_created` lines:

```sh
IV_CAPTURE_DIR="$TMPDIR/measured" GOMAXPROCS=2 GOFLAGS=-p=1 go test -p=1 -count=1 -run '^TestZZCaptureMeasuredProofRecords$' ./internal/sim/capacity/compare/
```

The test asserted cr-select's hand-worked values before writing: `content_proven`, one input set, `e2e.yaml` blob `61cc673f4dc92124f79de922a6bb806e81f01c64`, and no `fd42f9658` in either bound.
Its whole emitted stream (12 lines, sha256 `de476751ff7bfbe35aa80d620a1efa5554ed17e75fb1862e8dd4481718deae31`) has `recorded.jsonl`'s run identity; the two records are its lines 2 and 9, the same JSON values indented in one array.
The temporary test was removed after capture.
Those runs were created in November, outside the controlled one-hour window, so `TestTheReaderAcceptsRevisionProof` places each record at the last recorded moment before the boundary; its payload, the measured proof, stays as the writer wrote it.

The cancellation evidence matrix of `TestIndependentCheckerReadsCollectedInputs` reads cr-jobs' captured policy fixtures in place, without copying them: `internal/sim/capacity/testdata/policies/cancellation-policy.json` (the started act, the removal GitHub refused with 409, two accepted removals and the unjoined concurrency cancel), the kept actor logs and cancelled-job diagnostics in that directory's `capacity-input.json.gz`, its target runs' job pages, and the actor runs' job pages under `internal/sim/raw/testdata/captured/github/`.
Each directory's `CAPTURED.md` names their commands, capture times and digests.
The test relabels only the policy's `capacity_input_digest` to the writer stream's and writes those records into the raw directory as the collector keeps them; they are December shapes, not a fit of the scored week.

The `raw/` directory was written once by the actual built `legion-sim collect` command against a controlled HTTP server, before its capacity-only acquisition was deleted.
The server supplied the same controlled run/job values that `buildStreamFixture` uses, encoded as GitHub single-run and `filter=all` job-list response objects.
Dispatch returned an empty issue/event listing.
The command used project `ACME`, `[2026-12-06T10:00:00Z, 2026-12-06T11:00:00Z)`, a one-minute tick, the controlled daemon boot line in `raw/log.jsonl`, the fixture `traces.json` as `--trace-manifest`, and `cybermonklabs/oh-my-pi` as `--occupancy-repository`.
It used `--github-rate 0 --github-reserve 0` and a fixture release part at `2026-12-06T10:00:00Z`.
`raw/raw.json` and every file it names are retained unchanged; collection state and credentials are not retained.
The collector's UTC read time remains in its coverage record.

The deleted capacity acquisition also wrote `raw-collected/` once at pre-deletion commit `7a5585a2ace9ebc268188dbcfa068dfcecd2393c`.
`raw-collected/CAPTURED.md` records the exact capture command, its controlled servers, the manifest digest and the retained collector state.
`TestTheReaderReadsTheRawDirectoryAsCollected` now copies that committed directory into scratch, runs only `build` and `capacity inputs`, and executes the independently built validator on that copy.
It runs no `collect` command and starts no HTTP server.
The hold rows of `TestTheReaderRefuses` and `TestTheReaderAccepts` read the same copy, prepared once per test binary.
The retained hold-job pages came from `internal/sim/raw/testdata/captured/`; its `CAPTURED.md` records their original routes and dates.
Their job and step bytes were not translated; the run wrappers in `raw-collected/` are controlled test metadata, not captured physical revision claims.
The candidate pull-request trace of `TestTheReaderChecksModeSpecificTraceBindings` (run 81003, job 81301, head `5555…`) and the unjoined trace of `TestTheReaderRefusesAReferenceThatIsNotTheSidecars` are reader-only controls written by those tests, with every digest that names them recomputed.

Permanent mutation tests begin with these actual writer stream bytes and retain the original raw/reference files unless the named case deliberately mutates one.
Header/input mutations recompute the relevant digests and run/event identities.
Additional queue-only, performance-only and target-accounting protocol controls are explicitly labelled reader-only in their builders.
They are not writer evidence, real exporter output, collected arrival populations or an accepted API budget proof.
The target controls parse a full 9,440-source population without running a simulator replay.

The product accounting output is missing: the committed `capacity run` has no `--accounting` file flag.
The independent command does not invent its multi-stream wrapper or exact fractional wire codec.
Thus even the two semantically accepted writer streams return incomplete accounting integration rather than a complete passing capacity claim.
