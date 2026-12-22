#!/usr/bin/env bash
# Check the repository's declared architecture notes in the Bazel runfiles.
set -euo pipefail
exec "${1:?usage: architecture-notes.sh <architecture-check binary>}" .dispatch/architecture
