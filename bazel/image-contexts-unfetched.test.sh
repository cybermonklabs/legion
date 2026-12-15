#!/usr/bin/env bash
# Harness for bazel/image-contexts-unfetched.sh over a scratch output base and a stand-in Bazel,
# whose `info output_base` prints $STUB_BASE, or fails where $STUB_INFO_FAILS is set. Each case
# lays out <base>/external as an output base of Bazel 8.9.0 does (a directory per repository, its
# canonical name, beside a @<name>.marker file each) and reads the script's output and status:
#   clean            three ordinary repositories pass, with the summary line;
#   fetched          a directory +_repo_rules+worker_fetch_mise fails, naming it;
#   symlink          a symbolic link +_repo_rules+worker_debs_tools fails, naming it;
#   two fetched      two context repositories fail, naming each;
#   empty            an external/ that holds only marker files is UNKNOWN, and fails;
#   missing          no external/ at all is UNKNOWN, and fails;
#   info fails       a failing `bazel info` fails, naming it;
#   no kind          worker_pool, a repository whose name holds a context's after other letters
#                    (coworker_fetch_notes), and one that holds it before a dot, pass.
#
# Run from anywhere: bash bazel/image-contexts-unfetched.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

cat > "$work/bazel" <<'SH'
#!/usr/bin/env bash
if [ "$*" != "info output_base" ]; then
  echo "stand-in bazel: unexpected $*" >&2
  exit 2
fi
if [ -n "${STUB_INFO_FAILS:-}" ]; then
  echo "ERROR: the Bazel server could not start" >&2
  exit 37
fi
printf '%s\n' "$STUB_BASE"
SH
chmod +x "$work/bazel"

# base <name> <repository>...: a scratch output base whose external/ holds each repository, a
# directory, beside its marker file.
base() {
  local dir=$work/$1/output-base repo
  shift
  mkdir -p "$dir/external"
  for repo in "$@"; do
    mkdir -p "$dir/external/$repo"
    : > "$dir/external/@$repo.marker"
  done
  printf '%s' "$dir"
}
# run <name> <output base> [env...]: the script's output in $out and its status in $status.
run() {
  local name=$1 dir=$2
  shift 2
  status=0
  out=$(env "$@" BAZEL="$work/bazel" STUB_BASE="$dir" bash "$script_dir/image-contexts-unfetched.sh" 2>&1) || status=$?
  printf '%s\n' "$out" > "$work/$name.out"
}

ordinary=(rules_go+ "+_repo_rules2+bun" "gazelle++go_deps+org_golang_x_sys")

echo "clean"
dir=$(base clean "${ordinary[@]}")
run clean "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it prints the summary line" "$(is "$out" "image contexts unfetched: 3 repositories in $dir/external, none a context's")"

echo "fetched"
dir=$(base fetched "${ordinary[@]}" "+_repo_rules+worker_fetch_mise")
run fetched "$dir"
check "it exits 1" "$(is "$status" 1)"
check "it names the repository" \
  "$(contains "$out" "^::error::$dir/external/+_repo_rules+worker_fetch_mise: a context repository was fetched in this output base; a target that reaches it lacks the image-inputs tag")"
check "it prints no summary line" "$(is "$(contains "$out" "image contexts unfetched")" false)"

echo "symlink"
dir=$(base symlink "${ordinary[@]}")
ln -s "$work/elsewhere" "$dir/external/+_repo_rules+worker_debs_tools"
run symlink "$dir"
check "it exits 1" "$(is "$status" 1)"
check "it names the link" "$(contains "$out" "^::error::$dir/external/+_repo_rules+worker_debs_tools: a context repository was fetched")"

echo "two fetched"
dir=$(base two "${ordinary[@]}" "+_repo_rules+worker_base_bun" "_main~_repo_rules~worker_gomod_workspace")
run two "$dir"
check "it exits 1" "$(is "$status" 1)"
check "it names each" "$(is "$(grep -c '^::error::' <<<"$out")" 2)"
check "it names the Bazel 7 form too" "$(contains "$out" "_main~_repo_rules~worker_gomod_workspace: a context repository")"

echo "empty"
dir=$(base empty)
: > "$dir/external/@rules_go+.marker"
run empty "$dir"
check "it exits 1" "$(is "$status" 1)"
check "it says UNKNOWN, naming the directory" \
  "$(is "$out" "UNKNOWN: $dir/external holds no repository, so this reading cannot say whether a context repository was fetched")"

echo "missing"
dir=$work/missing/output-base
mkdir -p "$dir"
run missing "$dir"
check "it exits 1" "$(is "$status" 1)"
check "it says UNKNOWN, naming the directory" "$(contains "$out" "^UNKNOWN: $dir/external holds no repository")"

echo "info fails"
dir=$(base info "${ordinary[@]}")
run info "$dir" STUB_INFO_FAILS=1
check "it exits 1" "$(is "$status" 1)"
check "it names bazel info" "$(contains "$out" "^::error::bazel info output_base failed, so this reading cannot say")"

echo "no kind"
dir=$(base nokind "${ordinary[@]}" "+_repo_rules+worker_pool" "+_repo_rules+coworker_fetch_notes" "+_repo_rules+worker_fetch_mise_tools.tar")
run nokind "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it counts them as ordinary repositories" "$(contains "$out" "^image contexts unfetched: 6 repositories in ")"

summary "image-contexts-unfetched.sh fails an output base that holds a context repository, and one it cannot read"
