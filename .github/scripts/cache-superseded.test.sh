#!/usr/bin/env bash
# The earlier dependency build's key is accepted and scopes cleanup to that build and runner.
#
# Run from anywhere: .github/scripts/cache-superseded.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

export REF=refs/heads/main GH_REPO=example/test GH_TOKEN=unused
export PREFIX=dispatch-earlier-dependency-build-Linux-X64-
printf -v script_hash '%064d' 1
printf -v previous_hash '%064d' 2
printf -v commit '%040d' 1
export KEEP="$PREFIX$script_hash-$commit"
other="$PREFIX$previous_hash-$commit"
export CACHE_LIST
CACHE_LIST=$(jq -nc --arg keep "$KEEP" --arg other "$other" --arg ref "$REF" '[
  {id: 1, key: $other, ref: $ref},
  {id: 2, key: $keep, ref: $ref},
  {id: 3, key: $other, ref: $ref},
  {id: 4, key: $keep, ref: "refs/pull/17/merge"},
  {id: 5, key: ($other | sub("X64"; "ARM64")), ref: $ref},
  {id: 6, key: ($other | sub("earlier-dependency"; "first-rollout")), ref: $ref}
]')
export DELETED="$work/deleted"
export GH_READ_GH="$work/gh"
cat > "$GH_READ_GH" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  "cache list --key $PREFIX --sort created_at --order desc --limit 1000 --json id,key,ref")
    printf '%s\n' "$CACHE_LIST" ;;
  'cache delete '*) printf '%s\n' "$3" >> "$DELETED" ;;
  *) printf 'unexpected gh command: %s\n' "$*" >&2; exit 1 ;;
esac
SH
chmod +x "$GH_READ_GH"
PATH="$work:$PATH" bash "$script_dir/cache-superseded.sh" build
deleted=$(cat "$DELETED")
check "deletes only the older main entry and the pull request entry (3 and 4)" "$(is "$deleted" $'3\n4')"
summary "cleanup accepts the earlier dependency build key and keeps the right entries"
