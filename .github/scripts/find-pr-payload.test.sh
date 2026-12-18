#!/usr/bin/env bash
# Tests for `find-pr-payload.sh`: the payload files `.github/workflows/ci.yaml#pr-title` job hands
# to check-pr-text.sh, which is the event's own payload at every event that carries a pull request
# and, on a merge group, one payload for each pull request the group lands: every squash commit
# from main's commit under the group to the group's head, the entries ahead of the group's own pull
# request among them. And for `merge-group-entries.sh`, the reader of that range which
# find-pr-payload.sh calls, run here on its own over the same checkouts: its lines, oldest first,
# and each refusal it makes, its --staging mode among them.
#
# Each case writes the payload Actions would write and runs the script in a checkout of a fixture
# origin made as a job of ci.yaml holds one: the one commit actions/checkout leaves at the group's
# head, and then the whole history of HEAD and of main, without file contents, which the step that
# runs .github/scripts/fetch-main-history.sh brings. Two cases run in a checkout that stopped
# short of that history, which the base script refuses rather than read a range from a history
# that ends at a cut. A stand-in `gh` is first on PATH: it answers the script's GraphQL read of
# each pull request
# (`gh api graphql --input <file>`) with a fixture in GraphQL's own shape and records each read, its
# operation and variables, so a case can show which pull requests were read and that a refused
# head_ref reads nothing. The scripts under test are the files CI runs, the reader and the base
# script among them, and the fixture carries the real shapes: a main of one line of commits, merge
# groups of squash commits whose subjects end with ` (#<number>)`, each entry's on the one ahead of
# it, on `gh-readonly-queue/<base>/pr-<n>-<40 hex>` branches, and pull requests whose heads are
# their own, not the group's commit.
#
# Run from anywhere: .github/scripts/find-pr-payload.test.sh
# CI runs it as //.github/scripts:find_pr_payload_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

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
mkdir "$work/bin" "$work/temp"

git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com "$@"
}

# The origin. A bare repository serves only its tips, and no filter, unless told otherwise; GitHub
# serves any commit by its sha, and the filtered fetch the history step makes.
origin="$work/origin.git"
git_fixture init -q --bare "$origin"
git_fixture -C "$origin" config uploadpack.allowAnySHA1InWant true
git_fixture -C "$origin" config uploadpack.allowFilter true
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

main_first=$(on '' 'main, its first commit')
main=$(on "$main_first" 'main, its tip')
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
# The branch each run is on, by the commit its head is: a checkout clones one of these, as
# actions/checkout clones the branch the run names.
declare -A branch_of=(
  [$main]=main
  [$alone]="gh-readonly-queue/main/pr-2847-$main"
  [$behind]="gh-readonly-queue/main/pr-2847-$ahead"
  [$unnamed]="gh-readonly-queue/main/pr-2849-$main"
  [$other]="gh-readonly-queue/main/pr-2850-$main"
)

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

# The history step's own pkill and pgrep, after a fetch that does not complete, would kill every
# git process of the machine the harness runs on (fetch-main-history.test.sh), so stand-ins that
# find no process come first on its PATH.
mkdir "$work/history-stubs"
for tool in pkill pgrep; do
  printf '#!/usr/bin/env bash\nexit 1\n' > "$work/history-stubs/$tool"
  chmod +x "$work/history-stubs/$tool"
done

# checkout <sha>: the tree a job of ci.yaml reads a range in: what actions/checkout leaves of the
# branch whose tip is <sha>, one commit deep, and then the history the step that runs
# fetch-main-history.sh fetches into it, HEAD's and main's whole history without file contents.
# Prints its directory.
checkout() {
  local dir
  dir=$(shallow_checkout "$1")
  # The step's own lines stay out of the log of a passing run, and come out when it fails.
  if ! (cd "$dir" && PATH="$work/history-stubs:$PATH" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    "$script_dir/fetch-main-history.sh") > "$work/history.log" 2>&1; then
    cat "$work/history.log" >&2
    return 1
  fi
  echo "$dir"
}

# shallow_checkout <sha>: the same tree before the history step, the one commit actions/checkout
# leaves; prints its directory.
shallow_checkout() {
  local dir
  dir=$(mktemp -d "$work/checkout.XXXXXX")
  git_fixture clone -q --depth=1 --no-tags --single-branch --branch "${branch_of[$1]}" \
    "file://$origin" "$dir"
  echo "$dir"
}

merge_group_event() {
  jq -n --arg ref "$1" --arg sha "$2" '{merge_group: {head_ref: $ref, head_sha: $sha}}' \
    > "$work/event.json"
}

# payload_in <checkout> <event name> <GITHUB_SHA>: runs the script over $work/event.json in
# <checkout>; sets out (stdout, the paths), err (stderr) and status. Every case runs it under
# `timeout`, so a lookup that hung would fail its case instead of hanging the job.
payload_in() {
  local dir=$1
  rm -f "$work/gh-calls" "$work/temp"/*
  set +e
  out=$(cd "$dir" && PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r RUNNER_TEMP="$work/temp" \
    GITHUB_EVENT_NAME="$2" GITHUB_EVENT_PATH="$work/event.json" GITHUB_SHA="$3" \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    timeout 60 "$script_dir/find-pr-payload.sh" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

# find_payload <event name> [<group head>]: payload_in, in a checkout of the group's head where
# one is given.
find_payload() {
  local dir=$work
  [ $# -lt 2 ] || dir=$(checkout "$2")
  payload_in "$dir" "$1" "${2:-}"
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

# A job that skipped the history step holds the group's head alone, so a range read from it could
# miss entries the group lands; the base script refuses such a checkout, and the two scripts above
# it stop there.
echo "case: a merge group in a checkout that stopped at actions/checkout is refused, and no pull request is read"
merge_group_event "refs/heads/gh-readonly-queue/main/pr-2847-$ahead" "$behind"
payload_in "$(shallow_checkout "$behind")" merge_group "$behind"
check "it refuses" "$(is "$status" 1)"
check "the base script names the cut history and the step that fetches it" \
  "$(contains "$err" "^::error::this repository is shallow .*fetch-main-history.sh")"
check "the reader says which pull requests the group lands is unknown" \
  "$(contains "$err" "^::error::edited-migrations-base.sh exited 2, so main's commit under the merge group of #2847, ")"
check "it reads no route" "$(is "$(gh_calls)" "")"
check "it writes no payload" "$(is "$(compgen -G "$work/temp/pull-request-event*" > /dev/null && echo yes || echo no)" no)"

# entries_in <checkout> <event name> <GITHUB_SHA> <argument>...: runs merge-group-entries.sh with
# the arguments in <checkout>; sets out (stdout, the lines), err (stderr) and status.
entries_in() {
  local dir=$1
  set +e
  out=$(cd "$dir" && GITHUB_EVENT_NAME="$2" GITHUB_SHA="$3" GIT_CONFIG_GLOBAL=/dev/null \
    GIT_CONFIG_NOSYSTEM=1 timeout 60 "$script_dir/merge-group-entries.sh" "${@:4}" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

# entries_of <event name> <group head> <GITHUB_SHA> <argument>...: entries_in, in a checkout of
# the group's head.
entries_of() {
  entries_in "$(checkout "$2")" "$1" "${@:3}"
}

echo "case: the reader lists each pull request of a group behind another, oldest first, with its commit"
entries_of merge_group "$behind" "$behind" 2847
check "it answers" "$(is "$status" 0)"
check "the lines are #2846's commit, the entry ahead, then #2847's" "$(is "$out" "$ahead 2846"$'\n'"$behind 2847")"
check "it found main's tip as the range's base" \
  "$(contains "$err" "^edited-migrations base: $main, the merge base of HEAD $behind with main $main: ")"

echo "case: staging lists all entries from its named base"
BOT_STAGING=true MIGRATION_BASE="$main" GITHUB_REF=refs/heads/staging \
  entries_of workflow_dispatch "$behind" "$behind" --staging
check "it answers" "$(is "$status" 0)"
check "it lists both entries in order" "$(is "$out" "$ahead 2846"$'\n'"$behind 2847")"

echo "control: a staging ref still takes the base it names, group 1's head among them"
BOT_STAGING=true MIGRATION_BASE="$ahead" GITHUB_REF=refs/heads/staging \
  entries_of workflow_dispatch "$behind" "$behind" --staging
check "it answers" "$(is "$status" 0)"
check "it lists the entry above the named base" "$(is "$out" "$behind 2847")"

echo "case: a dispatch of the later merge group checks every queued entry"
BOT_STAGING=true MIGRATION_BASE="$main" GITHUB_REF="refs/heads/gh-readonly-queue/main/pr-2847-$ahead" \
  entries_of workflow_dispatch "$behind" "$behind" --staging
check "it answers" "$(is "$status" 0)"
check "it lists both entries in order" "$(is "$out" "$ahead 2846"$'\n'"$behind 2847")"

echo "case: a dispatch cannot narrow its history to the parent merge group"
BOT_STAGING=true MIGRATION_BASE="$ahead" GITHUB_REF="refs/heads/gh-readonly-queue/main/pr-2847-$ahead" \
  entries_of workflow_dispatch "$behind" "$behind" --staging
check "it refuses the parent group's head as a narrowed base" "$(is "$status" 1)"
check "it prints no entries" "$(is "$out" "")"

echo "case: a dispatch cannot narrow its history to the head itself"
BOT_STAGING=true MIGRATION_BASE="$behind" GITHUB_REF="refs/heads/gh-readonly-queue/main/pr-2847-$ahead" \
  entries_of workflow_dispatch "$behind" "$behind" --staging
check "it refuses the head as a narrowed base" "$(is "$status" 1)"
check "it prints no entries" "$(is "$out" "")"

echo "case: a dispatch given an older commit of main still checks every queued entry"
BOT_STAGING=true MIGRATION_BASE="$main_first" GITHUB_REF="refs/heads/gh-readonly-queue/main/pr-2847-$ahead" \
  entries_of workflow_dispatch "$behind" "$behind" --staging
check "it answers" "$(is "$status" 0)"
check "it lists both entries in order, from main's merge base" "$(is "$out" "$ahead 2846"$'\n'"$behind 2847")"

# The bot read main's tip as the base; then #2846's group merged, so main is #2846's head when the
# run reads it. A native merge_group run would check from the new tip too.
echo "case: after main moved onto the entry ahead, a dispatch keeps the base it was given and checks the entry left"
git_fixture -C "$fixture" push -q -f "$origin" "$ahead:refs/heads/main"
BOT_STAGING=true MIGRATION_BASE="$main" GITHUB_REF="refs/heads/gh-readonly-queue/main/pr-2847-$ahead" \
  entries_of workflow_dispatch "$behind" "$behind" --staging
git_fixture -C "$fixture" push -q -f "$origin" "$main:refs/heads/main"
check "it answers" "$(is "$status" 0)"
check "it lists #2847 alone, the entry not yet on main" "$(is "$out" "$behind 2847")"

echo "case: staging refuses an unnamed commit"
BOT_STAGING=true MIGRATION_BASE="$main" GITHUB_REF=refs/heads/staging \
  entries_of workflow_dispatch "$unnamed" "$unnamed" --staging
check "it refuses" "$(is "$status" 1)"
check "it names the commit" "$(contains "$err" "^::error::commit $unnamed of the merge bot staging .* names no pull request: ")"
check "it prints no line" "$(is "$out" "")"

echo "case: staging refuses an empty range"
BOT_STAGING=true MIGRATION_BASE="$main" GITHUB_REF=refs/heads/staging \
  entries_of workflow_dispatch "$main" "$main" --staging
check "it refuses" "$(is "$status" 1)"
check "it prints no line" "$(is "$out" "")"

echo "case: an ordinary dispatch cannot use the staging reader"
BOT_STAGING=false MIGRATION_BASE="$main" GITHUB_REF=refs/heads/staging \
  entries_of workflow_dispatch "$behind" "$behind" --staging
check "it refuses" "$(is "$status" 1)"
check "it prints no line" "$(is "$out" "")"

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

echo "case: the reader fails by name when the base script refuses a checkout that holds no main"
# The history step writes refs/remotes/origin/main, which the base script reads: a checkout
# without it has no main to find the range's base on, and the reader fails rather than guess.
dir=$(checkout "$alone")
git_fixture -C "$dir" update-ref -d refs/remotes/origin/main
entries_in "$dir" merge_group "$alone" 2847
check "it fails" "$(is "$status" 1)"
check "the base script names the ref it reads and the step that fetches it" \
  "$(contains "$err" "^::error::refs/remotes/origin/main names no commit this repository holds, .*fetch-main-history.sh fetches it\$")"
check "it names the base script and its status" \
  "$(contains "$err" "^::error::edited-migrations-base.sh exited 2, so main's commit under the merge group of #2847, and which pull requests the group lands, is unknown; its lines are above\$")"
check "it prints no line" "$(is "$out" "")"

echo "case: the reader fails by name in a checkout that stopped at actions/checkout, whose history ends at a cut"
entries_in "$(shallow_checkout "$behind")" merge_group "$behind" 2847
check "it fails" "$(is "$status" 1)"
check "the base script names the shallow repository and the step that unshallows it" \
  "$(contains "$err" "^::error::this repository is shallow (git rev-parse --is-shallow-repository printed 'true'), .*fetch-main-history.sh")"
check "it names the base script and its status" \
  "$(contains "$err" "^::error::edited-migrations-base.sh exited 2, so main's commit under the merge group of #2847, and which pull requests the group lands, is unknown; its lines are above\$")"
check "it prints no line" "$(is "$out" "")"

echo "case: the reader fails by name when the repository holds no commit the group's head names"
entries_of merge_group "$alone" 1111111111111111111111111111111111111111 2847
check "it fails" "$(is "$status" 1)"
check "it names the range git could not list" \
  "$(contains "$err" "^::error::git could not list the commits of the merge group of #2847 from main's commit under it, $main, to its head 1111111111111111111111111111111111111111\$")"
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

summary "the pull request payloads the pr-title job checks the text of, and the merge group's pull requests they come from"
