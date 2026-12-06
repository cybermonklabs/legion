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

- `jobs-47251097814.json` (99 jobs) and `jobs-46755306161.json` (115 jobs, the run of #6057's group),
  INFRA-7845's jobs file of each run:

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

## Hand-made

- `zip-15805860071/merge-group-work.json`: the plan's `merge-group-work.json`, the record of
  INFRA-7845's plan, section "The record", with the field decision 9 of this issue's plan adds:
  `{"base_sha", "event_base_sha", "head_sha", "changes": {"result", "outputs"}}`. It lies in
  `zip-15805860071/` because the stand-in `gh` answers the zip of artifact 15805860071, the one
  `artifacts-one.json` renames, with the files of that directory. Its values are run 47251097814's:
  `base_sha` is `6fe28d84…`, the `CI_FILTERS_BASE` its `changes` log prints and the base its
  `head_branch` names; `event_base_sha` is the same commit, the event's `merge_group.base_sha`,
  since the two are equal until INFRA-6699 lands; `head_sha` is the run's; `changes.result` is
  `success`, the conclusion of its `changes` job in `jobs-47251097814.json`. The API returns no
  job's outputs, so `changes.outputs` is what `ci_router_outputs.py` (at `4c4b5987`, before this
  branch changed it) computes over `ci.yaml` at the run's commit with the paths-filter step's own
  outputs from that run's `changes` log, the `FILTER` value (`toJSON(steps.filter.outputs)`) its
  lane-verdicts step prints:

  ```bash
  gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/144766717418/logs > changes.log
  gh api -H 'Accept: application/vnd.github.raw' \
    'repos/cybermonklabs/legion/contents/.github/workflows/ci.yaml?ref=6e0db2eea80679b38125c53b1e5b428a8f0ea3d9' > ci.yaml
  n=$(grep -n '^.\{28\} *FILTER: {' changes.log | head -1 | cut -d: -f1)
  { echo '{'; awk -v s=$((n + 1)) 'NR >= s { if ($0 ~ /^}/) { print "}"; exit } print }' changes.log; } > filter-outputs.json
  jq -r 'to_entries[] | "\(.key)=\(.value)"' filter-outputs.json > filter-output.txt
  sed -n '24631,25544p' changes.log | grep -o 'Filter [a-z0-9_]* = [a-z]*' | awk '{print $2": []"}' > filters.yaml
  .github/scripts/ci_router_outputs.py ci.yaml --filters filters.yaml --event merge_group \
    --sha 6e0db2eea80679b38125c53b1e5b428a8f0ea3d9 --base 6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1 \
    --ref refs/heads/gh-readonly-queue/main/pr-6861-6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1 \
    --step-outputs filter=filter-output.txt > outputs.txt
  ```

  Lines 24631 to 25544 of the log are the paths-filter step's. Each `<name>=<value>` record of
  `outputs.txt` is one output, in the order of `.jobs.changes.outputs` of that `ci.yaml`, and the
  lines after one that do not open with the next output's name are the rest of its value
  (`filter_verdicts` spans lines); a short Python script read them so, asserted that the names are
  exactly those 55 outputs, and wrote the record with `json.dumps(record, indent=2)`. T3 step 6
  replaces this file with the record INFRA-7845's writer produces (its case `work: WK5`).

  `event_base_sha` was added by hand, on 2026-12-06, as the line after `base_sha`, with the value
  of `base_sha`. Every other record a case needs (another base, event base or head, a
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
  alone, `outside`, as INFRA-7845's plan classes it (its row CL9b, from that very job). Both were
  completed by hand on 2026-12-06 from those two files.

- `history/`: no file. The case of a cancelled `changes` (plan, Trace, "when `changes` was
  cancelled") builds the commits B, H1 and H2 in a temporary repository itself and hands it to
  `ci_router_outputs.py --history`.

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
