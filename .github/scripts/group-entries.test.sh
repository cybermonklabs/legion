#!/usr/bin/env bash
# Tests for group-entries.sh, with a stand-in gh and merge-bot-check in a depth-1 clone of a
# scratch repository whose chain from the base to the head is four entries long, deeper than
# edited-migrations-base.sh --hold's first fetch, so the hold must fetch deeper to reach the base.
# Run from anywhere: .github/scripts/group-entries.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

commit() {
  git -C "$work/origin" -c user.name=t -c user.email=t@t -c commit.gpgsign=false commit -q --allow-empty -m "$1"
  git -C "$work/origin" rev-parse HEAD
}
git init -q -b main "$work/origin"
mkdir -p "$work/origin/.github/scripts"
cp "$script_dir/group-entries.sh" "$script_dir/gh-read.sh" "$script_dir/edited-migrations-base.sh" \
  "$script_dir/fetch-depth-if-shallow.sh" "$work/origin/.github/scripts/"
git -C "$work/origin" add -A
base=$(commit base)
git -C "$work/origin" checkout -q -b side
off_chain=$(commit "an older entry, off this chain (#10)")
git -C "$work/origin" checkout -q main
commit "feat: one (#11)" > /dev/null
commit "feat: two (#12)" > /dev/null
commit "feat: three (#13)" > /dev/null
head=$(commit "fix: four (#14)")
git -C "$work/origin" config uploadpack.allowAnySHA1InWant true

mkdir "$work/bin"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
set -euo pipefail
case "\$*" in
  "run download 41 --repo o/r --name ci-targets --dir "*)
    [ -d "$work/targets" ] || { echo "no artifact ci-targets" >&2; exit 1; }
    cp -R "$work/targets/." "\$9/" ;;
  *) echo "unexpected gh \$*" >&2; exit 2 ;;
esac
GH
chmod +x "$work/bin/gh"

# The stand-in merge-bot-check says whether the checkout it runs in holds the chain.
cat > "$work/check" <<CHECK
#!/usr/bin/env bash
printf '%s\n' "\$@" > "$work/check-args"
if git merge-base --is-ancestor "$base" "$head" 2> /dev/null; then echo "the chain is held"; else echo "the chain is not held"; fi
echo "| //a:a_test | FAILED | #12 | #12's group (run 202) |"
echo "PASS: entries"
exit "\${CHECK_STATUS:-0}"
CHECK
chmod +x "$work/check"

# entries <base.txt> [VAR=value ...]: a fresh depth-1 clone of the head; sets status and summary.
entries() {
  rm -rf "$work/repo" "$work/targets" "$work/check-args" "$work/runner"
  git clone -q --depth 1 "file://$work/origin" "$work/repo"
  mkdir -p "$work/targets" "$work/runner"
  printf '%s\n' "$1" > "$work/targets/base.txt"
  shift
  : > "$work/summary"
  set +e
  (cd "$work/repo" && env PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 \
    RUNNER_TEMP="$work/runner" GITHUB_STEP_SUMMARY="$work/summary" \
    CHECK_RUN_ID=7 MERGE_BOT_CHECK="$work/check" "$@" "$work/repo/.github/scripts/group-entries.sh") > "$work/log" 2>&1
  status=$?
  set -e
  summary=$(cat "$work/summary")
}

echo "a depth-1 checkout is deepened to the base, and merge-bot-check's table reaches the summary"
check "the clone holds the head alone" "$(is "$(git clone -q --depth 1 "file://$work/origin" "$work/probe" && git -C "$work/probe" rev-list --count HEAD)" 1)"
entries "$base"
check "exits 0" "$(is "$status" 0)"
check "merge-bot-check reads the run, this job's own check run, the base and the head commit" \
  "$(is "$(paste -sd ' ' "$work/check-args")" "entries --repo o/r --run 41 --self 7 --base $base --head $head --record $work/runner/group-entries/record.json")"
check "the chain from the base was fetched before merge-bot-check ran" "$(contains "$summary" "the chain is held")"
check "the summary holds the table" "$(contains "$summary" "| //a:a_test | FAILED | #12 | #12's group (run 202) |")"
check "the summary holds no PASS line, since nothing is judged" "$(is "$(grep -c 'PASS' <<< "$summary" || true)" 0)"
check "the hold reached the base by fetching deeper than its first fetch" "$(contains "$(cat "$work/log")" "the base this run's targets job chose, held at $head")"

echo "a base off the head's chain cannot be held: the summary says so, and the job still exits 0"
entries "$off_chain"
check "exits 0" "$(is "$status" 0)"
check "it names the history it could not fetch" "$(contains "$summary" "the history from $off_chain to $head could not be fetched, so the entries are not known")"
check "merge-bot-check still runs, given that base" "$(contains "$(paste -sd ' ' "$work/check-args")" "--base $off_chain --head $head")"

echo "merge-bot-check's unknown is named, and the job still exits 0"
entries "$base" CHECK_STATUS=3
check "exits 0" "$(is "$status" 0)"
check "it names the exit" "$(contains "$summary" "merge-bot-check entries exited 3.")"

echo "a read that fails before merge-bot-check is unknown, and merge-bot-check does not run"
entries "not-a-commit"
check "a base.txt that is no commit id still exits 0" "$(is "$status" 0)"
check "and is unknown" "$(contains "$summary" "UNKNOWN: ci-targets' base.txt holds \"not-a-commit\"")"
check "merge-bot-check did not run" "$(is "$(test -e "$work/check-args" && echo ran || echo not)" not)"
entries "$base" CHECK_RUN_ID=
check "no check run id is unknown" "$(contains "$summary" "UNKNOWN: it needs CHECK_RUN_ID")"
check "merge-bot-check did not run for it" "$(is "$(test -e "$work/check-args" && echo ran || echo not)" not)"
mv "$work/bin/gh" "$work/bin/gh.off"
printf '#!/usr/bin/env bash\necho "HTTP 404" >&2\nexit 1\n' > "$work/bin/gh"
chmod +x "$work/bin/gh"
entries "$base"
check "a ci-targets download that fails still exits 0" "$(is "$status" 0)"
check "and is unknown" "$(contains "$summary" "could not be downloaded")"

summary "group-entries.sh: its arguments, the chain it fetches, its summary and the reads that fail before it"
