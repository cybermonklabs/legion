#!/usr/bin/env bash
# Tests for group-entries.sh, with a stand-in gh and merge-bot-check, in a depth-1 clone of a
# scratch repository whose chain from the base to the head is four entries long, after the real
# .github/scripts/fetch-main-history.sh, as the job's step "Fetch HEAD's and main's history,
# without their files" runs it, and once without that step.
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
cp "$script_dir/group-entries.sh" "$script_dir/gh-read.sh" "$script_dir/fetch-main-history.sh" "$work/origin/.github/scripts/"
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
git -C "$work/origin" config uploadpack.allowFilter true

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
# The history step's own pkill and pgrep, after a fetch that does not complete, would kill every
# git process of the machine the harness runs on (fetch-main-history.test.sh), so these find none.
for tool in pkill pgrep; do
  printf '#!/usr/bin/env bash\nexit 1\n' > "$work/bin/$tool"
  chmod +x "$work/bin/$tool"
done

# The stand-in merge-bot-check says whether the checkout it runs in holds the chain from the base
# it is given, with lazy fetching as the script leaves it.
cat > "$work/check" <<CHECK
#!/usr/bin/env bash
printf '%s\n' "\$@" > "$work/check-args"
given=\$(awk 'previous == "--base" {print; exit} {previous = \$0}' "$work/check-args")
echo "lazy fetching: GIT_NO_LAZY_FETCH=\${GIT_NO_LAZY_FETCH:-unset}"
if git merge-base --is-ancestor "\$given" "$head" 2> /dev/null; then echo "the chain from \$given is held"; else echo "the chain from \$given is not held"; fi
echo "| //a:a_test | FAILED | #12 | #12's group (run 202) |"
echo "PASS: entries"
exit "\${CHECK_STATUS:-0}"
CHECK
chmod +x "$work/check"

# entries <history|shallow> <base.txt> [VAR=value ...]: a fresh depth-1 clone of the head, after
# the history step or without it; sets status and summary.
entries() {
  rm -rf "$work/repo" "$work/targets" "$work/check-args" "$work/runner"
  git clone -q --depth 1 "file://$work/origin" "$work/repo"
  if [ "$1" = history ]; then
    (cd "$work/repo" && PATH="$work/bin:$PATH" .github/scripts/fetch-main-history.sh) > /dev/null
  fi
  mkdir -p "$work/targets" "$work/runner"
  printf '%s\n' "$2" > "$work/targets/base.txt"
  shift 2
  : > "$work/summary"
  set +e
  (cd "$work/repo" && env PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 \
    RUNNER_TEMP="$work/runner" GITHUB_STEP_SUMMARY="$work/summary" \
    CHECK_RUN_ID=7 MERGE_BOT_CHECK="$work/check" "$@" "$work/repo/.github/scripts/group-entries.sh") > "$work/log" 2>&1
  status=$?
  set -e
  summary=$(cat "$work/summary")
}

echo "after the history step the checkout holds the chain, and merge-bot-check's table reaches the summary"
check "the clone holds the head alone before the step" "$(is "$(git clone -q --depth 1 "file://$work/origin" "$work/probe" && git -C "$work/probe" rev-list --count HEAD)" 1)"
entries history "$base"
check "exits 0" "$(is "$status" 0)"
check "merge-bot-check reads the run, this job's own check run, the base and the head commit" \
  "$(is "$(paste -sd ' ' "$work/check-args")" "entries --repo o/r --run 41 --self 7 --base $base --head $head --record $work/runner/group-entries/record.json")"
check "the chain from the base is held" "$(contains "$summary" "the chain from $base is held")"
check "merge-bot-check runs with lazy fetching off" "$(contains "$summary" "lazy fetching: GIT_NO_LAZY_FETCH=1")"
check "the summary holds the table" "$(contains "$summary" "| //a:a_test | FAILED | #12 | #12's group (run 202) |")"
check "the summary holds no PASS line, since nothing is judged" "$(is "$(grep -c 'PASS' <<< "$summary" || true)" 0)"
check "and no UNKNOWN line" "$(is "$(grep -c 'UNKNOWN' <<< "$summary" || true)" 0)"

echo "a base off the head's history is not fetched: merge-bot-check finds no chain from it"
entries history "$off_chain"
check "exits 0" "$(is "$status" 0)"
check "the chain from that base is not held" "$(contains "$summary" "the chain from $off_chain is not held")"
check "and the base was not fetched into the checkout" "$(is "$(GIT_NO_LAZY_FETCH=1 git -C "$work/repo" cat-file -e "$off_chain^{commit}" 2> /dev/null && echo held || echo absent)" absent)"

echo "without the history step the checkout is shallow: the summary says the entries are not known"
entries shallow "$base"
check "exits 0" "$(is "$status" 0)"
check "it names the shallow checkout and the step that did not run" \
  "$(contains "$summary" "UNKNOWN: this checkout is shallow (git rev-parse --is-shallow-repository printed \"true\"), so the entries from $base to $head cannot be read: the job's step that runs .github/scripts/fetch-main-history.sh did not run")"
check "merge-bot-check still runs, and finds no chain" "$(contains "$summary" "the chain from $base is not held")"

echo "merge-bot-check's unknown is named, and the job still exits 0"
entries history "$base" CHECK_STATUS=3
check "exits 0" "$(is "$status" 0)"
check "it names the exit" "$(contains "$summary" "merge-bot-check entries exited 3.")"

echo "a read that fails before merge-bot-check is unknown, and merge-bot-check does not run"
entries history "not-a-commit"
check "a base.txt that is no commit id still exits 0" "$(is "$status" 0)"
check "and is unknown" "$(contains "$summary" "UNKNOWN: ci-targets' base.txt holds \"not-a-commit\"")"
check "merge-bot-check did not run" "$(is "$(test -e "$work/check-args" && echo ran || echo not)" not)"
entries history "$base" CHECK_RUN_ID=
check "no check run id is unknown" "$(contains "$summary" "UNKNOWN: it needs CHECK_RUN_ID")"
check "merge-bot-check did not run for it" "$(is "$(test -e "$work/check-args" && echo ran || echo not)" not)"
mv "$work/bin/gh" "$work/bin/gh.off"
printf '#!/usr/bin/env bash\necho "HTTP 404" >&2\nexit 1\n' > "$work/bin/gh"
chmod +x "$work/bin/gh"
entries history "$base"
check "a ci-targets download that fails still exits 0" "$(is "$status" 0)"
check "and is unknown" "$(contains "$summary" "could not be downloaded")"

summary "group-entries.sh: its arguments, the history it reads after the history step, its summary and the reads that fail before it"
