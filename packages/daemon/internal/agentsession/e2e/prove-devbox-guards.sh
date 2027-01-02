#!/usr/bin/env bash
# Run from any directory with the live guard checkout, Bun, and a disposable PostgreSQL server.
# Run as root to include the separate Unix tool-user case.
set -euo pipefail

: "${LEGION_DEVBOX_GUARDS:?set to the absolute path of the dev box omp/extensions directory}"
: "${LEGION_TEST_PG_DSN:?set to a disposable PostgreSQL service with permission to create test databases}"
[[ $LEGION_DEVBOX_GUARDS == /* ]] || { echo 'LEGION_DEVBOX_GUARDS must be an absolute path' >&2; exit 1; }
command -v bun >/dev/null || { echo 'Bun must be on PATH' >&2; exit 1; }

cd -- "$(dirname -- "$0")"
exec go test -tags=devboxguards -count=1 -v -run '^TestDevboxGuards$' .
