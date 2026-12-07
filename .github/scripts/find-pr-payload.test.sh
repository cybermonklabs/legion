#!/usr/bin/env bash
# Tests for `find-pr-payload.sh`: the payload files `.github/workflows/ci.yaml#pr-title` job hands
# to check-pr-text.sh, which is the event's own payload at every event that carries a pull request
# and, on a merge group, one payload for each pull request the group lands: every squash commit
# from main's commit under the group to the group's head, the entries ahead of the group's own pull
# request among them. And for `merge-group-entries.sh`, the reader of that range which
# find-pr-payload.sh and priority-conflicts.sh both call, run here on its own over the same
# checkouts: its lines, oldest first, and each refusal it makes.
#
# Each case writes the payload Actions would write and runs the script in a checkout of a fixture
# origin, made as actions/checkout makes one, one commit deep at the group's head, with a stand-in
# `gh` first on PATH: it answers the script's GraphQL read of each pull request
# (`gh api graphql --input <file>`) with a fixture in GraphQL's own shape and records each read, its
# operation and variables, so a case can show which pull requests were read and that a refused
# head_ref reads nothing. The scripts under test are the files CI runs, the reader and the base
# script among them, and the fixture carries the real shapes: a main of one line of commits, merge
# groups of squash commits whose subjects end with ` (#<number>)`, each entry's on the one ahead of
# it, on `gh-readonly-queue/<base>/pr-<n>-<40 hex>` branches, and pull requests whose heads are
# their own, not the group's commit.
#
# Run from anywhere: .github/scripts/find-pr-payload.test.sh
set -euo pipefail
shopt -s inherit_errexit

# The fixtures are judged on git's defaults wherever the harness runs, so every git variable the
# environment sets goes before any git runs (edited-migrations-base.test.sh says which ones a
# Legion pod sets).
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
# A replacement run's identity, which only a case of it sets (replacement_entries_of, below).
unset REPLACES_RUN MERGE_GROUP_BASE

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin" "$work/temp"

git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com "$@"
}

# The origin. A bare repository serves only its tips unless told otherwise; GitHub serves any
# commit by its sha.
origin="$work/origin.git"
git_fixture init -q --bare "$origin"
git_fixture -C "$origin" config uploadpack.allowAnySHA1InWant true
fixture="$work/fixture"
git_fixture init -q -b main "$fixture"

# on <parent or ''> <subject>: a commit with that subject on <parent>, a root where none; prints
# its sha.
on() {
  if [ -n "$1" ]; then git_fixture -C "$fixture" checkout -q --detach "$1"; fi
  echo "$2" > "$fixture/file.txt"
  git_fixture -C "$fixture" add -A
  git_fixture -C "$fixture" commit -q -m "$2"
  git_fixture -C "$fixture" rev-parse HEAD
}

main=$(on '' 'main, its first commit')
main=$(on "$main" 'main, its tip')
# #2847's group alone on main's tip, and #2847's group behind #2846's, whose title is no
# conventional commit subject: the queue builds the second group on the first group's head.
alone=$(on "$main" 'fix(dispatch): keep the inbox order (#2847)')
ahead=$(on "$main" 'Keep the inbox order (#2846)')
behind=$(on "$ahead" 'fix(dispatch): keep the inbox order (#2847)')
unnamed=$(on "$main" 'a commit that names no pull request')
other=$(on "$main" 'fix(dispatch): another change (#2848)')
git_fixture -C "$fixture" push -q "$origin" "$main:refs/heads/main" \
  "$alone:refs/heads/gh-readonly-queue/main/pr-2847-$main" \
  "$behind:refs/heads/gh-readonly-queue/main/pr-2847-$ahead" \
  "$unnamed:refs/heads/gh-readonly-queue/main/pr-2849-$main" \
  "$other:refs/heads/gh-readonly-queue/main/pr-2850-$main"

# Each pull request's own head and base, which the script reads from GitHub: never the group's
# commit.
pull_base=7f3b9c2d5e8a1b4c6d9e0f2a3b5c7d8e9f0a1b2c
for pull in 2846 2847 2848; do
  jq -n --argjson number "$pull" --arg head "365e2766d4bd1f3a2e9c0b7a84f15d6c3e9a$pull" --arg base "$pull_base" \
    '{data: {repository: {pullRequest: {number: $number, baseRefOid: $base, headRefOid: $head}}}}' \
    > "$work/pull-$pull.answer"
done

cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
set -euo pipefail
[ "\$1 \$2 \$3" = "api graphql --input" ] && [ \$# -eq 4 ] || { echo "unexpected gh \$*" >&2; exit 2; }
request=\$(cat "\$4")
echo "graphql \$(jq -r '.operationName' <<< "\$request") \$(jq -c '.variables' <<< "\$request")" >> "$work/gh-calls"
cat "$work/pull-\$(jq -r '.variables.number' <<< "\$request").answer"
GH
chmod +x "$work/bin/gh"

# checkout <sha>: what actions/checkout makes of <sha>, one commit deep; prints its directory.
checkout() {
  local dir
  dir=$(mktemp -d "$work/checkout.XXXXXX")
  git_fixture -C "$dir" init -q
  git_fixture -C "$dir" remote add origin "file://$origin"
  git_fixture -C "$dir" fetch -q --no-tags --depth=1 origin "$1"
  git_fixture -C "$dir" checkout -q --detach FETCH_HEAD
  echo "$dir"
}

merge_group_event() {
  jq -n --arg ref "$1" --arg sha "$2" '{merge_group: {head_ref: $ref, head_sha: $sha}}' \
    > "$work/event.json"
}

# find_payload <event name> [<group head>]: runs the script over $work/event.json, in a checkout
# of the group's head where one is given; sets out (stdout, the paths), err (stderr) and status.
# Every case runs it under `timeout`, so a lookup that hung would fail its case instead of
# hanging the job.
find_payload() {
  local dir=$work
  rm -f "$work/gh-calls" "$work/temp"/*
  [ $# -lt 2 ] || dir=$(checkout "$2")
  set +e
  out=$(cd "$dir" && PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r RUNNER_TEMP="$work/temp" \
    GITHUB_EVENT_NAME="$1" GITHUB_EVENT_PATH="$work/event.json" GITHUB_SHA="${2:-}" \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    timeout 60 "$script_dir/find-pr-payload.sh" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

gh_calls() { cat "$work/gh-calls" 2> /dev/null || true; }
read_of() { echo "graphql QueuedPull {\"owner\":\"o\",\"repo\":\"r\",\"number\":$1}"; }

echo "case: a pull_request event carries the pull request, so its own payload comes back"
jq -n '{action: "opened", number: 2847, pull_request: {number: 2847}}' > "$work/event.json"
find_payload pull_request
check "it answers" "$(is "$status" 0)"
check "the path is the event payload Actions wrote" "$(is "$out" "$work/event.json")"
check "it reads no route" "$(is "$(gh_calls)" "")"
check "it says nothing else" "$(is "$err" "")"

echo "case: a group of one pull request on main's tip gives that pull request, in check-pr-text.sh's shape"
merge_group_event "refs/heads/gh-readonly-queue/main/pr-2847-$main" "$alone"
find_payload merge_group "$alone"
check "it answers" "$(is "$status" 0)"
check "the path is the payload it wrote under RUNNER_TEMP" \
  "$(is "$out" "$work/temp/pull-request-event-2847.json")"
check "it read the pull request the branch names" "$(is "$(gh_calls)" "$(read_of 2847)")"
check "the file holds the pull request" \
  "$(is "$(jq -r '.pull_request.head.sha' "$work/temp/pull-request-event-2847.json")" 365e2766d4bd1f3a2e9c0b7a84f15d6c3e9a2847)"
check "and its base" "$(is "$(jq -r '.pull_request.base.sha' "$work/temp/pull-request-event-2847.json")" "$pull_base")"
check "and its number, as a number" \
  "$(is "$(jq -r '.number | tostring + " " + type' "$work/temp/pull-request-event-2847.json")" "2847 number")"
check "the head is the pull request's, not the group's commit" \
  "$(is "$(contains "$(cat "$work/temp/pull-request-event-2847.json")" "$alone")" false)"
check "it found main's tip as the range's base" \
  "$(contains "$err" "^edited-migrations base: $main, the merge base of HEAD $alone with main $main: ")"
# GitHub has sent merge_group.head_ref both with and without the refs/heads/ prefix.
merge_group_event "gh-readonly-queue/main/pr-2847-$main" "$alone"
find_payload merge_group "$alone"
check "a branch name without the refs/heads/ prefix is the same ref" "$(is "$status" 0)"
check "it reads the same pull request" "$(is "$(gh_calls)" "$(read_of 2847)")"

# The queue builds #2847's group on #2846's head, which lands with it when it passes. #2846's
# title is no conventional commit subject; check-pr-text.sh refuses it once it is handed #2846.
echo "case: a group behind another gives the entry ahead of it too, so pr-title checks that pull request's text"
merge_group_event "refs/heads/gh-readonly-queue/main/pr-2847-$ahead" "$behind"
find_payload merge_group "$behind"
check "it answers" "$(is "$status" 0)"
check "the paths are #2846's, the entry ahead, then #2847's" \
  "$(is "$out" "$work/temp/pull-request-event-2846.json"$'\n'"$work/temp/pull-request-event-2847.json")"
check "it read each pull request once" "$(is "$(gh_calls)" "$(read_of 2846)"$'\n'"$(read_of 2847)")"
check "the entry ahead's payload holds #2846" \
  "$(is "$(jq -r '.pull_request.number' "$work/temp/pull-request-event-2846.json")" 2846)"
check "it read the range from main's tip, not from #2846's squash" \
  "$(contains "$err" "^edited-migrations base: $main, the merge base of HEAD $behind with main $main: ")"

echo "case: an answer that names no base and head sha is refused and named"
jq '.data.repository.pullRequest.headRefOid = null' "$work/pull-2847.answer" > "$work/pull-2847.held"
mv "$work/pull-2847.answer" "$work/pull-2847.good"
mv "$work/pull-2847.held" "$work/pull-2847.answer"
merge_group_event "refs/heads/gh-readonly-queue/main/pr-2847-$main" "$alone"
find_payload merge_group "$alone"
mv "$work/pull-2847.good" "$work/pull-2847.answer"
check "it refuses" "$(is "$status" 1)"
check "it names the pull request" \
  "$(contains "$err" "^::error::GitHub's GraphQL API answered no base and head sha for #2847, a pull request the merge group of #2847 lands\$")"
check "it writes no payload" "$(is "$(test -s "$work/temp/pull-request-event-2847.json" && echo yes || echo no)" no)"

echo "case: a commit of the range that names no pull request is refused, naming the commit and not its subject"
merge_group_event "refs/heads/gh-readonly-queue/main/pr-2849-$main" "$unnamed"
find_payload merge_group "$unnamed"
check "it refuses" "$(is "$status" 1)"
check "it names the commit" \
  "$(contains "$err" "^::error::commit $unnamed of the merge group of #2849 names no pull request: ")"
check "it prints no subject" "$(is "$(contains "$err" 'a commit that names no pull request')" false)"
check "it reads no route" "$(is "$(gh_calls)" "")"

echo "case: a range that does not hold the pull request its branch names is refused"
merge_group_event "refs/heads/gh-readonly-queue/main/pr-2850-$main" "$other"
find_payload merge_group "$other"
check "it refuses" "$(is "$status" 1)"
check "it names both" "$(contains "$err" "^::error::the commits of the merge group of #2850 name #2848 and not #2850, ")"
check "it reads no route" "$(is "$(gh_calls)" "")"

echo "case: a ref that names no pull request is refused and named"
merge_group_event refs/heads/main "$alone"
find_payload merge_group
check "it refuses" "$(is "$status" 1)"
check "it names the ref and the shape it wanted" \
  "$(contains "$err" "^::error::merge_group.head_ref 'refs/heads/main' names no queued pull request (want refs/heads/gh-readonly-queue/<base>/pr-<number>-<40 hex>)\$")"
check "it reads no route" "$(is "$(gh_calls)" "")"
check "it writes no payload" "$(is "$(compgen -G "$work/temp/pull-request-event*" > /dev/null && echo yes || echo no)" no)"

echo "case: a ref whose sha is not 40 hex characters is refused, not trimmed to a number"
short=${main:0:39}
merge_group_event "refs/heads/gh-readonly-queue/main/pr-2847-$short" "$alone"
find_payload merge_group
check "it refuses" "$(is "$status" 1)"
check "it names the ref" \
  "$(contains "$err" "^::error::merge_group.head_ref 'refs/heads/gh-readonly-queue/main/pr-2847-$short' names no queued pull request ")"
check "it reads no route" "$(is "$(gh_calls)" "")"

# entries_of <event name> <group head> <GITHUB_SHA> <argument>...: runs merge-group-entries.sh with
# the arguments in a checkout of the group's head; sets out (stdout, the lines), err (stderr) and
# status.
entries_of() {
  local dir
  dir=$(checkout "$2")
  set +e
  out=$(cd "$dir" && GITHUB_EVENT_NAME="$1" GITHUB_SHA="$3" GIT_CONFIG_GLOBAL=/dev/null \
    GIT_CONFIG_NOSYSTEM=1 timeout 60 "$script_dir/merge-group-entries.sh" "${@:4}" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

echo "case: the reader lists each pull request of a group behind another, oldest first, with its commit"
entries_of merge_group "$behind" "$behind" 2847
check "it answers" "$(is "$status" 0)"
check "the lines are #2846's commit, the entry ahead, then #2847's" "$(is "$out" "$ahead 2846"$'\n'"$behind 2847")"
check "it found main's tip as the range's base" \
  "$(contains "$err" "^edited-migrations base: $main, the merge base of HEAD $behind with main $main: ")"

echo "case: the reader refuses a commit that names no pull request, naming the commit and not its subject"
entries_of merge_group "$unnamed" "$unnamed" 2849
check "it refuses" "$(is "$status" 1)"
check "it names the commit" \
  "$(contains "$err" "^::error::commit $unnamed of the merge group of #2849 names no pull request: ")"
check "it prints no subject" "$(is "$(contains "$err" 'a commit that names no pull request')" false)"
check "it prints no line" "$(is "$out" "")"

echo "case: the reader refuses a range that does not hold the pull request it is given"
entries_of merge_group "$other" "$other" 2850
check "it refuses" "$(is "$status" 1)"
check "it names both" "$(contains "$err" "^::error::the commits of the merge group of #2850 name #2848 and not #2850, the pull request its branch names\$")"
check "it prints no line" "$(is "$out" "")"

echo "case: the reader refuses a range that holds no commit"
entries_of merge_group "$main" "$main" 2847
check "it refuses" "$(is "$status" 1)"
check "it names the base and the head" \
  "$(contains "$err" "^::error::the merge group of #2847 holds no commit between main's commit under it, $main, and its head $main\$")"

echo "case: the reader fails by name when the base script cannot find main's commit under the group"
entries_of merge_group "$alone" 1111111111111111111111111111111111111111 2847
check "it fails" "$(is "$status" 1)"
check "it names the base script and its status" \
  "$(contains "$err" "^::error::edited-migrations-base.sh exited [0-9]*, so main's commit under the merge group of #2847, and which pull requests the group lands, is unknown; its lines are above\$")"
check "it prints no line" "$(is "$out" "")"

echo "case: the reader refuses an event that is no merge group, a group with no head, and a call that names no number"
entries_of pull_request "$alone" "$alone" 2847
check "another event: it refuses" "$(is "$status" 1)"
check "another event: it says why" \
  "$(contains "$err" "^::error::merge-group-entries.sh reads a merge group's range, and a pull_request run has none\$")"
entries_of merge_group "$alone" "" 2847
check "no GITHUB_SHA: it refuses" "$(is "$status" 1)"
check "no GITHUB_SHA: it says why, in an ::error:: line" \
  "$(contains "$err" "^::error::GITHUB_SHA must name the head of the merge group of #2847, the commit its range ends at\$")"
check "no GITHUB_SHA: it prints no line" "$(is "$out" "")"
entries_of merge_group "$alone" "$alone"
check "no number: it refuses as a usage error" "$(is "$status" 2)"
entries_of merge_group "$alone" "$alone" pr-2847
check "a number that is no number: it refuses as a usage error" "$(is "$status" 2)"

# The merge queue's replacement run of a group (plan of INFRA-7843, #replacement): a
# workflow_dispatch on the group's queue branch whose step hands the reader the group's identity
# that ci-replacement.sh accepted, REPLACES_RUN and MERGE_GROUP_BASE, main's commit under the group
# as the replaced run recorded it. The reader reads that range as the group's own run read it:
# edited-migrations-base.sh prints the recorded base and never finds main's commit again, which
# once the group ahead of #2847's has merged is #2846's squash, whose range would leave #2846 out.
# replacement_entries_of <recorded base> <group head> <head of the group ahead> <number>
# [<scripts dir>]: runs merge-group-entries.sh (or a control's copy, beside its base script) as
# entries_of does, on a workflow_dispatch on the group's queue branch that replaces run
# 47251097814; sets out, err and status.
replacement_entries_of() {
  local dir
  dir=$(checkout "$2")
  set +e
  out=$(cd "$dir" && GITHUB_EVENT_NAME=workflow_dispatch GITHUB_SHA="$2" \
    GITHUB_REF="refs/heads/gh-readonly-queue/main/pr-$4-$3" REPLACES_RUN=47251097814 \
    MERGE_GROUP_BASE="$1" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    timeout 60 "${5:-$script_dir}/merge-group-entries.sh" "$4" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}
# The controls: copies of the reader and its base script. found-again's base script reads no
# recorded base and finds main's commit under the group again; dispatch-refused's reader refuses
# every event but merge_group, as it did at 4e46160e.
for copy in found-again dispatch-refused; do
  mkdir -p "$work/$copy"
  cp "$script_dir/merge-group-entries.sh" "$script_dir/edited-migrations-base.sh" \
    "$script_dir/fetch-depth-if-shallow.sh" "$work/$copy/"
done
sed 's/^if \[ "\$event" = workflow_dispatch \] && \[ -n "\${REPLACES_RUN:-}" \]; then$/if false; then/' \
  "$script_dir/edited-migrations-base.sh" > "$work/found-again/edited-migrations-base.sh"
sed 's/^  ! { \[ "\${GITHUB_EVENT_NAME:-}" = workflow_dispatch \] && \[ -n "\${REPLACES_RUN:-}" \]; }; then$/  true; then/' \
  "$script_dir/merge-group-entries.sh" > "$work/dispatch-refused/merge-group-entries.sh"
chmod +x "$work/found-again/"*.sh "$work/dispatch-refused/"*.sh
if cmp -s "$script_dir/edited-migrations-base.sh" "$work/found-again/edited-migrations-base.sh"; then
  check "the found-again control changes edited-migrations-base.sh" false
fi
if cmp -s "$script_dir/merge-group-entries.sh" "$work/dispatch-refused/merge-group-entries.sh"; then
  check "the dispatch-refused control changes merge-group-entries.sh" false
fi

# Main moves to #2846's squash for these runs alone, as once the group ahead merged, and back after
# them: every case above reads main at its tip.
git_fixture -C "$origin" update-ref refs/heads/main "$ahead" "$main"
echo "case: a replacement's reader lists its group from the base the group recorded, after the group ahead merged"
# Negative control: the found-again copy, which takes #2846's squash, main's tip now, and lists
# #2847 alone.
replacement_entries_of "$main" "$behind" "$ahead" 2847
recorded=$( [ "$status" -eq 0 ] && [ "$out" = "$ahead 2846"$'\n'"$behind 2847" ] && echo true || echo false)
check "it answers" "$(is "$status" 0)"
check "the lines are #2846's commit, the entry ahead, then #2847's, as the group's own run read them" \
  "$(is "$out" "$ahead 2846"$'\n'"$behind 2847")"
check "it took the recorded base, and found no merge base with main" \
  "$( [ "$(contains "$err" "^edited-migrations base: $main, the base the group of run 47251097814 recorded (MERGE_GROUP_BASE), ")" = true ] && [ "$(contains "$err" 'the merge base of HEAD')" = false ] && echo true || echo false)"
replacement_entries_of "$main" "$behind" "$ahead" 2847 "$work/found-again"
check "negative control: the found-again copy lists #2847 alone" \
  "$( [ "$recorded" = true ] && [ "$status" -eq 0 ] && [ "$out" = "$behind 2847" ] && echo true || echo false)"

echo "case: a replacement's dispatch is read as its group, not refused as a dispatch"
# Negative control: the dispatch-refused copy, which refuses it as an event with no range.
replacement_entries_of "$main" "$alone" "$main" 2847
read_as_group=$( [ "$status" -eq 0 ] && [ "$out" = "$alone 2847" ] && echo true || echo false)
check "it answers #2847's commit" "$read_as_group"
replacement_entries_of "$main" "$alone" "$main" 2847 "$work/dispatch-refused"
check "negative control: the dispatch-refused copy refuses it" \
  "$( [ "$read_as_group" = true ] && [ "$status" -eq 1 ] && [ "$(contains "$err" "^::error::merge-group-entries.sh reads a merge group's range, and a workflow_dispatch run has none\$")" = true ] && echo true || echo false)"

echo "case: a replacement whose recorded base is no commit fails by name, and finds no base of its own"
# Negative control: the found-again copy, which finds main's commit under the group and answers.
replacement_entries_of '' "$behind" "$ahead" 2847
check "it fails" "$(is "$status" 1)"
check "the base script names the missing base" \
  "$(contains "$err" "^::error::this workflow_dispatch run on .* replaces run 47251097814, and MERGE_GROUP_BASE is '', not the whole commit id")"
check "it prints no line" "$(is "$out" "")"
replacement_entries_of '' "$behind" "$ahead" 2847 "$work/found-again"
check "negative control: the found-again copy answers a range" "$(is "$status" 0)"
git_fixture -C "$origin" update-ref refs/heads/main "$main" "$ahead"

echo "case: a dispatch that replaces no run has no range"
entries_of workflow_dispatch "$alone" "$alone" 2847
check "it refuses" "$(is "$status" 1)"
check "it says why" \
  "$(contains "$err" "^::error::merge-group-entries.sh reads a merge group's range, and a workflow_dispatch run has none\$")"

summary "the pull request payloads the pr-title job checks the text of, and the merge group's pull requests they come from"
