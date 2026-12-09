#!/usr/bin/env bash
# The existing arm64 live-fetch carrier. No x86-only corruption, nowhere or final-state claims.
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
reading TestArmBaselineReading healthy-jj
uses --id healthy-elan --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-elan
reading TestInstalledTool healthy-elan
uses --id healthy-bazel --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/setup-bazel job=tool-fallback-arm bazel-diff=true restore-cache=false
reading TestInstalledTool healthy-bazel
uses --id healthy-mise-rows --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-mise tools=rows "config=$work/subject-config"
reading TestInstalledTool healthy-mise-rows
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
reading TestFaultAssociation probe-mise-rows
uses --id fallback-mise-rows --timeout "$bound" .github/actions/install-mise tools=rows "config=$work/subject-config"
reading TestInstalledTool fallback-mise-rows
reading TestSourceRefusal fallback-mise-rows
rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
uses --id fallback-models --timeout "$bound" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-model-tools java=false
reading TestModelAssignments fallback-models
rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
uses --id fallback-java-models --timeout "$bound" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-model-tools java=true
reading TestModelAssignments fallback-java-models
reading TestModelConsumers consumers --env "CI_TOOLS_GHCR_BASE=$ghcr"
reading TestModelConcurrentPublication concurrent

take_subject oras-aarch64
reading TestFaultAssociation probe-cold-oras
reading TestOCIClientLifecycle hide
uses --id cold-oras --timeout "$bound" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-mise tools=oras "config=$work/subject-config"
reading TestOCIClientLifecycle restore
reading TestSourceRefusal cold-oras
reading TestInstalledTool cold-oras
export http_proxy='' https_proxy='' HTTP_PROXY='' HTTPS_PROXY=''
printf 'tool-fallback-arm: real healthy, alternate, model and cold-no-client readings completed\n'
