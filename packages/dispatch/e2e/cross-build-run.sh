#!/usr/bin/env bash
set -euo pipefail

declare -A groups=(
  [core]="a page of (this tree's build \\(Dispatch A\\)|the previous build \\(Dispatch B\\)) works against the server of (this tree's build \\(Dispatch A\\)|the previous build \\(Dispatch B\\))$|an already-loaded page of (this tree's build \\(Dispatch A\\)|the previous build \\(Dispatch B\\)) lazy-loads from (this tree's build \\(Dispatch A\\)|the previous build \\(Dispatch B\\))$|a kept write a page of [AB] kept while Dispatch was unreachable lands once from a page of [AB] after a reload in the same tab$"
  [lock]="a page of the previous build \\(Dispatch B\\) syncs writable on the server of this tree's build \\(Dispatch A\\) while a writer holds the document's lock, and its saved rows are applied$"
  [retired]='a tab of a retired build keeps its refused write and its drafts through the reload Dispatch asks for, into build A$'
  [comment-read]='a comment edit \([abc]\): .+$'
  [comment-save]='a comment edit \(d\): .+$'
  [comment-control]='a comment edit \(e\): .+$'
  [saved]='saved edits \((c-text-404|hidden project|c-pages|rollback|login)\): .+$'
  [saved-root]="saved edits \\(c-pages, the root's test\\): .+$"
  [residual]='residual R-[12]: .+$'
  [references]="a page of this tree's build \\(Dispatch A\\) against the server of the previous build \\(Dispatch B\\) reads its references as their targets' names$"
  [rollback]='a rollback: .+$'
  [held-append]='safe delete: store across processes: held append: .+$'
  [receipt]='safe delete: store across processes: receipt on B: .+$'
  [returning]='safe delete: flag and capability: returning tab: .+$'
  [deleted]='safe delete: flag and capability: deleted on return: .+$'
  [typing]='safe delete: earlier page keeps its rows: .+$'
)
[[ $# == 1 ]] || { echo 'cross-build-run: expected one declared partition' >&2; exit 2; }
selection=(--grep)
if [[ $1 == other ]]; then
  selection=(--grep-invert)
  pattern=
  for group in "${!groups[@]}"; do pattern+="${pattern:+|}(?:(^| )(${groups[$group]}))"; done
elif [[ -v groups[$1] ]]; then
  pattern="(^| )(${groups[$1]})"
else
  echo "cross-build-run: unknown partition: $1" >&2
  exit 2
fi
selection+=("$pattern")

: "${TEST_SRCDIR:?}" "${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?the target must declare the earlier Dispatch release}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
dir="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE"
commit=$(<"$dir/COMMIT")
if [[ "$commit" != "${DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE:?the target must name its earlier commit}" ]]; then
  echo "cross-build-run: Dispatch B is $commit, expected $DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE" >&2
  exit 1
fi
export DISPATCH_PREVIOUS_BUILD="$dir"
export DISPATCH_E2E_PG_BIN="$PGBIN"
export DISPATCH_E2E_BINARY_B="$dir/envoy-dispatch"
export DISPATCH_E2E_WEB_DIST_B="$dir/web"
exec bun run e2e:multiprocess:run -- \
  --project=chromium --output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results" \
  "${selection[@]}" e2e/cross-build.multiprocess.e2e.ts
