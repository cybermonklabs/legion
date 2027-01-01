#!/usr/bin/env bash
set -euo pipefail

isolated=${1:?isolated repo root}
package_dir=${2:?package directory}

(cd "$isolated/$package_dir" && bun scripts/build.ts)
