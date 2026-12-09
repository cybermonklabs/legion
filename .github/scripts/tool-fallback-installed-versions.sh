#!/usr/bin/env bash
# What the head's own installs under the fault left on this runner: every tool is held to the
# version its row pins, the docker provider plugin's tarball to its row's digest, the Bun install
# to the bunx beside it, and the fault proxy is asked how many requests to github.com and to
# get.helm.sh it refused since the probe, which is the half a version and a digest cannot say.
#
# Who runs it: the step "Check every tool is the version its row pins" of
# .github/workflows/ci-job-tool-fallback.yaml's tool-fallback job; the comments below say what each of
# those readings answers for. Its one argument is the docker provider plugin's tarball, which the
# install-docker-plugin step hands back as `steps.docker-plugin.outputs.tarball`: a step's output
# is a workflow expression, which no script can read, so the step passes it. That job checks this
# repository out in its first step, above every step below it, so this script, the helper it
# sources and the rig it runs are all in the checkout when the step runs.
#
# Run from the repository root: LEGION_TEST_UV=<uv binary> .github/scripts/tool-fallback-installed-versions.sh <tarball>
# LEGION_TEST_UV is the uv binary the install-uv action fetched, which that action writes to
# GITHUB_ENV; the script runs it for uv's version. It reads it only inside a command
# substitution, so an unset one ends that subshell alone (`set -u`): uv's reading is empty, and
# the script ends naming uv among the tools that answered a version their rows do not pin.
# CI runs it in ci-job-tool-fallback.yaml's tool-fallback job, at the step "Check every tool is
# the version its row pins".
set -euo pipefail

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
wrong=""
.github/scripts/ci-tools-proof.sh version-answers crane "$(crane version)" || wrong="$wrong crane"
.github/scripts/ci-tools-proof.sh version-answers changie "$(changie --version)" || wrong="$wrong changie"
.github/scripts/ci-tools-proof.sh version-answers gotestsum "$(gotestsum --version)" || wrong="$wrong gotestsum"
.github/scripts/ci-tools-proof.sh version-answers jj "$(jj --version)" || wrong="$wrong jj"
.github/scripts/ci-tools-proof.sh version-answers bun-linux-x64 "$(bun --version)" || wrong="$wrong bun-linux-x64"
.github/scripts/ci-tools-proof.sh version-answers elan "$(elan --version)" || wrong="$wrong elan"
.github/scripts/ci-tools-proof.sh version-answers uv "$("$LEGION_TEST_UV" --version)" || wrong="$wrong uv"
.github/scripts/ci-tools-proof.sh version-answers pulumi-cli "$(pulumi version)" || wrong="$wrong pulumi-cli"
# The runner image carries a helm of its own at another version, so this reading is also what
# tells the helm install-helm put first on PATH from the image's.
.github/scripts/ci-tools-proof.sh version-answers helm "$(helm version --short)" || wrong="$wrong helm"
# bazelisk answers its own version only through `bazel version`, which starts a Bazel server
# behind it, so its reading is the digest of the binary on PATH, by the one digest reader of this
# repository, as the jj binary's is in the arm64 job. `bazel --version` is the Bazel binary's own
# answer, which bazelisk gives from the binary setup-bazel seeded its cache with.
ci_tools_verify bazelisk "$(command -v bazel)" "the bazelisk on this runner's PATH" || wrong="$wrong bazelisk"
.github/scripts/ci-tools-proof.sh version-answers bazel "$(bazel --version)" || wrong="$wrong bazel"
.github/scripts/ci-tools-proof.sh version-answers bazel-diff "$(bazel-diff --version)" || wrong="$wrong bazel-diff"
# The docker provider plugin prints no version of its own: nothing is installed, and
# what the action hands back is the tarball the live tests are given. Its reading is
# therefore the row's own digest, read by the one digest reader of this repository.
# The name of that tarball is no reading at all: install-docker-plugin builds it
# from `ci_tools_field pulumi-docker version`, the field this step would compare it
# with, so the two cannot disagree. What holds the name to the constant the live
# tests read is .github/scripts/check-ci-tools.sh, in lint.
# A digest is no version, so this keeps its own word as the bunx reading does rather
# than joining the list below, whose sentence is about versions.
plugin='read'
tarball="$1"
echo "pulumi-docker is the tarball $tarball, and its row pins $(ci_tools_field pulumi-docker version)"
ci_tools_verify pulumi-docker "$tarball" "the docker provider plugin tarball this job installed" ||
  plugin=refused
# The name that Bun install must have left beside the bun one of those lines read. It
# is a reading of its own and not one more version-answers line because what can be
# missing here is the name rather than the version: npm serves the binary alone, so a
# faulted install that left no bunx behind answers every reading above and fails at
# the first bunx a later job runs. The verb prints which of the three things it reads
# — the name, the version, the bytes — was wrong, so this keeps its own word and does
# not join the list below, whose sentence is about versions.
bunx='read'
.github/scripts/ci-tools-proof.sh installed-bunx || bunx=refused
# The other half of every reading above: how many requests to github.com and to get.helm.sh the
# fault proxy refused since the probe, and which. A version says which tool is here and a
# digest says it is the pinned one; neither can say that the first source did not
# serve it, because a row's two sources are one binary by design. The 504s say it.
# get.helm.sh is read on its own because helm's install is the one that asks it: a count of
# github.com alone would pass with helm read from its primary.
refusals='read'
.github/scripts/ci-tools-proof.sh refusals github.com || refusals=refused
.github/scripts/ci-tools-proof.sh refusals get.helm.sh || refusals=refused
if [ -n "$wrong" ]; then
  echo "::error::$wrong answered a version its row does not pin, so the source that served it served something else" >&2
fi
if [ -n "$wrong" ] || [ "$plugin" = refused ] || [ "$bunx" = refused ] || [ "$refusals" = refused ]; then
  exit 1
fi
