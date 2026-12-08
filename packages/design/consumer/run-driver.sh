#!/usr/bin/env bash
# Run only in the authorized builds Job: this builds two apps and launches Chromium.
set -e
consumer=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
cd "$consumer"
exec bun driver.ts "$@"
