#!/usr/bin/env bash
set -euo pipefail

log=${1:?readback required cases: usage: readback-required-cases.sh <test log> <test arguments>...}
shift
given=()
while (($# > 0)); do
  case $1 in
    -test.run | --test.run)
      shift
      (($# == 0)) || shift
      continue
      ;;
    -test.run=* | --test.run=*)
      shift
      continue
      ;;
  esac
  given+=("$1")
  shift
done

exec "${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/packages/daemon/internal/daemon/readback_required_cases.sh" "$log" "${given[@]}"
