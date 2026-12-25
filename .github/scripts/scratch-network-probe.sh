#!/usr/bin/env bash
# Scratch only, never merged: what network a test's processes reach. It passes only where none.
echo "probe: /proc/net/dev:"
cat /proc/net/dev 2>&1
if getent hosts github.com; then echo "probe: DNS resolves github.com"; reached=1; else echo "probe: DNS does not resolve github.com"; fi
if timeout 5 bash -c 'exec 3<>/dev/tcp/140.82.112.3/443' 2>/dev/null; then echo "probe: TCP 140.82.112.3:443 connects"; reached=1; else echo "probe: TCP 140.82.112.3:443 does not connect"; fi
[ -z "${reached:-}" ]
