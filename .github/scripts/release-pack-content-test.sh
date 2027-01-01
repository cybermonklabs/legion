#!/usr/bin/env bash
set -euo pipefail
cd .github/scripts
exec python3 -B -m unittest -v "$@"
