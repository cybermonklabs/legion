#!/usr/bin/env bash
# The existing x86-64 live-fetch carrier. Native programs supply proof, origin and models.
# Real composite actions run through steps.sh. Go testing reads their actual outputs and windows.
# The source/case map and remaining integration obligations are in ci-job-tool-fallback.md.
set -euo pipefail
shopt -s inherit_errexit
[ "$(uname -m)" = x86_64 ] || { echo 'tool-fallback needs x86_64' >&2; exit 1; }
# shellcheck source=.github/ci/jobs/steps.sh
. .github/ci/jobs/steps.sh
# shellcheck source=.github/scripts/tool-fallback-carrier.sh
. .github/scripts/tool-fallback-carrier.sh
carrier_start tool-fallback
bound=660
dead=http://127.0.0.1:1

# The script text runs later through bash -c, so its expansions stay unexpanded here.
# shellcheck disable=SC2016
docker_plugin='set -euo pipefail
. .github/scripts/ci-tools.sh
version=$(ci_tools_field pulumi-docker version)
tarball="$RUNNER_TEMP/pulumi-resource-docker-v$version-linux-amd64.tar.gz"
ci_tools_fetch pulumi-docker "$tarball"
echo "tarball=$tarball" >> "$GITHUB_OUTPUT"'

step -- .github/scripts/tool-fallback-package-blobs.sh
reading TestStagePayload stage
carrier_origin
carrier_curl
reading TestCurlStandIn host-only

# Gitleaks retains the real credential-free release-guard entry and its checksum refusal.
step --id healthy-gitleaks --timeout "$bound" -- env -u RELEASE_PUSH_LEAK_ENGINE bash .github/scripts/release-push.sh leak-engine
reading TestSingleSourceInstall healthy-gitleaks
gitleaks_digest=$("$CI_TOOLS_CONFTEST" parse --parser yaml .github/ci-tools.yaml | jq -er '.no_second_source[] | select(.url | contains("/gitleaks/")) | .digest')
gitleaks_cache="$RUNNER_TEMP/release-push-gitleaks-$gitleaks_digest.tar.gz"
mv -- "$gitleaks_cache" "$work/gitleaks-kept.tar.gz"
printf 'no_second_source:gitleaks\n' > "$work/single-corrupt"
step --id gitleaks-checksum --continue-on-error --timeout "$bound" -- env -u RELEASE_PUSH_LEAK_ENGINE bash .github/scripts/release-push.sh leak-engine
reading TestSingleSourceInstall gitleaks-checksum
rm -f "$work/single-corrupt"
mv -- "$work/gitleaks-kept.tar.gz" "$gitleaks_cache"

uses --id healthy-omp --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-omp
reading TestInstalledTool healthy-omp

# Change only the host-detection input. The exit trap also restores the owned bind.
sed 's/avx2//g' /proc/cpuinfo > "$work/cpuinfo"
sudo mount --bind "$work/cpuinfo" /proc/cpuinfo
: > "$work/cpuinfo-mounted"
uses --id healthy-baseline-bun --timeout "$bound" --env "https_proxy=$dead" --env "CI_TOOLS_NPM_BASE=$npm" .github/actions/setup-bun
reading TestBaselineBun healthy-baseline-bun
sudo umount /proc/cpuinfo
rm -f "$work/cpuinfo-mounted" "$HOME/.bun/bin/bun" "$HOME/.bun/bin/bunx"

uses --id healthy-models --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-model-tools java=false
reading TestModelAssignments healthy-models
rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
uses --id healthy-java-models --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-model-tools java=true
reading TestModelAssignments healthy-java-models

# install-jj's healthy route reads the real release before the fault: mise installs jj through
# the row's github: spec, and its data goes before the seeded case.
uses --id healthy-jj --timeout "$bound" .github/actions/install-jj
reading TestHealthyJJ healthy-jj
clear_mise

# Cached jj corruption runs before the proxy, since mise still resolves its version list.
reading TestMiseSeedLocation jj-primary
uses --id jj-primary --continue-on-error --timeout "$bound" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-jj
reading TestCorruptInstall jj-primary
clear_mise
: > "$work/curl.log"
carrier_fault
reading TestFaultAssociation probe-nowhere

# Each real refusal has its own start mark, outcome and unchanged 600-second reading.
nowhere=(--continue-on-error --timeout "$bound")
CRANE_AT=$(now)
uses --id base-crane "${nowhere[@]}" --env "CI_TOOLS_GHCR_BASE=$dead" .github/actions/install-crane
CHANGIE_AT=$(now)
uses --id base-changie "${nowhere[@]}" --env "CI_TOOLS_GHCR_BASE=$dead" .github/actions/install-changie
JJ_AT=$(now)
uses --id base-jj "${nowhere[@]}" --env "CI_TOOLS_GHCR_BASE=$dead" .github/actions/install-jj
BUN_AT=$(now)
uses --id base-bun "${nowhere[@]}" --env "CI_TOOLS_NPM_BASE=$dead" .github/actions/setup-bun
rm -rf "$RUNNER_TEMP/elan"
ELAN_AT=$(now)
uses --id base-elan "${nowhere[@]}" --env "CI_TOOLS_GHCR_BASE=$dead" .github/actions/install-elan
UV_AT=$(now)
uses --id base-uv "${nowhere[@]}" --env "CI_TOOLS_URL_BASE=$dead" .github/actions/install-uv
PULUMI_DOCKER_AT=$(now)
step --id nowhere-pulumi-docker "${nowhere[@]}" --env "CI_TOOLS_URL_BASE=$dead" -- bash -c "$docker_plugin"
PULUMI_CLI_AT=$(now)
uses --id base-pulumi "${nowhere[@]}" --env "http_proxy=$dead" --env "https_proxy=$dead" .github/actions/install-pulumi
reading TestNowhereInstalls nowhere-baseline \
  --env "CRANE=$(outcome base-crane)" --env "CHANGIE=$(outcome base-changie)" --env "JJ=$(outcome base-jj)" \
  --env "BUN=$(outcome base-bun)" --env "ELAN=$(outcome base-elan)" --env "UV=$(outcome base-uv)" \
  --env "PULUMI_DOCKER=$(outcome nowhere-pulumi-docker)" --env "PULUMI_CLI=$(outcome base-pulumi)" \
  --env "CRANE_AT=$CRANE_AT" --env "CHANGIE_AT=$CHANGIE_AT" --env "JJ_AT=$JJ_AT" --env "BUN_AT=$BUN_AT" \
  --env "ELAN_AT=$ELAN_AT" --env "UV_AT=$UV_AT" --env "PULUMI_DOCKER_AT=$PULUMI_DOCKER_AT" --env "PULUMI_CLI_AT=$PULUMI_CLI_AT"

# Only this installation retains the full retry ladder. The actual curl.log remains evidence.
uses --id head-crane --timeout "$bound" --env CI_TOOLS_PROOF_FULL_LADDER=crane-head .github/actions/install-crane
reading TestInstalledTool head-crane
uses --id head-changie --timeout "$bound" .github/actions/install-changie
reading TestInstalledTool head-changie
uses --id head-jj --timeout "$bound" .github/actions/install-jj
reading TestInstalledTool head-jj
uses --id head-bun --timeout "$bound" .github/actions/setup-bun
reading TestInstalledTool head-bun
rm -rf "$RUNNER_TEMP/elan"
uses --id head-elan --timeout "$bound" .github/actions/install-elan
reading TestInstalledTool head-elan
uses --id head-uv --timeout "$bound" .github/actions/install-uv
reading TestInstalledTool head-uv
step --id docker-plugin --timeout "$bound" -- bash -c "$docker_plugin"
reading TestInstalledTool docker-plugin --env "INSTALLED=$(output docker-plugin tarball)"
uses --id head-pulumi --timeout "$bound" --env "CI_TOOLS_URL_BASE=$dead" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-pulumi
reading TestInstalledTool head-pulumi
uses --id head-helm --timeout "$bound" .github/actions/install-helm
reading TestInstalledTool head-helm
uses --id head-bazel --timeout "$bound" .github/actions/setup-bazel job=tool-fallback bazel-diff=true restore-cache=false
reading TestInstalledTool head-bazel
uses --id head-omp --timeout "$bound" .github/actions/install-omp
reading TestInstalledTool head-omp

# Conftest's real route is install-model-tools, whose prepare-conftest.sh refuses before any model
# install. Each case starts from an empty prerequisite cache, so no verified archive serves it.
rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
CONFTEST_AT=$(now)
uses --id nowhere-conftest "${nowhere[@]}" --env "CI_TOOLS_GHCR_BASE=$dead" .github/actions/install-model-tools java=false
reading TestNowhereInstalls nowhere-conftest --env "CONFTEST=$(outcome nowhere-conftest)" --env "CONFTEST_AT=$CONFTEST_AT"
rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
corrupt_action conftest-primary conftest --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-model-tools java=false
rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
corrupt_action conftest-second-source conftest --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-model-tools java=false
: > "$work/corrupt"

rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
uses --id fallback-models --timeout "$bound" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-model-tools java=false
reading TestModelAssignments fallback-models
rm -rf "$RUNNER_TEMP/model-tools" "$RUNNER_TEMP/model-tools-prerequisites"
uses --id fallback-java-models --timeout "$bound" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-model-tools java=true
reading TestModelAssignments fallback-java-models
reading TestModelConsumers consumers --env "CI_TOOLS_GHCR_BASE=$ghcr"
reading TestModelConcurrentPublication concurrent

# Transferred and cached corruption of the baseline rows, each a real action invocation.
corrupt_action crane-primary crane --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-crane
corrupt_action crane-second-source crane --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-crane
corrupt_action changie-primary changie --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-changie
corrupt_action changie-second-source changie --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-changie
# head-jj's mise install and download cache go, so this install meets the fault and reads the copy.
rm -rf "$MISE_DATA_DIR/installs" "$MISE_CACHE_DIR"
corrupt_action jj-second-source jj --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-jj
: > "$work/corrupt"
reading TestChangedInstalledBun bun-primary
uses --id bun-primary --continue-on-error --timeout "$bound" .github/actions/setup-bun
reading TestCorruptInstall bun-primary
rm -f "$HOME/.bun/bin/bun" "$HOME/.bun/bin/bunx"
corrupt_action bun-second-source bun-linux-x64 --env "CI_TOOLS_NPM_BASE=$npm" .github/actions/setup-bun
rm -rf "$RUNNER_TEMP/elan"
corrupt_action elan-primary elan --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-elan
rm -rf "$RUNNER_TEMP/elan"
corrupt_action elan-second-source elan --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-elan
corrupt_action uv-primary uv --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_URL_BASE=$url" .github/actions/install-uv
corrupt_action uv-second-source uv --env "CI_TOOLS_URL_BASE=$url" .github/actions/install-uv
printf 'pulumi-docker\n' > "$work/corrupt"
step --id pulumi-docker-primary --continue-on-error --timeout "$bound" --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_URL_BASE=$url" -- bash -c "$docker_plugin"
reading TestCorruptInstall pulumi-docker-primary
step --id pulumi-docker-second-source --continue-on-error --timeout "$bound" --env "CI_TOOLS_URL_BASE=$url" -- bash -c "$docker_plugin"
reading TestCorruptInstall pulumi-docker-second-source
corrupt_action pulumi-cli-primary pulumi-cli --env "CI_TOOLS_URL_BASE=$url" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-pulumi
corrupt_action pulumi-cli-second-source pulumi-cli --env "CI_TOOLS_URL_BASE=$dead" --env "CI_TOOLS_GITHUB_BASE=$github" .github/actions/install-pulumi
corrupt_action helm-primary helm --env "CI_TOOLS_URL_BASE=$url" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-helm
corrupt_action helm-second-source helm --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-helm
corrupt_action omp-primary omp --env "CI_TOOLS_GITHUB_BASE=$github" --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-omp
corrupt_action omp-second-source omp --env "CI_TOOLS_GHCR_BASE=$ghcr" .github/actions/install-omp
: > "$work/corrupt"
reading TestFinalInstalledTools after-the-refusals
export http_proxy='' https_proxy='' HTTP_PROXY='' HTTPS_PROXY=''
printf 'tool-fallback: real caller readings completed; retain curl.log for direct retry evidence\n'
