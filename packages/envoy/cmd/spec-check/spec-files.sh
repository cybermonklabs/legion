#!/usr/bin/env bash
# Check the declared spec documents, including a repository that has no spec yet.
set -euo pipefail
exec "${1:?usage: spec-files.sh <spec-check binary>}" tree --dir .dispatch/spec --allow-empty
