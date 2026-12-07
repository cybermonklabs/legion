# merge-group-47635160871

One run of the tree's own `.github/scripts/ci-filters-generate.sh`, made in Job `infra-8194-crsel-mg160871-t2qpd` (a Kubernetes build Job, end condition `Complete`), pod `infra-8194-crsel-mg160871-t2qpd-qbwzc`.

| Command | Job | UTC time (`date -u +%FT%TZ`) | Seconds |
| --- | --- | --- | --- |
| `git -C /w/clone worktree add --detach /w/head 54d42eda5a95939a9952b44954dc50d2d9c1648b && (cd /w/head && bun install --frozen-lockfile) && mkdir -p /w/filters && GITHUB_OUTPUT=/w/filters/github-output CI_FILTERS_BASE=4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 /w/head/.github/scripts/ci-filters-generate.sh /w/filters/ci-filters.yaml >/w/filters/generator.log 2>&1; echo "exit $?" >>/w/filters/generator.log` | `infra-8194-crsel-mg160871-t2qpd` | 2026-12-07T01:40:14Z | 138 |

- The command is cr-select's task line 32 with this run's commits, run by the Job's script (`job.sh`, sha256 `041d982859b308c6654645e1f7a4e8c8c2822223b4cd5fb47056dc2f40ef640c`) in a scratch worktree under `/w`. The script left CI_FILTERS_BASE_COMPUTED, GITHUB_STEP_SUMMARY, CI_FILTERS_LIMIT unset (`env -u`), set GOTOOLCHAIN=local as the changes job's Go install does, and ran the generator whatever `bun install` exited (here it exited 0, in 6 s). The UTC time is `date -u +%FT%TZ` just before the generator started; the seconds are the generator's alone.
- The clone: `git clone --filter=blob:none --no-checkout --depth=1 --no-tags https://github.com/cybermonklabs/legion.git /w/clone`, then `git fetch --filter=blob:none --depth=1 --no-tags origin <tree> <base>` by SHA (one commit deep, as the changes job's checkout is).
- Tree `54d42eda5a95939a9952b44954dc50d2d9c1648b` (tree hash `8c3c642b1bffab3fb73fb8c50ed27bab0b44c03b`); base `4803fa099a4d9cf439f8814daa4d8f76bdf4ff65` (tree hash `866c107dae006709794417bb825fe5f0e47d1756`); base kind `event`.
- Exit status 0; precision label `forced`, from `ci-filters.yaml`'s first line: `` # FORCED: dispatch_memory, envoy_infra_build, envoy_infra_go, pi_legion, pi_legion_build differ from the base tree's filters, so each matches every path. ``.
- Toolchain: `go version go1.27.3 linux/amd64`, Bun 1.4.4, Python 3.12.3; image mirror.gcr.io/library/ubuntu@sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391 (Ubuntu 24.04.5 LTS, x86_64); Go from go.dev by the tree's go-install-archive.sh, Bun bun-linux-x64 release asset, Node.js v22.23.5 from nodejs.org as the ubuntu-24.04-arm 20261129.199 image carries it, python3, python3-yaml and build-essential from apt. CI's changes job runs on GitHub's `ubuntu-24.04-arm` runner (image version 20261129.199.1 in the Dec 6 changes-job logs; its readme lists Node.js 22.23.5 and Python 3.12.3) with the same Go and Bun versions, on arm64. The build pool offers no arm64 class with a use rule, so this ran on x86_64; at the final head every Go architecture build constraint names amd64 and arm64 together (`(amd64 || arm64)` or its negation), so the two select the same Go files there.
- The Job printed the directory as a base64 tar.gz (sha256 `91ba01d0d7246a59b71a92f8938576fdee83c7fef76150a9bb3b3ab1c96fe59f`) in its log, which was followed into the issue pod while the pod ran, and kept the same bytes in a build bucket. The Job wrote `run.json` with its own evidence under `need`; that `need` was then replaced in the issue pod by the contract's `need` member, and the evidence is the text of this file.
- `run.json` `need`: `{"kind": "recorded_run", "repository": "cybermonklabs/legion", "run": 47635160871, "attempt": 1, "input_set": null, "tree": "54d42eda5a95939a9952b44954dc50d2d9c1648b", "base": "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"}`.

The execution tree: the run's `head_sha` `54d42eda5a95939a9952b44954dc50d2d9c1648b`, from `packages/daemon/internal/sim/raw/testdata/captured/github/jobs-legion-47635160871.json`.

The base, from `.github/scripts/edited-migrations-base.sh` in the changes job: `gh api repos/cybermonklabs/legion/actions/jobs/146036500620/logs`, captured 2026-12-07T01:13:15Z, log sha256 `08dc8b4f6cc530eb6b2bb592dd501a45f77676d760461856d0f94106935b641a`; the changes job's base-reading step, which runs .github/scripts/edited-migrations-base.sh: its fetch line(s) and the base line it printed, which the generate step took as CI_FILTERS_BASE:
- line 25805: `` 2026-12-06T09:55:07.3818805Z From https://github.com/cybermonklabs/legion ``
- line 25806: `` 2026-12-06T09:55:07.3819244Z  * branch              54d42eda5a95939a9952b44954dc50d2d9c1648b -> FETCH_HEAD ``
- line 25807: `` 2026-12-06T09:55:07.3819612Z    dd5508d2..4803fa09  main       -> origin/main ``
- line 25808: `` 2026-12-06T09:55:07.3928551Z edited-migrations base: 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65, the merge base of HEAD 54d42eda5a95939a9952b44954dc50d2d9c1648b with main 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65: a merge group lands onto main, and from there it checks every entry ahead of it in the queue too ``

## changed-paths.txt

The 139 paths the paths-filter step (dorny/paths-filter) compared, one per line, in the order it listed them: the output of its `git diff --no-renames --name-status -z <base>..<head>` (log line 25941, NUL-separated status and path pairs; the statuses are dropped). Log: `gh api repos/cybermonklabs/legion/actions/jobs/146036500620/logs`, captured 2026-12-07T01:13:15Z, sha256 `08dc8b4f6cc530eb6b2bb592dd501a45f77676d760461856d0f94106935b641a`. Lines:
- line 25932: `` 2026-12-06T09:56:18.3092253Z Changes will be detected between 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 and 54d42eda5a95939a9952b44954dc50d2d9c1648b ``
- line 25940: `` 2026-12-06T09:56:18.3237728Z [command]/usr/bin/git diff --no-renames --name-status -z 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65..54d42eda5a95939a9952b44954dc50d2d9c1648b ``
- line 25943: `` 2026-12-06T09:56:18.3365183Z Detected 139 changed files ``
- line 25941: the diff's output, 139 status/path pairs (M 122, A 17).

## event.json

`action` is `checks_requested`, `labels` is empty, `draft` is false and `number` is null by the `merge_group` payload rule: GitHub's `merge_group` event has the one activity type `checks_requested` (https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#merge_group) and carries no pull request, so it has no labels, draft state or number. `base_ref` is `main`, the base branch the run's queue branch names (`gh-readonly-queue/main/…`).
