#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077
source "$(dirname -- "$0")/production-process-env.sh"
run_production_reader request "$@"
