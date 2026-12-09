#!/usr/bin/env bash
# The existing arm64 live-fetch carrier. Its own corruption and nowhere cases are Conftest's on
# the real model route; it makes no x86 corruption, nowhere or final-state claim.
# Native binaries drive standard Go readings after the real composite steps.
set -euo pipefail
shopt -s inherit_errexit
case $(uname -m) in aarch64 | arm64) ;; *) echo 'tool-fallback-arm needs arm64' >&2; exit 1 ;; esac
# shellcheck source=.github/ci/jobs/steps.sh
. .github/ci/jobs/steps.sh
# shellcheck source=.github/scripts/tool-fallback-carrier.sh
. .github/scripts/tool-fallback-carrier.sh
carrier_start tool-fallback-arm
bound=660
dead=http://127.0.0.1:1
reading TestStagePayload stage
carrier_origin
carrier_curl
reading TestCurlStandIn host-only

uses --id healthy-bun --timeout "$bound" .github/actions/setup-bun
reading TestArmBaselineReading healthy-bun
uses --id healthy-crane --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-crane
reading TestInstalledTool healthy-crane
uses --id healthy-changie --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-changie
reading TestInstalledTool healthy-changie
uses --id healthy-jj --timeout "$bound" .github/actions/install-jj
reading TestHealthyJJ healthy-jj
uses --id healthy-elan --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-elan
reading TestInstalledTool healthy-elan
uses --id healthy-bazel --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/setup-bazel job=tool-fallback-arm bazel-diff=true restore-cache=false
reading TestInstalledTool healthy-bazel
uses --id healthy-models --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-model-tools java=false
reading TestModelAssignments healthy-models
rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
uses --id healthy-java-models --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-model-tools java=true
reading TestModelAssignments healthy-java-models

carrier_fault
# Bun's first fallback keeps its original real ladder. Other deliberate refusals are shortened.
reading TestFaultAssociation probe-bun
rm -f "$HOME/.bun/bin/bun" "$HOME/.bun/bin/bunx"
uses --id fallback-bun --timeout "$bound" --env "CI_TOOLS_NPM_BASE=$npm" .github/actions/setup-bun
reading TestInstalledTool fallback-bun
: > "$work/curl.log"
reading TestFaultAssociation probe-crane
uses --id fallback-crane --timeout "$bound" .github/actions/install-crane
reading TestInstalledTool fallback-crane
reading TestSourceRefusal fallback-crane
reading TestFaultAssociation probe-changie
uses --id fallback-changie --timeout "$bound" .github/actions/install-changie
reading TestInstalledTool fallback-changie
reading TestSourceRefusal fallback-changie
reading TestFaultAssociation probe-jj
clear_mise
uses --id fallback-jj --timeout "$bound" .github/actions/install-jj
reading TestInstalledTool fallback-jj
reading TestSourceRefusal fallback-jj
reading TestFaultAssociation probe-elan
rm -rf "$RUNNER_TEMP/elan"
uses --id fallback-elan --timeout "$bound" .github/actions/install-elan
reading TestInstalledTool fallback-elan
reading TestSourceRefusal fallback-elan
reading TestFaultAssociation probe-bazel
uses --id fallback-bazel --timeout "$bound" .github/actions/setup-bazel job=tool-fallback-arm bazel-diff=true restore-cache=false
reading TestInstalledTool fallback-bazel
reading TestSourceRefusal fallback-bazel

# Conftest's real route on this row is install-model-tools, whose prepare-conftest.sh refuses
# before any model install. Each case starts from an empty prerequisite cache.
rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
CONFTEST_AT=$(now)
uses --id arm-nowhere-conftest --continue-on-error --timeout "$bound" --env "CI_TOOLS_GHCR_BASE=$dead" .github/actions/install-model-tools java=false
reading TestNowhereInstalls arm-nowhere-conftest --env "CONFTEST=$(outcome arm-nowhere-conftest)" --env "CONFTEST_AT=$CONFTEST_AT"
rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
corrupt_action arm-conftest-primary conftest-aarch64 --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-model-tools java=false
rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
corrupt_action arm-conftest-second-source conftest-aarch64 --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-model-tools java=false
: > "$work/corrupt"

rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
uses --id fallback-models --timeout "$bound" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-model-tools java=false
reading TestModelAssignments fallback-models
rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
uses --id fallback-java-models --timeout "$bound" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-model-tools java=true
reading TestModelAssignments fallback-java-models
reading TestModelConsumers consumers --env "CI_TOOLS_GHCR_BASE=$ghcr"
reading TestModelConcurrentPublication concurrent
export http_proxy='' https_proxy='' HTTP_PROXY='' HTTPS_PROXY=''
printf 'tool-fallback-arm: real healthy, alternate, Conftest refusal and model readings completed\n'
