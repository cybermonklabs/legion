#!/usr/bin/env bash
set -euo pipefail
root=$(dirname "${BASH_SOURCE[0]}")
python3 "$root/ci-cache-compare.test.py"
python3 "$root/ci-cache-find.test.py"
