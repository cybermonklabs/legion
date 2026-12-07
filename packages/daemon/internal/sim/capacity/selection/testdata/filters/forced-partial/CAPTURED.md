# forced-partial

One run of the tree's own `.github/scripts/ci-filters-generate.sh`, made in Job `infra-8194-crsel-forced-lhpng` (a Kubernetes build Job, end condition `Complete`), pod `infra-8194-crsel-forced-lhpng-9ccm9`.

| Command | Job | UTC time (`date -u +%FT%TZ`) | Seconds |
| --- | --- | --- | --- |
| `git -C /w/clone worktree add --detach /w/head 53020e4fab3e92b1c6d4bcca5e1a5b530c79f992 && (cd /w/head && bun install --frozen-lockfile) && mkdir -p /w/filters && GITHUB_OUTPUT=/w/filters/github-output CI_FILTERS_BASE=4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 /w/head/.github/scripts/ci-filters-generate.sh /w/filters/ci-filters.yaml >/w/filters/generator.log 2>&1; echo "exit $?" >>/w/filters/generator.log` | `infra-8194-crsel-forced-lhpng` | 2026-12-07T01:45:13Z | 154 |

- The command is cr-select's task line 32 with this run's commits, run by the Job's script (`job.sh`, sha256 `041d982859b308c6654645e1f7a4e8c8c2822223b4cd5fb47056dc2f40ef640c`) in a scratch worktree under `/w`. The script left CI_FILTERS_BASE_COMPUTED, GITHUB_STEP_SUMMARY, CI_FILTERS_LIMIT unset (`env -u`), set GOTOOLCHAIN=local as the changes job's Go install does, and ran the generator whatever `bun install` exited (here it exited 0, in 20 s). The UTC time is `date -u +%FT%TZ` just before the generator started; the seconds are the generator's alone.
- The clone: `git clone --filter=blob:none --no-checkout --depth=1 --no-tags https://github.com/cybermonklabs/legion.git /w/clone`, then `git fetch --filter=blob:none --depth=1 --no-tags origin <tree> <base>` by SHA (one commit deep, as the changes job's checkout is).
- Tree `53020e4fab3e92b1c6d4bcca5e1a5b530c79f992` (tree hash `a0e262ee111036da1375ee044a51d2dda84a8848`); base `4803fa099a4d9cf439f8814daa4d8f76bdf4ff65` (tree hash `866c107dae006709794417bb825fe5f0e47d1756`); base kind `event`.
- Exit status 0; precision label `forced`, from `ci-filters.yaml`'s first line: `` # FORCED: envoy_go_build, text_checks differ from the base tree's filters, so each matches every path. ``.
- Toolchain: `go version go1.27.3 linux/amd64`, Bun 1.4.4, Python 3.12.3; image mirror.gcr.io/library/ubuntu@sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391 (Ubuntu 24.04.5 LTS, x86_64); Go from go.dev by the tree's go-install-archive.sh, Bun bun-linux-x64 release asset, Node.js v22.23.5 from nodejs.org as the ubuntu-24.04-arm 20261129.199 image carries it, python3, python3-yaml and build-essential from apt. CI's changes job runs on GitHub's `ubuntu-24.04-arm` runner (image version 20261129.199.1 in the Dec 6 changes-job logs; its readme lists Node.js 22.23.5 and Python 3.12.3) with the same Go and Bun versions, on arm64. The build pool offers no arm64 class with a use rule, so this ran on x86_64; at the final head every Go architecture build constraint names amd64 and arm64 together (`(amd64 || arm64)` or its negation), so the two select the same Go files there.
- The Job printed the directory as a base64 tar.gz (sha256 `440dd0c0c0885641fd2bb5c5ed8573ed9cb6bde3e9247d667b484d90611364d5`) in its log, which was followed into the issue pod while the pod ran, and kept the same bytes in a build bucket. The Job wrote `run.json` with its own evidence under `need`; that `need` was then replaced in the issue pod by the contract's `need` member, and the evidence is the text of this file.
- `run.json` `need`: `{"kind": "forced_fixture", "repository": "cybermonklabs/legion", "run": 47636215789, "attempt": 1, "input_set": null, "tree": "53020e4fab3e92b1c6d4bcca5e1a5b530c79f992", "base": "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"}`.

The execution tree: `gh api repos/cybermonklabs/legion/actions/jobs/146039884926/logs`, captured 2026-12-07T01:19:32Z (file mtime), log sha256 `bf496a9dcf3f45bdaa43dc262d2ad1c7c364930dd821de3c7d608e4eb2773cb7`; refs/pull/7133/merge at 53020e4fab3e92b1c6d4bcca5e1a5b530c79f992, 'Merge aa98d10e into 4803fa09':
- line 25479: `` 2026-12-06T10:09:40.1166485Z [command]/usr/bin/git -c protocol.version=2 fetch --no-tags --prune --no-recurse-submodules --depth=1 origin +53020e4fab3e92b1c6d4bcca5e1a5b530c79f992:refs/remotes/pull/7133/merge ``
- line 25490: `` 2026-12-06T10:09:40.7534568Z HEAD is now at 53020e4f Merge aa98d10e175ee5c4768c4b8b2cfd6976cfb2469f into 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 ``

The base, from `.github/scripts/edited-migrations-base.sh` in the changes job: `gh api repos/cybermonklabs/legion/actions/jobs/146039884926/logs`, captured 2026-12-07T01:19:32Z (file mtime), log sha256 `bf496a9dcf3f45bdaa43dc262d2ad1c7c364930dd821de3c7d608e4eb2773cb7`; the changes job's base-reading step, which runs .github/scripts/edited-migrations-base.sh: its fetch line(s) and the base line it printed, which the generate step took as CI_FILTERS_BASE:
- line 25822: `` 2026-12-06T10:09:50.3709442Z From https://github.com/cybermonklabs/legion ``
- line 25823: `` 2026-12-06T10:09:50.3709846Z  * branch              53020e4fab3e92b1c6d4bcca5e1a5b530c79f992 -> FETCH_HEAD ``
- line 25824: `` 2026-12-06T10:09:50.3727664Z edited-migrations base: 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65, the first parent of 53020e4fab3e92b1c6d4bcca5e1a5b530c79f992, the commit this pull_request run checked out ``

The run: `gh api repos/cybermonklabs/legion/actions/runs/47636215789`, captured 2026-12-07T01:21:55Z, sha256 `eb1059fe28e8b0e48550300f6d67728d21753e0f71cd4c97bf60e0d825925525`. Recorded in `packages/daemon/internal/sim/raw/testdata/captured/github/runs-pull-request.json`.

CI's own generator on this pair: `gh api repos/cybermonklabs/legion/actions/jobs/146039884926/logs`, captured 2026-12-07T01:19:32Z (file mtime), log sha256 `bf496a9dcf3f45bdaa43dc262d2ad1c7c364930dd821de3c7d608e4eb2773cb7`; CI's own generator at this tree and base: the change touches 6 computation inputs and 2 of 131 filters differ:
- line 25875: `` 2026-12-06T10:10:13.4797487Z this change touches 6 file(s) the filters are computed with: ``
- line 25876: `` 2026-12-06T10:10:13.4804046Z   .github/actions/harness-times-upload/action.yml ``
- line 25877: `` 2026-12-06T10:10:13.4804307Z   .github/scripts/ci_filter_coverage.py ``
- line 25878: `` 2026-12-06T10:10:13.4805615Z   .github/scripts/ci_job_reads.py ``
- line 25879: `` 2026-12-06T10:10:13.4806105Z   .github/workflows/ci-job-envoy-go-build.yaml ``
- line 25880: `` 2026-12-06T10:10:13.4806346Z   .github/workflows/ci-job-lint.yaml ``
- line 25881: `` 2026-12-06T10:10:13.4806573Z   .github/workflows/ci-job-text-checks.yaml ``
- line 25883: `` 2026-12-06T10:10:13.8894761Z 2 of 131 filters differ from the base tree's; each selects every path in this run ``
- line 25884: `` 2026-12-06T10:10:13.8895493Z envoy_go_build: 0 pattern(s) only in the base tree, 1 only in this one ``
- line 25886: `` 2026-12-06T10:10:13.8896056Z text_checks: 0 pattern(s) only in the base tree, 1 only in this one ``

Why this pair: chosen among the captured ci.yaml pull_request runs (runs-pull-request.json) whose changes-job log shows a partial FORCED set: its change touches computation inputs (.github/scripts/ci_filter_coverage.py, ci_job_reads.py and four workflow files), and CI forced 2 of 131 filters (envoy_go_build, text_checks).
