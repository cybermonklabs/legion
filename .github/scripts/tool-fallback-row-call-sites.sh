#!/usr/bin/env bash
# Every row of .github/ci-tools.yaml printed beside the two call sites that read its digest: the
# line of the manifest that holds the literal, and what reads that row: an action, the rig, or a
# Bazel repository rule.
# A row nothing reads fails the job, since its digest is then pinned and read by no install.
#
# It reads the manifest; every file under .github/actions and .github/scripts/ci-tools-proof.sh,
# for the ci_tools_* calls and `row=` lines that name a row; and MODULE.bazel's literal row
# assignments and ci_tool platform-row mappings. Repository-rule aliases are resolved without
# running the module or selecting only the current host's row.
#
# Who runs it: the step "Print every row beside the two call sites that read its digest" of
# .github/workflows/ci-job-tool-fallback.yaml's tool-fallback job;
# .github/ci-notes/ci-job-tool-fallback.md#why-every-row-is-printed-beside-the-two-call-sites-that-read-its-digest
# says why one literal is the evidence. It takes no argument. That job checks this repository
# out in its first
# step, above every step below it, so this script is in the checkout when the step runs.
#
# Run from the repository root: .github/scripts/tool-fallback-row-call-sites.sh
# CI runs it in ci-job-tool-fallback.yaml's tool-fallback job, at the step "Print every row beside
# the two call sites that read its digest".
set -euo pipefail

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
rows=$(ci_tools_rows)
bazel_readers=$(python3 - <<'PY'
import ast
from pathlib import Path

path = Path("MODULE.bazel")
source = path.read_text()
tree = ast.parse(source, filename=str(path))
interfaces = {
    ("//bazel:ci_tools.bzl", "ci_tools_archive"): "row",
    ("//bazel/tools:repositories.bzl", "ci_tool"): "rows",
}
bindings = {}
for statement in tree.body:
    if not isinstance(statement, ast.Assign) or len(statement.targets) != 1:
        continue
    call = statement.value
    if not isinstance(statement.targets[0], ast.Name) or not isinstance(call, ast.Call):
        continue
    if not isinstance(call.func, ast.Name) or call.func.id != "use_repo_rule" or len(call.args) != 2:
        continue
    if not all(isinstance(value, ast.Constant) and isinstance(value.value, str) for value in call.args):
        continue
    field = interfaces.get(tuple(value.value for value in call.args))
    if field:
        bindings[statement.targets[0].id] = field
lines = source.splitlines()
for statement in tree.body:
    if not isinstance(statement, ast.Expr) or not isinstance(statement.value, ast.Call):
        continue
    call = statement.value
    if not isinstance(call.func, ast.Name) or call.func.id not in bindings:
        continue
    field = bindings[call.func.id]
    value = next((keyword.value for keyword in call.keywords if keyword.arg == field), None)
    if field == "rows":
        if not isinstance(value, ast.Dict):
            raise SystemExit(f"{path}:{call.lineno}: {call.func.id} requires a literal rows mapping for the reader census")
        values = value.values
    else:
        values = [value]
    for row in values:
        if not isinstance(row, ast.Constant) or not isinstance(row.value, str):
            raise SystemExit(f"{path}:{call.lineno}: {call.func.id} requires literal row names for the reader census")
        print(f"{row.value}\t{path}:{row.lineno}:{lines[row.lineno - 1]}")
PY
)
unread=""
for row in $rows; do
  digest=$(ci_tools_digest "$row")
  echo "$row: sha256 $digest, of $(ci_tools_field "$row" digest_of)"
  pinned=$(grep -n "digest: $digest" .github/ci-tools.yaml || true)
  # The lines that read the row rather than every line that says its name: a
  # ci_tools_* call that names it, and the `row=` an action assigns it to where the
  # call site names the row through a variable (.github/actions/setup-bun does).
  readers=$(grep -rn -- "$row" .github/actions .github/scripts/ci-tools-proof.sh \
    | grep -E 'ci_tools_|row=' || true)
  bazel_reader=""
  while IFS=$'\t' read -r reader_row site; do
    if [ "$reader_row" = "$row" ]; then
      bazel_reader=${bazel_reader:+$bazel_reader$'\n'}$site
    fi
  done <<<"$bazel_readers"
  if [ -n "$bazel_reader" ]; then
    readers=${readers:+$readers$'\n'}$bazel_reader
  fi
  echo "  the manifest's own line:"
  printf '%s\n' "$pinned" | sed 's|^|    .github/ci-tools.yaml:|'
  echo "  what reads that row, in an action, the rig or a Bazel repository rule:"
  printf '%s\n' "$readers" | sed 's|^|    |'
  { [ -n "$pinned" ] && [ -n "$readers" ]; } || unread="$unread $row"
done
if [ -n "$unread" ]; then
  echo "::error::nothing reads$unread, so that row's digest is pinned and read by no install" >&2
  exit 1
fi
