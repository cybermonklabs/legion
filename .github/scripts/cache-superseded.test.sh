#!/usr/bin/env bash
# Tests for cache-superseded.sh's version mode, which ci-caches.yaml's bun-superseded job runs once
# a leg of the bun job has saved or restored the bun entry of its architecture and variant, and
# through it for the rules every mode of that script shares: nothing is deleted unless KEEP is among
# this ref's entries, a run deletes three entries at most and warns of the rest, and an id the list
# gives that is not a number fails the run before `gh cache delete` gets it.
#
# Each case runs the real script with a stand-in `gh` first on PATH. It answers `gh cache list`
# with the case's fixture list, as `--json id,key,ref` prints one, logs every call and logs the id
# of each `gh cache delete`, so a case counts the entries the script deleted. It answers every list
# with the whole fixture, whatever --key and --ref asked for, so what keeps another ref's entry and
# a key of another shape is the script's own selection and not the filter of the list. `sleep` is a
# no-op on the script's PATH, so a retry's waits would cost nothing, and every case runs under
# `timeout`, so a script that hung would fail its case instead of hanging the job.
#
# Then the harness for commit mode over the shared per-platform repository caches
# (bazel-repository-<os>-<arch>), and build mode over the Dispatch builds' keys
# (dispatch-<build>-build-<os>-<arch>-<hash>-<commit>), using a stand-in gh on PATH and the same
# no-op `sleep`.
# Build cases cover main's head and the order of build commits, not creation order alone.
#
# Run from anywhere: .github/scripts/cache-superseded.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

mkdir "$work/bin"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
# The stand-in GitHub: every call goes to calls, a list is answered with list.json, and the id of
# each delete goes to deleted.
set -euo pipefail
echo "\$*" >> "$work/calls"
case "\${1:-} \${2:-}" in
  "cache list") cat "$work/list.json" ;;
  "cache delete") echo "\${3:-}" >> "$work/deleted" ;;
  *) echo "unexpected gh \$*" >&2; exit 2 ;;
esac
GH
chmod +x "$work/bin/gh"

# retry_fetch sleeps 10, 20, 40 and 80 seconds between its five attempts. Those waits are
# ci-retry.test.sh's to prove, by measuring them; here no attempt is refused, and a refused one
# would cost nothing, since `sleep` is a no-op on this PATH.
cat > "$work/bin/sleep" <<'SH'
#!/usr/bin/env bash
exit 0
SH
chmod +x "$work/bin/sleep"

# fresh: a case's stand-in GitHub, with no list and no call behind it.
fresh() {
  rm -f "$work/list.json"
  : > "$work/calls"
  : > "$work/deleted"
}
# lists <id> <key> <ref>...: the entries the stand-in's list answers with, in that order.
lists() {
  local json='' comma=''
  while [ "$#" -gt 0 ]; do
    json+="$comma{\"id\":$1,\"key\":\"$2\",\"ref\":\"$3\"}"
    comma=,
    shift 3
  done
  printf '[%s]\n' "$json" > "$work/list.json"
}
# deleted <id>: how many deletes of that id the case made.
deleted() { grep -cx -- "$1" "$work/deleted" || true; }
# deletes: how many deletes the case made.
deletes() { grep -c '' "$work/deleted" || true; }
# calls <text>: how many gh calls the case made whose words hold that text.
calls() { grep -c -- "$1" "$work/calls" || true; }

main=refs/heads/main
pull=refs/pull/5331/merge
# oven-sh/setup-bun's own cache key, which that action wrote before this repository passed it
# no-cache: true: bun- and the base64 SHA-1 of the release asset's URL (its getCacheKey), here
# that of bun-v1.4.3/bun-linux-x64.zip.
setup_bun_key='bun-+NUKu9E/U4apAe78eSCZvQ/GSdc='

# run_version <keep> [<family>]: the version mode for that kept key on main, its stdout and stderr
# together in `out` (the job log holds both) and its exit status in `status`.
run_version() {
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GH_REPO=o/r KEEP="$1" REF="$main" \
    timeout 60 "$script_dir/cache-superseded.sh" version "${2-bun}" 2>&1)
  status=$?
  set -e
}

echo "case: an x64 leg keeps 1.4.4 and deletes this ref's 1.4.3 of its architecture and variant"
fresh
lists 11 bun-Linux-X64-1.4.4 "$main" \
  12 bun-Linux-X64-1.4.3 "$main" \
  13 bun-Linux-X64-baseline-1.4.3 "$main" \
  14 bun-Linux-ARM64-1.4.3 "$main" \
  15 bun-Linux-X64-1.4.3 "$pull" \
  16 bun-Linux-X64-1.4.3-rc "$main" \
  17 "$setup_bun_key" "$main"
run_version bun-Linux-X64-1.4.4
check "the script ends green" "$(is "$status" 0)"
check "it lists this ref's entries under the kept key's prefix up to the version" \
  "$(is "$(calls "cache list --key bun-Linux-X64- --ref $main ")" 1)"
check "it deletes the superseded entry of the same architecture and variant" "$(is "$(deleted 12)" 1)"
check "it keeps the kept entry" "$(is "$(deleted 11)" 0)"
check "it keeps the other variant's entry" "$(is "$(deleted 13)" 0)"
check "it keeps the other architecture's entry" "$(is "$(deleted 14)" 0)"
check "it keeps another ref's entry" "$(is "$(deleted 15)" 0)"
check "it keeps a key of another shape under the same prefix" "$(is "$(deleted 16)" 0)"
check "it keeps oven-sh/setup-bun's own hashed key" "$(is "$(deleted 17)" 0)"
check "and it deletes nothing else" "$(is "$(deletes)" 1)"

echo "case: a baseline leg keeps its variant's 1.4.4 and deletes its variant's 1.4.3 alone"
fresh
lists 21 bun-Linux-X64-baseline-1.4.4 "$main" \
  22 bun-Linux-X64-baseline-1.4.3 "$main" \
  23 bun-Linux-X64-1.4.3 "$main"
run_version bun-Linux-X64-baseline-1.4.4
check "the script ends green" "$(is "$status" 0)"
check "it deletes the baseline variant's superseded entry" "$(is "$(deleted 22)" 1)"
check "it keeps the other variant's entry" "$(is "$(deleted 23)" 0)"
check "and it deletes nothing else" "$(is "$(deletes)" 1)"

echo "case: an arm64 leg deletes its architecture's 1.4.3 and keeps x64's"
fresh
lists 31 bun-Linux-ARM64-1.4.4 "$main" \
  32 bun-Linux-ARM64-1.4.3 "$main" \
  33 bun-Linux-X64-1.4.3 "$main"
run_version bun-Linux-ARM64-1.4.4
check "the script ends green" "$(is "$status" 0)"
check "it deletes the arm64 entry the kept version supersedes" "$(is "$(deleted 32)" 1)"
check "it keeps the x64 entry" "$(is "$(deleted 33)" 0)"
check "and it deletes nothing else" "$(is "$(deletes)" 1)"

echo "case: a kept key that is not among this ref's entries deletes nothing"
fresh
lists 41 bun-Linux-X64-1.4.3 "$main" \
  42 bun-Linux-X64-1.4.4 "$pull"
run_version bun-Linux-X64-1.4.4
check "the script ends green" "$(is "$status" 0)"
check "it says the kept entry is not among this ref's entries" \
  "$(contains "$out" "^::warning::the new bun entry is not among this ref's entries")"
check "it deletes nothing" "$(is "$(deletes)" 0)"

echo "case: malformed JSON from the cache list fails before any deletion"
fresh
printf '[{"id":91,"key":"bun-Linux-X64-1.4.4","ref":"%s"}\n' "$main" > "$work/list.json"
run_version bun-Linux-X64-1.4.4
check "the script fails" "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
check "it reads the stand-in's malformed list once" "$(is "$(calls 'cache list')" 1)"
check "it reports the JSON parse error" "$(contains "$out" 'parse error')"
check "it does not report a missing kept entry" "$(is "$(contains "$out" 'entry is not among')" false)"
check "it deletes nothing" "$(is "$(deletes)" 0)"

echo "case: a kept key of another shape fails and deletes nothing"
for keep in bun-Linux-X64-latest bun-Linux-X64-1.4 bun-1.4.4 bun-Linux-X64-1.4.4-rc \
  bun-Linux-X64-Baseline-1.4.4 node-Linux-X64-1.4.4 "$setup_bun_key"; do
  fresh
  lists 51 "$keep" "$main" \
    52 bun-Linux-X64-1.4.3 "$main"
  run_version "$keep"
  check "$keep: the script exits 1" "$(is "$status" 1)"
  check "$keep: it names the shape" "$(contains "$out" '^::error::the kept key does not have the shape')"
  check "$keep: it makes no gh call" "$(is "$(calls '')" 0)"
  check "$keep: it deletes nothing" "$(is "$(deletes)" 0)"
done

echo "case: five superseded entries delete three, in the list's order, and warn of the other two"
fresh
lists 61 bun-Linux-X64-1.4.4 "$main" \
  62 bun-Linux-X64-1.4.3 "$main" \
  63 bun-Linux-X64-1.4.2 "$main" \
  64 bun-Linux-X64-1.4.1 "$main" \
  65 bun-Linux-X64-1.4.0 "$main" \
  66 bun-Linux-X64-1.3.9 "$main"
run_version bun-Linux-X64-1.4.4
check "the script ends green" "$(is "$status" 0)"
check "it deletes three entries" "$(is "$(deletes)" 3)"
check "the first three the list gave" \
  "$(is "$(deleted 62)$(deleted 63)$(deleted 64)" 111)"
check "it warns that the other two stay for the next run" \
  "$(contains "$out" '^::warning::2 more bun entries, .* stay for the next run to delete')"

echo "case: an id the list gives that is not a number fails and deletes nothing more"
# The id is JSON text, as a list GitHub did not write could give one, of an entry the version mode
# selects; the entry after it is one the mode selects too, so the case shows the loop stops there.
fresh
lists 81 bun-Linux-X64-1.4.4 "$main" \
  '"12; --all"' bun-Linux-X64-1.4.3 "$main" \
  83 bun-Linux-X64-1.4.2 "$main"
run_version bun-Linux-X64-1.4.4
check "the script exits 1" "$(is "$status" 1)"
check "it names the id that is not a number" \
  "$(contains "$out" '^::error::the cache list gave an id that is not a number')"
check "it calls no gh cache delete" "$(is "$(calls 'cache delete')" 0)"
check "it deletes nothing" "$(is "$(deletes)" 0)"

echo "case: the version mode without its family exits 2 naming the usage"
fresh
lists 71 bun-Linux-X64-1.4.4 "$main"
run_version bun-Linux-X64-1.4.4 ''
check "the script exits 2" "$(is "$status" 2)"
check "it names the usage" "$(contains "$out" '^::error::usage: cache-superseded.sh')"
check "it deletes nothing" "$(is "$(deletes)" 0)"

summary "cache-superseded.sh's version mode"

# The commit-mode and build-mode cases, with a stand-in gh of their own.
rm -rf "$work"
trap - EXIT
source "$script_dir/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
bin="$work/bin"
mkdir -p "$bin"
cat > "$bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "${1:-}:${2:-}" in
  cache:list) cat "$STUB_CACHES_JSON" ;;
  cache:delete) printf '%s\n' "$3" >> "$STUB_DELETED" ;;
  # gh_wait_reset reads the budgets after a call fails with 1: none is spent, so it waits for none.
  api:rate_limit) printf '0\n' ;;
  api:repos/owner/repo/git/ref/heads/main) printf '%s\n' "$STUB_MAIN_HEAD" ;;
  api:repos/owner/repo/compare/*)
    if [ "$STUB_COMPARE_STATUS" = fail ]; then
      echo "stub gh: build commits could not be compared" >&2
      exit 1
    fi
    printf '%s\n' "$STUB_COMPARE_STATUS"
    ;;
  *) echo "stub gh: unexpected $*" >&2; exit 2 ;;
esac
SH
chmod +x "$bin/gh"

# The no-op `sleep` of the version-mode cases: a compare that fails runs all five of retry_fetch's
# attempts, and its waits of 10, 20, 40 and 80 s would cost 150 s.
cat > "$bin/sleep" <<'SH'
#!/usr/bin/env bash
exit 0
SH
chmod +x "$bin/sleep"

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

echo "case: commit keeps its platform's new repository entry and deletes that platform's older ones"
# Entries are ordered newest-first, as GitHub returns for --sort created_at --order desc.
caches=$(cat <<JSON
[
  {"id": 100, "key": "bazel-repository-Linux-X64-$NEW", "ref": "refs/heads/main"},
  {"id": 101, "key": "bazel-repository-Linux-X64-$SHA", "ref": "refs/heads/main"},
  {"id": 102, "key": "bazel-repository-Linux-X64-$OLD", "ref": "refs/heads/main"},
  {"id": 103, "key": "bazel-repository-Linux-X64-[daemon-go]-$OLD", "ref": "refs/heads/main"},
  {"id": 104, "key": "bazel-repository-Linux-X64-$OLD", "ref": "refs/heads/other"},
  {"id": 201, "key": "bazel-repository-Linux-ARM64-$SHA", "ref": "refs/heads/main"},
  {"id": 202, "key": "bazel-repository-Linux-ARM64-$OLD", "ref": "refs/heads/main"}
]
JSON
)
REF=refs/heads/main SHA=$SHA KEEP="bazel-repository-Linux-X64-$SHA" \
  run_superseded "$caches" "" commit bazel-repository-Linux-X64
check "exits 0" "$(is "$status" 0)"
check "deletes older shared X64 and legacy per-job X64" "$(is "$deleted" "102 103")"
check "keeps newer concurrent X64 entry (100)" "$(is "$(contains " $deleted " ' 100 ')" false)"
check "keeps the kept entry (101)" "$(is "$(contains " $deleted " ' 101 ')" false)"
check "keeps other ref entry (104)" "$(is "$(contains " $deleted " ' 104 ')" false)"
check "keeps the other platform's entries (201, 202)" \
  "$(is "$(contains " $deleted " ' 201 \| 202 ')" false)"

echo "case: a platform whose new entry is missing keeps its old entries"
caches_partial=$(cat <<JSON
[
  {"id": 101, "key": "bazel-repository-Linux-X64-$SHA", "ref": "refs/heads/main"},
  {"id": 102, "key": "bazel-repository-Linux-X64-$OLD", "ref": "refs/heads/main"},
  {"id": 202, "key": "bazel-repository-Linux-ARM64-$OLD", "ref": "refs/heads/main"}
]
JSON
)
REF=refs/heads/main SHA=$SHA KEEP="bazel-repository-Linux-ARM64-$SHA" \
  run_superseded "$caches_partial" "" commit bazel-repository-Linux-ARM64
check "exits 0" "$(is "$status" 0)"
check "deletes nothing of ARM64's (202) or X64's (102)" "$(is "$deleted" "")"
check "warns that ARM64's new entry is missing" \
  "$(contains "$out" '::warning::the new bazel-repository-Linux-ARM64 entry is not among this ref')"

echo "case: a kept key that does not end in this run's commit deletes nothing"
REF=refs/heads/main SHA=$SHA KEEP="bazel-repository-Linux-X64-$OLD" \
  run_superseded "$caches" "" commit bazel-repository-Linux-X64
check "exits 1" "$(is "$status" 1)"
check "deletes nothing" "$(is "$deleted" "")"
check "names the refusal" "$(contains "$out" "does not end in this run's commit")"

echo "case: non-numeric id from gh cache list is refused"
caches_bad=$(cat <<JSON
[
  {"id": 101, "key": "bazel-repository-Linux-X64-$SHA", "ref": "refs/heads/main"},
  {"id": "--all", "key": "bazel-repository-Linux-X64-$OLD", "ref": "refs/heads/main"}
]
JSON
)
REF=refs/heads/main SHA=$SHA KEEP="bazel-repository-Linux-X64-$SHA" \
  run_superseded "$caches_bad" "" commit bazel-repository-Linux-X64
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

echo "case: build mode: older base entries of main and every other ref's base entries are deleted, three at most"
KEEP=$BASE_KEEP REF=refs/heads/main SHA=$SHA run_superseded "$caches_builds" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes main's older base entries (402, 403) and the first other ref's (404)" \
  "$(is "$deleted" "402 403 404")"
check "warns that the other ref's 406 stays for the next run" \
  "$(contains "$out" '::warning::1 more dispatch-base-build-Linux-X64- entries, .* stay for the next run to delete')"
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
check "reads the compare five times, as retry_fetch's ladder does" \
  "$(contains "$out" 'the build commit order of entry 403 failed to download after 5 attempts')"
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
