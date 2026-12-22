#!/usr/bin/env bash
# Tests for ci-ok-untouched.sh, with a stand-in gh and merge-bot-check in a scratch repository.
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

# untouched <base.txt> [VAR=value ...]: sets out, status, verdict and summary.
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

# A clone that lacks the base fetches it from origin. A whole clone stays whole (INFRA-2257: a
# fetch with a depth made a developer's whole clone shallow, so every worktree of it read cut
# history), and a shallow one, as actions/checkout leaves the runner's, still fetches one commit
# deep. The origin is a bare copy of the scratch repository with a branch side one commit past
# base; each clone takes main alone, so it lacks side's tip.
mv "$work/bin/gh.off" "$work/bin/gh"
origin=$work/origin.git
git clone -q --bare "$repo" "$origin"
git -C "$origin" config uploadpack.allowAnySHA1InWant true
side_tip=$(git -C "$origin" -c user.name=t -c user.email=t@t commit-tree -p "$base" -m side "$base^{tree}")
git -C "$origin" update-ref refs/heads/side "$side_tip"
# clone <name> [git clone option...]: a clone of origin's main alone with this script beside it.
clone() {
  local dir=$work/$1
  shift
  git clone -q --single-branch --branch "$(git -C "$repo" symbolic-ref --short HEAD)" "$@" "file://$origin" "$dir"
  mkdir -p "$dir/.github/scripts"
  cp "$script_dir/ci-ok-untouched.sh" "$script_dir/gh-read.sh" "$dir/.github/scripts/"
  echo "$dir"
}
holds() { git -C "$1" cat-file -e "$2^{commit}" 2>/dev/null && echo true || echo false; }

echo "a whole clone that lacks the base fetches it and stays whole"
saved_repo=$repo
repo=$(clone whole)
check "the clone lacks side's tip before the run" "$(is "$(holds "$repo" "$side_tip")" false)"
untouched "$side_tip"
check "the verdict is pass" "$(is "$status:$verdict" 0:pass)"
check "the base is fetched" "$(is "$(holds "$repo" "$side_tip")" true)"
check "the clone is still whole" "$(is "$(git -C "$repo" rev-parse --is-shallow-repository)" false)"

echo "a shallow clone that lacks the base still fetches it one commit deep"
repo=$(clone shallow --depth=1)
check "the clone is shallow before the run" "$(is "$(git -C "$repo" rev-parse --is-shallow-repository)" true)"
untouched "$side_tip"
check "the verdict is pass" "$(is "$status:$verdict" 0:pass)"
check "the base is fetched" "$(is "$(holds "$repo" "$side_tip")" true)"
check "the clone is still shallow, its base one commit deep" \
  "$(is "$(git -C "$repo" rev-parse --is-shallow-repository):$(git -C "$repo" rev-list --count "$side_tip")" true:1)"
repo=$saved_repo

summary "ci-ok-untouched.sh: its verdicts, its arguments and the reads that fail before it"
