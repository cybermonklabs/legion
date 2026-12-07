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

The raw directory was written by the actual built `legion-sim collect` command against a controlled HTTP server.
The server supplied the same controlled run/job values that `buildStreamFixture` uses, encoded as GitHub single-run and `filter=all` job-list response objects.
Dispatch returned an empty issue/event listing.
The command used project `ACME`, `[2026-12-06T10:00:00Z, 2026-12-06T11:00:00Z)`, a one-minute tick, the controlled daemon boot line in `raw/log.jsonl`, the fixture `traces.json` as `--trace-manifest`, and `cybermonklabs/oh-my-pi` as `--occupancy-repository`.
It used `--github-rate 0 --github-reserve 0` and a fixture release part at `2026-12-06T10:00:00Z`.
`raw/raw.json` and every file it names are retained unchanged; collection state and credentials are not retained.
The collector's UTC read time remains in its coverage record.

`TestTheReaderReadsTheRawDirectoryAsCollected` repeats the actual collect/build/capacity-input pipeline against `internal/githubtest` and then executes the independently built validator on that fresh raw directory.
It additionally serves the existing shared captured hold-job pages without translating their job/step bytes.
Those pages remain owned by `internal/sim/raw/testdata/captured/`; its `CAPTURED.md` records their original routes and dates.
The test labels the wrappers used to request those pages as controlled run metadata.

Permanent mutation tests begin with these actual writer stream bytes and retain the original raw/reference files unless the named case deliberately mutates one.
Header/input mutations recompute the relevant digests and run/event identities.
Additional queue-only, performance-only and target-accounting protocol controls are explicitly labelled reader-only in their builders.
They are not writer evidence, real exporter output, collected arrival populations or an accepted API budget proof.
The target controls parse a full 9,440-source population without running a simulator replay.

The product accounting output is missing: the committed `capacity run` has no `--accounting` file flag.
The independent command does not invent its multi-stream wrapper or exact fractional wire codec.
Thus even the two semantically accepted writer streams return incomplete accounting integration rather than a complete passing capacity claim.
