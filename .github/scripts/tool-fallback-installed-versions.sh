#!/usr/bin/env bash
set -euo pipefail

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
proof=.github/scripts/ci-tools-proof.sh
wrong=""
"$proof" version-answers crane "$(crane version)" || wrong="$wrong crane"
"$proof" version-answers changie "$(changie --version)" || wrong="$wrong changie"
"$proof" version-answers gotestsum "$(gotestsum --version)" || wrong="$wrong gotestsum"
"$proof" version-answers jj "$(jj --version)" || wrong="$wrong jj"
"$proof" version-answers bun-linux-x64 "$(bun --version)" || wrong="$wrong bun-linux-x64"
"$proof" version-answers elan "$(elan --version)" || wrong="$wrong elan"
"$proof" version-answers uv "$("$LEGION_TEST_UV" --version)" || wrong="$wrong uv"
"$proof" version-answers pulumi-cli "$(pulumi version)" || wrong="$wrong pulumi-cli"
"$proof" version-answers helm "$(helm version --short)" || wrong="$wrong helm"
ci_tools_verify bazelisk "$(command -v bazel)" "the bazelisk on this runner's PATH" || wrong="$wrong bazelisk"
"$proof" version-answers bazel "$(bazel --version)" || wrong="$wrong bazel"
"$proof" version-answers bazel-diff "$(bazel-diff --version)" || wrong="$wrong bazel-diff"
plugin='read'
tarball="$1"
echo "pulumi-docker is the tarball $tarball, and its row pins $(ci_tools_field pulumi-docker version)"
ci_tools_verify pulumi-docker "$tarball" "the docker provider plugin tarball this job installed" ||
  plugin=refused
bunx='read'
"$proof" installed-bunx || bunx=refused
refusals='read'
"$proof" refusals github.com || refusals=refused
"$proof" refusals get.helm.sh || refusals=refused
if [ -n "$wrong" ]; then
  echo "::error::$wrong answered a version its row does not pin, so the source that served it served something else" >&2
fi
if [ -n "$wrong" ] || [ "$plugin" = refused ] || [ "$bunx" = refused ] || [ "$refusals" = refused ]; then
  exit 1
fi
