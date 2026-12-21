#!/usr/bin/env bash
# Runs check-daemon-api-contract.sh as //.github/scripts:check_daemon_api_contract does: in the
# target's copy of its files (bazel/sh/harness.sh), against the change base the target declares.
#
# The check reads git, so the copy becomes a repository of its own, whose one commit, HEAD, holds
# the files the target declares: every file the check reads at the head, which tree_files picks
# from the whole tree (tree_checks.bzl: the paths it compares with the base, and package.json, the
# state fixtures and version.json, which it reads at the head alone). The base is the repository's
# branch change-base: HEAD's tree with each path that @daemon_api_contract_base (bazel/change_base.bzl,
# keyed on LEGION_BASE_SHA; MODULE.bazel) reads as the base holds it. That repository holds the
# base's bytes of version.go, of the entry files beside it and of the frozen records, which the
# check reads, and lists by blob id the entry fixtures and every changelog fragment, of which the
# check reads only whether the change adds or edits one: a listed file whose bytes are not HEAD's is
# held by its id alone. Outside those paths the two trees are one, so the diff the check reads is
# the change's over the paths it judges. The run reads no history or index of the checkout's
# and fetches nothing.
#
# Each path the check compares with the base (COMPARED_PATHS, tree_files' list) must lie below a
# selector the change-base repository reads, or it would read as added: a fragment of a new
# .changes directory that the repository does not list fails the run, naming the repository to
# extend. With the no-base fact the check runs its head-only rules (CI_COMPARISON_KIND=none); with
# neither LEGION_BASE_SHA nor the fact in Bazel's environment the run fails, naming LEGION_BASE_SHA.
set -euo pipefail

fail() {
  echo "check-daemon-api-contract-ci.sh: $*" >&2
  exit 2
}
[ -n "${TEST_SRCDIR:-}" ] || fail "TEST_SRCDIR is unset: the script runs as the check_daemon_api_contract target"
[ -n "${CHANGE_BASE_STATE:-}" ] ||
  fail "CHANGE_BASE_STATE must name the change-base repository's state file, as a runfiles path"
[ -n "${COMPARED_PATHS:-}" ] ||
  fail "COMPARED_PATHS must name the list of the paths the check compares with the base, as a runfiles path"
state_file=$TEST_SRCDIR/$CHANGE_BASE_STATE
compared=$TEST_SRCDIR/$COMPARED_PATHS
[ -f "$state_file" ] || fail "the change-base repository's state file $state_file is missing"
[ -f "$compared" ] || fail "the list of the compared paths $compared is missing"
base=$(dirname "$state_file")
state=$(< "$state_file")
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

unset "${!GIT_@}" DAEMON_API_CONTRACT_BASE CI_COMPARISON_KIND
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
# The checker uses Git's glob pathspec to find committed package.json files.
export GIT_AUTHOR_NAME=check-daemon-api-contract-ci.sh GIT_AUTHOR_EMAIL=check-daemon-api-contract-ci.sh@example.invalid
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
export GIT_AUTHOR_DATE='@0 +0000' GIT_COMMITTER_DATE='@0 +0000'
git init -q
git add -A -f
git commit -q --no-verify -m "the head: the files check_daemon_api_contract declares"

case "$state" in
  none)
    export CI_COMPARISON_KIND=none
    exec .github/scripts/check-daemon-api-contract.sh
    ;;
  unset)
    fail "no change base: LEGION_BASE_SHA is unset in Bazel's environment, which the change-base repository @daemon_api_contract_base reads. CI's test legs export it (.github/scripts/ci-leg.sh); outside CI, run LEGION_BASE_SHA=<commit> bazel test //.github/scripts:check_daemon_api_contract, or pass --repo_env=LEGION_BASE_SHA=<commit> (or CI_COMPARISON_KIND=none, for a run with no base)"
    ;;
  base) ;;
  *)
    fail "the change-base repository's state file $state_file holds \"$state\", not base, none or unset"
    ;;
esac

[ -f "$base/listed" ] && [ -f "$base/listing" ] ||
  fail "the change-base repository $base lists no directory: MODULE.bazel's daemon_api_contract_base lists the fragments' and the fixtures' directories"
mapfile -t read_paths < <(cat "$base/paths" "$base/listed")
uncovered=$(awk '
  NR == FNR { read[++n] = $0; next }
  {
    for (i = 1; i <= n; i++) {
      p = read[i]
      last = substr(p, length(p))
      if (last == "/" && index($0, p) == 1) next
      if (last == "*") {
        prefix = substr(p, 1, length(p) - 1)
        if (index($0, prefix) == 1 && index(substr($0, length(prefix) + 1), "/") == 0) next
      } else if ($0 == p) next
    }
    print
  }' <(printf '%s\n' "${read_paths[@]}") "$compared")
[ -z "$uncovered" ] ||
  fail "the check compares these files with the base, and MODULE.bazel's daemon_api_contract_base reads no path that holds them, so each would read as added: $(paste -sd ' ' <<< "$uncovered"). Name each one's directory in that repository's listed (or its paths)"

# The base's tree: HEAD's, less the compared head paths, plus each listed file by its id and
# each read file by its bytes. The runfiles are links into the repository's directory: find follows
# them, and hash-object reads each file at the path a link names, since given a link it would hash
# the link's own text.
export GIT_INDEX_FILE=$TEST_TMPDIR/base.index
git read-tree HEAD
tr '\n' '\0' < "$compared" | git update-index --force-remove -z --stdin
git update-index -z --index-info < "$base/listing"
mapfile -d '' -t read_files < <(cd "$base/files" 2> /dev/null && find -L . -type f -print0 | sort -z)
[ "${#read_files[@]}" -gt 0 ] ||
  fail "the change-base repository $base holds no file of the paths it reads ($(paste -sd ' ' "$base/paths"))"
for path in packages/daemon/internal/api/version.go packages/contracts/fixtures/daemon-api/released-contracts.json; do
  [ -f "$base/files/$path" ] || fail "the change-base repository $base is missing the required base file $path"
done
mapfile -t oids < <(realpath -- "${read_files[@]/#./$base/files}" | git hash-object -w --stdin-paths)
[ "${#oids[@]}" -eq "${#read_files[@]}" ] || fail "git hash-object wrote ${#oids[@]} of the base's ${#read_files[@]} files"
for i in "${!read_files[@]}"; do
  printf '100644 %s\t%s\0' "${oids[$i]}" "${read_files[$i]#./}"
done | git update-index -z --index-info
tree=$(git write-tree --missing-ok)
git update-ref refs/heads/change-base "$(git commit-tree -m "the change base at the paths check_daemon_api_contract reads" "$tree")"
unset GIT_INDEX_FILE
echo "check-daemon-api-contract-ci.sh: the change base (@daemon_api_contract_base, read at LEGION_BASE_SHA) is this copy's branch change-base: HEAD's tree with the base's $(wc -l < "$base/paths") read and $(wc -l < "$base/listed") listed paths ($((${#read_files[@]})) files by their bytes, $(tr -cd '\0' < "$base/listing" | wc -c) by their ids)"
export DAEMON_API_CONTRACT_BASE=change-base
exec .github/scripts/check-daemon-api-contract.sh
