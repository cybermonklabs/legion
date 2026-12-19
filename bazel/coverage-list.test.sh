#!/usr/bin/env bash
# Tests for bazel/coverage-list.py's configuration reader over rc files alone (coverage-list-rc.sh,
# which this harness sources). The checkouts each case reads (.bazelrc) are written here by hand,
# under $TMPDIR (mktemp -d honours it), never /tmp by name, and nothing here reaches Bazel or the
# network.
#
# Run from anywhere: bazel/coverage-list.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tool="$script_dir/coverage-list.py"
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

# The configuration reader's cases, over checkouts of an rc file alone.
# shellcheck source=bazel/coverage-list-rc.sh
source "$script_dir/coverage-list-rc.sh"

summary "coverage-list.py's configuration reader over rc files alone"
