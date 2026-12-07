# What this directory holds for `ci-replacement.test.sh`, and which of it is derived

The captured GitHub answers here are the canonical ones of INFRA-7845. They were captured under
`tests/ci/ci-ok-replace/` at `edbe0750` (`refs/remotes/origin/legion/INFRA-7844-old-layout`), and
that branch's `.github/scripts/testdata/ci-replacement/README.md` names them canonical.
`README.md` here is their capture record, `tests/ci/ci-ok-replace/README.md`, copied unchanged.
The four captures of it kept here are copied unchanged too, each byte for byte the file at
`edbe0750` (compared by SHA-256):

- `run-47251097814.json` and `jobs-47251097814.json`, fixture F-i of `README.md`: a `merge_group`
  run of `ci.yaml` that ended `cancelled`, and its 99 jobs, which the cases read;
- `artifacts-47251097814-ci-filters.json`, fixture F-l: one page of that run's artifacts list, as
  `gh api` prints it. No case reads it: `artifacts-47251097814-replacement.json` (below) is
  derived from it;
- `job-140956701409.log.answer`, fixture F-c: a 404 answer as `gh api -i` printed it. The stand-in
  `gh` prints its body for every refused read.

`README.md` lists other captures too, and this directory does not hold them. One of its sentences
says the captures stand outside `.github/`. That holds for `tests/ci/ci-ok-replace/`, not for these
copies, which INFRA-7843's plan (`#replacement`) puts here.

## Derived here, not captured

No run lists a `merge-group-work` artifact before INFRA-7800's producer side pull request merges
(Decision 42, option A). No run of #7520's configured graph has been captured here either. So these
files are derived from the captures. After each edit, `node_modules/.bin/biome format --write <file>`
(Biome 2.5.15) formatted the file. Formatting changes no value.

- `jobs-47251097814-entries.json`: the jobs of run 47251097814 under the names that the configured
  graph's `ci.yaml` gives them. Eleven captured jobs keep their objects, renamed, and every other job
  is left out. The lost job is the captured `test / test`, which ended `cancelled`; it becomes the
  entry `shard (x86-64-1)`:

  ```bash
  jq '[.[] | ({"changes": "changes", "test / test": "shard (x86-64-1)", "text-checks / text-checks": "shard (x86-64-2)",
      "typecheck / typecheck": "shard (arm64-1)", "dispatch-browser / binaries": "browser (alone)",
      "dispatch-browser / dashboard": "browser (embedder)", "lint / lint": "lint", "ci-filters / ci-filters": "browser-report",
      "priority-conflicts": "priority-conflicts", "pr-title": "pr-title", "ci-ok": "ci-ok"}[.name]) as $name
    | select($name != null) | .name = $name]' jobs-47251097814.json > jobs-47251097814-entries.json
  ```

- `artifacts-47251097814-replacement.json`: that run's artifacts list holding `shard-plan` (id
  15801827088) and `merge-group-work` (id 15801827089). Each is the captured `ci-filters` artifact
  object with its `id`, `name`, `url` and `archive_download_url` changed:

  ```bash
  jq '.artifacts[0] as $a | {total_count: 2, artifacts: [
      ($a | .id = 15801827088 | .name = "shard-plan" | .url = "https://api.github.com/repos/cybermonklabs/legion/actions/artifacts/15801827088" | .archive_download_url = (.url + "/zip")),
      ($a | .id = 15801827089 | .name = "merge-group-work" | .url = "https://api.github.com/repos/cybermonklabs/legion/actions/artifacts/15801827089" | .archive_download_url = (.url + "/zip"))]}' \
    artifacts-47251097814-ci-filters.json > artifacts-47251097814-replacement.json
  ```

## Made by the harness at run time

`ci-replacement.test.sh` writes these into its own temporary directory, never here. Its comments
give each command.

- A git history that stands in for GitHub's repository: main's M0 and M1, the group ahead's head G
  on M1, and this group's head H on G. Two bare origins hold main at M1, and at G once main moved.
  The record's base is M1 and its event base G.
- The replaced run: `run-47251097814.json` with `head_sha` (and `head_commit.id`) set to H. Each
  variant changes one more field: `path`, `event`, `head_branch` or `head_sha`. These are the edits
  that `edbe0750`'s `.github/scripts/testdata/ci-replacement/README.md` lists under "Derived from a
  capture, one edit each".
- The replaced run's jobs: `jobs-47251097814-entries.json` with every job but `ci-ok` ended
  `success`, and the jobs a case names lost. A lost job takes the `status`, `conclusion`, `steps` and
  times of the captured `test / test`. One variant adds a step to `ci-ok`: "Upload the record of this
  group's work", concluded `cancelled`.
- Every record, `merge-group-work.json`, derived from the format of INFRA-7845's spec v28, not
  captured: `base_sha`, `base_source` (`shard-plan`, `changes-base` or `none`), `event_base_sha`,
  `head_sha` and `changes.result`. The producer reference's record writer was read only for these
  field names; none of its code is copied.
- Every replaced shard plan, `shard-plan.json` and its `shard-plan-labels/`, derived from the
  planner's schema in `tools/bazelci/cmd/bazel-shards`'s package doc.
- Each case's artifacts list. Each is `artifacts-47251097814-replacement.json` with an artifact
  left out, marked `expired` or listed twice.

The stand-in `gh` answers an artifact's zip by zipping the directory `zip-<id>/` beside the case's
list at the time of the read. Its header gives every route and how it answers.
