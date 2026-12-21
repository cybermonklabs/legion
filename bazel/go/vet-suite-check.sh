#!/usr/bin/env bash
# The program of //bazel/go:vet_suite_test (vet.bzl, go_vet_suite_test): the analyzers the Go
# SDK's cmd/vet runs, read off the Suite of its vendored golang.org/x/tools/go/analysis/suite/vet,
# against VET_ANALYZERS, the analyzers of //bazel/go:vet. Each line of the Suite must be an
# `<identifier>.Analyzer,` entry, a comment or blank: a line of any other shape fails the test
# rather than leaving an analyzer out of the comparison.
set -euo pipefail
expected=@@EXPECTED@@
suite=@@SUITE@@
block=$(sed -n '/^var Suite = /,/^}/p' "$suite")
if [ -z "$block" ]; then
  echo "vet_suite_test: $suite has no var Suite block, so it cannot say what go vet runs" >&2
  exit 1
fi
unread=$(printf '%s\n' "$block" | sed '1d;$d' | grep -Ev '^[[:space:]]*([A-Za-z_][A-Za-z0-9_]*\.Analyzer,)?[[:space:]]*(//.*)?$' || true)
if [ -n "$unread" ]; then
  printf 'vet_suite_test: these lines of the Suite of %s are no <identifier>.Analyzer, entry:\n%s\n' "$suite" "$unread" >&2
  exit 1
fi
actual=$(printf '%s\n' "$block" | sed '1d;$d' | sed -nE 's/^[[:space:]]*([A-Za-z_][A-Za-z0-9_]*)\.Analyzer,.*/\1/p' | LC_ALL=C sort)
if [ -z "$actual" ]; then
  echo "vet_suite_test: read no analyzer from the Suite of $suite, so it cannot say what go vet runs" >&2
  exit 1
fi
if ! diff <(printf '%s\n' "$actual") "$expected"; then
  echo "vet_suite_test: VET_ANALYZERS of bazel/go/vet.bzl (>) is not the Suite of the Go SDK's cmd/vet (<), $suite" >&2
  exit 1
fi
echo "vet_suite_test: VET_ANALYZERS is the $(wc -l < "$expected") analyzers of the Go SDK's cmd/vet"
