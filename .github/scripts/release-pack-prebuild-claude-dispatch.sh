#!/usr/bin/env bash
set -euo pipefail

package_dir=${1:?package directory}

(cd "$package_dir" && bun scripts/build.ts)
