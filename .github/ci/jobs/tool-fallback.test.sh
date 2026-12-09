#!/usr/bin/env bash
# tool-fallback: the live proof that every tool install of this repository reads the second source
# .github/ci-tools.yaml names when the first source does not serve the bytes, and that no
# unverified byte is ever installed, on an x86_64 machine.
# It runs the steps of the tool-fallback job this target replaced, in their order: each install
# action of .github/actions runs whole, as the runner runs it (steps.sh and the Bazel-built
# tools/cmd/ci-composite command), behind the fault .github/scripts/ci-tools-proof.sh starts in
# front of GitHub's release hosts and get.helm.sh (.github/scripts/ci-fault-proxy.py), and the rig's verbs read each
# install. Its order is:
#   - the package holds the blob of every mirrored row, and every row has a reader;
#   - `stage` fetches the correct bytes of every row a case serves while the network is whole, and
#     the origin that stands in for all four sources starts;
#   - case 5 of the eighteen corrupted payloads (jj's primary), which runs before the fault;
#   - the stand-in curl, the fault and its probe;
#   - the negative control: eight installs with nowhere to go, each of which must fail, in its own
#     time;
#   - the head's own installs under the fault, each of which must succeed through the second source
#     its row names (install-crane among them keeps the pinned ladder, CI_TOOLS_PROOF_FULL_LADDER),
#     and the reading of every tool they left;
#   - the other seventeen corrupted payloads, each of which the install must refuse, from the
#     source the case names;
#   - what the machine holds after them, and the reading of the one pinned ladder.
# .github/ci-notes/ci-job-tool-fallback.md holds the derivation of each step and case, and its
# first lines say where this run departs from the job's steps: the negative control installs with
# this tree's actions and dead ports, the docker provider plugin's install is the one command its
# deleted action ran, setup-bazel restores no Actions cache, and oven-sh/setup-bun, a Node action,
# runs as ci-composite's stand-in.
#
# It fetches from GitHub's release assets, ghcr.io, npm, PyPI, get.pulumi.com and get.helm.sh on
# purpose: a member of R13's exception class, a test whose subject is a live fetch, listed so in
# bazel/fetch/targets.json.
#
# Off Bazel, build tools/cmd/ci-composite first and set CI_COMPOSITE to its absolute path.
# Run from the repository root of an x86_64 Linux machine: .github/ci/jobs/tool-fallback.test.sh
# CI runs it as //.github/ci/jobs:tool_fallback_test, in the pattern set of the x86-64
# configuration (.github/ci/configurations.json) from tool-fallback; harness.sh runs it from a copy
# of the target's files.
set -euo pipefail
shopt -s inherit_errexit

machine=$(uname -m)
if [ "$machine" != x86_64 ]; then
  echo "tool-fallback: this proof installs the x86_64 rows of .github/ci-tools.yaml, which each action picks from uname -m, and this machine is $machine; //.github/ci/jobs:tool_fallback_arm_test is the arm64 one" >&2
  exit 1
fi

# shellcheck source=.github/ci/jobs/steps.sh
. .github/ci/jobs/steps.sh
job_start tool-fallback

proof=.github/scripts/ci-tools-proof.sh
# The dead address every control's seam and the base-pulumi control's proxy name: the rig's
# DEAD_ADDRESS, which its stand-in curl recognises as a fetch this job arranged to fail.
dead=http://127.0.0.1:1
# Each install step's bound, the old job's `timeout-minutes: 11`
# (.github/ci-notes/ci-job-tool-fallback.md#the-jobs-budget-and-the-bound-every-install-step-carries).
bound=660

# The fetch install-docker-plugin ran, which the envoy-infra live tests' plugin tarball is: the
# action left with the job, and this one command, the one
# packages/envoy/infra/internal/pulumitest/pulumitest.go names, is its whole install.
docker_plugin='set -euo pipefail
. .github/scripts/ci-tools.sh
version=$(ci_tools_field pulumi-docker version)
tarball="$RUNNER_TEMP/pulumi-resource-docker-v$version-linux-amd64.tar.gz"
ci_tools_fetch pulumi-docker "$tarball"
echo "tarball=$tarball" >> "$GITHUB_OUTPUT"'

# why: .github/ci-notes/ci-job-tool-fallback.md#why-the-packages-blob-is-read-for-every-mirrored-row
step -- .github/scripts/tool-fallback-package-blobs.sh
# why: .github/ci-notes/ci-job-tool-fallback.md#why-every-row-is-printed-beside-the-two-call-sites-that-read-its-digest
step -- .github/scripts/tool-fallback-row-call-sites.sh
step -- "$proof" stage
step --id origin -- "$proof" origin-start
github=$(output origin github)
ghcr=$(output origin ghcr)
npm=$(output origin npm)
url=$(output origin url)

# why: .github/ci-notes/ci-job-tool-fallback.md#case-5-of-18-and-why-it-runs-before-the-fault
step -- "$proof" corrupt
step -- bash -euo pipefail -c '
  proof=.github/scripts/ci-tools-proof.sh
  corrupted="$RUNNER_TEMP/jj-one-byte-changed"
  cp -- "$("$proof" payload-path jj)" "$corrupted"
  "$proof" flip-last-byte "$corrupted"
  "$proof" seed-mise-jj "$corrupted"
  rm -f "$corrupted"'
uses --id jj-primary --continue-on-error --timeout "$bound" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-jj
step -- "$proof" report jj-primary --outcome "$(outcome jj-primary)" --row jj --expect-source github-release

# why: .github/ci-notes/ci-job-tool-fallback.md#why-mises-install-directory-is-taken-away-again
step -- rm -rf "$HOME/.local/share/mise"
# why: .github/ci-notes/ci-job-tool-fallback.md#the-stand-in-curl-what-it-shortens-and-why-it-is-installed-at-this-position
step -- "$proof" shorten-ladder
# why: .github/ci-notes/ci-job-tool-fallback.md#the-fault-and-the-routing-of-every-later-step-through-it
step -- "$proof" start-fault
step -- "$proof" probe github.com

# why: .github/ci-notes/ci-job-tool-fallback.md#the-negative-control-and-why-it-does-not-expire
# why: .github/ci-notes/ci-job-tool-fallback.md#why-each-install-with-nowhere-to-go-carries-a-mark-step
nowhere=(--continue-on-error --timeout "$bound")
CRANE_AT=$(now)
uses --id base-crane "${nowhere[@]}" --env "CI_TOOLS_GHCR_BASE=$dead" --env "CI_TOOLS_NPM_BASE=$dead" .github/actions/install-crane
CHANGIE_AT=$(now)
uses --id base-changie "${nowhere[@]}" --env "CI_TOOLS_GHCR_BASE=$dead" --env "CI_TOOLS_NPM_BASE=$dead" .github/actions/install-changie
JJ_AT=$(now)
uses --id base-jj "${nowhere[@]}" --env "CI_TOOLS_GHCR_BASE=$dead" --env "CI_TOOLS_NPM_BASE=$dead" .github/actions/install-jj
BUN_AT=$(now)
uses --id base-bun "${nowhere[@]}" --env "CI_TOOLS_GHCR_BASE=$dead" --env "CI_TOOLS_NPM_BASE=$dead" .github/actions/setup-bun
# why: .github/ci-notes/ci-job-tool-fallback.md#why-elan-is-taken-away-before-the-control-installs
step -- rm -rf "$RUNNER_TEMP/elan"
ELAN_AT=$(now)
uses --id base-elan "${nowhere[@]}" --env "CI_TOOLS_GHCR_BASE=$dead" --env "CI_TOOLS_NPM_BASE=$dead" .github/actions/install-elan
# why: .github/ci-notes/ci-job-tool-fallback.md#which-seam-sends-uvs-control-to-a-dead-port
UV_AT=$(now)
uses --id base-uv "${nowhere[@]}" --env "CI_TOOLS_URL_BASE=$dead" .github/actions/install-uv
# why: .github/ci-notes/ci-job-tool-fallback.md#the-docker-provider-plugins-control-and-why-it-does-not-expire
PULUMI_DOCKER_AT=$(now)
step --id nowhere-pulumi-docker "${nowhere[@]}" --env "CI_TOOLS_URL_BASE=$dead" -- bash -c "$docker_plugin"
# why: .github/ci-notes/ci-job-tool-fallback.md#the-pulumi-clis-control-and-the-two-proxy-spellings-it-carries
PULUMI_CLI_AT=$(now)
uses --id base-pulumi "${nowhere[@]}" --env "http_proxy=$dead" --env "https_proxy=$dead" .github/actions/install-pulumi
# why: .github/ci-notes/ci-job-tool-fallback.md#why-the-control-step-reads-the-clock-as-well
step \
  --env "CRANE=$(outcome base-crane)" --env "CHANGIE=$(outcome base-changie)" --env "JJ=$(outcome base-jj)" \
  --env "BUN=$(outcome base-bun)" --env "ELAN=$(outcome base-elan)" --env "UV=$(outcome base-uv)" \
  --env "PULUMI_DOCKER=$(outcome nowhere-pulumi-docker)" --env "PULUMI_CLI=$(outcome base-pulumi)" \
  --env "CRANE_AT=$CRANE_AT" --env "CHANGIE_AT=$CHANGIE_AT" --env "JJ_AT=$JJ_AT" --env "BUN_AT=$BUN_AT" \
  --env "ELAN_AT=$ELAN_AT" --env "UV_AT=$UV_AT" --env "PULUMI_DOCKER_AT=$PULUMI_DOCKER_AT" \
  --env "PULUMI_CLI_AT=$PULUMI_CLI_AT" \
  -- .github/scripts/tool-fallback-nowhere-controls.sh

# why: .github/ci-notes/ci-job-tool-fallback.md#the-heads-own-installs-under-the-fault
# This install is the one case that keeps the pinned ladder, and the ladder-report step at the end
# of this job reads the measurement it leaves.
uses --timeout "$bound" --env CI_TOOLS_PROOF_FULL_LADDER=crane-head .github/actions/install-crane
uses --timeout "$bound" .github/actions/install-changie
uses --timeout "$bound" .github/actions/install-jj
uses --timeout "$bound" .github/actions/setup-bun
# why: .github/ci-notes/ci-job-tool-fallback.md#why-the-faulted-elan-install-must-read-the-copy
step -- rm -rf "$RUNNER_TEMP/elan"
uses --timeout "$bound" .github/actions/install-elan
# why: .github/ci-notes/ci-job-tool-fallback.md#why-the-faulted-uv-install-reads-the-wheel-pypi-serves
uses --timeout "$bound" .github/actions/install-uv
# why: .github/ci-notes/ci-job-tool-fallback.md#why-the-faulted-docker-provider-plugin-install-reads-getpulumicom
step --id docker-plugin --timeout "$bound" -- bash -c "$docker_plugin"
# why: .github/ci-notes/ci-job-tool-fallback.md#the-pulumi-clis-own-fallback-and-why-the-origin-serves-its-second-source
uses --timeout "$bound" --env "CI_TOOLS_URL_BASE=$dead" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-pulumi
# why: .github/ci-notes/ci-job-tool-fallback.md#why-the-faulted-helm-install-reads-the-copy
uses --timeout "$bound" .github/actions/install-helm
# The bazelisk, bazel and bazel-diff rows, whose primaries are GitHub release assets the fault
# refuses, so each is read from its copy. No Actions cache is restored: none is reachable here,
# and none is an install.
uses --timeout "$bound" .github/actions/setup-bazel job=tool-fallback bazel-diff=true restore-cache=false
step -- .github/scripts/tool-fallback-installed-versions.sh "$(output docker-plugin tarball)"
# Darwin bootstrap rows are installer inputs too. This Linux proof verifies their fallback
# bytes without executing them. Native Darwin execution belongs to the Darwin proof.
step --timeout "$bound" -- bash -euo pipefail -c '
  . .github/scripts/ci-tools.sh
  for row in bazelisk-darwin bazelisk-darwin-aarch64 bazel-darwin bazel-darwin-aarch64; do
    ci_tools_fetch "$row" "$RUNNER_TEMP/$row"
  done'

# corrupted_case <case> <row> <report expectation...> -- <install: uses arguments, or `step` and a
# step's arguments>: one corrupted case, as each of the old job's three steps were: the payload of
# <row> corrupted at the origin, the install, and the reading of it.
corrupted_case() {
  local name=$1 row=$2
  shift 2
  local -a expect=()
  while [ "$1" != -- ]; do expect+=("$1"); shift; done
  shift
  step -- "$proof" corrupt "$row"
  if [ "$1" = step ]; then
    shift
    step --id "$name" --continue-on-error --timeout "$bound" "$@"
  else
    uses --id "$name" --continue-on-error --timeout "$bound" "$@"
  fi
  step -- "$proof" report "$name" --outcome "$(outcome "$name")" --row "$row" "${expect[@]}"
}

# why: .github/ci-notes/ci-job-tool-fallback.md#the-eighteen-corrupted-payloads-and-case-1-of-them
corrupted_case crane-primary crane --expect-source github-release --expect-untried ghcr-mirror -- \
  --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-crane
# Case 2 of 18: crane's second source serves one byte changed, after the primary (the real host,
# which the fault holds) did not serve them at all.
corrupted_case crane-second-source crane --expect-source ghcr-mirror -- \
  --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-crane
# Case 3 of 18: changie's primary serves one byte changed.
corrupted_case changie-primary changie --expect-source github-release --expect-untried ghcr-mirror -- \
  --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-changie
# Case 4 of 18: changie's second source serves one byte changed.
corrupted_case changie-second-source changie --expect-source ghcr-mirror -- \
  --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-changie

# why: .github/ci-notes/ci-job-tool-fallback.md#case-6-of-18-and-what-the-case-before-it-left
step -- "$proof" corrupt jj
step -- rm -rf "$HOME/.local/share/mise"
uses --id jj-second-source --continue-on-error --timeout "$bound" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-jj
step -- "$proof" report jj-second-source --outcome "$(outcome jj-second-source)" --row jj --expect-source ghcr-mirror

# why: .github/ci-notes/ci-job-tool-fallback.md#case-7-of-18-and-the-branch-setup-bun-takes-for-it
step -- "$proof" corrupt
step -- bash -euo pipefail -c '
  .github/scripts/ci-tools-proof.sh flip-last-byte "$HOME/.bun/bin/bun"
  revision=$("$HOME/.bun/bin/bun" --revision)
  pinned=$(tr -d "[:space:]" < .bun-version)
  echo "the changed binary answers --revision $revision, and .bun-version pins $pinned"
  if [ "${revision%%+*}" != "$pinned" ]; then
    echo "::error::the changed Bun no longer answers the pinned version, so setup-bun would take its npm branch and this case would read something else" >&2
    exit 1
  fi'
uses --id bun-primary --continue-on-error --timeout "$bound" .github/actions/setup-bun
step -- "$proof" report bun-primary --outcome "$(outcome bun-primary)" --row bun-linux-x64 --expect-source github-release

# why: .github/ci-notes/ci-job-tool-fallback.md#case-8-of-18-and-why-it-takes-the-bun-pair-away-itself
step -- rm -f "$HOME/.bun/bin/bun" "$HOME/.bun/bin/bunx"
corrupted_case bun-second-source bun-linux-x64 --expect-source npm -- \
  --env "CI_TOOLS_NPM_BASE=$npm" .github/actions/setup-bun

# Case 9 of 18: elan's primary serves one byte changed, and the copy must stay untried.
step -- rm -rf "$RUNNER_TEMP/elan"
corrupted_case elan-primary elan --expect-source github-release --expect-untried ghcr-mirror -- \
  --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-elan
# Case 10 of 18: elan's copy serves one byte changed, after the primary (the real host, which the
# fault holds) did not serve them at all.
step -- rm -rf "$RUNNER_TEMP/elan"
corrupted_case elan-second-source elan --expect-source ghcr-mirror -- \
  --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-elan

# why: .github/ci-notes/ci-job-tool-fallback.md#case-11-of-18-and-the-digest-the-changed-byte-trips
corrupted_case uv-primary uv --expect-source github-release --expect-untried pypi -- \
  --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_URL_BASE=$url" .github/actions/install-uv
# why: .github/ci-notes/ci-job-tool-fallback.md#case-12-of-18-where-the-changed-byte-is-and-how-each-archive-refuses-it
corrupted_case uv-second-source uv --expect-source pypi -- \
  --env "CI_TOOLS_URL_BASE=$url" .github/actions/install-uv

# Case 13 of 18: the docker provider plugin's release asset serves one byte changed, and
# get.pulumi.com must stay untried.
corrupted_case pulumi-docker-primary pulumi-docker --expect-source github-release --expect-untried pulumi-releases -- \
  step --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_URL_BASE=$url" -- bash -c "$docker_plugin"
# why: .github/ci-notes/ci-job-tool-fallback.md#case-14-of-18-and-the-one-payload-the-origin-serves-on-two-routes
corrupted_case pulumi-docker-second-source pulumi-docker --expect-source pulumi-releases -- \
  step --env "CI_TOOLS_URL_BASE=$url" -- bash -c "$docker_plugin"

# why: .github/ci-notes/ci-job-tool-fallback.md#case-15-of-18-and-why-the-untried-reading-is-a-reading
corrupted_case pulumi-cli-primary pulumi-cli --expect-source pulumi-releases --expect-untried github-release -- \
  --env "CI_TOOLS_URL_BASE=$url" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-pulumi
# why: .github/ci-notes/ci-job-tool-fallback.md#case-16-of-18-and-why-it-is-a-dead-port-rather-than-the-fault
corrupted_case pulumi-cli-second-source pulumi-cli --expect-source github-release -- \
  --env "CI_TOOLS_URL_BASE=$dead" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-pulumi

# why: .github/ci-notes/ci-job-tool-fallback.md#case-17-of-18-and-the-seam-a-helm-releases-primary-is-read-through
corrupted_case helm-primary helm --expect-source helm-releases --expect-untried ghcr-mirror -- \
  --env "CI_TOOLS_URL_BASE=$url" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-helm
# Case 18 of 18: helm's copy serves one byte changed, after the primary (get.helm.sh, which the
# fault holds) did not serve them at all.
corrupted_case helm-second-source helm --expect-source ghcr-mirror -- \
  --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-helm

# why: .github/ci-notes/ci-job-tool-fallback.md#what-this-runner-holds-after-the-eighteen-refusals
step -- .github/scripts/tool-fallback-final-state.sh
# why: .github/ci-notes/ci-job-tool-fallback.md#what-the-reading-of-the-stand-in-curl-refuses
step -- "$proof" ladder-report
# why: .github/ci-notes/ci-job-tool-fallback.md#why-the-fault-stops-before-the-last-steps
step -- "$proof" stop-fault
echo "tool-fallback: every install read the second source its row names under the fault, eight with nowhere to go failed, and eighteen corrupted payloads were refused"
