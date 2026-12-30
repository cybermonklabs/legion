#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C

case ${1:?mode} in
  stage)
    root=${2:?checkout}
    S1_RELEASE_COMMIT=${3:?S1 release commit}
    output=${4:?absolute output directory}
    [[ $S1_RELEASE_COMMIT =~ ^[0-9a-f]{40}$ ]]
    unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
    export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_NO_REPLACE_OBJECTS=1 GIT_TERMINAL_PROMPT=0
    head=$(git -C "$root" rev-parse --verify 'HEAD^{commit}')
    work=$(mktemp -d)
    trap 'rm -rf -- "$work"' EXIT
    repo=$root
    if ! git -C "$root" cat-file -e "$S1_RELEASE_COMMIT^{commit}" 2>/dev/null; then
      repo=$work/repo
      objects=$(git -C "$root" rev-parse --path-format=absolute --git-path objects)
      git init --bare -q "$repo"
      printf '%s\n' "$objects" > "$repo/objects/info/alternates"
      git -C "$repo" update-ref --no-deref HEAD "$head"
      git -C "$repo" fetch --no-tags --depth=1 -q https://github.com/cybermonklabs/legion.git "$S1_RELEASE_COMMIT"
    fi
    {
      printf 'S1 %s\nS2 %s\n' "$S1_RELEASE_COMMIT" "$head"
      cd "$repo"
      git diff --diff-filter=A --name-only "$S1_RELEASE_COMMIT" HEAD -- 'packages/envoy/internal/dispatch/store/migrations/*.up.sql'
      [[ $(git rev-parse HEAD) == "$head" ]]
    } > "$output/receipt.txt"
    migrations=packages/envoy/internal/dispatch/store/migrations
    git -C "$root" archive "$head" -- "$migrations" | tar -xf - -C "$work"
    (cd "$work" && sha256sum "$migrations"/*.up.sql) > "$output/up.sha256"
    ;;
  verify)
    receipt=${2:?staged receipt}
    manifest=${3:?staged migration digests}
    output=${4:?output receipt}
    shift 4
    work=$(mktemp -d)
    trap 'rm -rf -- "$work"' EXIT
    printf '%s\n' "$@" | awk '/\.up\.sql$/' | sort > "$work/inputs"
    test -s "$work/inputs"
    awk '{print $2}' "$manifest" | sort > "$work/staged"
    diff -u "$work/staged" "$work/inputs"
    sha256sum --check --status "$manifest"
    cp -- "$receipt" "$output"
    ;;
  *) exit 64 ;;
esac
