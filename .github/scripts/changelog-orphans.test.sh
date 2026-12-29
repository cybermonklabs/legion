#!/usr/bin/env bash
set -euo pipefail
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=check GIT_AUTHOR_EMAIL=check@example.invalid
export GIT_COMMITTER_NAME=check GIT_COMMITTER_EMAIL=check@example.invalid

git_local_env=$(git rev-parse --local-env-vars)
while IFS= read -r name; do
  unset "$name"
done <<<"$git_local_env"

release_push=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/release-push.sh
repo=$(mktemp -d)
trap 'rm -rf -- "$repo"' EXIT
cd "$repo"
git init -q -b main
blob=$(printf 'kind: Added\nbody: fixture\n' | git hash-object -w --stdin)

failed=0
check() {
  if [ "$2" = true ]; then
    printf 'ok: %s\n' "$1"
  else
    printf 'FAIL: %s (exit %s): %s\n' "$1" "$rc" "$out" >&2
    failed=1
  fi
}

at_head() {
  local path
  git read-tree --empty
  for path; do
    if [ "$path" = "$symlink" ]; then
      printf '120000 %s\t%s\n' "$link" "$path"
    else
      printf '100644 %s\t%s\n' "$blob" "$path"
    fi
  done | git update-index --index-info
  git update-ref HEAD "$(git commit-tree -m fixture "$(git write-tree)")"
}

fold_orphans() {
  rc=0
  out=$(bash "$release_push" fold-orphans "$@" 2>&1) || rc=$?
}

names() {
  local path
  for path; do
    [[ $out == *"$path"* ]] || return 1
  done
}

daemon=packages/daemon/.changes/unreleased/pr1-Added-20260101-000000.yaml
plugin=plugins/pi-dispatch/.changes/unreleased/pr2-Added-20260101-000000.yaml
nested=packages/daemon/component/.changes/unreleased/pr3-Added-20260101-000000.yaml
unlisted=packages/unlisted/.changes/unreleased/pr4-Added-20260101-000000.yaml
unlisted_plugin=plugins/unlisted/.changes/unreleased/pr5-Added-20260101-000000.yaml
symlink=packages/daemon/.changes/unreleased/pr6-Added-20260101-000000.yaml
link=$(printf '%s' "${daemon##*/}" | git hash-object -w --stdin)
second=packages/daemon/.changes/unreleased/nested/.changes/unreleased/pr7-Added-20260101-000000.yaml
outside=tools/.changes/unreleased/pr8-Added-20260101-000000.yaml
spaced='packages/daemon/.changes/unreleased/pr9 café notes.yaml'
listed=(packages/daemon plugins/pi-dispatch)

at_head "$daemon" "$plugin" "$spaced"
fold_orphans "${listed[@]}"
check 'the fragments of listed packages pass, one named with a space and a letter outside ASCII' \
  "$([ "$rc|$out" = '0|' ] && echo true)"

at_head "$daemon" "$plugin" "$unlisted" "$nested" "$unlisted_plugin"
fold_orphans "${listed[@]}"
check 'an unlisted package, a package nested in a listed one and an unlisted plugin are refused by name' \
  "$([ "$rc" = 1 ] && names "$unlisted" "$nested" "$unlisted_plugin" && echo true)"
check 'that refusal names no fragment of a listed package' \
  "$(names "$daemon" || names "$plugin" || echo true)"

at_head "$daemon" "$plugin" "$nested"
fold_orphans "${listed[@]}" packages/daemon/component
check 'a nested package listed as itself passes' "$([ "$rc|$out" = '0|' ] && echo true)"

at_head "$daemon" "$symlink"
fold_orphans "${listed[@]}"
check 'a symbolic link in a listed package, though it names a fragment, is refused by name' \
  "$([ "$rc" = 1 ] && names "$symlink" && ! names "$daemon" && echo true)"

at_head "$daemon" "$second"
fold_orphans "${listed[@]}"
check 'a fragment under a second .changes/ in a listed package is refused by name' \
  "$([ "$rc" = 1 ] && names "$second" && ! names "$daemon" && echo true)"

at_head "$daemon" "$outside"
fold_orphans "${listed[@]}"
check 'a fragment under a .changes/ outside packages/ and plugins/ is refused by name' \
  "$([ "$rc" = 1 ] && names "$outside" && echo true)"

mkdir -p .github/workflows
printf '%s\n' "${listed[@]}" packages/unlisted > .github/changelog-packages
printf '          plan_family server server-v packages/daemon\n          plan_family plugin plugin-v plugins/pi-dispatch\n' \
  > .github/workflows/release-plan-reserve.yaml
at_head "$daemon" "$plugin" "$unlisted"
fold_orphans
check 'a listed package without a release is refused by package and planner path' \
  "$([ "$rc" = 1 ] && names packages/unlisted .github/workflows/release-plan-reserve.yaml && echo true)"

printf '          plan_family extra extra-v packages/unlisted\n' >> .github/workflows/release-plan-reserve.yaml
fold_orphans
check 'the same fragment passes once its package has a planned release' "$([ "$rc|$out" = '0|' ] && echo true)"

printf '%s\n' "${listed[@]}" > .github/changelog-packages
fold_orphans
check 'a planned package omitted from the list is refused by package and list path' \
  "$([ "$rc" = 1 ] && names packages/unlisted .github/changelog-packages && echo true)"

exit "$failed"
