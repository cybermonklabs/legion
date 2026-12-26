# Oh My Pi's Bun build

This branch, `legion/INFRA-8096-bun-build` of cybermonklabs/legion, builds the Bun that Oh My Pi ships. It is an orphan
branch: it holds only `.github/workflows/omp-bun.yml` and this directory, and shares no history with legion's `main`.
A push runs `omp-bun.yml`, which checks out the cybermonklabs/bun commit in `target.json`, builds on GitHub's hosted
runners, and compares the result with official Bun 1.4.5 (BUN-REL, tag `bun-v1.4.5`, commit
`a7733435cf40429e3b35c36072769df2052b80f1`). The run publishes nothing. `publish.sh`, run from the pod after its
output scan, makes the cybermonklabs/bun release `omp-bun-1.4.5-<first 12 hex of the Bun commit>`. Oh My Pi pins each
archive by SHA-256.

## Where it runs

`omp-bun.yml` runs on a push to `legion/INFRA-8096-bun-build` only; it has no tag trigger, no `workflow_dispatch` and
no other branch. Nothing else runs on that push: the branch carries no other workflow file, and no workflow of legion's
`main` has a push trigger that matches it. A pull request from this branch would start legion's pull-request
workflows, so none is ever opened.

Every job runs with the generated job token alone, with `contents: read` and every other scope none, declared at the
top of the workflow and on each job. No job reads a repository, organisation or Environment secret, writes to
cybermonklabs/legion, or holds a credential that can publish; uploading artifacts needs none of those. cybermonklabs/bun
is public, so the job token reads it.

## The target file

`target.json` is a JSON object. It accepts only `mode`, `commit`, and, on the Linux builds Job route, `job`.
Duplicate keys fail. `mode` is `stub`, `member` or `port`; `commit` is a full lowercase 40-hex cybermonklabs/bun commit.
The initial target is:

```json
{"mode": "stub", "commit": "a7733435cf40429e3b35c36072769df2052b80f1"}
```

Stub targets name BUN-REL's commit and no other, so their trees hold no member-only capability tests. Member targets
name the member's head. Port targets name the capabilities ported onto upstream `main`; they publish nothing.
`target.sh read` validates the whole file before printing any fields, and prints BUN-REL's commit as `OMP_BUN_REL`
beside the mode and the Bun commit; `publish.sh` takes BUN-REL's commit from there. The `mode` job fails on invalid
data, and no build or test starts. Neither the branch name nor `GITHUB_SHA` chooses the mode or Bun commit.

On the Job route, add this object to a member target; a target that names a Job on BUN-REL's own commit is refused.
Replace each placeholder with its recorded value:

```json
"job": {
  "name": "<Job name>",
  "uid": "<Job UUID>",
  "scripts_commit": "<40-hex legion scripts commit>",
  "asset": {
    "name": "bun-linux-x64.zip",
    "url": "https://github.com/cybermonklabs/bun/releases/download/omp-bun-1.4.5-<first 12 hex>/bun-linux-x64.zip",
    "sha256": "<64-hex archive SHA-256>"
  }
}
```

The URL must name that commit's release tag and `bun-linux-x64.zip`. The hosted Linux job downloads this public
asset without a bucket credential. It records the Job's name, uid and scripts commit; the verdict records that scripts
commit beside the later run's branch commit. A change to the workflow or scripts gets a green stub run before a build.

## Jobs

The job names are the check-run names GitHub shows.

The jobs run one at a time: mode, Linux build, Darwin build, Linux tests, then Darwin tests.

- `mode` reads `target.json` with `target.sh read`, prints its fields, and passes them to the build and test jobs.
- `build linux-x64` (`ubuntu-24.04`) and `build darwin-arm64` (`macos-15`) check out this branch's commit as `tool/`
  (this directory only) and cybermonklabs/bun at `OMP_TREE_SHA` as `tree/`, both with `persist-credentials: false`.
  Right after the checkout, `target.sh check tree <commit>` prints the commit `tree/` holds and stops the job unless it
  is `OMP_TREE_SHA`. The job then frees disk, installs the toolchain that `tree/` pins (`setup-toolchain.sh`), and
  builds with `build.sh`:
  `GITHUB_SHA=<commit> node scripts/build.ts --profile=release --ci=on --os=<os> --arch=<arch> [--abi=gnu] --canary=off`.
  `build.sh` checks again that `tree/` holds `<commit>`, and sets the variable in the shell so that `Bun.revision` is
  the checked-out commit, never this branch's. Where the job's cgroup v2
  CPU quota (`/sys/fs/cgroup/cpu.max`, rounded up to whole CPUs) is below `nproc`, the command also gets
  the `-j` ninja would choose on that many CPUs (2 for one, 3 for two, else the quota + 2, so a 4-CPU quota runs 6
  jobs as a 4-CPU runner does), which build.ts passes on to ninja; otherwise ninja runs its default. `build-info.txt`
  records which, with the quota and CPU-count command. Every mode configures with `--configure-only` first.
  It downloads the prebuilt WebKit named in `build.ninja`, records its URL and SHA-256, and gives those bytes to a
  source build. Stub mode then downloads BUN-REL's pinned ZIP for the host; the Job route downloads the target's public
  Linux ZIP. Both use the same download, archive-name, SHA-256 and `Bun.revision` checks. A downloaded primary ZIP is
  kept byte for byte. Linux also packs the same binary as `bun-linux-x64-baseline.zip`, as the source-build route does.
  Right before the build, a step checks the runner against the measured build's bounds (see "Measurements"), in every
  mode, and stops the job, naming the bound, when the runner falls short of one or the build would run with another
  parallelism than the measured one.
  Artifact `bun-<platform>` holds every archive, baseline included, and `build-info.txt`: per-name archive SHA-256,
  Bun commit, mode, run identity, versions, WebKit identity, command and parallelism.
- `test linux-x64` and `test darwin-arm64` check out and verify the same Bun commit, verify the downloaded ZIP against
  the build job's SHA-256, and require `Bun.revision` to match the target in every mode, stub included.
  `choose-list.sh <mode>` selects the list: member uses `own-tests.txt` or, until it exists, `candidate-tests.txt`;
  port requires `port-tests.txt`; stub always uses `candidate-tests.txt`, even when either other list exists.

There is no publish job: no job of the run can write to cybermonklabs/bun, and the release is made by hand.

## No caches

The run restores and saves no Actions cache, so it takes nothing from cybermonklabs/legion's cache quota, which
legion's own CI uses. Every build starts cold, as a release build does: it installs its toolchain and fills ccache from
nothing. ccache still runs inside the build, and its statistics stay in the build's log artifact.

## The test jobs

Each job runs the list selected above and also `js/bun/loader/` when it exists under `tree/test/`. Entries are paths
relative to `test/`, matched by substring as `scripts/runner.node.ts` matches positional filters.
`candidate-tests.txt` inventories Bun's tests touched by the member. The candidates that pass BUN-REL become the
nonempty frozen `own-tests.txt`; later changes may add entries but remove none. `port-tests.txt` is supplied when a
port target is prepared; a missing port list fails instead of falling back.

The job removes `tree/test/parallel-allowlist.json`, so that no file runs in the runner's parallel batch, whose
failures count as passes when a solo rerun passes. It runs the list with official Bun 1.4.5 (the base side), then with
the build (the build side), on the same runner and checkout, each time as
`node scripts/runner.node.ts --exec-path <bun> --retries=0 --vendor=false --results-json <file> --junit --junit-temp-dir <name> <entries>`
with `CI` set and `BUN_LOADER_TWIN_EXE` naming the base side's Bun, on which the loader tests run their native twins.
Each file's outcome comes from `--results-json`, and test names from the runner's JUnit files. Every
call's log must say `test/parallel-allowlist.json not loaded` and must show no batch phase, or the job fails. A list
that names `test/internal/parallel-allowlist.test.ts` gets a failure on both sides by design, because that test reads
the removed file.

The job passes when every listed file and test meets this rule (`compare.ts` applies it):

- A file under `js/bun/loader/` is a capability test. It fails on official Bun by design, so it is judged on the build
  alone and must pass there.
- Any other file must pass on the build wherever it passes on the base side.
- A file that passes on the base side and fails on the build side gets five fresh reruns on each side; the pair of runs
  that picked it does not count, and reruns are counted per side after it. It counts against the build, and fails the
  job, when a one-sided Fisher exact test of its build-side failures against its base-side failures gives p < 0.01;
  five build-side failures against none on the base side gives p = 1/252. When the build side failed more often without
  reaching that, it gets twenty more reruns on each side and is judged on all twenty-five the same way. After those, a
  test whose base side never failed and whose p is at least 0.01 and below 0.05 (5 or 6 of 25 against none) is
  borderline: it fails the job and is listed apart with its counts for the Bun member's reviewer, not as refused, so a
  later head's run judges it again. Otherwise it is listed as flaky with both counts.
- A file that fails on both sides gates nothing by itself. Its tests are compared by position, and a test that passes
  at the base and fails (or is missing) on the build is judged by the rerun rule above.
- A test's position is its describe path, then the line it was declared on, then its name with every run of digits
  masked. Tests of one describe path declared on one line whose masked names are equal (`test.each`, a loop, a name
  that holds a random port) are judged as one group: it passes when every member passes and fails when any fails.
- If the two sides' test lists for a file differ in length, in a masked name or in a group's size, or a rerun's list
  differs from that side's list, the file gives no result. That is a failed setup: it fails the job and is listed apart
  from refusals, never as a pass or as flaky. Capability tests are exempt, since official Bun cannot load them.
- A side's test list of a file is its first JUnit list: the first run's, or, when the runner wrote none for the file
  (as when its per-file timeout kills it), the first rerun's that has one. A file with no build-side list gets the five
  fresh reruns and is then refused if only the base side has a list, recorded as failing on both sides if neither ever
  has one, and otherwise judged as above, per file if it passes at the base; a file with no base-side list gives no
  result when a test fails in the build side's list, and is judged per file otherwise.
- A failing `beforeAll` or `afterAll` hook gives no result when it fails on the build side only. When it fails on both
  sides, the file is recorded as failing on both and decides nothing. A hook that fails on the base side alone leaves
  the file a base-side failure when the build passes, and gives no result when the build fails, since that failure has
  no base result to compare with.
- A file that fails on the base side alone is recorded and not rerun.
- A side that lacks an outcome for a file it was given fails the job, as does an entry that names no file the runner
  runs. A file that `test/expectations.txt` takes out of the run on that platform is recorded as skipped on both sides.

Before the comparison, a self-check step plants eighteen files, `p1-…` to `p18-…`, under
`tree/test/js/omp-ci-self-check/`, runs them through the same comparison, and removes them. They act only while
`OMP_CI_SELF_CHECK`, which only the self-check sets, names a directory, where a plant counts its runs on each side
(the run that picked it is run 1). The job fails unless each gets exactly its verdict and its reruns on each side:

| Plant | Planted | Verdict | Reruns per side |
| --- | --- | --- | --- |
| P1 | fails on every build-side run | refused, 5/5 against 0/5 | 5 |
| P2 | fails on the first build-side run only | flaky | 5 |
| P3 | fails on the first two build-side runs | flaky, 1/5 then 1/25 | 25 |
| P4 | fails on every odd build-side run | refused, 2/5 then 12/25 | 25 |
| P5 | fails on both sides, and one test fails on every build-side run | that test refused at its position, 5/5 | 5 |
| P6 | fails on build-side runs 1, 2, 8, 13, 18 and 23 | borderline, 5/25 against 0/25, p ≈ 0.025 | 25 |
| P7 | fails on both sides, writes no JUnit on its first build-side run, then has a test that passes at the base and fails on every build-side rerun | that test refused at its position, 5/5 | 5 |
| P8 | passes at the base, and writes no JUnit on any build-side run | refused, 5/5 | 5 |
| P9 | writes no JUnit on either side | failing on both sides, deciding nothing | 5 |
| P10 | is not a test file, so it gets no outcome | refused | 0 |
| P11 | names its test after the side it runs on | no result | 0 |
| P12 | registers an extra test on the build side only | no result | 0 |
| P13 | fails on both sides, and the middle one of three tests on one line fails on every build-side run | the group refused, 5/5 | 5 |
| P14 | has a `beforeAll` that fails on the build side only | no result | 0 |
| P15 | has a `beforeAll` that fails on the base side only, and a test that fails on the build side | no result | 0 |
| P16 | fails on both sides, and its one-line group has one more member on the build side | no result | 0 |
| P17 | writes no JUnit on the base side, and on the build side writes JUnit with one failing test | no result | 0 |
| P18 | as P7, but the build side's reruns register one extra test before the one that fails | no result | 1 |

### Attempts and the record

A test job that fails for a cause outside the test outcomes (a lost runner, a failed download, a cancelled job) may
run again as a new attempt in the same run, which reuses the built zips. Every attempt keeps its
outcomes as the artifact `test-<platform>-attempt-<n>`: `self-check/` and `comparison/` hold each runner call's
`--results-json` file, JUnit directory and log, and `verdict.json` and `verdict.md` give each file's verdict and why.
A later attempt downloads the earlier attempts' artifacts, and every file or test that an earlier attempt refused stays
refused, so a later green attempt never replaces a refusal, and a run with a refusal in any attempt is not published.
To read the record of a run, read every `test-<platform>-attempt-<n>/comparison/verdict.json` of it, not only the last.

## Measurements

Every job records its wall time, peak memory and free disk with `measure.sh`, under the workflow, job and check-run
names, the repository, the run id, the attempt, this branch's commit and the Bun commit. Each job's step summary shows
the record. A build job keeps it in the
artifact `build-log-<platform>-attempt-<n>` with ninja's log, the build timings page, the memory samples, ccache's
statistics and `build-info.txt`. That step runs even when the build fails or runs out of time, so a build that does not
fit its runner still leaves its progress and measurements.

The build jobs bind what the first source build, run 50651561659 of BUN-REL's own commit, measured on each standard
runner. On `ubuntu-24.04` (4 CPUs, 15.6 GiB, 110.2 GiB free before the build) it peaked at 8680 MiB of memory and used
3.3 GiB of disk; on `macos-15` (3 CPUs, 7.0 GiB, 61.5 GiB free) it peaked at 5471 MiB and used 4.6 GiB. Each job's
`OMP_MEASURED_*` variables hold those values. Right before the build, a step stops the job unless the runner has:

- the measured CPU count, as `build.sh` reads it, and no CPU quota that `build.sh` would turn into a `-j`: ninja's
  default follows the CPU count, so any other count or a quota gives another parallelism than the one measured;
- total memory at least a quarter above the measured peak (10850 MiB on Linux, 6838 MiB on macOS);
- free disk at least twice what the build used (6758 MiB on Linux, 9420 MiB on macOS).

The build step's timeout is 50 minutes, twice the longer measured build step (22m40s, macOS; Linux took 20m28s).
Each build job's timeout is that plus twice the measured time of its other steps, rounded up to 5 minutes: 65 minutes
for Linux (6m36s of other steps) and 55 for macOS (2m14s), so the steps after a timed-out build still keep its log.

## Checks before a push

Use a checkout of the exact commit to be pushed. Save the reading before any job starts:

```sh
python3 omp-ci/read-permissions.py . HEAD
agent-secrets PRIVATE_NAME_TERMS -- omp-ci/private-names-scan.sh pre-push .
agent-secrets PRIVATE_NAME_TERMS -- omp-ci/private-names-scan.sh bun-member <bun checkout> bun-v1.4.5..<member head>
```

The permission reader prints top-level and per-job scopes, secret, variable and Environment references, actions, and
write commands. It refuses a scope other than `contents: read`, a secret, an Environment, a reusable workflow, an
unrecognised action or a GitHub write command. Artifact upload is allowed. It needs Python 3 and PyYAML.

The text scanner uses the pinned, unchanged `check-private-names.sh` from legion `main` at
`b13e819d57758044a6879fb02979b07cb6a8e333`. Set `OMP_PRIVATE_NAMES_CHECK` to a trusted scratch copy; no job receives
the terms. The `pre-push` mode checks every committed tree and message, author, committer and the branch name.
`bun-member` checks each changed file and message above the official base, not untouched upstream files.
The issue key inside either branch name is allowed.

## Scan downloaded outputs

First run the small selector and archive fixtures. The archive tests use a placeholder term, never the deployment's
term list:

```sh
OMP_PRIVATE_NAMES_CHECK=<trusted check-private-names.sh> python3 omp-ci/check-output-names.test.py
```

Download a run without a publishing token, using the role's own `gh` configuration for cybermonklabs/legion. Run
`download-run.sh` outside any git checkout, or in a checkout without `extensions.worktreeConfig`: `legion gh` sends
nothing from a checkout whose worktrees each keep their own configuration.

```sh
run=<run id>
work=$(mktemp -d)
omp-ci/download-run.sh "$run" "$work/download"
agent-secrets PRIVATE_NAME_TERMS -- python3 omp-ci/check-output-names.py \
  --check "$OMP_PRIVATE_NAMES_CHECK" --record "$work/output-scan.json" \
  "$work/download/artifacts/"*.zip "$work/download/logs/"*.zip
```

`download-run.sh` keeps outer Actions artifact ZIPs and every attempt's logs ZIP; it checks each artifact's API digest.
`check-output-names.py` inventories every ZIP member and nested Bun ZIP, checks CRCs, and fails on unreadable ZIPs or
unsupported compressed content. It writes names and metadata as text and payloads under numeric aliases, so names
such as `bun.lock` cannot invoke the text scanner's lockfile exclusion. It scans raw bytes and a second view with
invalid UTF-8 bytes replaced by spaces. Both run under `C.UTF-8`.

The checker verifies the trusted scanner's SHA-256 and makes a scratch copy whose diff holds two changes: the content
grep's `-I` becomes `-a`, and `allowed()` passes the whole matches that Bun's runner writes as its JUnit package name
and the class names built from it (`scripts/runner.node.ts:3193` at BUN-REL), which the host rule matches but which
name no host; the term rule still reads them. The coverage record includes that diff and both hashes, the scanner's
masked output and term-count line, each outer archive digest, and every member name, byte count, digest and numeric
alias.
A finding or unreadable archive produces a failed record without the unmasked inventory.
Step summaries contain what `measure.sh` and `compare.ts` also print in logs and retain in artifacts.

## Publishing by hand

Read all test-attempt verdicts, not only the latest. A stub draft is made with its own run's scripts. Any other run is
published with the `publish.sh` and `target.sh` of the newest commit of this branch whose stub run and stub draft
passed; those scripts are the run's own or later ones, since no script change reaches a member target without its own
stub run. So take the stub draft after every stub run of a script change. Run every step from a checkout of that
commit with no changed files: `prepare` records the commit as `scripts_sha`, refuses changed files and refuses a stub
run whose branch commit is not `scripts_sha`, and `identify` and `release` refuse another commit.

First run the kind check on its four fixture copies of an earlier stub draft's saved `release.json`, one for each
setting of the `draft` and `prerelease` flags:

```sh
bash omp-ci/publish.test.sh
```

`publish.sh prepare` downloads the run again with the role's own `gh`, refuses non-green or port runs, verifies that the
completed output scan covers every archive and nested member, checks build-info and archive hashes, writes
`SHASUMS256.txt`, and writes `prepared.txt`. It makes no GitHub write.

```sh
omp-ci/publish.sh prepare "$run" "$work/output-scan.json" "$work/publish"
```

`prepare` takes the release's kind from the target alone, with BUN-REL's commit as `target.sh read` prints it, and
writes it as `release_kind`. No argument sets it, and `identify` and `release` refuse a stored kind that the stored mode
and commit do not give:

| `release_kind` | Run | Release | Create flags |
| --- | --- | --- | --- |
| `final` | member run of a member commit | `omp-bun-1.4.5-<12 hex>`, final, not marked latest | `--latest=false` |
| `prerelease` | member run of BUN-REL's own commit: BUN-SRC, a control build of the official base that nothing pins | `omp-bun-1.4.5-<12 hex>`, pre-release | `--prerelease` |
| `stub-draft` | stub run, whose target always names BUN-REL's commit | `omp-bun-stub-<run id>-<attempt>`, pre-release draft, read back and deleted | `--draft --prerelease` |

The publisher is the brokered App `sjawhar-agent[bot]`. The profile name remains a parameter. Every call that writes a
release or asset runs inside `agent-secrets`, narrowed to cybermonklabs/bun. The script takes its token only from the
profile's environment variable and passes it as `GH_TOKEN`; it never prints the value. Supply the actual broker
grant's id, requesting session and issue time:

```sh
profile=GITHUB_APP_SJAWHAR_AGENT
agent-secrets "$profile" --target cybermonklabs/bun --reason "<why>" -- \
  omp-ci/publish.sh identify "$work/publish" "$profile" 'sjawhar-agent[bot]' \
  <grant id> <requesting session> <YYYY-MM-DDTHH:MM:SSZ>
```

`identify` reads the authenticated identity from GitHub and refuses any other identity. It writes
`token-record.txt` before a release exists: profile, identity, grant id, session and issue time, never the token.
The operator records that file on the work issue before publication. It also writes `body.md` and
`release-preview.json`. A `final` or `prerelease` body, not a stub draft's, whose zips are BUN-REL's own Buildkite
builds, holds one line, with no link, saying that the build links without Bun's symbol order file and giving the start
difference measured on BUN-SRC; `release` refuses a preview without that line before it creates anything. Scan the
preview with the normal trusted text scanner, which writes a digest-bound receipt:

```sh
agent-secrets PRIVATE_NAME_TERMS -- \
  omp-ci/private-names-scan.sh release "$work/publish/release-preview.json"
agent-secrets "$profile" --target cybermonklabs/bun --reason "<why>" -- \
  omp-ci/publish.sh release "$work/publish" "$profile"
agent-secrets PRIVATE_NAME_TERMS -- \
  omp-ci/private-names-scan.sh release "$work/publish/release.json"
```

`release` makes a new release by one create call with its kind's flags. A stub draft's saved `release.json` remains
available for the final scan after the draft is deleted.

On the Job route, the existing release must be a pre-release whose body names the Job uid and full Bun commit and
whose sole asset is the target's public Linux ZIP with its recorded SHA-256. `publish.sh` preserves that asset and its
creation record, uploads only the other files without `--clobber`, adds the run record above the original Job body,
and makes the release final. Any other pre-existing release is refused without overwriting assets.

The read-back saves `release.json` before any check, then runs `publish.sh check-kind <release json> <kind>`, which
writes nothing: a `final` release has neither the `draft` nor the `prerelease` flag, a `prerelease` release has
`prerelease` alone, and a `stub-draft` has both. It then checks the tag and target, downloads and hashes every asset,
and checks the release author and every uploader against the token record. `publish-record.txt` combines the token
record with the run's `branch_sha`, the `scripts_sha`, the release kind, and each API `created_at`, uploader and
downloaded digest. A missing token record, missing metadata-scan receipt or different identity fails.

A release that a publish created and whose read-back then fails stays as it is: `publish.sh` neither deletes nor redoes
it, apart from a stub draft, which the next publish of its run deletes. The release, its saved `release.json`, the token
record and the failure go to the architect, who decides whether it is deleted.

## Records and scripts

| Record | Where |
| --- | --- |
| Mode, Bun commit and optional Job record | `target.json` at the run's branch commit; `mode` log |
| Checked-out Bun commit | each build and test job's checkout-check step |
| Versions, command, `-j`, WebKit identity and per-archive hashes | `build-info.txt` in `bun-<platform>` and the build-log artifact |
| Wall time, peak memory and free disk | step summary and `measure.txt` in build-log or test artifacts |
| Every comparison and self-check attempt | `test-<platform>-attempt-<n>`; JSON and markdown retain run, branch, Bun and optional Job provenance |
| Output-name coverage | local `output-scan.json`, including the pinned scanner result and term-count line |
| Publisher and release identities and times | local `token-record.txt`, `publish-record.txt` and read-back `release.json` |
| Release kind and the commit of the publishing scripts | local `prepared.txt` and `publish-record.txt` |

`target.sh` validates JSON and checkout identity. `choose-list.sh` selects the mode's test list.
`setup-toolchain.sh` installs the pins from the chosen Bun tree; `bun-rel.sh` fetches BUN-REL and can print its pin.
`build.sh` configures and builds or fetches the archive. `compare.ts` implements the unchanged comparison and eighteen
plants. `measure.sh` records runner use. `publish.test.sh` checks `publish.sh check-kind` on its four fixture copies.
The download, output scan, text scan, permission reading and publish scripts run only in the pod, never as
credentialed Actions jobs.
