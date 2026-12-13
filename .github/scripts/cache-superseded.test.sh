#!/usr/bin/env bash
# Harness for .github/scripts/cache-superseded.sh: commit-batch mode over shared per-platform
# repository caches (bazel-repository-<os>-<arch>) and per-job disk caches
# (bazel-disk-<os>-<arch>-[<job>]), and build mode over the Dispatch builds' keys
# (dispatch-<build>-build-<os>-<arch>-<hash>-<commit>), using a stand-in gh on PATH.
# Build cases cover main's head and the order of build commits, not creation order alone.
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
  api:rate_limit)
    printf '0\n'
    ;;
  api:repos/owner/repo/git/ref/heads/main)
    printf '%s\n' "$STUB_MAIN_HEAD"
    ;;
  api:repos/owner/repo/compare/*)
    if [ "$STUB_COMPARE_STATUS" = fail ]; then
      echo "stub gh: build commits could not be compared" >&2
      exit 1
    fi
    printf '%s\n' "$STUB_COMPARE_STATUS"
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
    STUB_MAIN_HEAD="${STUB_MAIN_HEAD:-$SHA}" STUB_COMPARE_STATUS="${STUB_COMPARE_STATUS:-behind}" \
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

HASH_NEW=dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd
HASH_OLD=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
BASE_KEEP="dispatch-base-build-Linux-X64-$HASH_NEW-$NEW"
PREVIOUS_KEEP="dispatch-previous-build-Linux-X64-$HASH_NEW-$NEW"
FIRST_ROLLOUT_KEEP="dispatch-first-rollout-build-Linux-X64-$HASH_NEW-$NEW"
# Every ref's entries of the three builds, newest first, as GitHub returns for --sort created_at
# --order desc. The stand-in answers every --key with all of them, so each cleanup must pick its
# own build's entries out of the list.
caches_builds=$(cat <<JSON
[
  {"id": 400, "key": "dispatch-base-build-Linux-X64-$HASH_NEW-$SHA", "ref": "refs/heads/main"},
  {"id": 401, "key": "$BASE_KEEP", "ref": "refs/heads/main"},
  {"id": 402, "key": "dispatch-base-build-Linux-X64-$HASH_OLD-$NEW", "ref": "refs/heads/main"},
  {"id": 403, "key": "dispatch-base-build-Linux-X64-$HASH_NEW-$OLD", "ref": "refs/heads/main"},
  {"id": 404, "key": "$BASE_KEEP", "ref": "refs/pull/1/merge"},
  {"id": 405, "key": "dispatch-base-build-Linux-ARM64-$HASH_OLD-$OLD", "ref": "refs/heads/main"},
  {"id": 406, "key": "dispatch-base-build-Linux-X64-$HASH_OLD-$OLD", "ref": "refs/heads/feature"},
  {"id": 500, "key": "$PREVIOUS_KEEP", "ref": "refs/heads/main"},
  {"id": 501, "key": "dispatch-previous-build-Linux-X64-$HASH_OLD-$OLD", "ref": "refs/heads/main"},
  {"id": 502, "key": "$PREVIOUS_KEEP", "ref": "refs/pull/1/merge"},
  {"id": 600, "key": "$FIRST_ROLLOUT_KEEP", "ref": "refs/heads/main"},
  {"id": 601, "key": "dispatch-first-rollout-build-Linux-X64-$HASH_OLD-$OLD", "ref": "refs/heads/main"},
  {"id": 602, "key": "$FIRST_ROLLOUT_KEEP", "ref": "refs/pull/1/merge"}
]
JSON
)

echo "case: build mode: a base key is accepted"
KEEP=$BASE_KEEP REF=refs/heads/main SHA=$SHA run_superseded "[{\"id\": 401, \"key\": \"$BASE_KEEP\", \"ref\": \"refs/heads/main\"}]" "" build
check "exits 0" "$(is "$status" 0)"
check "does not refuse its shape" "$(is "$(contains "$out" 'does not have the shape')" false)"
check "deletes nothing beside the one kept entry" "$(is "$deleted" "")"

echo "case: build mode: older base entries of main and every other ref's base entries are deleted"
KEEP=$BASE_KEEP REF=refs/heads/main SHA=$SHA run_superseded "$caches_builds" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes main's older base entries (402, 403) and the other refs' (404, 406)" \
  "$(is "$deleted" "402 403 404 406")"
check "keeps main's newer base entry (400), the kept one (401) and ARM64's (405)" \
  "$(is "$(contains " $deleted " ' 400 \| 401 \| 405 ')" false)"

echo "case: build mode: a stale-fill keeps main's entries and deletes only other refs' entries"
KEEP=$BASE_KEEP REF=refs/heads/main SHA=$SHA STUB_MAIN_HEAD=$NEW run_superseded "$caches_builds" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes only the other refs' base entries (404, 406)" "$(is "$deleted" "404 406")"
check "keeps main's older base entries (402, 403)" \
  "$(is "$(contains " $deleted " ' 402 \| 403 ')" false)"
check "names main's head mismatch" "$(contains "$out" "not this run's commit")"

echo "case: build mode: an ahead build commit is kept"
KEEP=$BASE_KEEP REF=refs/heads/main SHA=$SHA STUB_MAIN_HEAD=$SHA STUB_COMPARE_STATUS=ahead \
  run_superseded "$caches_builds" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes only the same-commit and other-ref entries (402, 404, 406)" \
  "$(is "$deleted" "402 404 406")"
check "keeps the later build's entry (403)" "$(is "$(contains " $deleted " ' 403 ')" false)"
check "says entry 403 built a later commit" "$(contains "$out" 'Entry 403 built a later commit')"

echo "case: build mode: a diverged build commit is kept"
KEEP=$BASE_KEEP REF=refs/heads/main SHA=$SHA STUB_MAIN_HEAD=$SHA STUB_COMPARE_STATUS=diverged \
  run_superseded "$caches_builds" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes only the same-commit and other-ref entries (402, 404, 406)" \
  "$(is "$deleted" "402 404 406")"
check "keeps the diverged build's entry (403)" "$(is "$(contains " $deleted " ' 403 ')" false)"
check "warns that entry 403 built a diverged commit" \
  "$(contains "$out" '::warning::entry 403 built a commit that diverged')"

echo "case: build mode: a failed-compare keeps the entry whose build order could not be read"
KEEP=$BASE_KEEP REF=refs/heads/main SHA=$SHA STUB_MAIN_HEAD=$SHA STUB_COMPARE_STATUS=fail \
  run_superseded "$caches_builds" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes only the same-commit and other-ref entries (402, 404, 406)" \
  "$(is "$deleted" "402 404 406")"
check "keeps the entry whose build order could not be read (403)" \
  "$(is "$(contains " $deleted " ' 403 ')" false)"
check "warns that entry 403's build order could not be read" \
  "$(contains "$out" "::warning::entry 403: the order of its build commit and this run's could not be read")"

echo "case: build mode: previous and first-rollout entries survive a base cleanup, and base entries survive theirs"
KEEP=$BASE_KEEP REF=refs/heads/main SHA=$SHA run_superseded "$caches_builds" "" build
check "the base cleanup deletes no previous or first-rollout entry" \
  "$(is "$(contains " $deleted " ' 50[0-9] \| 60[0-9] ')" false)"
KEEP=$PREVIOUS_KEEP REF=refs/heads/main SHA=$SHA run_superseded "$caches_builds" "" build
check "the previous cleanup exits 0" "$(is "$status" 0)"
check "the previous cleanup deletes its own older and other-ref entries alone (501, 502)" \
  "$(is "$deleted" "501 502")"
KEEP=$FIRST_ROLLOUT_KEEP REF=refs/heads/main SHA=$SHA run_superseded "$caches_builds" "" build
check "the first-rollout cleanup exits 0" "$(is "$status" 0)"
check "the first-rollout cleanup deletes its own older and other-ref entries alone (601, 602)" \
  "$(is "$deleted" "601 602")"

echo "case: build mode: the fixed rollback entry survives a newer previous release's cleanup"
rollback_keep="dispatch-previous-build-Linux-X64-$HASH_NEW-$OLD"
caches_rollback=$(cat <<JSON
[
  {"id": 800, "key": "$PREVIOUS_KEEP", "ref": "refs/heads/main"},
  {"id": 801, "key": "$rollback_keep", "ref": "refs/heads/main"},
  {"id": 802, "key": "$rollback_keep", "ref": "refs/pull/1/merge"},
  {"id": 803, "key": "dispatch-previous-build-Linux-X64-$HASH_OLD-$OLD", "ref": "refs/heads/main"},
  {"id": 804, "key": "dispatch-previous-build-Linux-X64-$HASH_OLD-$NEW", "ref": "refs/heads/main"},
  {"id": 805, "key": "$FIRST_ROLLOUT_KEEP", "ref": "refs/heads/main"}
]
JSON
)
KEEP=$PREVIOUS_KEEP ROLLBACK_KEEP=$rollback_keep REF=refs/heads/main SHA=$SHA \
  run_superseded "$caches_rollback" "" build
check "exits 0" "$(is "$status" 0)"
check "keeps main's rollback entry and deletes its other-ref and older-script entries (802, 803, 804)" \
  "$(is "$deleted" "802 803 804")"

echo "case: build mode: an unknown family is refused and nothing is deleted"
unknown="dispatch-other-build-Linux-X64-$HASH_NEW-$NEW"
KEEP=$unknown REF=refs/heads/main SHA=$SHA run_superseded \
  "[{\"id\": 700, \"key\": \"$unknown\", \"ref\": \"refs/heads/main\"}, {\"id\": 701, \"key\": \"dispatch-other-build-Linux-X64-$HASH_OLD-$OLD\", \"ref\": \"refs/heads/main\"}]" "" build
check "exits 1" "$(is "$status" 1)"
check "deletes nothing" "$(is "$deleted" "")"
check "names the refusal" "$(contains "$out" 'does not have the shape dispatch-builds gives it')"

echo "case: build mode: a kept key absent from the listing deletes nothing"
KEEP="dispatch-base-build-Linux-X64-$HASH_OLD-$SHA" REF=refs/heads/main SHA=$SHA run_superseded "$caches_builds" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes nothing" "$(is "$deleted" "")"
check "warns that the kept entry is not among main's" \
  "$(contains "$out" '::warning::the new dispatch-base-build-Linux-X64- entry is not among this ref')"

echo "case: unknown mode exits 2 with usage"
REF=refs/heads/main SHA=$SHA run_superseded "[]" "" bogus
check "exits 2" "$(is "$status" 2)"
check "prints usage" "$(contains "$out" 'usage: cache-superseded.sh')"

summary ".github/scripts/cache-superseded.sh"
