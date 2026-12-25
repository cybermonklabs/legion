# W3's inputs

Each file here is an input of INFRA-8446's W3 tools (w3items, w3ledger, w3check, range_comment.py).

- `pr-body-r2.md`: cybermonklabs/legion#10646's body written at `eb2934face43` (GitHub's body revision of 2026-12-19T17:18:51Z), the first `-history` of w3items.
- `pr-body-3bd920b6.md`: the body written at `3bd920b6ae84` (revision of 2026-12-20T04:32:46Z), the second `-history`.
- `pr-body-r4.md`: the body at round 4's start (revision of 2026-12-20T18:34:24Z; byte-identical to `w3/pr-body.md` in dispatch://INFRA-8446/artifact/r4-evidence-dc9623f9b4fb-tar-gz), w3check's `-reference-body`.
- `w3-runs-recorded.tsv`, `w3-runs-needed.tsv`: the runs tables, as stored in dispatch://INFRA-8446/artifact/r5-evidence-b291b2f93116-tar-gz (`w3/`).
- `spec-v39.md`, `spec-v46.md`, `ver-v41.md`, `ver-v50.md`: `dispatch doc-read` of the issue's spec and Verification document at those versions.
- `body-502e704e-final.md`: the body published at `502e704e20a9` (revision of 2026-12-24T13:30:03Z).

Reproduced at `502e704e20a9` with these inputs and the controls tree of `controls-502e704e20a9-3`: w3items writes `carried-items.tsv`, `rows.tsv` and `findings.tsv` byte-identical to that tree's, and w3check prints `SUMMARY items=1395 body_characters=64990 failures=0 accepted=58`, the summary of the run recorded at that head.
- `body-pre-ce2be6848f66.md`: `w3ledger`'s `-body` at `ce2be6848f66` after INFRA-8446's architect's corrections of 2026-12-25 (a7e70a3f, 5df015c0, ff543599 and marker precision ec715393). The completed W3 result in `proof-ce2be6848f66/` predates the marker-only wording correction; `proof-marker-ce2be6848f66/` preserves its exact diff and publication readback without a rerun.

At `ce2be6848f66`, `tools/w3-r7.sh` with `SPEC=spec-v39.md`, `VER=ver-v41.md`, `REFERENCE=pr-body-r4.md`, `BODY_PRE=body-pre-ce2be6848f66.md` and `ARTIFACTS` unset runs `items`, `ledger` and `check` in that order; `ledger` reads `../data/controls-ce2be6848f66.md` as the Controls section.
