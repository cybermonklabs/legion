# Fixtures for the replacement selector and `ci_router_outputs.py`

The answers GitHub gives about a replaced merge-group run, for the selector of a queue's replacement
run (`.github/scripts/ci-replacement.sh`, plan of INFRA-7844, D2) and for `ci_router_outputs.py`,
whose run root runs the `changes` job's scope step against the stand-in `gh` in this directory.

Read from `cybermonklabs/legion` on 2026-12-05 between 19:55Z and 20:10Z with gh 2.98.0, by GET
alone. After a capture or a derivation each JSON file was formatted with
`bunx --package @biomejs/biome@2.5.15 biome format --write <file>`, as the lint job's whole-tree
Biome check requires; formatting changes no value.

## Captured

- `run-47251097814.json`, a `merge_group` run of `.github/workflows/ci.yaml` whose `head_branch` is
  `gh-readonly-queue/main/pr-6861-6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1`, `head_sha`
  `6e0db2eea80679b38125c53b1e5b428a8f0ea3d9`, conclusion `cancelled`:

  ```bash
  gh api repos/cybermonklabs/legion/actions/runs/47251097814 > run-47251097814.json
  ```

- The canonical `tests/ci/ci-ok-replace/jobs-47251097814.json` (99 jobs) and
  `jobs-46755306161.json` (115 jobs, the run of #6057's group), INFRA-7845's captured jobs arrays.
  The former copies in this directory were byte-identical (`cmp` exited 0 for each) and are removed.

  ```bash
  gh api --paginate "repos/cybermonklabs/legion/actions/runs/<id>/jobs?filter=latest&per_page=100" \
    --jq '.jobs[]' | jq -s . > jobs-<id>.json
  ```

  The plan's command reads 30 a page; this one reads 100 a page, as
  `skill://legion-worker/references/github-reads.md` asks. `jq -s` joins every page into one array,
  so the file is the same.

- `artifacts-47251097814.json`, the run's artifacts list (46 artifacts), cut to its first three, which
  is enough for the shape and for a list that holds no `merge-group-work` (the "no artifact" case):

  ```bash
  gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47251097814/artifacts?per_page=100' > artifacts-raw.json
  jq '.artifacts |= .[:3] | .total_count = (.artifacts | length)' artifacts-raw.json > artifacts-47251097814.json
  ```

## Derived from a capture, one edit each

- `run-47251097814-path.json`, made by `jq '.path = ".github/workflows/ci-results.yaml"' run-47251097814.json`,
  a run of another workflow.
- `run-47251097814-event.json`, made by `jq '.event = "pull_request"' run-47251097814.json`.
- `run-47251097814-branch.json`, made by
  `jq '.head_branch = "gh-readonly-queue/main/pr-6862-6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1"' run-47251097814.json`,
  another queue branch.
- `run-47251097814-sha.json`, made by `jq '.head_sha = "6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1"' run-47251097814.json`,
  another commit (the group's base).
- `artifacts-one.json`, made by `jq '.artifacts[0].name = "merge-group-work"' artifacts-47251097814.json`.
  Hand-made in that one field: no run has a `merge-group-work` artifact before INFRA-7845 merges.
- `artifacts-expired.json`, made by `jq '.artifacts[0].expired = true' artifacts-one.json`.
- `artifacts-two.json`, made by `jq '.artifacts[1].name = "merge-group-work"' artifacts-one.json`, two artifacts
  of that name.

## Writer-produced record

- `zip-15805860071/merge-group-work.json` is produced by
  `.github/scripts/ci-replacement-record.test-helper.sh`, which reuses the real WK5 path that
  `ci-ok-replace-work-test-lib.sh` defines (its functions `wk_before`, `wk_serve`,
  `wk_before_artifact`, `wk_writer` and `wk_verdict`). It executes the real `changes-outputs.sh` and
  `ci-ok-replace.sh verdict`, including the real classifier over the canonical F-a evidence.
  The artifact transport still uses the recorded artifact id renamed by `artifacts-one.json`.
  The selection base is a stated test SHA, B (`3333333333333333333333333333333333333333`);
  the event base is H1 (`6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1`), and the head is the
  captured run's head. The record therefore proves that the writer keeps the bases distinct,
  rather than deriving that proof by changing JSON after writing it.
  Its output assignments keep the 55 output values of the earlier hand-made record (at
  `85a3cc527a28`, read from run 47251097814's `changes` log as that file's history describes);
  each value is handed through the real changes-output writer, the new `base` output carries B,
  and the scope outputs a merge group's own run writes empty (`requested_jobs`, `refusal`,
  `same_head_run`, `merge_group_base`, `merge_group_event_base`) are handed on empty. Made on
  2026-12-06 by:

  ```bash
  path=.github/scripts/testdata/ci-replacement/zip-15805860071/merge-group-work.json
  git show "85a3cc527a28:$path" > old.json
  mapfile -d '' -t kept < <(jq -j '.changes.outputs | to_entries[] | "\(.key)=\(.value)\u0000"' old.json)
  .github/scripts/ci-replacement-record.test-helper.sh "$path" \
    3333333333333333333333333333333333333333 6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1 \
    6e0db2eea80679b38125c53b1e5b428a8f0ea3d9 "${kept[@]}" \
    requested_jobs= refusal= same_head_run= merge_group_base= merge_group_event_base=
  jq --indent 2 . "$path" > formatted.json && mv formatted.json "$path"
  ```

  The last line only lays the writer's one-line JSON out; `biome format` (2.5.15) leaves the result
  unchanged. The `replacement-callers` group of `wait-in-place.test.sh` independently produces a
  fresh B/H1 record through the same helper on every run.

  Every other record a case needs (another base, event base or head, a
  `changes.result` that is not `success`, every flag `true`, a record that is no JSON, a zip
  without the file) the case builds in its own temporary directory from this one: an artifacts
  list copied from `artifacts-one.json` and a `zip-15805860071/` directory beside it, which the
  stand-in `gh` answers as it answers this directory. So no such variant is a file here.

- `classes-47251097814.json` and `classes-46755306161.json`: maps for `ci_router_outputs.py
  --classifier` and for `ci-replacement.test.sh`, the stand-in classifier's answers. They follow
  INFRA-7845's plan, "Proof on the real surface": on run 47251097814 `test / test` gives
  `outside`, on run 46755306161 `dispatch-browser / shard (3)` gives `outside`. Each map classes
  every job of each work the cases name, since a selector may class each job of a work and a job
  the map leaves out makes the stand-in exit 1. On run 47251097814 those are the jobs of `test`,
  `lint` and `changes`: `lint / lint`, `lint / private-names` and `changes` are classed `success`,
  their conclusions in `jobs-47251097814.json`, and `test / tooling-checks`, which that file gives
  `skipped`, `failure`, the answer of `classify` for a skipped job (its row CL3). On run
  46755306161 they are the jobs of `dispatch-browser`: every one that `jobs-46755306161.json` gives
  `success` is classed `success`, and `dispatch-browser / merge`, which failed after the lost shard
  alone, `failure`: INFRA-7837 removed the merge job, and with it the row CL9b that classed that
  very job `outside` (dispatch://INFRA-7844/comment/675d7946-0218-4405-a33a-21e553f21b78), so the
  real classifier now gives it CL10. Both maps were completed by hand on 2026-12-06 from those two
  files; the merge job's class was changed on the same day with that decision.

- `history/`: no file. The case of a cancelled `changes` (plan, Trace, "when `changes` was
  cancelled") builds the commits B, H1 and H2 in a temporary repository itself and hands it to
  `ci_router_outputs.py --history`.

## Real writer-to-selector proofs vs synthetic selector component inputs

No record of a lost `changes` is a file here either. `ci-replacement.test.sh` runs
`.github/scripts/ci-replacement-record.test-helper.sh --capture-rows=<dir>`, which runs INFRA-7845's
`.github/scripts/ci-ok-replace-capture-cases.sh` unchanged, with its own checks, and keeps the record
that each producer row's real writer wrote: `changes` lost while its base step ran (`none`), while
the capture upload ran (`none`), after the capture (`changes-base`, twice: before and after the
first other base reader), and recorded run 47647512949's published `changes-base`. Publication
without acknowledgement reuses that file's after-capture producer, with F-a's one cancelled step
named as the capture step (a stated mutation of the jobs alone). The helper's header names each
row's selector inputs and stated pairings. `ci-replacement-writer-cases.sh` hands each record
unchanged to `ci-replacement.sh` with the real `ci-ok-replace.sh classify`, beside a successful
router's `changes-outputs` record from the same helper, and holds every explicit-none identity
boundary against a copy of `ci-replacement.sh` that checks identity on the committed path alone.

`ci-replacement-component-cases.sh`, also sourced by `ci-replacement.test.sh`, separately constructs
synthetic JSON inputs to test provenance/type/state refusals and isolated selector component paths
without modifying any writer-produced record or raw capture.

## Stand-ins

- `gh`: the stand-in `gh` that `ci_router_outputs.py` puts first on `PATH` in its run root, and that
  the harnesses of `ci-replacement.sh` and `ci-pull-request-runs.sh` can put first on `PATH`
  themselves. It answers the replaced run, its jobs, its artifacts list and an artifact's zip, and
  the reads and force-cancels of a pull request's runs (the layout of
  `../ci-pull-request-runs/README.md`), each from the file or directory a `CI_RUNS_GH_*` variable
  names; it hands every other call to `../ci-scope/gh`. Its header lists the variables, the routes,
  the layout and how it answers a refused read.
- `ci-ok-replace.sh`: the stand-in for INFRA-7845's `.github/scripts/ci-ok-replace.sh classify`
  until that script is on the branch. It answers from the map `CI_REPLACEMENT_CLASSES` names (one of
  the `classes-*.json` files, or a case's own) and exits 1 for a job name the map does not hold.
  `ci_router_outputs.py --classifier <map>` puts it at `.github/scripts/ci-ok-replace.sh` in its run
  root.
