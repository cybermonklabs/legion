#!/usr/bin/env bash
# Every row of .github/ci-tools.yaml printed beside the two call sites that read its digest: the
# line of the manifest that holds the literal, and what reads that row in an action, in the rig,
# in the Mac bootstrap or in a ci_tool repository of MODULE.bazel (bazel/tools/repositories.bzl).
# Each consumer checks the installed tool against the row's digest.
# A row nothing reads fails the job, since its digest is then pinned and read by no install.
#
# Who runs it: the x86_64 tool fallback proof, .github/ci/jobs/tool-fallback.test.sh, second of
# its steps;
# .github/ci-notes/ci-job-tool-fallback.md#why-every-row-is-printed-beside-the-two-call-sites-that-read-its-digest
# says why one literal is the evidence. It takes no argument, and runs from the root of the copy
# of that target's files, which holds .github/actions, the Mac bootstrap and MODULE.bazel.
#
# Run from the repository root: .github/scripts/tool-fallback-row-call-sites.sh
# CI runs it in //.github/ci/jobs:tool_fallback_test.
set -euo pipefail

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
rows=$(ci_tools_rows)
# MODULE.bazel's literal rows dictionaries are valid Python expressions.
# Read the dictionary nodes, including multiline entries, rather than grep one source line.
native_readers=$(python3 -B - <<'PY'
import ast
from pathlib import Path

path = Path("MODULE.bazel")
text = path.read_text()
lines = text.splitlines()
for call in ast.walk(ast.parse(text, filename=str(path))):
    if not isinstance(call, ast.Call) or not isinstance(call.func, ast.Name) or call.func.id != "ci_tool":
        continue
    for argument in call.keywords:
        if argument.arg != "rows":
            continue
        if not isinstance(argument.value, ast.Dict):
            raise SystemExit("MODULE.bazel: ci_tool rows must be a literal dictionary")
        for value in argument.value.values:
            row = ast.literal_eval(value)
            if not isinstance(row, str):
                raise SystemExit("MODULE.bazel: each ci_tool row name must be a string")
            print(f"{row}\t{path}:{value.lineno}:{lines[value.lineno - 1]}")
PY
)
unread=""
for row in $rows; do
  digest=$(ci_tools_digest "$row")
  echo "$row: sha256 $digest, of $(ci_tools_field "$row" digest_of)"
  pinned=$(grep -n "digest: $digest" .github/ci-tools.yaml || true)
  # The lines that read the row rather than every line that says its name: a
  # ci_tools_* call that names it, the `row=` an action or the Mac bootstrap assigns where the
  # call site names the row through a variable, and the ci_tool's actual `rows` dictionary.
  # Match each row's whole name, so jj-aarch64 cannot count as a reader of jj.
  row_pattern=$(printf '%s' "$row" | sed 's/[][\\.^$*+?(){}|]/\\&/g')
  readers=$( {
    grep -rnE -- "(^|[^[:alnum:]_-])${row_pattern}([^[:alnum:]_-]|$)" \
      .github/actions .github/scripts/ci-tools-proof.sh \
      .github/scripts/bootstrap-bazel-macos.sh | grep -E 'ci_tools_|row=' || true
    while IFS=$'\t' read -r name site; do
      if [ "$name" = "$row" ]; then printf '%s\n' "$site"; fi
    done <<<"$native_readers"
  } )
  echo "  the manifest's own line:"
  printf '%s\n' "$pinned" | sed 's|^|    .github/ci-tools.yaml:|'
  echo "  what reads that row, in an action, the rig, the Mac bootstrap or a ci_tool repository:"
  printf '%s\n' "$readers" | sed 's|^|    |'
  { [ -n "$pinned" ] && [ -n "$readers" ]; } || unread="$unread $row"
done
if [ -n "$unread" ]; then
  echo "::error::nothing reads$unread, so that row's digest is pinned and read by no install" >&2
  exit 1
fi
