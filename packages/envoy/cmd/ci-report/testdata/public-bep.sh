#!/usr/bin/env bash
# Preserve recorded BEP events except command-line/environment records: those
# contain a private issue branch name and are not target/case/tag evidence.
set -euo pipefail
jq -c 'select(.id | (has("unstructuredCommandLine") or has("optionsParsed") or has("structuredCommandLine")) | not)' "${1:?usage: public-bep.sh <raw-bep.json>}"
