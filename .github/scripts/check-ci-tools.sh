#!/usr/bin/env bash
# The tree-only gate on .github/ci-tools.yaml. It installs nothing and makes no network read.
# jv validates the native manifest root against .github/ci-tools.schema.json. Conftest combines
# that YAML with the native worker Dockerfile and evaluates rules/conftest/ci-tools plus the
# authoritative ci_tools.pairing namespace in rules/conftest/quint-pairing.
#
# Schema owns static fields, source-specific required pairs, native value classes, allowed
# null/empty fields and digest formats. Both native readers guard the declared value classes.
# Rego owns the relationships: unique trimmed names; version-bearing URLs and archive members;
# primary member/archive digest coupling; Bun, worker ARG, Go constant and conditional Helm
# pins; architecture pairs; and the shared Quint/evaluator/Apalache pairing. A bundle row or
# the actual model-tools directory, including an empty directory, requires the pairing policy.
#
# Rule 3 reads original text in every file under .github, except this manifest and basenames
# holding .test., for release-asset URLs and download hosts derived from declared source URLs.
# Its npm half reads only lower-case .yml/.yaml under actions and workflows. The measured URL
# patterns and their explicit reach boundaries live beside asset_body/api_body in the policy.
# Own-repository assets, exact declared URLs and valid single-source entries are allowed.
# Declines require a live URL, real digest-bearing pin file, Dockerfile ARG identity where
# applicable, no already-covered repository and a substantive reason. Rule 4 refuses short
# tool-blob registry references in every scanned file except .github/ci-images.yaml.
#
# ci-tools-inputs.sh is a separate checked Bash process. It supplies only original bytes,
# an original NUL filename inventory and separate load stream, successful repo-paths output, directory presence and
# standard -ef pin/manifest identities under data.ci_tools_context. Required read/encoding/process
# failures refuse; identity facts require exactly the distinct consumed pin paths and booleans.
# Arbitrary scanned invalid UTF-8 alone is a named skip. Diagnostics use original source paths and actual raw-text
# lines, or manifest row/index/field JSON pointers. No YAML physical line is invented.
#
# The actual Conftest status and standard JSON report must agree: status 0 with no failures
# passes, and status 1 with failures is a domain denial. Any other pairing, and an engine, read,
# malformed-report or zero-rule failure, is an evaluation failure, not a domain denial.
# The main namespace must evaluate at least one rule.
# Run from anywhere: bash .github/scripts/check-ci-tools.sh
# mise run check:ci-tools verifies both policy directories, then invokes this entry once.
set -euo pipefail
cd "$(dirname "$0")/../.."
CI_TOOLS=.github/ci-tools.yaml
SCHEMA=.github/ci-tools.schema.json
POLICY=rules/conftest/ci-tools
PAIRING=rules/conftest/quint-pairing
INPUTS=.github/scripts/ci-tools-inputs.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0
if ! jv "$SCHEMA" "$CI_TOOLS" > "$work/jv.out" 2>&1; then
  printf '::error file=%s::%s refuses the native %s, or cannot read it; locations are manifest JSON pointers.\n' "$SCHEMA" "$SCHEMA" "$CI_TOOLS" >&2
  cat "$work/jv.out" >&2
  failed=1
fi
if ! bash "$INPUTS" "$work"; then
  printf '::error file=%s::native input preparation failed; no successful policy evaluation is claimed\n' "$INPUTS" >&2
  exit 1
fi
policy_status=0
conftest test --combine --no-color --show-builtin-errors --output json \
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
  # parse_config errors have no filename argument. Keep the original required identities and
  # declaring pointers beside engine diagnostics, without claiming which input caused them.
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
