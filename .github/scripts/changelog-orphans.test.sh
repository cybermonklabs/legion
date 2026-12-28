#!/usr/bin/env bash
set -euo pipefail
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

mapfile -t listed < "$root/.github/changelog-packages"
if [ "${#listed[@]}" -eq 0 ]; then
  echo 'FAIL: .github/changelog-packages names no package' >&2
  exit 1
fi

failed=0
fail() {
  printf 'FAIL: %s\n' "$1" >&2
  failed=1
}

repo=$work/repo
git init -q -b main "$repo"
git -C "$root" --git-dir="$repo/.git" --work-tree=. add -- ':(glob)packages/**/.changes/**'
commit() { git -C "$repo" -c user.name=check -c user.email=check@example.invalid commit -q -m "$1"; }
commit fragments
printf 'fold-orphans reads %s files under .changes/, with the packages %s\n' \
  "$(git -C "$repo" ls-files | wc -l)" "${listed[*]}"

fold_orphans() {
  (cd "$repo" && bash "$root/.github/scripts/release-push.sh" fold-orphans "${listed[@]}") \
    > /dev/null 2> "$work/err"
}

if ! fold_orphans; then
  cat "$work/err" >&2
  fail 'a changelog fragment is in a package that .github/changelog-packages does not list, so no release renders it'
fi

planted=packages/unlisted-control/.changes/unreleased/pr1-Added-20260101-000000.yaml
blob=$(printf 'kind: Added\nbody: planted\n' | git -C "$repo" hash-object -w --stdin)
git -C "$repo" update-index --add --cacheinfo "100644,$blob,$planted"
commit planted
if fold_orphans; then
  fail 'fold-orphans takes a fragment planted in a package the list leaves out'
elif ! grep -qF "$planted" "$work/err"; then
  fail "fold-orphans refuses a planted fragment without naming it: $(<"$work/err")"
fi

exit "$failed"
