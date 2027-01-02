#!/usr/bin/env bash
set -euo pipefail

root=${TEST_SRCDIR:?}/${TEST_WORKSPACE:?}
# shellcheck source=bazel/sh/test-lib.sh
source "$root/bazel/sh/test-lib.sh"
# shellcheck source=scripts/e2e/lib/postgres-image.sh
source "$root/scripts/e2e/lib/postgres-image.sh"
digest=${postgres_image##*:}
loader_tag=${postgres_image%@*}:pgvector-textsearch-${digest:0:8}

declare -A exceptions=()
declare -A remaining=()
while IFS=$'\t' read -r path repository selector count reason; do
  [[ -n $path && -n $repository && -n $selector && $count =~ ^[1-9][0-9]*$ && -n $reason ]]
  remaining["$path $repository$selector"]=$count
  exceptions["$path $repository$selector"]=$reason
done < "$root/bazel/images/postgres_image_pin_exceptions.tsv"

found=0
while IFS=$'\t' read -r path line reference kind; do
  place=$path:$line
  key="$path $reference"
  if [[ $kind == postgres && ${remaining[$key]:-0} -gt 0 && $reference != "$postgres_image" ]]; then
    check "$place $reference (${exceptions[$key]})" true
    remaining["$key"]=$((remaining[$key] - 1))
  elif [[ $reference == "$postgres_image" ]]; then
    check "$place $reference" true
    if [[ $kind != owner ]]; then found=$((found + 1)); fi
  elif [[ $path == bazel/images/tags.bzl && $reference == "$loader_tag" ]]; then
    check "$place $reference (local Bazel image tag)" true
  elif [[ $kind == postgres || $reference == *"@sha256:$digest" ]]; then
    check "$place $reference, expected $postgres_image" false
  fi
done < "$TEST_SRCDIR/$1"
for key in "${!remaining[@]}"; do
  if [[ ${remaining[$key]} -gt 0 ]]; then
    check "exception no longer matches ${remaining[$key]} occurrence(s): $key" false
  fi
done
check 'the checkout holds a pin to the PostgreSQL image' "$([[ $found -gt 0 ]] && echo true || echo false)"
summary 'all PostgreSQL image pins match the image row'
