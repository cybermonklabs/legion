# merge-group-44994579769: the filters its changes job read

Run 44994579769 (`merge_group`, `.github/workflows/ci.yaml`, attempt 1) ran at tree `58f30a673a598aa1a7f8be5d1e7c351cbb149335`, the run's `head_sha` (`packages/daemon/internal/sim/raw/testdata/captured/github/jobs-reported-44994579769.json`). That tree has no `.github/scripts/ci-filters-generate.sh`: `gh api 'repos/cybermonklabs/legion/contents/.github/scripts/ci-filters-generate.sh?ref=58f30a673a598aa1a7f8be5d1e7c351cbb149335'` answered `404 Not Found` (2026-12-07T01:13Z). Its changes job ran no generator: its `dorny/paths-filter` step read the committed `.github/ci-filters.yaml`. So no generator run exists for this tree, and none was made.

| File | Command | Job | UTC time (`date -u +%FT%TZ`) | Seconds |
| --- | --- | --- | --- | --- |
| ci-filters.yaml | `git show 58f30a673a598aa1a7f8be5d1e7c351cbb149335:.github/ci-filters.yaml` in a scratch bare repository after `git init --bare; git fetch --filter=blob:none --depth=1 --no-tags https://github.com/cybermonklabs/legion.git 58f30a673a598aa1a7f8be5d1e7c351cbb149335` | none (a read in the issue pod; no generator run) | 2026-12-07T01:24:31Z | none |

- `ci-filters.yaml` is the blob's bytes: blob `b2e4b117fb450520d28a90cc6992bfa51ed5730c` (`git rev-parse 58f30a67…:.github/ci-filters.yaml`; `git hash-object` of the file gives the same), 147037 bytes, sha256 `227dc1ac405a1c4e25b43fea0ca576962c24eb73cdd7d311e2858d1fb32285e2`. Tree hash `9b0a8f2457a47a2f34b2b00a5c2e8d9898a8caf9`.
- `run.json` says `precision_label` and `base_kind` `committed`, with `base_commit`, `base_tree_hash`, `generator_blobs`, `toolchain`, `environment`, `exit_status` and `seconds` null, since no run was made. Its `need`: `{"kind": "recorded_run", "repository": "cybermonklabs/legion", "run": 44994579769, "attempt": 1, "input_set": null, "tree": "58f30a673a598aa1a7f8be5d1e7c351cbb149335", "base": null}`.

The read, from the changes job's log: `gh api repos/cybermonklabs/legion/actions/jobs/137122732300/logs`, captured 2026-12-07T01:13:19Z, log sha256 `2bf838553f4386c515f61f84215a0292f75d1d31d3485c54b9fa47e35f1bebc6`; the changes job checked out 58f30a67 and its dorny/paths-filter step read `filters: .github/ci-filters.yaml`; no generator step ran:
- line 17: `` 2026-11-22T06:37:51.9389295Z Image: ubuntu-24.04-arm ``
- line 18: `` 2026-11-22T06:37:51.9389914Z Version: 20261116.188.1 ``
- line 162: `` 2026-11-22T06:37:52.9856428Z [command]/usr/bin/git -c protocol.version=2 fetch --no-tags --prune --no-recurse-submodules --depth=1 origin +58f30a673a598aa1a7f8be5d1e7c351cbb149335:refs/remotes/origin/gh-readonly-queue/main/pr-4812-7a56b1c7eeeb9acfc66e1bc4f1b6b0efb79854b5 ``
- line 164: `` 2026-11-22T06:38:03.3527174Z  * [new ref]         58f30a673a598aa1a7f8be5d1e7c351cbb149335 -> origin/gh-readonly-queue/main/pr-4812-7a56b1c7eeeb9acfc66e1bc4f1b6b0efb79854b5 ``
- line 179: `` 2026-11-22T06:38:04.2715574Z [command]/usr/bin/git log -1 --format=%H ``
- line 180: `` 2026-11-22T06:38:04.2743478Z 58f30a673a598aa1a7f8be5d1e7c351cbb149335 ``
- line 209: `` 2026-11-22T06:38:04.4177528Z ##[group]Run dorny/paths-filter@ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d ``
- line 212: `` 2026-11-22T06:38:04.4179260Z   filters: .github/ci-filters.yaml ``

Absent files, and why:

- `ci-filters.computed.yaml` and `ci-filters.computed.yaml.inputs`: the generator writes them, and this tree has no generator.
- `github-output`: the generator writes `every_filter=true` there only when it falls open; no generator ran.
- `generator.log`: no generator ran, so there is no log of one.

## changed-paths.txt

The 22 paths the paths-filter step (dorny/paths-filter) compared, one per line, in the order it listed them: the output of its `git diff --no-renames --name-status -z <base>..<head>` (log line 294, NUL-separated status and path pairs; the statuses are dropped). Log: `gh api repos/cybermonklabs/legion/actions/jobs/137122732300/logs`, captured 2026-12-07T01:13:19Z, sha256 `2bf838553f4386c515f61f84215a0292f75d1d31d3485c54b9fa47e35f1bebc6`. Lines:
- line 280: `` 2026-11-22T06:38:04.5683977Z Changes will be detected between 7a56b1c7eeeb9acfc66e1bc4f1b6b0efb79854b5 and 58f30a673a598aa1a7f8be5d1e7c351cbb149335 ``
- line 293: `` 2026-11-22T06:38:04.8485777Z [command]/usr/bin/git diff --no-renames --name-status -z 7a56b1c7eeeb9acfc66e1bc4f1b6b0efb79854b5..58f30a673a598aa1a7f8be5d1e7c351cbb149335 ``
- line 296: `` 2026-11-22T06:38:04.8541972Z Detected 22 changed files ``
- line 294: the diff's output, 22 status/path pairs (M 16, A 6).

## event.json

`action` is `checks_requested`, `labels` is empty, `draft` is false and `number` is null by the `merge_group` payload rule: GitHub's `merge_group` event has the one activity type `checks_requested` (https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#merge_group) and carries no pull request, so it has no labels, draft state or number. `base_ref` is `main`, the base branch the run's queue branch names (`gh-readonly-queue/main/…`).
