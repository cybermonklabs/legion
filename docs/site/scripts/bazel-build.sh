#!/usr/bin/env bash
# The command of //docs/site:build (bazel/bun/defs.bzl, bun_output), run from the root of the
# action's copy of the declared files: builds the static site with the declared reference binaries,
# checks it, and copies it into the output directory, its one argument.
#
# The binaries are the target's tool :reference_binaries, a directory output.sh puts first on PATH
# under its own name. The generators read the examples under deploy/kubernetes from the copy
# (DOCS_EXAMPLES_DECLARED, generators/legion-config.ts), which holds the declared files alone.
# The site's pages embed screenshots that this build does not take: docs-site.yaml adds them at
# publication (docs/site/README.md).
set -euo pipefail

if [ "$#" -ne 1 ]; then
  echo "usage: $0 <output directory>" >&2
  exit 2
fi
output=$1
bin_dir=${PATH%%:*}/reference_binaries
[ -x "$bin_dir/legion" ] || { echo "bazel-build.sh: no declared reference binaries in $bin_dir" >&2; exit 1; }

# The generated API modules that packages/contracts/src imports (generators/dispatch-api.ts and
# dispatch-tools.ts read it), which the root manifest's postinstall writes in a checkout.
bun packages/contracts/scripts/gen-api.ts
DOCS_REFERENCE_BIN_DIR="$bin_dir" DOCS_EXAMPLES_DECLARED=1 bun run docs:build
ls -l docs/site/dist/THIRD_PARTY_NOTICES.txt
PRIVATE_NAME_PUBLIC_ONLY=yes .github/scripts/check-private-names.sh docs/site/dist
cp -a docs/site/dist/. "$output/"
