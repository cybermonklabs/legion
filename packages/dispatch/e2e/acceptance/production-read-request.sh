#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077
exec bun "$(dirname -- "$0")/production-read.ts" request "$@"
