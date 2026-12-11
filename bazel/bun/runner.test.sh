#!/usr/bin/env bash
# Exercises the real Bun runner's --git-index copy over an owned checkout and explicit runfiles.
# The command observes the copy through the shell, so no Bun install or dependency tree is needed.
# Run from anywhere: bash bazel/bun/runner.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
runner="$script_dir/runner.sh"
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../../.github/scripts/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
work=$(cd "$work" && pwd -P)
mkdir -p "$work/home" "$work/tmp"

# Neither fixture Git nor the runner inherits the caller's Git, auth or session environment.
fixture_env=(env -i "PATH=$PATH" "HOME=$work/home" "TMPDIR=$work/tmp" LC_ALL=C
  GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ALLOW_PROTOCOL=file
  GIT_TERMINAL_PROMPT=0)
git_at() { "${fixture_env[@]}" git -C "$1" "${@:2}"; }
same_file() { cmp -s -- "$1" "$2" && echo true || echo false; }

# Include modes, link text, empty directories and file bytes, but not Git's own metadata.
tree_state() {
  (cd "$1" && find . -path ./.git -prune -o -printf '%y %m %p -> %l\n' \
    -type f -exec sha256sum {} + | LC_ALL=C sort)
}

root="$work/checkout"
runfiles="$work/runfiles"
mkdir -p "$root/targets/directory" "$runfiles/_main"
printf 'build --symlink_prefix=/\n' > "$root/.bazelrc"
printf 'indexed bytes\n' > "$root/regular.txt"
printf 'file target bytes\n' > "$root/targets/file.txt"
printf 'directory child bytes\n' > "$root/targets/directory/child.txt"
printf 'tracked but not declared\n' > "$root/undeclared.txt"
ln -s targets/file.txt "$root/linked-file"
ln -s targets/directory "$root/linked-dir"
git_at "$root" init -q
git_at "$root" config core.symlinks true
git_at "$root" config core.fileMode true
git_at "$root" add -- .bazelrc regular.txt targets undeclared.txt linked-file linked-dir
printf 'unstaged worktree bytes\n' > "$root/regular.txt"
printf 'declared but not tracked\n' > "$root/untracked.txt"

# Runfiles are links to declared paths, including a glob's flattened child of a directory link.
# The tracked undeclared.txt exists in the checkout but has no runfile. All links stay in work.
declared=(.bazelrc regular.txt targets/file.txt targets/directory/child.txt
  linked-file linked-dir/child.txt untracked.txt)
for path in "${declared[@]}"; do
  mkdir -p "$runfiles/_main/$(dirname "$path")"
  ln -s "$root/$path" "$runfiles/_main/$path"
done

links=(linked-file linked-dir)
link_entries=$(git_at "$root" ls-files --stage -- "${links[@]}")
expected_paths=$(git_at "$root" ls-files -- . ':!:undeclared.txt')
index_before=$(sha256sum < "$root/.git/index")
state_before=$(tree_state "$root")

# run_copy <name> <option>... -- <command>...: no install, and a fresh TEST_TMPDIR for each call.
# The unused Bun runfile argument is -, since the observation command never invokes Bun.
run_copy() {
  local name=$1 tmp="$work/$1"
  shift
  mkdir -p "$tmp"
  copy="$tmp/ws"
  status=0
  out=$(cd "$root" && "${fixture_env[@]}" TEST_SRCDIR="$runfiles" TEST_TMPDIR="$tmp" \
    bash "$runner" - - . "$@" 2>&1) || status=$?
  if [ "$status" -ne 0 ]; then
    printf '%s: runner exited %s\n%s\n' "$name" "$status" "$out"
  fi
}

echo "case: --git-index copies worktree bytes and only the declared tracked paths"
run_copy copied --git-index -- bash -euo pipefail -c 'pwd -P; cat regular.txt'
check "the real runner and its observation command exit 0" "$(is "$status" 0)"
check "the command runs in the copy and reads the unstaged bytes" \
  "$(is "$out" "$(printf '%s\nunstaged worktree bytes' "$copy")")"
check "the regular file keeps the checkout's disk bytes" \
  "$(same_file "$copy/regular.txt" "$root/regular.txt")"
check "the caller's index still holds the older regular-file bytes" \
  "$(is "$(git_at "$root" show :regular.txt)" 'indexed bytes')"
check "the copied index adds the regular file's disk bytes" \
  "$(is "$(git_at "$copy" show :regular.txt)" 'unstaged worktree bytes')"
for path in "${links[@]}"; do
  check "$path remains a symlink" "$([ -L "$copy/$path" ] && echo true || echo false)"
  check "$path keeps the checkout's exact link text" \
    "$(is "$(readlink "$copy/$path" || true)" "$(readlink "$root/$path")")"
done
check "the copied index keeps both symlinks' modes and blob entries" \
  "$(is "$(git_at "$copy" ls-files --stage -- "${links[@]}")" "$link_entries")"
check "the copied tracked path set is exactly the declared subset of the caller's index" \
  "$(is "$(git_at "$copy" ls-files)" "$expected_paths")"
check "no child of the tracked directory symlink enters the copied index" \
  "$(is "$(git_at "$copy" ls-files -- 'linked-dir/*')" '')"
check "the directory symlink still resolves to its declared child" \
  "$(same_file "$copy/linked-dir/child.txt" "$root/targets/directory/child.txt")"
check "the declared untracked file is present with its disk bytes" \
  "$(same_file "$copy/untracked.txt" "$root/untracked.txt")"
check "the declared untracked file stays untracked" \
  "$(is "$(git_at "$copy" ls-files -- untracked.txt)" '')"
check "the undeclared tracked file is not silently copied" \
  "$([ ! -e "$copy/undeclared.txt" ] && [ ! -L "$copy/undeclared.txt" ] && echo true || echo false)"
check "the caller's index is byte-for-byte unchanged after copying" \
  "$(is "$(sha256sum < "$root/.git/index")" "$index_before")"
check "the caller's worktree is unchanged after copying" \
  "$(is "$(tree_state "$root")" "$state_before")"

echo "case: --git-index --checkout refuses before copying or changing the checkout"
run_copy conflicting --git-index --checkout -- bash -euo pipefail -c \
  'printf "changed by checkout command\n" > regular.txt; : > "$1"' _ "$work/checkout-command-ran"
check "the real runner refuses the conflicting options with exit 2" "$(is "$status" 2)"
check "the refusal explains why the options conflict" \
  "$(contains "$out" '--git-index makes the copy a repository, and --checkout runs in the checkout')"
check "the checkout command never runs" \
  "$([ ! -e "$work/checkout-command-ran" ] && echo true || echo false)"
check "the refusal creates no copied workspace" "$([ ! -e "$copy" ] && echo true || echo false)"
check "the caller's index is byte-for-byte unchanged after refusal" \
  "$(is "$(sha256sum < "$root/.git/index")" "$index_before")"
check "the caller's worktree is unchanged after refusal" \
  "$(is "$(tree_state "$root")" "$state_before")"

summary "the Bun runner preserves copied-file and Git-index behavior and refuses conflicting options"
