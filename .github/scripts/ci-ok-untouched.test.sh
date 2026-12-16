#!/usr/bin/env bash
# Tests for ci-ok-untouched.sh, ci-ok's reading of its own run before its verdict. Each case runs a
# copy of the script inside a scratch git repository that holds the group's base and head, with a
# stand-in `gh` first on PATH that downloads the run's ci-targets, and a stand-in merge-bot-check
# (MERGE_BOT_CHECK) that records its arguments and exits as the case asks.
#
# The cases: merge-bot-check's exit 0, 1 and 3 give the verdicts pass, fail and unknown, and its
# lines reach the job summary; it is called with the run, ci-ok's own check run id, base.txt's
# commit and HEAD, and --staging on the bot's staging run alone; and each read that fails before
# it -- the ci-targets download, a base.txt that is no commit id, a base that cannot be fetched, a
# missing check run id -- gives unknown without calling it. The script exits 0 every time.
#
# Run from anywhere: .github/scripts/ci-ok-untouched.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

repo=$work/repo
mkdir -p "$repo/.github/scripts"
cp "$script_dir/ci-ok-untouched.sh" "$script_dir/gh-read.sh" "$repo/.github/scripts/"
git -C "$repo" init -q
git -C "$repo" -c user.name=t -c user.email=t@t -c commit.gpgsign=false commit -q --allow-empty -m base
base=$(git -C "$repo" rev-parse HEAD)
echo change > "$repo/change.txt"
git -C "$repo" add change.txt
git -C "$repo" -c user.name=t -c user.email=t@t -c commit.gpgsign=false commit -q -m head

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

cat > "$work/check" <<CHECK
#!/usr/bin/env bash
printf '%s\n' "\$@" > "$work/check-args"
echo "failed target //a:a_test (FAILED): the group's change does not reach it"
exit "\${CHECK_STATUS:-0}"
CHECK
chmod +x "$work/check"

# untouched [VAR=value ...]: runs the copy for run 41 with base.txt holding $1; sets out, status,
# verdict and summary.
untouched() {
  rm -rf "$work/targets" "$work/check-args" "$work/runner"
  mkdir -p "$work/targets" "$work/runner"
  printf '%s\n' "$1" > "$work/targets/base.txt"
  shift
  : > "$work/output"
  : > "$work/summary"
  set +e
  (cd "$repo" && env PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 \
    RUNNER_TEMP="$work/runner" GITHUB_OUTPUT="$work/output" GITHUB_STEP_SUMMARY="$work/summary" \
    CHECK_RUN_ID=7 MERGE_BOT_CHECK="$work/check" "$@" "$repo/.github/scripts/ci-ok-untouched.sh") > "$work/log" 2>&1
  status=$?
  set -e
  verdict=$(sed -n 's/^verdict=//p' "$work/output")
  summary=$(cat "$work/summary")
}

echo "merge-bot-check's pass is the verdict pass, and its lines reach the summary"
untouched "$base"
check "exits 0" "$(is "$status" 0)"
check "the verdict is pass" "$(is "$verdict" pass)"
check "merge-bot-check reads the run, ci-ok's own job, the base and HEAD" \
  "$(is "$(paste -sd ' ' "$work/check-args")" "untouched --repo o/r --run 41 --self 7 --base $base --head HEAD --record $work/runner/untouched/record.json")"
check "the summary names the verdict" "$(contains "$summary" "A failure the group did not cause: pass")"
check "the summary holds merge-bot-check's lines" "$(contains "$summary" "//a:a_test (FAILED): the group's change does not reach it")"

echo "its fail and its unknown are the verdicts fail and unknown"
untouched "$base" CHECK_STATUS=1
check "exit 1 is fail" "$(is "$status:$verdict" 0:fail)"
untouched "$base" CHECK_STATUS=3
check "exit 3 is unknown" "$(is "$status:$verdict" 0:unknown)"

echo "the bot's staging run alone passes --staging"
untouched "$base" STAGING=true
check "staging passes --staging" "$(contains "$(paste -sd ' ' "$work/check-args")" "--head HEAD --staging --record")"
untouched "$base" STAGING=false
check "no staging passes none" "$(is "$(awk '/^--staging$/ {n++} END {print n + 0}' "$work/check-args")" 0)"

echo "a read that fails before merge-bot-check is unknown, and merge-bot-check does not run"
untouched "not-a-commit"
check "a base.txt that is no commit id is unknown" "$(is "$status:$verdict" 0:unknown)"
check "it names base.txt" "$(contains "$summary" "base.txt holds \"not-a-commit\"")"
check "merge-bot-check did not run" "$(is "$(test -e "$work/check-args" && echo ran || echo not)" not)"
untouched "0123456789abcdef0123456789abcdef01234567"
check "a base that cannot be fetched is unknown" "$(is "$status:$verdict" 0:unknown)"
check "merge-bot-check did not run for it" "$(is "$(test -e "$work/check-args" && echo ran || echo not)" not)"
untouched "$base" CHECK_RUN_ID=
check "no check run id is unknown" "$(is "$status:$verdict" 0:unknown)"
mv "$work/bin/gh" "$work/bin/gh.off"
printf '#!/usr/bin/env bash\necho "HTTP 404" >&2\nexit 1\n' > "$work/bin/gh"
chmod +x "$work/bin/gh"
untouched "$base"
check "a ci-targets download that fails is unknown" "$(is "$status:$verdict" 0:unknown)"
check "it names the download" "$(contains "$summary" "could not be downloaded")"

summary "ci-ok-untouched.sh: its verdicts, its arguments and the reads that fail before it"
