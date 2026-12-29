#!/usr/bin/env bash
set -u
export TMPDIR=$(mktemp -d)
cd "$(dirname "$0")"
for r in 1 2; do python3 -I bench-call.py 40 tree-u tree-y; done
python3 -I bench-parts.py 40 tree-y
for r in 1 2; do python3 -I runner-phases.py 40 tree-u; python3 -I runner-phases.py 40 tree-y; done
nproc; python3 --version; bash --version | head -1
