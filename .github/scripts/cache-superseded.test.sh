#!/usr/bin/env bash
# Harness for .github/scripts/cache-superseded.sh: commit mode over the shared per-platform
# repository caches (bazel-repository-<os>-<arch>), and build mode over the Dispatch builds' keys
# (dispatch-<build>-build-<os>-<arch>-<hash>-<commit>), using a stand-in gh on PATH for the cache
# list and deletes. Build cases cover main's head and the order of build commits, not creation
# order alone. Build mode reads both with git, so its cases run the git on PATH against a bare
# repository served through file:// at $GITHUB_SERVER_URL/owner/repo.git, told to serve a filter
# and any commit by its SHA as GitHub serves them. Its main is a root commit, OLD, NEW (KEEP's
# build commit), LATER and SHA (main's head and the run's commit), and its branch side forks at
# OLD with SIDE; UNFETCHABLE names no commit it holds. The stand-in gh refuses GitHub's ref and
# compare routes, so a case whose run reads either through the API fails.
#
# Run from anywhere: bash .github/scripts/cache-superseded.test.sh
set -euo pipefail

# The fixtures are judged on git's defaults wherever the harness runs, so every git variable the
# environment sets goes before any git runs (edited-migrations-base.test.sh says which ones a
# Legion pod sets).
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

bin="$work/bin"
mkdir -p "$bin" "$work/temp"
cat > "$bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$STUB_CALLS"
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
  api:repos/*/git/ref/* | api:repos/*/compare/*)
    echo "stub gh: refused $2: git holds this answer" >&2
    exit 1
    ;;
  *)
    echo "stub gh: unexpected $*" >&2
    exit 2
    ;;
esac
SH
chmod +x "$bin/gh"

# run_superseded <caches json> <stdin> <argument>...: runs the script with the stand-in gh first on
# PATH, SHA as the run's commit (main's head unless a case sets another), and its git reading the
# fixture's server, or SERVER_URL where a case names another. Sets status, out and deleted;
# $work/calls holds the run's gh calls and $work/git-trace its git trace.
run_superseded() {
  local caches_json=$1 stdin_bases=$2
  shift 2
  STUB_CACHES_JSON="$work/caches.json"
  STUB_DELETED="$work/deleted.txt"
  printf '%s\n' "$caches_json" > "$STUB_CACHES_JSON"
  : > "$STUB_DELETED"
  : > "$work/calls"
  : > "$work/git-trace"
  status=0
  out=$(PATH="$bin:$PATH" STUB_CACHES_JSON="$STUB_CACHES_JSON" STUB_DELETED="$STUB_DELETED" \
    STUB_CALLS="$work/calls" GH_TOKEN=stub GH_REPO=owner/repo JOB_TIMEOUT_MINUTES=5 SHA="$SHA" \
    GITHUB_SERVER_URL="${SERVER_URL:-file://$server}" RUNNER_TEMP="$work/temp" \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TRACE="$work/git-trace" \
    "$script_dir/cache-superseded.sh" "$@" <<<"$stdin_bases" 2>&1) || status=$?
  deleted=$(tr '\n' ' ' < "$STUB_DELETED" | sed 's/ $//')
}

# api_reads: how many GitHub API calls (`gh api`) the last run made.
api_reads() { grep -c '^api ' "$work/calls" || true; }
# git_runs <command>: how many times the last run started `git <command>`, a lazy fetch among them.
git_runs() { grep -c "trace: built-in: git $1 " "$work/git-trace" || true; }

git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com "$@"
}

server="$work/server"
origin="$server/owner/repo.git"
git_fixture init -q --bare "$origin"
git_fixture -C "$origin" config uploadpack.allowFilter true
git_fixture -C "$origin" config uploadpack.allowAnySHA1InWant true
fixture="$work/fixture"
git_fixture init -q -b main "$fixture"
# commit <subject>: commits on the fixture's branch and prints the commit.
commit() {
  git_fixture -C "$fixture" commit -q --allow-empty -m "$1" &&
    git_fixture -C "$fixture" rev-parse HEAD
}
commit root > /dev/null
OLD=$(commit old)
NEW=$(commit new)
LATER=$(commit later)
SHA=$(commit head)
git_fixture -C "$fixture" checkout -q -b side "$OLD"
SIDE=$(commit side)
git_fixture -C "$fixture" push -q "$origin" main side
UNFETCHABLE=ffffffffffffffffffffffffffffffffffffffff
# A server whose repository has no main.
git_fixture init -q --bare "$work/empty/owner/repo.git"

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
REF=refs/heads/main KEEP="bazel-repository-Linux-X64-$SHA" \
  run_superseded "$caches" "" commit bazel-repository-Linux-X64
check "exits 0" "$(is "$status" 0)"
check "deletes older shared X64 and legacy per-job X64" "$(is "$deleted" "102 103")"
check "keeps newer concurrent X64 entry (100)" "$(is "$(contains " $deleted " ' 100 ')" false)"
check "keeps the kept entry (101)" "$(is "$(contains " $deleted " ' 101 ')" false)"
check "keeps other ref entry (104)" "$(is "$(contains " $deleted " ' 104 ')" false)"
check "keeps the other platform's entries (201, 202)" \
  "$(is "$(contains " $deleted " ' 201 \| 202 ')" false)"

echo "case: hash cleanup keeps the new tar archive and scopes deletion to its ref and architecture"
new_tar_hash=$(printf '%064d' 1)
old_tar_hash=$(printf '%064d' 2)
tar_caches=$(cat <<JSON
[
  {"id": 301, "key": "worker-tar-v1-X64-$new_tar_hash", "ref": "refs/heads/main"},
  {"id": 302, "key": "worker-tar-v1-X64-$old_tar_hash", "ref": "refs/heads/main"},
  {"id": 303, "key": "worker-tar-v1-ARM64-$old_tar_hash", "ref": "refs/heads/main"},
  {"id": 304, "key": "worker-tar-v1-X64-$old_tar_hash", "ref": "refs/heads/other"},
  {"id": 305, "key": "worker-tar-v2-X64-$old_tar_hash", "ref": "refs/heads/main"}
]
JSON
)
REF=refs/heads/main KEEP="worker-tar-v1-X64-$new_tar_hash" run_superseded "$tar_caches" "" hash worker-tar-v1
check "exits 0" "$(is "$status" 0)"
check "deletes only the superseded tar cache entry" "$(is "$deleted" 302)"
REF=refs/heads/main KEEP="worker-tar-v1-X64-$(printf '%064d' 3)" run_superseded "$tar_caches" "" hash worker-tar-v1
check "if the replacement is not visible, the old cache is kept" "$(is "$deleted" "")"
check "the missing replacement is reported" "$(contains "$out" 'the new worker-tar-v1 entry is not among this ref')"

echo "case: a platform whose new entry is missing keeps its old entries"
caches_partial=$(cat <<JSON
[
  {"id": 101, "key": "bazel-repository-Linux-X64-$SHA", "ref": "refs/heads/main"},
  {"id": 102, "key": "bazel-repository-Linux-X64-$OLD", "ref": "refs/heads/main"},
  {"id": 202, "key": "bazel-repository-Linux-ARM64-$OLD", "ref": "refs/heads/main"}
]
JSON
)
REF=refs/heads/main KEEP="bazel-repository-Linux-ARM64-$SHA" \
  run_superseded "$caches_partial" "" commit bazel-repository-Linux-ARM64
check "exits 0" "$(is "$status" 0)"
check "deletes nothing of ARM64's (202) or X64's (102)" "$(is "$deleted" "")"
check "warns that ARM64's new entry is missing" \
  "$(contains "$out" '::warning::the new bazel-repository-Linux-ARM64 entry is not among this ref')"

echo "case: a kept key that does not end in this run's commit deletes nothing"
REF=refs/heads/main KEEP="bazel-repository-Linux-X64-$OLD" \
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
REF=refs/heads/main KEEP="bazel-repository-Linux-X64-$SHA" \
  run_superseded "$caches_bad" "" commit bazel-repository-Linux-X64
check "exits 1" "$(is "$status" 1)"
check "deletes nothing" "$(is "$deleted" "")"
check "names the refusal" "$(contains "$out" 'id that is not a number')"

HASH_NEW=dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd
HASH_OLD=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
PREVIOUS_KEEP="dispatch-previous-build-Linux-X64-$HASH_NEW-$NEW"
FIRST_ROLLOUT_KEEP="dispatch-first-rollout-build-Linux-X64-$HASH_NEW-$NEW"
# builds <commit>: every ref's entries of the two builds, newest first, as GitHub returns for
# --sort created_at --order desc, with main's older first-rollout entry (403) built at <commit>.
# The stand-in answers every --key with all of them, so each cleanup must pick its own build's
# entries out of the list.
builds() {
  cat <<JSON
[
  {"id": 400, "key": "dispatch-first-rollout-build-Linux-X64-$HASH_NEW-$SHA", "ref": "refs/heads/main"},
  {"id": 401, "key": "$FIRST_ROLLOUT_KEEP", "ref": "refs/heads/main"},
  {"id": 402, "key": "dispatch-first-rollout-build-Linux-X64-$HASH_OLD-$NEW", "ref": "refs/heads/main"},
  {"id": 403, "key": "dispatch-first-rollout-build-Linux-X64-$HASH_NEW-$1", "ref": "refs/heads/main"},
  {"id": 404, "key": "$FIRST_ROLLOUT_KEEP", "ref": "refs/pull/1/merge"},
  {"id": 405, "key": "dispatch-first-rollout-build-Linux-ARM64-$HASH_OLD-$OLD", "ref": "refs/heads/main"},
  {"id": 406, "key": "dispatch-first-rollout-build-Linux-X64-$HASH_OLD-$OLD", "ref": "refs/heads/feature"},
  {"id": 500, "key": "$PREVIOUS_KEEP", "ref": "refs/heads/main"},
  {"id": 501, "key": "dispatch-previous-build-Linux-X64-$HASH_OLD-$OLD", "ref": "refs/heads/main"},
  {"id": 502, "key": "$PREVIOUS_KEEP", "ref": "refs/pull/1/merge"}
]
JSON
}
caches_builds=$(builds "$OLD")

echo "case: build mode: a first-rollout key is accepted"
KEEP=$FIRST_ROLLOUT_KEEP REF=refs/heads/main run_superseded "[{\"id\": 401, \"key\": \"$FIRST_ROLLOUT_KEEP\", \"ref\": \"refs/heads/main\"}]" "" build
check "exits 0" "$(is "$status" 0)"
check "does not refuse its shape" "$(is "$(contains "$out" 'does not have the shape')" false)"
check "deletes nothing beside the one kept entry" "$(is "$deleted" "")"
check "reads main's head with git and makes no API read" \
  "$(is "$(git_runs ls-remote)/$(api_reads)" 1/0)"
check "fetches nothing, since no entry needs an order" "$(is "$(git_runs fetch)" 0)"

echo "case: build mode: older first-rollout entries of main and every other ref's are deleted"
KEEP=$FIRST_ROLLOUT_KEEP REF=refs/heads/main run_superseded "$caches_builds" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes main's older first-rollout entries (402, 403) and the other refs' (404, 406)" \
  "$(is "$deleted" "402 403 404 406")"
check "keeps main's newer first-rollout entry (400), the kept one (401) and ARM64's (405)" \
  "$(is "$(contains " $deleted " ' 400 \| 401 \| 405 ')" false)"
check "reads main's head and the order of OLD with git, and makes no API read" \
  "$(is "$(git_runs ls-remote)/$(api_reads)" 1/0)"
check "fetches main's history once, which holds OLD and NEW" "$(is "$(git_runs fetch)" 1)"
check "leaves no history repository in RUNNER_TEMP" "$(is "$(ls -A "$work/temp")" "")"

echo "case: build mode: a stale-fill keeps main's entries and deletes only other refs' entries"
KEEP=$FIRST_ROLLOUT_KEEP REF=refs/heads/main SHA=$LATER run_superseded "$caches_builds" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes only the other refs' first-rollout entries (404, 406)" "$(is "$deleted" "404 406")"
check "keeps main's older first-rollout entries (402, 403)" \
  "$(is "$(contains " $deleted " ' 402 \| 403 ')" false)"
check "names main's head mismatch" "$(contains "$out" "main's head is $SHA, not this run's commit $LATER")"
check "fetches nothing" "$(is "$(git_runs fetch)" 0)"

echo "case: build mode: an ahead build commit is kept"
KEEP=$FIRST_ROLLOUT_KEEP REF=refs/heads/main run_superseded "$(builds "$LATER")" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes only the same-commit and other-ref entries (402, 404, 406)" \
  "$(is "$deleted" "402 404 406")"
check "keeps the later build's entry (403)" "$(is "$(contains " $deleted " ' 403 ')" false)"
check "says entry 403 built a later commit" "$(contains "$out" 'Entry 403 built a later commit')"
check "makes no API read" "$(is "$(api_reads)" 0)"

echo "case: build mode: a diverged build commit is kept"
KEEP=$FIRST_ROLLOUT_KEEP REF=refs/heads/main run_superseded "$(builds "$SIDE")" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes only the same-commit and other-ref entries (402, 404, 406)" \
  "$(is "$deleted" "402 404 406")"
check "keeps the diverged build's entry (403)" "$(is "$(contains " $deleted " ' 403 ')" false)"
check "warns that entry 403 built a diverged commit" \
  "$(contains "$out" '::warning::entry 403 built a commit that diverged')"
check "fetches main's history, then SIDE, which main's lacks, by its SHA" \
  "$(is "$(git_runs fetch)/$(contains "$(cat "$work/git-trace")" "built-in: git fetch .* origin $SIDE")" 2/true)"
# A fetch can start git's automatic maintenance in the background. If it creates an entry after
# the EXIT trap's rm lists its parent, rm can fail and replace the run's exit code under errexit.
# The check above shows the trace holds the run's two fetches. The harness clears every inherited
# GIT_ variable, GIT_TRACE_BARE among them, so each record starts a line with its time and source
# line. A path argument holding a newline and then a whole launch record would read as a launch
# and fail this check; it cannot hide a real one.
maintenance_launch='^[^[:space:]]\{1,\}[[:space:]][^[:space:]]\{1,\}[[:space:]]*trace: run_command: git maintenance run --auto\([[:space:]]\|$\)'
check "a fetch path containing git maintenance is not a maintenance launch" \
  "$(is "$(contains '0 run-command.c:1 trace: run_command: git fetch /tmp/git maintenance/repo' "$maintenance_launch")" false)"
check "a maintenance launch is recognized" \
  "$(contains '0 run-command.c:1 trace: run_command: git maintenance run --auto --quiet --detach' "$maintenance_launch")"
check "and starts no git maintenance, which would outlive the run" \
  "$(is "$(contains "$(cat "$work/git-trace")" "$maintenance_launch")" false)"
check "makes no API read" "$(is "$(api_reads)" 0)"

echo "case: build mode: an unfetchable build commit keeps the entry whose build order could not be read"
KEEP=$FIRST_ROLLOUT_KEEP REF=refs/heads/main run_superseded "$(builds "$UNFETCHABLE")" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes only the same-commit and other-ref entries (402, 404, 406)" \
  "$(is "$deleted" "402 404 406")"
check "keeps the entry whose build order could not be read (403)" \
  "$(is "$(contains " $deleted " ' 403 ')" false)"
check "warns that entry 403's build order could not be read" \
  "$(contains "$out" "::warning::entry 403: the order of its build commit and this run's could not be read")"
check "tried main's history and the commit, two fetches" "$(is "$(git_runs fetch)" 2)"
check "makes no API read" "$(is "$(api_reads)" 0)"

echo "case: build mode: after a by-SHA fetch fails, a later commit outside main's history gets a fetch of its own"
caches_after_failure=$(cat <<JSON
[
  {"id": 910, "key": "$FIRST_ROLLOUT_KEEP", "ref": "refs/heads/main"},
  {"id": 911, "key": "dispatch-first-rollout-build-Linux-X64-$HASH_OLD-$UNFETCHABLE", "ref": "refs/heads/main"},
  {"id": 912, "key": "dispatch-first-rollout-build-Linux-X64-$HASH_OLD-$SIDE", "ref": "refs/heads/main"},
  {"id": 913, "key": "dispatch-first-rollout-build-Linux-X64-$HASH_OLD-$OLD", "ref": "refs/heads/main"}
]
JSON
)
KEEP=$FIRST_ROLLOUT_KEEP REF=refs/heads/main run_superseded "$caches_after_failure" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes the entry of NEW's ancestor OLD (913) alone" "$(is "$deleted" "913")"
check "warns that entry 911's build order could not be read" \
  "$(contains "$out" "::warning::entry 911: the order of its build commit and this run's could not be read")"
check "warns that entry 912 built a diverged commit" \
  "$(contains "$out" '::warning::entry 912 built a commit that diverged')"
check "fetches main's history, UNFETCHABLE and SIDE, each by name" \
  "$(is "$(git_runs fetch)/$(contains "$(cat "$work/git-trace")" "built-in: git fetch .* origin $UNFETCHABLE")/$(contains "$(cat "$work/git-trace")" "built-in: git fetch .* origin $SIDE")" 3/true/true)"
check "makes no lazy fetch (git's own fetch, which reads the objects it wants from stdin)" \
  "$(is "$(contains "$(cat "$work/git-trace")" 'built-in: git fetch .*--stdin')" false)"

echo "case: build mode: a kept build commit main's history lacks is fetched by its SHA"
side_keep="dispatch-first-rollout-build-Linux-X64-$HASH_NEW-$SIDE"
caches_side=$(cat <<JSON
[
  {"id": 900, "key": "$side_keep", "ref": "refs/heads/main"},
  {"id": 901, "key": "dispatch-first-rollout-build-Linux-X64-$HASH_OLD-$NEW", "ref": "refs/heads/main"},
  {"id": 902, "key": "dispatch-first-rollout-build-Linux-X64-$HASH_OLD-$OLD", "ref": "refs/heads/main"}
]
JSON
)
KEEP=$side_keep REF=refs/heads/main run_superseded "$caches_side" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes the entry of SIDE's ancestor OLD (902)" "$(is "$deleted" "902")"
check "warns that entry 901, of NEW, diverged from SIDE" \
  "$(contains "$out" '::warning::entry 901 built a commit that diverged')"
check "fetches main's history, then SIDE by its SHA, once" \
  "$(is "$(git_runs fetch)/$(contains "$(cat "$work/git-trace")" "built-in: git fetch .* origin $SIDE")" 2/true)"

echo "case: build mode: previous entries survive a first-rollout cleanup, and first-rollout entries survive the previous one"
KEEP=$FIRST_ROLLOUT_KEEP REF=refs/heads/main run_superseded "$caches_builds" "" build
check "the first-rollout cleanup deletes no previous entry" \
  "$(is "$(contains " $deleted " ' 50[0-9] ')" false)"
KEEP=$PREVIOUS_KEEP REF=refs/heads/main run_superseded "$caches_builds" "" build
check "the previous cleanup exits 0" "$(is "$status" 0)"
check "the previous cleanup deletes its own older and other-ref entries alone (501, 502)" \
  "$(is "$deleted" "501 502")"

echo "case: build mode: an older previous-release entry of main is deleted, whatever commit it built"
older_previous="dispatch-previous-build-Linux-X64-$HASH_NEW-$OLD"
caches_previous=$(cat <<JSON
[
  {"id": 800, "key": "$PREVIOUS_KEEP", "ref": "refs/heads/main"},
  {"id": 801, "key": "$older_previous", "ref": "refs/heads/main"},
  {"id": 802, "key": "$older_previous", "ref": "refs/pull/1/merge"},
  {"id": 803, "key": "dispatch-previous-build-Linux-X64-$HASH_OLD-$OLD", "ref": "refs/heads/main"},
  {"id": 804, "key": "dispatch-previous-build-Linux-X64-$HASH_OLD-$NEW", "ref": "refs/heads/main"},
  {"id": 805, "key": "$FIRST_ROLLOUT_KEEP", "ref": "refs/heads/main"}
]
JSON
)
KEEP=$PREVIOUS_KEEP REF=refs/heads/main run_superseded "$caches_previous" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes main's entry of the older release OLD (801), the other ref's (802) and the older script's (803, 804)" \
  "$(is "$deleted" "801 802 803 804")"

echo "case: build mode: an unknown family is refused and nothing is deleted"
unknown="dispatch-other-build-Linux-X64-$HASH_NEW-$NEW"
KEEP=$unknown REF=refs/heads/main run_superseded \
  "[{\"id\": 700, \"key\": \"$unknown\", \"ref\": \"refs/heads/main\"}, {\"id\": 701, \"key\": \"dispatch-other-build-Linux-X64-$HASH_OLD-$OLD\", \"ref\": \"refs/heads/main\"}]" "" build
check "exits 1" "$(is "$status" 1)"
check "deletes nothing" "$(is "$deleted" "")"
check "names the refusal" "$(contains "$out" 'does not have the shape dispatch-builds gives it')"

for family in base rank-first; do
  echo "case: build mode: the $family build, which this repository fills no more, is refused as a family"
  family_keep="dispatch-$family-build-Linux-X64-$HASH_NEW-$NEW"
  KEEP=$family_keep REF=refs/heads/main run_superseded \
    "[{\"id\": 710, \"key\": \"$family_keep\", \"ref\": \"refs/heads/main\"}, {\"id\": 711, \"key\": \"dispatch-$family-build-Linux-X64-$HASH_OLD-$OLD\", \"ref\": \"refs/heads/main\"}]" "" build
  check "exits 1, deleting nothing and naming the refusal" \
    "$(is "$status|$deleted|$(contains "$out" 'does not have the shape dispatch-builds gives it')" "1||true")"
done

# release_one_other <kind>: the other release-one kind; the base's and the listener's builds share
# one pin.
release_one_other() {
  case "$1" in
    release-one-base) echo release-one-listener ;;
    *) echo release-one-base ;;
  esac
}
for kind in release-one-base release-one-listener; do
  echo "case: build mode: a $kind key is kept, its older entries deleted, and another kind's at its commit kept"
  kind_keep="dispatch-$kind-build-Linux-X64-$HASH_NEW-$NEW"
  other_kind="dispatch-$(release_one_other "$kind")-build-Linux-X64-$HASH_NEW-$NEW"
  KEEP=$kind_keep REF=refs/heads/main run_superseded "$(cat <<JSON
[
  {"id": 600, "key": "$kind_keep", "ref": "refs/heads/main"},
  {"id": 601, "key": "dispatch-$kind-build-Linux-X64-$HASH_OLD-$NEW", "ref": "refs/heads/main"},
  {"id": 602, "key": "dispatch-$kind-build-Linux-X64-$HASH_NEW-$OLD", "ref": "refs/heads/main"},
  {"id": 603, "key": "$other_kind", "ref": "refs/heads/main"},
  {"id": 604, "key": "$kind_keep", "ref": "refs/pull/1/merge"}
]
JSON
)" "" build
  check "exits 0" "$(is "$status" 0)"
  check "deletes its older script's (601) and older commit's (602) main entries and the other ref's (604)" \
    "$(is "$deleted" "601 602 604")"
  check "keeps the kept entry (600) and the other kind's entry at the same commit (603)" \
    "$(is "$(contains " $deleted " ' 600 \| 603 ')" false)"
done

echo "case: build mode: a kept key absent from the listing deletes nothing"
KEEP="dispatch-first-rollout-build-Linux-X64-$HASH_OLD-$SHA" REF=refs/heads/main run_superseded "$caches_builds" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes nothing" "$(is "$deleted" "")"
check "warns that the kept entry is not among main's" \
  "$(contains "$out" '::warning::the new dispatch-first-rollout-build-Linux-X64- entry is not among this ref')"

echo "case: build mode: main's head that cannot be read deletes nothing"
SERVER_URL="file://$work/nowhere" KEEP=$FIRST_ROLLOUT_KEEP REF=refs/heads/main \
  run_superseded "$caches_builds" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes nothing" "$(is "$deleted" "")"
check "warns that main's head could not be read" \
  "$(contains "$out" "::warning::main's head could not be read, so no entry is deleted")"
check "makes no API read" "$(is "$(api_reads)" 0)"

echo "case: build mode: a head read that lists no main deletes nothing"
SERVER_URL="file://$work/empty" KEEP=$FIRST_ROLLOUT_KEEP REF=refs/heads/main \
  run_superseded "$caches_builds" "" build
check "exits 0" "$(is "$status" 0)"
check "deletes nothing" "$(is "$deleted" "")"
check "warns that main's head was read as no commit" \
  "$(contains "$out" "::warning::main's head was read as no 40-hex commit, so no entry is deleted")"

echo "case: unknown mode exits 2 with usage"
REF=refs/heads/main run_superseded "[]" "" bogus
check "exits 2" "$(is "$status" 2)"
check "prints usage" "$(contains "$out" 'usage: cache-superseded.sh')"

summary ".github/scripts/cache-superseded.sh"
