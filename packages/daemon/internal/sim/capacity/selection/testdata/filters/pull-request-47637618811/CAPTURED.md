# pull-request-47637618811

One run of the tree's own `.github/scripts/ci-filters-generate.sh`, made in Job `infra-8194-crsel-pr618811-pxqjw` (a Kubernetes build Job, end condition `Complete`), pod `infra-8194-crsel-pr618811-pxqjw-2ss99`.

| Command | Job | UTC time (`date -u +%FT%TZ`) | Seconds |
| --- | --- | --- | --- |
| `git -C /w/clone worktree add --detach /w/head 8c3993daccf68961769fd461e23f277b5d81d61c && (cd /w/head && bun install --frozen-lockfile) && mkdir -p /w/filters && GITHUB_OUTPUT=/w/filters/github-output CI_FILTERS_BASE=4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 /w/head/.github/scripts/ci-filters-generate.sh /w/filters/ci-filters.yaml >/w/filters/generator.log 2>&1; echo "exit $?" >>/w/filters/generator.log` | `infra-8194-crsel-pr618811-pxqjw` | 2026-12-07T01:44:57Z | 75 |

- The command is cr-select's task line 32 with this run's commits, run by the Job's script (`job.sh`, sha256 `041d982859b308c6654645e1f7a4e8c8c2822223b4cd5fb47056dc2f40ef640c`) in a scratch worktree under `/w`. The script left CI_FILTERS_BASE_COMPUTED, GITHUB_STEP_SUMMARY, CI_FILTERS_LIMIT unset (`env -u`), set GOTOOLCHAIN=local as the changes job's Go install does, and ran the generator whatever `bun install` exited (here it exited 0, in 10 s). The UTC time is `date -u +%FT%TZ` just before the generator started; the seconds are the generator's alone.
- The clone: `git clone --filter=blob:none --no-checkout --depth=1 --no-tags https://github.com/cybermonklabs/legion.git /w/clone`, then `git fetch --filter=blob:none --depth=1 --no-tags origin <tree> <base>` by SHA (one commit deep, as the changes job's checkout is).
- Tree `8c3993daccf68961769fd461e23f277b5d81d61c` (tree hash `4af1c23a04b8ca106384027899cc1931688e40e6`); base `4803fa099a4d9cf439f8814daa4d8f76bdf4ff65` (tree hash `866c107dae006709794417bb825fe5f0e47d1756`); base kind `event`.
- Exit status 0; precision label `precise`, from `ci-filters.yaml`'s first line: `` # Every filter of .github/workflows/ci.yaml's changes job, computed by `.github/scripts/check-ci-filters.sh generate` from ``.
- Toolchain: `go version go1.27.3 linux/amd64`, Bun 1.4.4, Python 3.12.3; image mirror.gcr.io/library/ubuntu@sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391 (Ubuntu 24.04.5 LTS, x86_64); Go from go.dev by the tree's go-install-archive.sh, Bun bun-linux-x64 release asset, Node.js v22.23.5 from nodejs.org as the ubuntu-24.04-arm 20261129.199 image carries it, python3, python3-yaml and build-essential from apt. CI's changes job runs on GitHub's `ubuntu-24.04-arm` runner (image version 20261129.199.1 in the Dec 6 changes-job logs; its readme lists Node.js 22.23.5 and Python 3.12.3) with the same Go and Bun versions, on arm64. The build pool offers no arm64 class with a use rule, so this ran on x86_64; at the final head every Go architecture build constraint names amd64 and arm64 together (`(amd64 || arm64)` or its negation), so the two select the same Go files there.
- The Job printed the directory as a base64 tar.gz (sha256 `4a0383ad0e4a47717018f3c2f20d3137e1079c774065589a2dae893af40c1000`) in its log, which was followed into the issue pod while the pod ran, and kept the same bytes in a build bucket. The Job wrote `run.json` with its own evidence under `need`; that `need` was then replaced in the issue pod by the contract's `need` member, and the evidence is the text of this file.
- `run.json` `need`: `{"kind": "recorded_run", "repository": "cybermonklabs/legion", "run": 47637618811, "attempt": 1, "input_set": null, "tree": "8c3993daccf68961769fd461e23f277b5d81d61c", "base": "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"}`.

The execution tree: `gh api repos/cybermonklabs/legion/actions/jobs/146044336960/logs`, captured 2026-12-07T01:12:04Z, log sha256 `fccd95917886e18c99428e1663f4bf7acd298dbc4cd9c6fd9013dc8a834d5bb1`; refs/pull/6328/merge at 8c3993daccf68961769fd461e23f277b5d81d61c, 'Merge 4e48e28d into 4803fa09':
- line 25487: `` 2026-12-06T10:29:56.2789523Z [command]/usr/bin/git -c protocol.version=2 fetch --no-tags --prune --no-recurse-submodules --depth=1 origin +8c3993daccf68961769fd461e23f277b5d81d61c:refs/remotes/pull/6328/merge ``
- line 25489: `` 2026-12-06T10:29:56.6909094Z  * [new ref]           8c3993daccf68961769fd461e23f277b5d81d61c -> pull/6328/merge ``
- line 25496: `` 2026-12-06T10:29:56.8383363Z [command]/usr/bin/git checkout --progress --force refs/remotes/pull/6328/merge ``
- line 25498: `` 2026-12-06T10:29:57.1341515Z HEAD is now at 8c3993da Merge 4e48e28ddaf356d73ce682f1f89ac35e126c4f71 into 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 ``
- line 25501: `` 2026-12-06T10:29:57.1492131Z 8c3993daccf68961769fd461e23f277b5d81d61c ``

The base, from `.github/scripts/edited-migrations-base.sh` in the changes job: `gh api repos/cybermonklabs/legion/actions/jobs/146044336960/logs`, captured 2026-12-07T01:12:04Z, log sha256 `fccd95917886e18c99428e1663f4bf7acd298dbc4cd9c6fd9013dc8a834d5bb1`; the changes job's base-reading step, which runs .github/scripts/edited-migrations-base.sh: its fetch line(s) and the base line it printed, which the generate step took as CI_FILTERS_BASE:
- line 25830: `` 2026-12-06T10:30:09.2459390Z From https://github.com/cybermonklabs/legion ``
- line 25831: `` 2026-12-06T10:30:09.2459836Z  * branch              8c3993daccf68961769fd461e23f277b5d81d61c -> FETCH_HEAD ``
- line 25832: `` 2026-12-06T10:30:09.2485642Z edited-migrations base: 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65, the first parent of 8c3993daccf68961769fd461e23f277b5d81d61c, the commit this pull_request run checked out ``

The run: `gh api repos/cybermonklabs/legion/actions/runs/47637618811`, captured 2026-12-07T01:11:41Z, sha256 `5f328dd3e700764c6025e71c148adcaf68f4b988b7067633b45a1e11f0a26fe7`. run_attempt is 2 now; the changes job ran in attempt 1 (captured jobs file jobs-rerun-47637618811.json).

## changed-paths.txt

The 73 paths the paths-filter step (dorny/paths-filter) compared, one per line, in the order it printed them: it read them from the GitHub API (`listFiles` of pull request 6328) and printed each as `[status] path` on log lines 25940-26012; the statuses are dropped (modified 71, added 2). Log: `gh api repos/cybermonklabs/legion/actions/jobs/146044336960/logs`, captured 2026-12-07T01:12:04Z, sha256 `fccd95917886e18c99428e1663f4bf7acd298dbc4cd9c6fd9013dc8a834d5bb1`. Lines:
- line 25937: `` 2026-12-06T10:30:39.3627296Z ##[group]Fetching list of changed files for PR#6328 from GitHub API ``
- line 25939: `` 2026-12-06T10:30:39.9570334Z Received 73 items ``
- line 26014: `` 2026-12-06T10:30:39.9605331Z Detected 73 changed files ``

## event.json

Pull request 6328 as it stood at the run's `created_at`, 2026-12-06T10:17:06Z (attempt 2 reruns attempt 1's event, so the event is the one at `created_at`). Sources: the timeline `gh api --paginate 'repos/cybermonklabs/legion/issues/6328/timeline?per_page=100'` (captured 2026-12-07T01:46:46Z, sha256 `c5e2787aa7d98c52e52e715dbfd6a21e1c1b7d3b9fe6e1c2fee6f69249e918a4`, 114 events) and `gh api repos/cybermonklabs/legion/pulls/6328` (captured 2026-12-07T01:47:09Z, sha256 `5d4b9fb7639eb2582a720f69093013242809921c9322e156ef0880e85a2a22ea`).
- `action` `synchronize`: the pull request was opened on 2026-11-29T18:27:04Z (the pull request read's `created_at`), and the timeline's `committed` events 106 and 107 (by position in the listing) add 98f3048fee4502d9f75750e56c8aa7ec9087a548 (committer date 2026-12-06T10:16:40Z) and then 4e48e28ddaf356d73ce682f1f89ac35e126c4f71 (committer date 2026-12-06T10:16:42Z), the run's `head_sha`, to its head 24 s before the run; no `reopened`, `closed` or `head_ref_force_pushed` event is in the timeline. A new commit on an open pull request's head is the `synchronize` activity.
- `labels` empty: the timeline holds no `labeled` or `unlabeled` event, and the pull request read lists no label.
- `draft` false: the timeline holds no `convert_to_draft` or `ready_for_review` event, and the pull request read says `draft` false, so it was not a draft at the event.
- `number` 6328 and `base_ref` `main`: the run's `pull_requests` entry (number 6328, base ref `main`) and the pull request read.
- The timeline's event kinds: added_to_merge_queue 5, commented 10, committed 62, cross-referenced 2, mentioned 2, removed_from_merge_queue 5, reviewed 27, subscribed 1.
