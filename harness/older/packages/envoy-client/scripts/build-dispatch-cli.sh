#!/usr/bin/env bash
set -euo pipefail
[ $# -ge 1 ] && [ $# -le 2 ] || {
  echo "build-dispatch-cli: usage: build-dispatch-cli.sh <out dir> [<metafile>]" >&2
  exit 2
}
entry=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)/bin/dispatch.ts
bun build "$entry" --outfile "$1/dispatch.js" --target bun --format esm ${2:+"--metafile=$2"}
