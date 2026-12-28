#!/usr/bin/env bash
set -euo pipefail
uname -m
for f in "$@"; do ls -lL "$f"; done
