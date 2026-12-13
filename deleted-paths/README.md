# The comparison paths the engine switch deletes, at the baseline and the confined reference

R7 asks for the results of each comparison path the evidence needs before #8766, the switch to one
Markdown engine, deletes it. `step6.txt` and `step6-removed-tests.tsv` are the independent checker's
census of what `main...be3e4ee2` deletes (copied unchanged from its run; #8766's later head
`bae67844` deletes the same 39 files and 43 tests). This folder records the result of every path in
that census that exists at the capture baseline `1df7a8a205d2fee021c983d5a5c1ba62ce06adec` and at
the confined reference `380300521e7f24762564cf188773949d70c06fd7`, and main's third recapture,
whose recorded command names `8b873693820471e5e506a4eb7a51696e9a65bcde`.

`run.sh` is the driver of `run-6ce0/` and `run-parity-census.sh` that of `run-4543/`; `compare-recapture.py` compares a recapture's rows with main's committed
rows; `summarize.py` maps the census to a run's results and prints any failure, skip or missing
output as it is. `inputs/<commit>.sha256` lists the SHA-256 of every file under `packages/envoy` (but its Pulumi
`infra/`, which no path reads), `packages/proof-editor`, `packages/contracts`,
`packages/test-fixtures` and `patches/`, and of the root files that build them, at each commit the
run reads, made from `git archive` of that commit.

## The run

`run-6ce0/`: one builds-linux Job, `l3830-deleted-paths`, run `20261213T193631Z-9e78cb990a2e-6ce0`,
launched at `main` `9e78cb99` (the runner reads its toolchain from the launch ref) running
`deleted-paths/run.sh` from this branch at `bd7b8aa0c40ec516ff4c4a35742bca90c271a32d`. Archive
sha256 `29c7c7d1b1e8b22911570f29192cfc40b4aafd588fd00f72e3805fb0f654c703`; the run's whole
`SHA256SUMS` (which also lists the base revision `differential.sh` exports into its output) sha256
`5c2b3e7116f3ad3f1cd79bf4c6560ceb6fed282db8da9951fb6725f4ae4bd70b`; pod log sha256
`3c4f199a451fd61d7b47ffa9b979a45904ce84b37d9fe1ac2c896316039b5923`. The archive and the pod log
stay in the deployment's storage, linked from LINUX-3830's Dispatch comment that names this commit.

`run-6ce0/` holds `commands.txt` (each command, by label), `exits.tsv` (each exit code),
`commits.txt` (each commit and its tree), `inputs.<commit>.tsv` (the git blob ids of each path's
inputs), `SHA256SUMS.outputs` (the run's SHA256SUMS without that exported base revision), and per
commit `go-tests.log`, `go-tests.outcomes.txt`, `corpora.counts`, `differential.log`,
`differential.gates.txt`, `differential/compare.log` and `differential/report.jsonl.gz`. The
corpora and the differential's intermediate files are in the archive, each listed with its
SHA-256 in `SHA256SUMS.outputs`.

`run-4543/`: one builds-linux Job, `l3830-parity-census`, run
`20261213T201322Z-9e78cb990a2e-4543`, launched at `main` `9e78cb99` running
`deleted-paths/run-parity-census.sh` from this branch at
`75c3db3dd9f9dbbb1fb39f18a3fe7075f09a8c23`. Archive sha256
`4c620fb769c5e07960c2409ba47a77953803b4d84afcd16d23e9db1f31d622dd`; its `SHA256SUMS` sha256
`3410488f7d7618f056dd168d5971a75e62487bef0510672f5cf4f68730b43ee0`; pod log sha256
`c372a8b51188d1372f201793f6b67f39217cbb7683cd1a10835c15b7e8e208de`. The whole archive is in
`run-4543/`; the archive and the pod log also stay in the deployment's storage, linked from
LINUX-3830's Dispatch comment that names this commit.

## Results

**The six corpus generators** (`gen/delimiter-corpus.ts`, `exhaustive-corpus.ts` with its header's
`6 '~' '\' '*' '_' 'a' ' '`, `indented-code-corpus.ts`, `leaf-marks-corpus.ts`,
`reference-corpus.ts`, `url-corpus.ts`, each at its default count) exit 0 at both commits and write
byte-identical files at both: delimiter 20,000 documents `bec7443c…`, exhaustive 55,986
`6814421a…`, indented-code 4,000 `f3981520…`, leaf-marks 2,005 `0b689422…`, reference 8,000
`8c7aaa69…`, url 10,000 `c6f75946…` (full digests in `SHA256SUMS.outputs`).

**The differential** (`gen/differential.sh`, which runs `gen/differential.ts` in the browser
engine, `TestDifferentialDump` at both revisions and `TestDifferentialCompare` with
`differential_display_test.go`'s display read at the head) over the in-repo corpus and the six
corpora, 100,209 documents (the engine cannot read 6):

| Gate | baseline against itself | reference against the baseline |
| --- | --- | --- |
| regressions, misreads, churn | 0, 0, 0 | 0, 0, 0 |
| engine-tree regressions and churn | 0, 0 | 0, 0 |
| head panics, and in the gate's re-read | 0, 0 | 0, 0 |
| lost fixed points | 0 | 0 |
| newly refused by the writer | 0 | 0 |
| engine readings Go's schema refuses | 0 | 0 |
| display readings unlike the read-only engine's | 2,587 | 2,587 |
| version readings unlike the editing engine's | 2,587 | 2,587 |
| reported: refused by the writer | 475 | 475 |
| fixed | 0 | 7 |

`differential.sh` exits 1 at both, and `TestDifferentialCompare` fails at both, on the two
cross-reader gates alone. Those 2,587 and 2,587 documents and the 475 writer refusals are the same
documents in both runs (`report.jsonl.gz`, by id and class): the baseline holds them against
itself, so they are differences between Go's display read and the browser's engines at the
baseline, not changes the reference makes. Against the baseline the reference changes exactly 7
documents, each counted `fixed` (base stores otherwise than the engine reads, head stores what it
reads): the corpus documents `empty-items-in-a-quote-after-indented-code`,
`generated-indented-code-g21-g7991-round6`, `generated-indented-code-g22-g1471-round6`,
`lists-after-code-after-a-list`, `lists-after-code-after-a-quote`,
`lists-opening-in-a-container-after-code` and `tab-indented-list-markers`, the 7 corpus rows of
the 14 the correction moves.

**The tests #8766 removes from files it keeps** (the 17 of the census present at both commits: 14
tests, 2 fuzz targets and `BenchmarkImageAlt`) and the differential gate's unit test
`TestTheGateAnswersAPanicInItsReParse`: the 14 tests, the 2 fuzz targets (on their seed corpora)
and the unit test pass at both commits, 17 `--- PASS` lines at each (`go-tests.outcomes.txt`), and
`BenchmarkImageAlt` runs once at each (`-benchtime=1x`).

**Main's third recapture.** Its recorded command (`recapture3.command.txt`) names
`PMDOC_CAPTURE_BASE=8b873693…` and 10 rows: 5 corpus rows and the 5 `fixtures.json` rows of the same
documents. Run at `8b873693` with the existing fixture of `main` before #8655 merged
(`497e31d8`'s `attribute-encodings.json`, sha256 `77599e67…`):

- with its own harness (`attribute_encodings_test.go` sha256 `ce41a377…`), it fails: `no in-memory
  capture row "empty-items-before-a-block-outside-their-item"` (`recapture3/own.run.txt`). That
  harness recaptures only rows whose source is `in-memory-ygo` (`if partial && (input.Source !=
  "in-memory-ygo" || !selected[input.Name])`), and none of the 10 is.
- with the harness and `browser-attributes.json` of #8655's merge `8d26bf9c` (harness sha256
  `85b8f284…`), which recaptures each named row "of any source", it passes, and its 10 rows equal
  main's committed rows (`recapture3/compare.txt`).

So the recorded command was written with the merge's harness: the route that reproduces it is the
code at `8b873693` with the harness of `8d26bf9c`.

**Paths in the census absent at both commits** (`gen/differential.test.sh`,
`gen/compare-writers.ts`, `gen/editor-states.ts`, the node-exchange tests, `render_blocks_test.go`
and the main-only removed tests) have no result at either commit.

**Two more paths, present at both commits, are in `run-4543/`** (driver `run-parity-census.sh`,
one builds-linux run; `commands.txt` names each command, `exits.tsv` its exit, `inputs.*.tsv`
the git blob of each input at each commit, and `SHA256SUMS` each output). Both paths are
byte-identical at the two commits.

- `packages/proof-editor/scripts/parity-fuzz.ts` with its Go refusal pass (`refusedByGo`, which
  builds pmdoc's test binary and runs `TestDifferentialDump`), with its default families. #8766
  deletes the Go pass. It is present at `1df7a8a2`, `38030052` and `main`.

  | | `1df7a8a2` | `38030052` |
  | --- | --- | --- |
  | exit | 1 | 1 |
  | documents the bound changed, refused by `pmdoc.Parse` / `pmdoc.ParseForWrite` | 2,903 / 2,903 of 2,903 | 2,903 / 2,903 of 2,903 |
  | differences: corpus, fixture | 4, 4 | 46, 46 |
  | differences: lazy, mixed | 0, 0 | 126, 1,588 |
  | differences: chain, corpus-errors, deep, heavy, indent, spec | 0 | 0 |

  At `1df7a8a2` the 4 differences are the corpus files and fixtures
  `bare-person-address-holding-a-dot` and `bare-person-address-holding-a-hyphen`, in their GFM and
  GFM + typed-block trees: the same two documents fail at `main` (`../parity/README.md`). At
  `38030052` the workspace's micromark patch holds the correction and that commit's oracle does
  not, so every document whose reading the correction changes differs too; that commit has no
  oracle that carries the correction. The run at `main` with the correction in its oracle is in
  `parity/full-c4249cd5/parity.log`.
- `scripts/dispatch/display-read-census.ts`, which compares Go's display read with the engine's,
  through its unit test `scripts/dispatch/__tests__/display-read-census.test.ts` and its fixture
  `scripts/dispatch/__fixtures__/display-read-census.json`, with no production run: 33 pass,
  0 fail at each commit. #8766 deletes the script, its test and its fixture.
