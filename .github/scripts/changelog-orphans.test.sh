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
    printf '100644 %s\t%s\n' "$blob" "$path"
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
listed=(packages/daemon plugins/pi-dispatch)

at_head "$daemon" "$plugin"
fold_orphans "${listed[@]}"
check 'the fragments of listed packages pass' "$([ "$rc|$out" = '0|' ] && echo true)"

at_head "$daemon" "$plugin" "$unlisted" "$nested" "$unlisted_plugin"
fold_orphans "${listed[@]}"
check 'an unlisted package, a package nested in a listed one and an unlisted plugin are refused by name' \
  "$([ "$rc" = 1 ] && names "$unlisted" "$nested" "$unlisted_plugin" && echo true)"
check 'that refusal names no fragment of a listed package' \
  "$(names "$daemon" || names "$plugin" || echo true)"

at_head "$daemon" "$plugin" "$nested"
fold_orphans "${listed[@]}" packages/daemon/component
check 'a nested package listed as itself passes' "$([ "$rc|$out" = '0|' ] && echo true)"

exit "$failed"
