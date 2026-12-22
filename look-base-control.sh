#!/usr/bin/env bash
set -eu
git fetch --quiet --no-tags origin b2dbe5a41a97e86ec972955c2789a0012799fbb6
exec bash scripts/e2e/production-check-look-id.sh --base-commit b2dbe5a41a97e86ec972955c2789a0012799fbb6
