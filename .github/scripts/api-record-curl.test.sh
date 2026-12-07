#!/usr/bin/env bash
# Real curl requests through gh_read_curl and the shared forwardSocket implementation.
# Node's harness starts independent loopback servers (including a held, non-listening port),
# compares their traces with the real journal, and checks curl's own retry loop and stdio.
# Run: bash .github/scripts/api-record-curl.test.sh
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
node --test --test-name-pattern='curl' "$root/.github/actions/api-record/test/forward.test.cjs"
