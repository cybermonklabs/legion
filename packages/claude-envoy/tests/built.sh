#!/usr/bin/env bash
# The action of //packages/claude-envoy:built (bazel/bun/defs.bzl's bun_output, from its copy's
# root): one `scripts/build.ts --out` of this tree, as scripts/verify-build.sh's first build, and
# that build's dist/ and legion/ in <output>/claude-envoy-built.tar, as verify-build.sh tars them.
# The targets whose tests or pack read the two directories extract the tar into their copies. A tar
# and not the directories, because Bazel makes every file of an output directory executable, and
# the packs carry the modes the build gave each file.
#
# Usage: tests/built.sh <output>
set -euo pipefail

output=$1
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
bun packages/claude-envoy/scripts/build.ts --out "$scratch/plugin"
tar -cf "$output/claude-envoy-built.tar" -C "$scratch/plugin" dist legion
