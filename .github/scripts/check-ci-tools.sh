#!/usr/bin/env bash
# The tree-only gate on .github/ci-tools.yaml. It installs nothing and makes no network read.
# jv validates the native manifest root against .github/ci-tools.schema.json. Conftest combines
# that YAML with the native worker Dockerfile and evaluates rules/conftest/ci-tools plus the
# authoritative ci_tools.pairing namespace in rules/conftest/quint-pairing.
#
# Schema owns static fields, source-specific required pairs, native value classes, allowed
# null/empty fields and digest formats. Both native readers guard the declared value classes.
# Rego owns unique names across tools and pins, version-bearing URLs and archive members,
# primary member/archive digest coupling, Bun and Bazel pins, Go constants, conditional Helm
# pins, architecture pairs and shared Quint/evaluator/Apalache pairing. It also holds YAML
# fields to the line reading used by tools/bazelci/pins and bazel/bun/repositories.bzl.
# The worker image's bare ARGs receive manifest values through bazel-pins build-args.
# A bundle row or the actual model-tools directory requires the pairing policy.
#
# Rule 3 reads original text in every file under .github, except this manifest and basenames
# holding .test., for release-asset URLs and download hosts derived from declared source URLs.
# Its npm half reads only lower-case .yml/.yaml under actions and workflows. Own-repository
# assets, exact declared URLs and valid single-source entries are allowed. Declines require
# a live URL, real digest-bearing pin file, Dockerfile ARG identity where applicable, no
# already-covered repository and a substantive reason. Rule 4 refuses short tool-blob registry
# references in every scanned file except .github/ci-images.yaml.
#
# ci-tools-inputs.sh inventories the filesystem once with GNU find. A separate cp preserves
# the NUL load stream; base64 encodes filenames and bodies before jq checks framing and both
# inventories under data.ci_tools_context. Required read and process failures refuse before
# policy evaluation. Only arbitrary scanned invalid UTF-8 is a named skip. Diagnostics use
# original paths and raw-text lines or manifest JSON pointers, never invented YAML lines.
#
# Conftest status 0 with no failures passes; status 1 with failures is a domain denial.
# Engine, read, malformed-report and zero-rule failures are evaluation failures.
# The expected main namespace must evaluate at least one rule.
# Run from anywhere: bash .github/scripts/check-ci-tools.sh [--jv <executable>] [--conftest <executable>]
# With no option it runs the jv and conftest that PATH names. An option names the executable to
# run instead, as //.github/scripts:check_ci_tools passes the configured executables of its jv
# and conftest ci_tool repositories; an option whose path is empty or names no executable file
# refuses, whatever PATH holds. The gate hands ci-tools-inputs.sh the Conftest it runs.
set -euo pipefail
usage='usage: check-ci-tools.sh [--jv <executable>] [--conftest <executable>]'
declare -A given=()
while [[ $# -gt 0 ]]; do
  case $1 in
    --jv | --conftest)
      [[ $# -ge 2 ]] || { printf 'check-ci-tools: %s takes an executable path; %s\n' "$1" "$usage" >&2; exit 1; }
      path=$2
      [[ -z $path || $path == /* ]] || path=$PWD/$path
      [[ -n $path && -f $path && -x $path ]] ||
        { printf "check-ci-tools: %s '%s' names no executable file\n" "$1" "$2" >&2; exit 1; }
      given[${1#--}]=$path
      shift 2
      ;;
    *) printf 'check-ci-tools: unknown argument %s; %s\n' "$1" "$usage" >&2; exit 1 ;;
  esac
done
cd "$(dirname "$0")/../.."
for tool in jv conftest jq base64; do
  [[ ! ${given[$tool]+set} ]] || continue
  command -v "$tool" > /dev/null || { printf 'check-ci-tools: missing required tool: %s\n' "$tool" >&2; exit 1; }
done
jv=${given[jv]:-$(command -v jv)}
conftest=${given[conftest]:-$(command -v conftest)}
[[ $jv == /* ]] || jv=$PWD/$jv
[[ $conftest == /* ]] || conftest=$PWD/$conftest
CI_TOOLS=.github/ci-tools.yaml
SCHEMA=.github/ci-tools.schema.json
POLICY=rules/conftest/ci-tools
PAIRING=rules/conftest/quint-pairing
INPUTS=.github/scripts/ci-tools-inputs.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0
if ! "$jv" "$SCHEMA" "$CI_TOOLS" > "$work/jv.out" 2>&1; then
  printf '::error file=%s::%s refuses the native %s, or cannot read it; locations are manifest JSON pointers.\n' "$SCHEMA" "$SCHEMA" "$CI_TOOLS" >&2
  cat "$work/jv.out" >&2
  failed=1
fi
if ! bash "$INPUTS" "$work" "$conftest"; then
  printf '::error file=%s::native input preparation failed; no successful policy evaluation is claimed\n' "$INPUTS" >&2
  exit 1
fi
policy_status=0
"$conftest" test --combine --no-color --show-builtin-errors --output json \
  --policy "$POLICY" --policy "$PAIRING" --data "$work/facts.json" \
  "$CI_TOOLS" packages/daemon/docker/worker.Dockerfile \
  > "$work/verdict.json" 2> "$work/conftest.stderr" || policy_status=$?

# Conftest omits empty warnings/failures arrays. Require the expected namespace, valid standard
# counters/messages and a positive evaluated count, not a custom summary sentence or count.
if ! jq -e '
  type == "array" and length > 0 and
  all(.[]; type == "object" and .namespace == "main" and
    (.successes | type == "number" and . >= 0 and floor == .) and
    (.failures == null or (.failures | type == "array" and all(.[]; type == "object" and (.msg | type == "string")))) and
    (.warnings == null or (.warnings | type == "array" and all(.[]; type == "object" and (.msg | type == "string")))) and
    (.exceptions == null or (.exceptions | type == "array" and length == 0))) and
  ([.[] | .successes + ((.failures // [])|length) + ((.warnings // [])|length)] | add) > 0
' "$work/verdict.json" > /dev/null 2>&1; then
  printf '::error file=%s::conftest evaluation failed (status %s): malformed report, wrong main namespace, builtin error or zero evaluated rules\n' "$POLICY" "$policy_status" >&2
  cat "$work/conftest.stderr" >&2
  # parse_config errors have no filename argument. Preserve required source identities beside
  # engine diagnostics without claiming which input caused them.
  jq -r '.[] | "\(.path) (\(.declaration)): required input in this failed evaluation"' "$work/required.json" >&2
  exit 1
fi
problems=$(jq '[.[].failures[]?] | length' "$work/verdict.json")
if [[ ( $policy_status != 0 && ! ( $policy_status == 1 && $problems -gt 0 ) ) ||
      ( $policy_status == 0 && $problems -gt 0 ) ]]; then
  printf '::error file=%s::conftest evaluation failed: process status %s with %s reported failure(s) is not a domain denial\n' "$POLICY" "$policy_status" "$problems" >&2
  cat "$work/conftest.stderr" >&2
  exit 1
fi
if [[ $problems -gt 0 ]]; then
  jq -r '.[].failures[].msg' "$work/verdict.json" >&2
  printf '::error::%s problem(s) between %s and the tools CI installs\n' "$problems" "$CI_TOOLS" >&2
  failed=1
fi
[[ $failed == 0 ]] || exit 1
jq -r '.[].warnings[]?.msg' "$work/verdict.json"
