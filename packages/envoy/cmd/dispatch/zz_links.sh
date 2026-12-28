#!/usr/bin/env bash
set -uo pipefail
uname -m
(gcc --version | head -1; ld --version | head -1; ld.gold --version | head -1; grep PRETTY /etc/os-release) 2>&1
for f in "$@"; do ls -lL "$f"; echo "linker note: $(grep -aoE 'gold [0-9]+\.[0-9]+' "$f" | sort -u | tr '\n' ' ')"; done
exit 0
