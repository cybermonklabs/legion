#!/usr/bin/env bash
# tool-fallback-arm: the arm64 half of the tool fallback proof (tool-fallback.test.sh beside this
# file is the x86_64 one). It runs the steps of the two jobs this target replaced, one after the
# other, each with a RUNNER_TEMP and a HOME of its own, as two runners have:
#   - tool-fallback-arm: the two halves of the Bun install, the healthy one, where the release
#     asset serves Bun and .github/actions/setup-bun holds it to the bun-linux-aarch64 row, and the
#     npm one, under the fault, where the release hosts answer nothing; then the arm64 rows of
#     crane, changie, mise, jj and elan, each installed once from its release asset and once under
#     the fault, from its ghcr copy, each faulted install read beside the 504 that sent it there;
#   - tool-fallback-arm-bazel: setup-bazel's three arm64 rows (bazelisk-aarch64, bazel-aarch64 and
#     bazel-diff-aarch64), proved the same way.
# Each install action runs whole, as the runner runs it (steps.sh and the Bazel-built
# tools/cmd/ci-composite command); .github/ci-notes/ci-job-tool-fallback-arm.md#the-arm64-half-of-the-tool-fallback-proof says what
# this half proves, and .github/ci-notes/ci-job-tool-fallback.md's first lines where a run of these
# targets departs from the jobs' steps.
#
# It fetches from GitHub's release assets, ghcr.io and npm on purpose: a member of R13's exception
# class, a test whose subject is a live fetch, listed so in bazel/fetch/targets.json.
#
# Off Bazel, build tools/cmd/ci-composite first and set CI_COMPOSITE to its absolute path.
# Run from the repository root of an arm64 Linux machine: .github/ci/jobs/tool-fallback-arm.test.sh
# CI runs it as //.github/ci/jobs:tool_fallback_arm_test, in the pattern set of the arm64
# configuration (.github/ci/configurations.json) from tool-fallback-arm; harness.sh runs it from a
# copy of the target's files.
set -euo pipefail
shopt -s inherit_errexit

machine=$(uname -m)
case $machine in
  aarch64 | arm64) ;;
  *)
    echo "tool-fallback-arm: this proof installs the -aarch64 rows of .github/ci-tools.yaml, which each action picks from uname -m, and this machine is $machine; //.github/ci/jobs:tool_fallback_test is the x86_64 one" >&2
    exit 1
    ;;
esac

# shellcheck source=.github/ci/jobs/steps.sh
. .github/ci/jobs/steps.sh

proof=.github/scripts/ci-tools-proof.sh
# Each install step's bound, the old jobs' `timeout-minutes: 11`
# (.github/ci-notes/ci-job-tool-fallback.md#the-jobs-budget-and-the-bound-every-install-step-carries).
bound=660

# The reading of each tool an install left, against its row, and the jj binary held to its row once
# more where PATH finds it; <what> names the install in the refusal.
read_rows() {
  local what=$1
  shift
  step -- bash -euo pipefail -c '
    . .github/scripts/ci-tools.sh
    proof=.github/scripts/ci-tools-proof.sh
    what=$1
    shift
    wrong=""
    for row in "$@"; do
      case $row in
        crane-aarch64) printed=$(crane version) ;;
        changie-aarch64) printed=$(changie --version) ;;
        mise-aarch64) printed=$(mise --version) ;;
        jj-aarch64) printed=$(jj --version) ;;
        elan-aarch64) printed=$(elan --version) ;;
        bazel-aarch64) printed=$(bazel --version) ;;
        bazel-diff-aarch64) printed=$(bazel-diff --version) ;;
        # bazelisk answers its own version only through `bazel version`, which starts a Bazel
        # server behind it, so its reading is the digest of the binary on PATH, as jj also is.
        bazelisk-aarch64)
          ci_tools_verify bazelisk-aarch64 "$(command -v bazel)" "the bazelisk on this runner'"'"'s PATH" || wrong="$wrong $row"
          continue
          ;;
      esac
      "$proof" version-answers "$row" "$printed" || wrong="$wrong $row"
      if [ "$row" = jj-aarch64 ]; then
        ci_tools_verify jj-aarch64 "$(command -v jj)" "the jj on this runner'"'"'s PATH" || wrong="$wrong jj-aarch64"
      fi
    done
    if [ -n "$wrong" ]; then
      echo "::error::$what answer something other than the row they were held to:$wrong" >&2
      exit 1
    fi' read-rows "$what" "$@"
}

# The job tool-fallback-arm.
(
  job_start tool-fallback-arm

  # The healthy path, with nothing faulted: the release asset serves Bun, and the action's fourth
  # step holds what it installed to the row its third step read out of `uname -m`.
  uses --timeout "$bound" .github/actions/setup-bun
  step -- "$proof" installed-bun bun-linux-aarch64

  # The healthy path of the other arm64 rows, with nothing faulted: each action picks its -aarch64
  # row from `uname -m`, reads the release asset that row names, and holds the bytes to the row's
  # digest before it puts the tool on PATH. install-jj does that twice: the mise it installs jj
  # with is the mise-aarch64 row, and the jj mise installs is held to the jj-aarch64 row.
  uses --timeout "$bound" .github/actions/install-crane
  uses --timeout "$bound" .github/actions/install-changie
  uses --timeout "$bound" .github/actions/install-jj
  uses --timeout "$bound" .github/actions/install-elan
  read_rows "these arm64 installs" crane-aarch64 changie-aarch64 mise-aarch64 jj-aarch64 elan-aarch64

  # The fault and the routing of every later step through it, as in the x86_64 proof: the rig
  # starts the proxy over the release hosts its own FAULT_HOSTS names and writes the four
  # spellings of the two proxy variables and the two emptied bypass lists to GITHUB_ENV.
  step -- "$proof" start-fault
  step -- "$proof" probe github.com

  # Both names, because the action's refusal takes both: what must be read again is an install,
  # and not the bun the healthy half left behind.
  step -- rm -f "$HOME/.bun/bin/bun" "$HOME/.bun/bin/bunx"
  # The npm path on arm64: the release asset answers nothing behind the fault, so the action's
  # third step reads the @oven/bun-linux-aarch64 package the row names.
  uses --timeout "$bound" .github/actions/setup-bun
  # --expect-refused is this half's own reading of the source: the proxy's 504 for github.com after
  # the probe is the refusal that sent this install to npm, and the version and the digest cannot
  # say it, since both sources serve one binary.
  step -- "$proof" installed-bun bun-linux-aarch64 --expect-refused github.com

  # The stand-in curl the x86_64 proof runs, from here on: every install below tries its primary
  # first, which the fault refuses, and the stand-in ends each such refusal in about a second where
  # the pinned ladder would ride it out for a minute. It shortens no fetch of a host the fault does
  # not hold, so the ghcr copies are read on the pinned ladder. The Bun halves above ran before it.
  step -- "$proof" shorten-ladder

  # Each faulted install below is read the way the npm half above is: a probe marks the fault
  # proxy's log before it, and `refusals` after it reads the 504 that install met, so each reading
  # names the refusal that sent that one install to its ghcr copy.
  step -- "$proof" probe github.com
  uses --timeout "$bound" .github/actions/install-crane
  read_rows "the crane the copy served" crane-aarch64
  step -- "$proof" refusals github.com

  step -- "$proof" probe github.com
  uses --timeout "$bound" .github/actions/install-changie
  read_rows "the changie the copy served" changie-aarch64
  step -- "$proof" refusals github.com

  step -- "$proof" probe github.com
  # mise's own install of jj goes, so the faulted install must reach the release host and read the
  # copy. Two rows meet the fault here: the mise-aarch64 archive the action's first step fetches,
  # and the jj-aarch64 binary mise cannot fetch, which the second step reads from its copy.
  step -- rm -rf "$HOME/.local/share/mise"
  uses --timeout "$bound" .github/actions/install-jj
  read_rows "these faulted installs" mise-aarch64 jj-aarch64
  step -- "$proof" refusals github.com

  step -- "$proof" probe github.com
  # The action installs nothing where it finds an elan, so the one the healthy half left goes.
  step -- rm -rf "$RUNNER_TEMP/elan"
  uses --timeout "$bound" .github/actions/install-elan
  read_rows "the elan the copy served" elan-aarch64
  step -- "$proof" refusals github.com

  step -- "$proof" stop-fault
)

# The job tool-fallback-arm-bazel: setup-bazel's three arm64 rows, proved as the job above proves
# its other rows. No Actions cache is restored: none is reachable here, and none is an install.
(
  job_start tool-fallback-arm-bazel

  # The healthy path, with nothing faulted: the action picks the -aarch64 rows from `uname -m` and
  # holds each binary to its row's digest before it puts it on PATH.
  uses --timeout "$bound" .github/actions/setup-bazel job=tool-fallback-arm bazel-diff=true restore-cache=false
  read_rows "these arm64 installs" bazelisk-aarch64 bazel-aarch64 bazel-diff-aarch64

  # The fault, its first reading and the stand-in curl, as in the job above.
  step -- "$proof" start-fault
  step -- "$proof" probe github.com
  step -- "$proof" shorten-ladder
  step -- "$proof" probe github.com
  # setup-bazel fetches its three rows on every run, whatever it finds, so nothing is taken away
  # here: the binaries the healthy half left are overwritten by the ones the copies serve.
  uses --timeout "$bound" .github/actions/setup-bazel job=tool-fallback-arm bazel-diff=true restore-cache=false
  read_rows "these faulted installs" bazelisk-aarch64 bazel-aarch64 bazel-diff-aarch64
  step -- "$proof" refusals github.com

  step -- "$proof" stop-fault
)
echo "tool-fallback-arm: every arm64 row was installed from its release asset and, under the fault, from its second source"
