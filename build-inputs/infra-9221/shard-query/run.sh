#!/usr/bin/env bash
set -euo pipefail
proof=/work/restore-shards
mkdir -p "$proof"
sha256sum "$RT_INPUTS/"* | tee "$proof/inputs.txt"
read_tree() { awk -v name="$1" '$1 == name {print $2; found++} END {if (found != 1) exit 1}' "$RT_INPUTS/trees.tsv"; }
[[ $(git rev-parse HEAD) == "$(read_tree base)" ]]
[[ -z $(git status --porcelain) ]]
source .github/scripts/ci-tools.sh
[[ $(tr -d '[:space:]' < .bazelversion) == "$(ci_tools_field bazel version)" ]]
bazel_bin="$TMPDIR/restore-bazel"
ci_tools_fetch bazel "$bazel_bin"
chmod u+x "$bazel_bin"
"$bazel_bin" --version | tee "$proof/bazel-version.txt"
query() { "$bazel_bin" --batch --output_user_root="$TMPDIR/shard-query" query "$@"; }
apply_tree() {
  git restore --source=HEAD --staged --worktree -- .
  git apply --whitespace=nowarn --index "$RT_INPUTS/$1.patch"
  [[ $(git write-tree) == "$(read_tree "$2")" ]]
}
apply_tree reader-red reader_red
if query //packages/dispatch:all > "$proof/duplicate.log" 2>&1; then
  printf '%s\n' 'duplicate target was not rejected' >&2
  exit 1
fi
grep -E '(e2e_split_2195_closure|e2e_full_shard_2195)' "$proof/duplicate.log"
grep -Ei 'conflict|already declared|already defined|duplicat' "$proof/duplicate.log"
for subject in reader combined; do
  apply_tree "$subject" "$subject"
  query //packages/dispatch:all > "$proof/$subject.targets" 2> "$proof/$subject.log"
  for kind in e2e_full_shard e2e_split; do
    if [[ "$kind" == e2e_split ]]; then suffix=_closure; else suffix=; fi
    for number in 2195 2208; do
      grep -Fx "//packages/dispatch:${kind}_${number}${suffix}" "$proof/$subject.targets"
      [[ $(grep -Fxc "//packages/dispatch:${kind}_${number}${suffix}" "$proof/$subject.targets") == 1 ]]
    done
  done
  [[ -z $(LC_ALL=C sort "$proof/$subject.targets" | uniq -d) ]]
  printf '%s %s: %s distinct Bazel targets\n' "$subject" "$(git write-tree)" "$(wc -l < "$proof/$subject.targets")"
done
