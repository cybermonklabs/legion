#!/usr/bin/env bash
# Harness for .github/scripts/check-planted-modes.sh over a scratch git repository that stores one
# planted file 100644 and one 100755, whose name holds a space. Cases:
#   executable        the 100755 file fails the check (exit 1), naming it whole and not the other;
#   control           the same file stored 100644 passes (exit 0);
#   work tree         files the file system marks 0555, as a remote executor gives a Bazel input,
#                     still pass, since the check reads the stored mode alone;
#   nothing listed    a repository that stores no file there exits 2, UNKNOWN, not 0;
#   no repository     a directory git cannot read exits 2.
#
# Run from anywhere: bash .github/scripts/check-planted-modes.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
script=$script_dir/check-planted-modes.sh

work=$(mktemp -d)
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT

# fixture_git is git with the machine's own config left out.
fixture_git() {
  env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name=fixture \
    -c user.email=fixture@example.invalid -c init.defaultBranch=main "$@"
}
run() {
  status=0
  out=$("$script" "$1" 2>&1) || status=$?
}

dir=tools/quality/internal/plant/testdata/planted
repo=$work/repo
mkdir -p "$repo/$dir"
fixture_git init -q "$repo"
printf 'enabled: yes\n' > "$repo/$dir/plain.yaml"
exe="run me.sh.planted"
printf 'echo planted\n' > "$repo/$dir/$exe"
chmod 644 "$repo/$dir/plain.yaml"
chmod 755 "$repo/$dir/$exe"
fixture_git -C "$repo" add -A
fixture_git -C "$repo" commit -q -m fixture
stored=$(fixture_git -C "$repo" ls-files -s | cut -d' ' -f1 | paste -sd ' ' -)
[ "$stored" = "100644 100755" ] || { echo "FAIL: the fixture stores modes $stored, not 100644 100755"; exit 1; }

echo "executable"
run "$repo"
check "it exits 1" "$(is "$status" 1)"
check "it names the executable file and its mode" \
  "$(contains "$out" "^::error file=$dir/$exe::$dir/$exe is stored with mode 100755, not 100644")"
check "it does not name the 100644 file" "$(is "$(grep -c 'plain.yaml' <<<"$out" || true)" 0)"

echo "control"
fixture_git -C "$repo" update-index --chmod=-x "$dir/$exe"
run "$repo"
check "it exits 0" "$(is "$status" 0)"
check "it counts both files" "$(contains "$out" '^check-planted-modes: all 2 files under tools/quality/internal/plant/testdata are stored 100644$')"

echo "work tree"
chmod 555 "$repo/$dir/plain.yaml" "$repo/$dir/$exe"
run "$repo"
check "files the file system marks 0555 still pass" "$(is "$status" 0)"

echo "nothing listed"
empty=$work/empty
mkdir -p "$empty"
fixture_git init -q "$empty"
run "$empty"
check "it exits 2" "$(is "$status" 2)"
check "it says it read nothing" "$(contains "$out" '^::error::UNKNOWN: git lists no file under tools/quality/internal/plant/testdata')"

echo "no repository"
mkdir -p "$work/plain"
GIT_CEILING_DIRECTORIES=$work run "$work/plain"
check "it exits 2" "$(is "$status" 2)"
check "it says the modes are unknown" "$(contains "$out" '^::error::git ls-files -s failed in')"

summary "check-planted-modes.sh fails on a planted file stored executable, reads the stored mode and not the file system's, and refuses a listing of nothing"
