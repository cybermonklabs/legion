#!/usr/bin/env bash
# Harness for .github/scripts/cache-superseded.sh: commit-batch mode over shared per-platform
# repository caches (bazel-repository-<os>-<arch>) and per-job disk caches
# (bazel-disk-<os>-<arch>-[<job>]), using a stand-in gh on PATH.
#
# Run from anywhere: bash .github/scripts/cache-superseded.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

bin="$work/bin"
mkdir -p "$bin"
cat > "$bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "${1:-}:${2:-}" in
  cache:list)
    cat "$STUB_CACHES_JSON"
    ;;
  cache:delete)
    printf '%s\n' "$3" >> "$STUB_DELETED"
    ;;
  *)
    echo "stub gh: unexpected $*" >&2
    exit 2
    ;;
esac
SH
chmod +x "$bin/gh"

run_superseded() {
  local caches_json=$1 stdin_bases=$2
  shift 2
  STUB_CACHES_JSON="$work/caches.json"
  STUB_DELETED="$work/deleted.txt"
  printf '%s\n' "$caches_json" > "$STUB_CACHES_JSON"
  : > "$STUB_DELETED"
  status=0
  out=$(PATH="$bin:$PATH" STUB_CACHES_JSON="$STUB_CACHES_JSON" STUB_DELETED="$STUB_DELETED" \
    GH_TOKEN=stub GH_REPO=owner/repo JOB_TIMEOUT_MINUTES=5 \
    "$script_dir/cache-superseded.sh" "$@" <<<"$stdin_bases" 2>&1) || status=$?
  deleted=$(tr '\n' ' ' < "$STUB_DELETED" | sed 's/ $//')
}

SHA="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
OLD="bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
NEW="cccccccccccccccccccccccccccccccccccccccc"

echo "case: commit-batch keeps one shared repository entry per platform and deletes older ones"
# Entries are ordered newest-first, as GitHub returns for --sort created_at --order desc.
caches=$(cat <<JSON
[
  {"id": 100, "key": "bazel-repository-Linux-X64-$NEW", "ref": "refs/heads/main"},
  {"id": 101, "key": "bazel-repository-Linux-X64-$SHA", "ref": "refs/heads/main"},
  {"id": 102, "key": "bazel-repository-Linux-X64-$OLD", "ref": "refs/heads/main"},
  {"id": 103, "key": "bazel-repository-Linux-X64-[daemon-go]-$OLD", "ref": "refs/heads/main"},
  {"id": 104, "key": "bazel-repository-Linux-X64-$OLD", "ref": "refs/heads/other"},
  {"id": 201, "key": "bazel-repository-Linux-ARM64-$SHA", "ref": "refs/heads/main"},
  {"id": 202, "key": "bazel-repository-Linux-ARM64-$OLD", "ref": "refs/heads/main"},
  {"id": 301, "key": "bazel-disk-Linux-X64-[envoy-go]-$SHA", "ref": "refs/heads/main"},
  {"id": 302, "key": "bazel-disk-Linux-X64-[envoy-go]-$OLD", "ref": "refs/heads/main"},
  {"id": 303, "key": "bazel-disk-Linux-X64-[envoy-go-race]-$OLD", "ref": "refs/heads/main"}
]
JSON
)
bases=$(printf '%s\n' \
  "bazel-repository-Linux-X64" \
  "bazel-repository-Linux-ARM64" \
  "bazel-disk-Linux-X64-[envoy-go]")
REF=refs/heads/main SHA=$SHA run_superseded "$caches" "$bases" commit-batch bazel-
check "exits 0" "$(is "$status" 0)"
check "deletes older shared X64, legacy per-job X64, older shared ARM64, and older envoy-go disk" \
  "$(is "$deleted" "102 103 202 302")"
check "keeps newer concurrent X64 entry (100)" "$(is "$(contains " $deleted " ' 100 ')" false)"
check "keeps kept entries (101, 201, 301)" \
  "$(is "$(contains " $deleted " ' 101 \| 201 \| 301 ')" false)"
check "keeps other ref entry (104)" "$(is "$(contains " $deleted " ' 104 ')" false)"
check "does not touch envoy-go-race disk entry (303)" "$(is "$(contains " $deleted " ' 303 ')" false)"

echo "case: missing new shared entry for one platform keeps its old entries while superseding the other"
caches_partial=$(cat <<JSON
[
  {"id": 101, "key": "bazel-repository-Linux-X64-$SHA", "ref": "refs/heads/main"},
  {"id": 102, "key": "bazel-repository-Linux-X64-$OLD", "ref": "refs/heads/main"},
  {"id": 202, "key": "bazel-repository-Linux-ARM64-$OLD", "ref": "refs/heads/main"}
]
JSON
)
bases_two=$(printf '%s\n' "bazel-repository-Linux-X64" "bazel-repository-Linux-ARM64")
REF=refs/heads/main SHA=$SHA run_superseded "$caches_partial" "$bases_two" commit-batch bazel-
check "exits 0" "$(is "$status" 0)"
check "deletes only X64's superseded entry (102), not ARM64's (202)" "$(is "$deleted" "102")"
check "warns that ARM64's new entry is missing" \
  "$(contains "$out" '::warning::the new bazel-repository-Linux-ARM64 entry is not among this ref')"

echo "case: non-numeric id from gh cache list is refused"
caches_bad=$(cat <<JSON
[
  {"id": 101, "key": "bazel-repository-Linux-X64-$SHA", "ref": "refs/heads/main"},
  {"id": "--all", "key": "bazel-repository-Linux-X64-$OLD", "ref": "refs/heads/main"}
]
JSON
)
REF=refs/heads/main SHA=$SHA run_superseded "$caches_bad" "bazel-repository-Linux-X64" commit-batch bazel-
check "exits 1" "$(is "$status" 1)"
check "deletes nothing" "$(is "$deleted" "")"
check "names the refusal" "$(contains "$out" 'id that is not a number')"

echo "case: unknown mode exits 2 with usage"
REF=refs/heads/main SHA=$SHA run_superseded "[]" "" bogus
check "exits 2" "$(is "$status" 2)"
check "prints usage" "$(contains "$out" 'usage: cache-superseded.sh')"

echo "case: the dependency build cleanup keeps the newest main entry and other build families"
printf -v script_hash '%064d' 1
printf -v previous_hash '%064d' 2
prefix=dispatch-earlier-dependency-build-Linux-X64-
keep="$prefix$script_hash-$SHA"
other="$prefix$previous_hash-$SHA"
caches=$(jq -nc --arg keep "$keep" --arg other "$other" '[
  {id: 1, key: $other, ref: "refs/heads/main"},
  {id: 2, key: $keep, ref: "refs/heads/main"},
  {id: 3, key: $other, ref: "refs/heads/main"},
  {id: 4, key: $keep, ref: "refs/pull/17/merge"},
  {id: 5, key: ($other | sub("X64"; "ARM64")), ref: "refs/heads/main"},
  {id: 6, key: ($other | sub("earlier-dependency"; "first-rollout")), ref: "refs/heads/main"}
]')
REF=refs/heads/main PREFIX=$prefix KEEP=$keep run_superseded "$caches" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes only the older main entry and the pull request entry (3 and 4)" "$(is "$deleted" "3 4")"

summary ".github/scripts/cache-superseded.sh"
