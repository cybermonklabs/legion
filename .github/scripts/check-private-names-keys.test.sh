#!/usr/bin/env bash
# Tests for the issue-key rule: `check-private-names.sh`'s rule 6 (an issue key of the
# deployment's own projects, named by the `key:` lines of PRIVATE_NAME_TERMS), which
# `check-pr-text.sh` runs over a pull request's new text from a cutoff it derives at each
# run. The cases: the rule inactive until a release carries its marker commit; the cutoff, from
# the release history; a pull request and a commit before the cutoff not read; the title, body,
# comments, reviews, commits and the paths and lines they add read after it; a Dispatch link,
# which is no private name, passing where a key beside it or inside it is refused; every diff read
# from git, whole past the 3000 files GitHub's API lists, and one git cannot read refused as
# UNKNOWN; a key the same diff also removes carried over; a merge's own diff passed over for the pull
# request's net diff; a key beside a "_"; a list with terms and no `key:` line refused; a keys
# run under no list at all saying it checked nothing; and the count line of a `names` run,
# which reads the `key:` lines but checks none, saying so.
#
# The terms and the project key are placeholders this file and check-private-names-test-lib.sh
# set, never a real one, and every case is named by a neutral label, since this script's own
# output is the CI log; the last case runs the guard over that captured log.
#
# Run from anywhere: .github/scripts/check-private-names-keys.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit
# No tracing: a traced run would print every term the cases below expand.
set +x

# shellcheck source=.github/scripts/check-private-names-test-lib.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-private-names-test-lib.sh"

# THE ISSUE-KEY RULE (check-private-names.sh's rule 6, from check-pr-text.sh's cutoff).
# QUILL is a placeholder project key, given as a `key:` line beside the placeholder terms; its
# issue keys are spelled from pieces, so this file holds none whole, and no case label prints one.
key_project=QUILL
planted_key="$key_project-""123"
key_terms=$(printf '%s\n' "$planted_terms" "key:$key_project" key:LEGION)
link='dispatch://'
cutoff_at=2026-11-20T00:00:00Z
before_cutoff=2026-11-19T00:00:00Z
after_cutoff=2026-11-21T01:00:00Z
later_after=2026-11-21T02:00:00Z
# git_fixture <dir> <git args...>: git in a fixture repository, with no user or system
# configuration of this machine (a signing setting, say) in the way.
git_fixture() {
  local dir=$1
  shift
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -C "$dir" -c user.name=Dev \
    -c user.email=dev@example.com "$@"
}
# history_remote: adds to main, once, the marker's history the cases share: a commit before the
# marker, tagged legion-v8.9.9; the commit that adds .github/issue-key-cutoff, kept as marker_sha;
# and three after it, tagged legion-v9.0.0 (and pi-envoy-v20.0.0), legion-v9.1.0 and
# legion-v10.0.0, all dated before every release; then pushes main and the tags to the remote.
history_remote() {
  if [ ! -e "$work/history-marker" ]; then
    pr_init
    pr_git checkout -q -f main
    pr_commit_as - 2026-11-18T00:00:00Z "before the marker"
    pr_git tag legion-v8.9.9
    mkdir -p "$pr_src/.github"
    : > "$pr_src/.github/issue-key-cutoff"
    pr_git add .github/issue-key-cutoff
    pr_commit_as - 2026-11-18T00:00:00Z "add the marker"
    pr_git rev-parse HEAD > "$work/history-marker"
    for tags in "legion-v9.0.0 pi-envoy-v20.0.0" legion-v9.1.0 legion-v10.0.0; do
      pr_commit_as - 2026-11-18T00:00:00Z "after the marker"
      for tag in $tags; do pr_git tag "$tag"; done
    done
    pr_git push -q "$pr_remote" main --tags
  fi
  marker_sha=$(< "$work/history-marker")
}
release() { jq -nc --arg tag "$1" --arg at "$2" '{tag_name: $tag, published_at: $at, draft: false}' > "$work/release.$1"; }
# marker_on_main: the marker's history on main, and GraphQL's history of the marker listing its
# commit (`$work/cutoff-commits`).
marker_on_main() {
  history_remote
  jq -nc --arg sha "$marker_sha" '[{sha: $sha, commit: {committer: {date: "2026-11-18T00:00:00Z"}}}]' \
    > "$work/cutoff-commits"
}
# marker_after <n>: the history names n later commits that touch the marker, later-0 to
# later-<n - 1>, then the marker commit, the oldest; all dated before every release. The history
# lists 100 a page, so the marker is on its page n / 100 + 1: the second at 100, the third at 200.
marker_after() {
  history_remote
  jq -nc --arg sha "$marker_sha" --argjson n "$1" '[range($n) | {sha: "later-\(.)"}] + [{sha: $sha}]
    | map(. + {commit: {committer: {date: "2026-11-18T00:00:00Z"}}})' > "$work/cutoff-commits"
}
key_rule_on() {
  marker_on_main
  release legion-v8.9.9 2026-11-19T00:00:00Z
  release legion-v9.0.0 "$cutoff_at"
  release legion-v9.1.0 2026-11-20T06:00:00Z
}
# release_calls: the tags whose release the run asked for, in order, one a line.
release_calls() { sed -n 's#^api repos/example/repo/releases/tags/##p' "$work/calls"; }
# other_calls: the calls that are neither PrText nor a release, one a line.
other_calls() { grep -v -e '^graphql PrText ' -e '^api repos/example/repo/releases/tags/' "$work/calls" || true; }
# opened_at <time>: the pull request was opened then.
opened_at() { jq --arg at "$1" '.created_at = $at' "$work/pull" > "$work/pull.next" && mv "$work/pull.next" "$work/pull"; }
# totals <files> <additions> [deletions]: GitHub's totals of the pull request's diff, which THE
# READ answers as changedFiles, additions and deletions.
totals() {
  jq --argjson files "$1" --argjson additions "$2" --argjson deletions "${3:-0}" \
    '.changed_files = $files | .additions = $additions | .deletions = $deletions' "$work/pull" \
    > "$work/pull.next"
  mv "$work/pull.next" "$work/pull"
}
# new_text [title] [body] [branch]: a pull request, the rule on, opened after the cutoff, with its
# commits begun afresh on main; the case writes them and pushes the head (pr_push).
new_text() {
  write_pr_event "${1:-fix(dispatch): keep the inbox order}" "${2:-Refs LEGION-7}" "${3:-fix/keep-the-order}"
  key_rule_on
  opened_at 2026-11-21T00:00:00Z
  pr_start
}
# main_change <path> <line>...: another pull request lands on main, writing <path> as those lines.
main_change() {
  local path=$1
  shift
  pr_git checkout -q -f main
  pr_write "$path" "$@"
  pr_commit_as - 2026-11-20T12:00:00Z "feat: another pull request's change"
  pr_git checkout -q -f pr
}
# merge_main <label> <message> [<path> <line>...]: merges main into the pull request's branch with
# that message after the cutoff, recorded as short[<label>]; with a path, the merge also writes
# that file as those lines, as a conflict resolved by hand does.
merge_main() {
  local label=$1 message=$2 sha
  shift 2
  if [ $# -gt 0 ]; then
    GIT_AUTHOR_DATE=$later_after GIT_COMMITTER_DATE=$later_after pr_git merge -q --no-ff --no-commit main
    pr_write "$@"
    GIT_AUTHOR_DATE=$later_after GIT_COMMITTER_DATE=$later_after pr_git commit -q -m "$message"
  else
    GIT_AUTHOR_DATE=$later_after GIT_COMMITTER_DATE=$later_after pr_git merge -q --no-ff -m "$message" main
  fi
  sha=$(pr_git rev-parse HEAD)
  short[$label]=${sha:0:12}
}
key_run() { PRIVATE_NAME_TERMS=$key_terms run_pr_text; }
key_refused="names an issue key of the deployment's own projects"

echo "case: the issue-key rule is inactive until a release carries its marker commit"
write_pr_text "fix(dispatch): keep the $planted_key order" "Refs LEGION-7" "fix: keep the order"
key_run
check "with no marker commit on main, a planted key in the title passes" "$(is "$status" 0)"
check "says the rule is inactive and why" \
  "$(contains "$out" '^check-pr-text: the issue-key rule is inactive: no commit on main adds')"
write_pr_text "fix(dispatch): keep the $planted_key order" "Refs LEGION-7" "fix: keep the order"
marker_on_main
release legion-v8.9.9 2026-11-19T00:00:00Z
key_run
check "with a marker commit and no release of a version that contains it, the key still passes" "$(is "$status" 0)"
check "says no release contains it" "$(contains "$out" 'no legion-v\* release contains the commit')"
check "asked for the three versions that contain it, a tag with no release yet being skipped" \
  "$(is "$(release_calls | paste -sd' ')" 'legion-v9.0.0 legion-v9.1.0 legion-v10.0.0')"

echo "case: the cutoff is the lowest legion-v version that contains the marker and has a release"
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
marker_on_main
release legion-v8.9.9 2026-11-19T00:00:00Z
release legion-v9.1.0 2026-11-20T10:30:00Z
release legion-v10.0.0 2026-11-20T12:00:00Z
key_run
check "active since legion-v9.1.0, the first version with a release" \
  "$(contains "$out" '^check-pr-text: the issue-key rule is active since legion-v9.1.0, published 2026-11-20T10:30:00Z$')"
check "asks for the releases in version order, and stops after the one past the first" \
  "$(is "$(release_calls | paste -sd' ')" 'legion-v9.0.0 legion-v9.1.0 legion-v10.0.0')"

echo "case: the API calls stay the same however many releases there are"
# Every pr-title run derives the cutoff, so its cost must not grow with each release. Sixty more
# legion-v versions, each with a release, leave the run's calls as they were.
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
key_rule_on
key_run
few_calls=$(wc -l < "$work/calls")
check "two release calls with three versions after the marker" \
  "$(is "$(release_calls | paste -sd' ')" 'legion-v9.0.0 legion-v9.1.0')"
check "and no call but PrText, which also lists the marker's history, and those releases" "$(is "$(other_calls)" '')"
for n in $(seq 0 59); do
  git_fixture "$pr_remote" tag "legion-v11.$n.0" main
  release "legion-v11.$n.0" "2026-11-2$((1 + n / 10))T00:00:00Z"
done
key_run
check "the same cutoff with sixty more versions" \
  "$(contains "$out" "^check-pr-text: the issue-key rule is active since legion-v9.0.0, published $cutoff_at\$")"
check "the same two release calls" "$(is "$(release_calls | paste -sd' ')" 'legion-v9.0.0 legion-v9.1.0')"
check "and as many calls in all" "$(is "$(wc -l < "$work/calls")" "$few_calls")"
for n in $(seq 0 59); do git_fixture "$pr_remote" tag -d "legion-v11.$n.0" > /dev/null; done

echo "case: a later version published before a lower one is refused, not trusted"
# The lowest version is the earliest release only while versions rise in publish order, which the
# release workflow keeps; the next version's release is the check that it did.
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
marker_on_main
release legion-v9.0.0 2026-11-20T00:00:00Z
release legion-v9.1.0 2026-11-19T12:00:00Z
key_run
check "exits 2" "$(is "$status" 2)"
check "says the versions are not in publish order" \
  "$(contains "$out" '^::error::UNKNOWN: legion-v9.1.0 was published at 2026-11-19T12:00:00Z, before legion-v9.0.0 .* not in publish order')"

echo "case: a release GitHub does not answer, or a history git cannot read, is UNKNOWN, never a pass"
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
marker_on_main
echo 'HTTP 500' > "$work/release.legion-v9.0.0"
key_run
check "a server error on a release exits 2" "$(is "$status" 2)"
check "names the release it could not read" \
  "$(contains "$out" '^::error::UNKNOWN: GitHub did not answer for the release of legion-v9.0.0 (gh: Server Error (HTTP 500))')"
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
key_rule_on
mv "$work/remote" "$work/remote.held"
key_run
mv "$work/remote.held" "$work/remote"
check "a history git cannot read exits 2" "$(is "$status" 2)"
check "says git could not read it" "$(contains "$out" "^::error::UNKNOWN: git could not read main's history")"
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
key_rule_on
git_fixture "$pr_remote" for-each-ref --format='create %(refname) %(objectname)' 'refs/tags/legion-v*' \
  > "$work/legion-tags.held"
awk '{ print "delete " $2 }' "$work/legion-tags.held" | git_fixture "$pr_remote" update-ref --stdin
key_run
git_fixture "$pr_remote" update-ref --stdin < "$work/legion-tags.held"
check "a remote that lists no legion-v tag exits 2, not inactive" "$(is "$status" 2)"
check "says the remote lists none" "$(contains "$out" '^::error::UNKNOWN: the remote lists no legion-v tag')"
check "and does not call the rule inactive" "$(is "$(contains "$out" 'issue-key rule is inactive')" false)"

echo "case: once a release carries the marker commit, a pull request opened before it is not read"
write_pr_text "fix(dispatch): keep the $planted_key order" "Refs LEGION-7" "fix: keep the order"
key_rule_on
opened_at 2026-11-19T12:00:00Z
key_run
check "a key in the title of a pull request opened before the cutoff passes" "$(is "$status" 0)"
check "names the release the rule is active since" \
  "$(contains "$out" "^check-pr-text: the issue-key rule is active since legion-v9.0.0, published $cutoff_at")"
check "says the pull request is not read" "$(contains "$out" 'before the issue-key rule.s cutoff')"

echo "case: a pull request opened after the cutoff is read in its title and body, not its branch"
# opened_after <title> <body> [branch]: new_text, with one clean commit after the cutoff.
opened_after() {
  new_text "$@"
  pr_write docs/notes.md "clean text" "" "Nothing private here."
  pr_commit_as new "$after_cutoff" "fix: keep the order"
  pr_push
}
opened_after "fix(dispatch): keep the $planted_key order" "Refs LEGION-7"
key_run
check "a key in the title fails" "$(is "$status" 1)"
check "names the title" "$(contains "$out" "title:1: $key_refused")"
check "prints no key" "$(is "$(contains "$out" "$planted_key")" false)"
opened_after "fix(dispatch): keep the inbox order" "Refs LEGION-123, with the word $key_project alone."
key_run
check "Legion's own key and the bare project word pass" "$(is "$status" 0)"
# A key is the upper-case form Dispatch prints; a lower-case string of the same shape, such as a
# job name, is not one. The same text with the key in upper case is refused.
lower_key="${key_project,,}-123-job"
opened_after "fix(dispatch): keep the inbox order" "Runs as the $lower_key job."
key_run
check "a lower-case job name of a key's shape passes" "$(is "$status" 0)"
opened_after "fix(dispatch): keep the inbox order" "Runs as the $planted_key job."
key_run
check "the same text with the key in upper case is refused" "$(is "$status" 1)"
opened_after "fix(dispatch): keep the inbox order" "$(printf 'Line one.\nTracked as %s.\n' "$planted_key")"
key_run
check "a key in the body fails" "$(is "$status" 1)"
check "names the body's line" "$(contains "$out" "body:2: $key_refused")"
# The daemon names an issue's branch after its key today; the change that names branches another
# way adds the branch name to this rule.
opened_after "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix/$planted_key-keep-order"
key_run
check "a key in the branch name is not read by this rule" "$(is "$status" 0)"

echo "case: a pull request opened after the cutoff is read in its comments and reviews"
opened_after
items 501 "Fine." 502 "Tracked as $planted_key." > "$work/comments.1"
items 601 "$(printf 'See %sx/spec.\nTracked as %s.\n' "$link" "$planted_key")" > "$work/reviews.1"
key_run
check "a key in a comment and one in a review fail" "$(is "$status" 1)"
check "names the comment" "$(contains "$out" "comment:502:1: $key_refused")"
check "names the review's key line" "$(contains "$out" "review:601:2: $key_refused")"
check "and not the review's link line" "$(is "$(contains "$out" 'review:601:1:')" false)"

echo "case: a Dispatch link in new text passes, and a key beside it or inside it is still refused"
new_text "fix(dispatch): keep the inbox order" \
  "$(printf 'See %sLEGION-7/ask/x for the decision.\nTracked as %s.\n' "$link" "$planted_key")"
pr_write docs/notes.md "See ${link}example/1." "" "Nothing private here."
pr_commit_as new "$after_cutoff" "fix: keep the order, as ${link}LEGION-7 says"
pr_push
items 701 "Answered at ${link}example/ask/1." > "$work/comments.1"
key_run
check "a body with a link and a key fails, on the key" "$(is "$status" 1)"
check "names the key's line" "$(contains "$out" "body:2: $key_refused")"
check "and not the link's line" "$(is "$(contains "$out" 'body:1:')" false)"
check "and not the commit's message, which holds only a link" "$(is "$(contains "$out" "commit:${short[new]}:1:")" false)"
check "and not the line it adds, which holds only a link" "$(is "$(contains "$out" 'docs/notes.md:1:')" false)"
check "and not the comment, which holds only a link" "$(is "$(contains "$out" 'comment:701')" false)"
check "and the run over the text, the first, reports one finding, the key" \
  "$(is "$(grep -m 1 -o '^check-private-names: [0-9]* finding(s)' <<< "$out" || true)" 'check-private-names: 1 finding(s)')"
check "and none over the added line, which holds only a link" \
  "$(contains "$out" "^check-private-names: no text names an issue key of the deployment's own projects")"
opened_after "fix(dispatch): keep the inbox order" "See ${link}LEGION-7/ask/x."
key_run
check "the same link with no key beside it passes" "$(is "$status" 0)"
opened_after "fix(dispatch): keep the inbox order" "See ${link}$planted_key/ask/x."
key_run
check "a link that holds a key fails" "$(is "$status" 1)"
check "names its line as a key" "$(contains "$out" "body:1: $key_refused")"
check "prints no key" "$(is "$(contains "$out" "$planted_key")" false)"

echo "case: a commit is read after the cutoff and not before it"
new_text
pr_write docs/notes.md "line one" "old $planted_key line" "# Notes" "" "Nothing private here."
pr_commit_as old "$before_cutoff" "fix: as $planted_key said"
pr_write docs/notes.md "line one" "old $planted_key line" "# Notes" "clean" "new $planted_key line" "" \
  "Nothing private here."
pr_commit_as new "$after_cutoff" "fix: as $planted_key said"
pr_push
key_run
check "fails on the new commit" "$(is "$status" 1)"
check "names the new commit's message" "$(contains "$out" "commit:${short[new]}:1: $key_refused")"
check "names the line the new commit adds, at its line in the file" \
  "$(contains "$out" "commit:${short[new]}:docs/notes.md:5: $key_refused")"
check "reads nothing of the commit dated before the cutoff" "$(is "$(contains "$out" "commit:${short[old]}")" false)"
check "and asks GitHub for no commit's files" "$(is "$(other_calls)" '')"

echo "case: a commit's date is compared in UTC, whatever offset its committer's clock wrote"
# git keeps the committer's own offset, where the cutoff is in UTC; the script has git give the
# date in UTC. The first commit was made 4 hours after the cutoff on a clock 8 hours behind UTC, so
# its date as written sorts before the cutoff's; the second 2 hours before the cutoff on a clock
# 8 hours ahead, so its date as written sorts after.
new_text
pr_write docs/notes.md "# Notes" "" "Nothing private here." "new $planted_key line"
pr_commit_as west 2026-11-19T20:00:00-08:00 "fix: as $planted_key said"
pr_commit_as east 2026-11-20T06:00:00+08:00 "fix: as $planted_key said"
pr_push
key_run
check "the commits keep their clocks' offsets, as written" \
  "$(is "$(git_fixture "$pr_remote" log -2 --format=%cI refs/pull/7/head | paste -sd' ')" '2026-11-20T06:00:00+08:00 2026-11-19T20:00:00-08:00')"
check "fails on the commit made after the cutoff on a clock behind UTC" "$(is "$status" 1)"
check "names its message" "$(contains "$out" "commit:${short[west]}:1: $key_refused")"
check "names the line it adds" "$(contains "$out" "commit:${short[west]}:docs/notes.md:4: $key_refused")"
check "reads nothing of the commit made before the cutoff on a clock ahead of UTC" \
  "$(is "$(contains "$out" "commit:${short[east]}")" false)"
check "and asks GitHub for no commit's files" "$(is "$(other_calls)" '')"

echo "case: the marker commit is found past the first page of its history"
# The marker commit is the oldest that touches the marker, the last listed; here 100 later commits
# touch it too, so it is on the second page.
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
key_rule_on
marker_after 100
key_run
check "the rule is active since the release that holds it" \
  "$(contains "$out" "^check-pr-text: the issue-key rule is active since legion-v9.0.0, published $cutoff_at\$")"
check "reads the history's second page by its cursor" \
  "$(contains "$(< "$work/calls")" '^graphql PrText .*"history":true.*"historyAfter":"1"')"
echo 1 > "$work/cut.history"
key_run
check "a history GitHub lists short of its total exits 1" "$(is "$status" 1)"
check "names the list and both counts" \
  "$(contains "$out" "^::error::GitHub's GraphQL API reports 101 commits on main that touch .github/issue-key-cutoff but listed 100")"

echo "case: a history GitHub's GraphQL API counts other than it lists is read again, then refused"
opened_after
echo 1 > "$work/miscount.history"
key_run
check "a history counted one short at its first read passes at its second" "$(is "$status" 0)"
check "says the history is read again, naming both counts" \
  "$(contains "$out" "^check-pr-text: GitHub's GraphQL API reports 0 commits on main that touch .github/issue-key-cutoff but listed 1, so they are read again in 0 s\$")"
check "the rule is active since the release that holds the marker, as with no miscount" \
  "$(contains "$out" "^check-pr-text: the issue-key rule is active since legion-v9.0.0, published $cutoff_at\$")"
echo 3 > "$work/miscount.history"
key_run
check "a history counted one short at all three reads exits 1" "$(is "$status" 1)"
check "the refusal names the history and both counts" \
  "$(contains "$out" "^::error::GitHub's GraphQL API reports 0 commits on main that touch .github/issue-key-cutoff but listed 1, so not every one can be checked")"
check "after three reads of the history" "$(is "$(grep -c '^graphql PrText .*"history":true' "$work/calls")" 3)"
marker_after 100
echo 2 > "$work/miscount.history"
key_run
history_reads=$(grep '^graphql PrText .*"history":true' "$work/calls" || true)
check "a two-page history counted short at its first read passes at its second" "$(is "$status" 0)"
check "in four calls that ask for the history, two a read" "$(is "$(wc -l <<< "$history_reads")" 4)"
check "its second read asks for the history from the first page again" \
  "$(is "$(contains "$(sed -n 3p <<< "$history_reads")" '"historyAfter"')" false)"
check "and then for the second page by its cursor" \
  "$(contains "$(sed -n 4p <<< "$history_reads")" '"historyAfter":"1"')"
marker_after 200
echo 1 > "$work/cut.history"
echo 1 > "$work/miscount.history"
key_run
check "a three-page history counted short at its first read and listed short at all three exits 1" \
  "$(is "$status" 1)"
check "says the history's first read's counts" \
  "$(contains "$out" "^check-pr-text: GitHub's GraphQL API reports 200 commits on main that touch .github/issue-key-cutoff but listed 100, so they are read again in 0 s\$")"
check "the refusal names the history and the last read's counts, which differ from the first read's" \
  "$(contains "$out" "^::error::GitHub's GraphQL API reports 201 commits on main that touch .github/issue-key-cutoff but listed 100, so not every one can be checked")"
check "and no refusal names the first read's" \
  "$(is "$(contains "$out" '^::error::.*[^0-9]200[^0-9]')" false)"

echo "case: a path a new commit adds is new text, and a path it only changes is not"
new_text
pr_write "docs/notes-$planted_key.md" "clean text"
pr_commit_as new "$after_cutoff" "fix: keep the order"
pr_push
key_run
check "an added file whose path holds a key fails" "$(is "$status" 1)"
check "names the path, masked" \
  "$(contains "$out" "^::error::commit:${short[new]}:docs/<name>: $key_refused .* in its path\$")"
check "prints no key" "$(is "$(contains "$out" "$planted_key")" false)"
new_text
pr_write "docs/notes-$planted_key.md" "line one"
pr_commit_as - "$before_cutoff" "docs: the notes"
pr_write "docs/notes-$planted_key.md" "line one" "clean text"
pr_commit_as new "$after_cutoff" "fix: keep the order"
pr_push
key_run
check "a clean line added to a file whose old path holds a key passes" "$(is "$status" 0)"

echo "case: the lines a commit adds are read from git, at their line in the file"
# big_head <content>: the pull request's one new commit, which adds docs/big.md holding <content>.
big_head() {
  new_text
  pr_write docs/big.md "$1"
  pr_commit_as big "$after_cutoff" "fix: keep the order"
  pr_push
}
big_head "$(printf 'line one\nline two, as %s said' "$planted_key")"
key_run
check "a key in a file the commit adds fails" "$(is "$status" 1)"
check "names the line git read, at its line in the file" \
  "$(contains "$out" "commit:${short[big]}:docs/big.md:2: $key_refused")"
check "prints no key" "$(is "$(contains "$out" "$planted_key")" false)"
big_head "$(printf 'line one\nline two')"
key_run
check "the same file, clean, passes" "$(is "$status" 0)"
check "and nothing is UNKNOWN" "$(is "$(contains "$out" 'UNKNOWN')" false)"

echo "case: a commit's diff git cannot read whole is UNKNOWN, never passed"
big_head "$(printf 'line one\nline two, as %s said' "$planted_key")"
failing_git "$work/diff-fails" diff --no-ext-diff
PATH="$work/diff-fails:$PATH" key_run
check "a diff git fails to read exits 2" "$(is "$status" 2)"
check "says UNKNOWN and names the commit" \
  "$(contains "$out" "UNKNOWN: git could not read commit ${short[big]} (fatal: the case refuses this read)")"
fail_dir="$work/failing-cat"
mkdir -p "$fail_dir"
# The script's own "$@" and $a are for the fake cat to expand, not this harness.
# shellcheck disable=SC2016
printf '#!/usr/bin/env bash\nfor a in "$@"; do case $a in */sections/*) echo "cat: refused $a" >&2; exit 1 ;; esac; done\nexec %q "$@"\n' \
  "$(command -v cat)" > "$fail_dir/cat"
chmod +x "$fail_dir/cat"
big_head "$(printf 'line one\nline two, as %s said' "$planted_key")"
PATH="$fail_dir:$PATH" key_run
check "a section git's diff cannot copy into its entry's patch: exits 2" "$(is "$status" 2)"
check "says UNKNOWN and names the section it could not copy" \
  "$(contains "$out" "UNKNOWN: git could not read commit ${short[big]} (section 1 of git's diff could not be copied into entry 1's patch)")"
split_dir="$work/failing-awk"
mkdir -p "$split_dir"
# The script's own "$@" and $a are for the fake awk to expand, not this harness.
# shellcheck disable=SC2016
printf '#!/usr/bin/env bash\nfor a in "$@"; do case $a in dir=*/sections) echo "awk: refused $a" >&2; exit 1 ;; esac; done\nexec %q "$@"\n' \
  "$(command -v awk)" > "$split_dir/awk"
chmod +x "$split_dir/awk"
big_head "$(printf 'line one\nline two, as %s said' "$planted_key")"
PATH="$split_dir:$PATH" key_run
check "a split of git's diff that fails: exits 2" "$(is "$status" 2)"
check "says UNKNOWN and names the failed split" \
  "$(contains "$out" "UNKNOWN: git could not read commit ${short[big]} (git's diff could not be split into its file sections)")"

echo "case: a file that becomes a directory, a late NUL and a typechange, each read from git"
# A file that becomes a directory: git's diff of that commit lists the rename of the file and the
# file added under the directory of its old name, and each gets its own patch, so the key the
# commit moves into the new file is carried once, not counted twice. The file is written before
# the cutoff, so only the commit that moves it is new.
new_text
pr_write docs/old "neutral line 1" "neutral line 2" "neutral line 3" "neutral line 4" "neutral line 5" \
  "neutral line 6" "neutral line 7" "neutral line 8" "neutral line 9" "neutral line 10" \
  "Tracked as $planted_key."
pr_commit_as - "$before_cutoff" "docs: a file"
pr_git rm -q docs/old
pr_write docs/moved "neutral line 1" "neutral line 2" "neutral line 3" "neutral line 4" "neutral line 5" \
  "neutral line 6" "neutral line 7" "neutral line 8" "neutral line 9" "neutral line 10"
pr_write docs/old/notes.md "Tracked as $planted_key."
pr_commit_as moved "$after_cutoff" "docs: the file becomes a directory"
pr_push
key_run
check "a key moved from a file into the directory that replaces it passes" "$(is "$status" 0)"
check "and nothing is UNKNOWN" "$(is "$(contains "$out" 'UNKNOWN')" false)"
# A file whose first NUL byte comes past byte 8000, which git reads as text: the key on the line
# after the NUL is read, and not skipped as binary.
new_text
{
  for n in $(seq 1 200); do printf 'filler line %03d of neutral text, long enough\n' "$n"; done
  printf 'a line with a NUL \000 byte\n'
  printf 'Tracked as %s.\n' "$planted_key"
} > "$pr_src/docs/nul.md"
pr_git add docs/nul.md
pr_commit_as nul "$after_cutoff" "docs: a file with a late NUL"
pr_push
key_run
check "a key after a NUL past byte 8000 fails" "$(is "$status" 1)"
check "names its line" "$(contains "$out" "commit:${short[nul]}:docs/nul.md:202: $key_refused")"
# typechange_head <big.md content> [link path] [link target]: a commit that adds docs/big.md and
# turns <link path> (docs/link.md by default), a file written before the cutoff, into a symlink to
# <link target> (notes.md by default): git's diff gives that typechange two sections and its name
# list one entry.
typechange_head() {
  local link=${2:-docs/link.md}
  new_text
  pr_write "$link" "a plain file"
  pr_commit_as - "$before_cutoff" "docs: a plain file"
  rm "$pr_src/$link"
  ln -s "${3:-notes.md}" "$pr_src/$link"
  printf '%s\n' "$1" > "$pr_src/docs/big.md"
  pr_git add "$link" docs/big.md
  pr_commit_as link "$after_cutoff" "docs: a link and a big file"
  pr_push
}
typechange_head "$(printf 'line one\nline two')"
key_run
check "a commit that also turns a file into a symlink passes clean" "$(is "$status" 0)"
check "and nothing is UNKNOWN" "$(is "$(contains "$out" 'UNKNOWN')" false)"
typechange_head "$(printf 'line one\nline two, as %s said' "$planted_key")"
key_run
check "the same commit with a key in the big file fails" "$(is "$status" 1)"
check "names that line" "$(contains "$out" "commit:${short[link]}:docs/big.md:2: $key_refused")"
# A path the typechange keeps is no new text: each section of its patch starts afresh, so the
# second section's `+++ b/<path>` header is no added line, though that path holds a key.
typechange_head "$(printf 'line one\nline two')" "docs/$planted_key-link.md"
key_run
check "a file whose path holds a key, turned into a symlink, passes: the path is no new text" "$(is "$status" 0)"
typechange_head "$(printf 'line one\nline two')" docs/link.md "$planted_key.md"
key_run
check "a symlink whose target holds a key, from a file, fails: its new side is read" "$(is "$status" 1)"
check "names the link's one line" "$(contains "$out" "commit:${short[link]}:docs/link.md:1: $key_refused")"

echo "case: a key the same diff also removes is carried over, not new"
# carry_commit <path> <old line> <new line>...: <path> written before the cutoff as "line one" and
# <old line>, then rewritten by the pull request's one new commit as "line one" and the new lines.
carry_commit() {
  local path=$1 old=$2
  shift 2
  new_text
  pr_write "$path" "line one" "$old"
  pr_commit_as - "$before_cutoff" "docs: the note"
  pr_write "$path" "line one" "$@"
  pr_commit_as new "$after_cutoff" "fix: keep the order"
  pr_push
}
carry_commit docs/notes.md "Tracked as $planted_key, see ${link}example/1." \
  "Now tracked as $planted_key, see ${link}example/1."
key_run
check "a line re-worded around the key it held, beside a link, passes" "$(is "$status" 0)"
carry_commit docs/notes.md "Tracked as $planted_key." "Now tracked as $planted_key." "And again as $planted_key."
key_run
check "a second copy of the key, which no removed line carries, fails" "$(is "$status" 1)"
check "names the second copy's line" "$(contains "$out" "commit:${short[new]}:docs/notes.md:3: $key_refused")"
check "and not the carried one's" "$(is "$(contains "$out" "commit:${short[new]}:docs/notes.md:2:")" false)"
carry_commit docs/notes.md "See ${link}example/1." "See ${link}example/2."
key_run
check "a link to another place passes: a link is no private name" "$(is "$status" 0)"
carry_commit docs/notes.md "See $link$planted_key/ask/1." "See $link$planted_key/comment/2."
key_run
check "a key a re-pointed link keeps is carried by the key alone: passes" "$(is "$status" 0)"
carry_commit docs/notes.md "See ${link}example/1." "See $link$planted_key/ask/1."
key_run
check "a key a link gains, which no removed line carries, fails" "$(is "$status" 1)"
check "names its line as a key" "$(contains "$out" "commit:${short[new]}:docs/notes.md:2: $key_refused")"
# The removed file holds ten more lines, so git reads a removal and an addition, not a rename.
new_text
pr_write docs/old.md "Tracked as $planted_key." "neutral line 1" "neutral line 2" "neutral line 3" \
  "neutral line 4" "neutral line 5" "neutral line 6" "neutral line 7" "neutral line 8" "neutral line 9" \
  "neutral line 10"
pr_commit_as - "$before_cutoff" "docs: the old notes"
pr_git rm -q docs/old.md
pr_write docs/new.md "Tracked as $planted_key."
pr_commit_as new "$after_cutoff" "fix: keep the order"
pr_push
key_run
check "a key a commit moves from a removed file into an added one passes" "$(is "$status" 0)"
# rename_commit <old path> <new path>: <old path>, ten lines, written before the cutoff unless main
# holds it, then moved to <new path> with one clean line added by the pull request's one new commit.
rename_commit() {
  new_text
  if [ ! -e "$pr_src/$1" ]; then
    pr_write "$1" "neutral line 1" "neutral line 2" "neutral line 3" "neutral line 4" "neutral line 5" \
      "neutral line 6" "neutral line 7" "neutral line 8" "neutral line 9" "neutral line 10"
    pr_commit_as - "$before_cutoff" "docs: the notes"
  fi
  mkdir -p "$(dirname "$pr_src/$2")"
  pr_git mv "$1" "$2"
  printf 'clean text\n' >> "$pr_src/$2"
  pr_git add "$2"
  pr_commit_as new "$after_cutoff" "fix: keep the order"
  pr_push
}
rename_commit "docs/old/$planted_key-notes.md" "docs/$planted_key-notes.md"
key_run
check "a renamed file whose new path keeps its old path's key passes" "$(is "$status" 0)"
rename_commit docs/notes.md "docs/$planted_key-notes.md"
key_run
check "a renamed file whose new path adds a key fails" "$(is "$status" 1)"
check "names the path, masked" "$(contains "$out" "^::error::commit:${short[new]}:docs/<name>: $key_refused .* in its path\$")"
carry_commit docs/notes.md "$(printf 'Filed as \xc3\xa9%s.' "$planted_key")" "Filed as $planted_key."
key_run
check "a removed word beside a non-ASCII letter, which is no key, carries no key: fails" "$(is "$status" 1)"
check "names the added key's line" "$(contains "$out" "commit:${short[new]}:docs/notes.md:2: $key_refused")"
carry_commit docs/notes.md "Filed as fix_$planted_key." "Filed as $planted_key."
key_run
check "a removed key beside a \"_\", which is a key, carries it: passes" "$(is "$status" 0)"
for mark in . ',' ';' :; do
  carry_commit docs/notes.md "Tracked at $link$planted_key today." \
    "Recorded at $link$planted_key$mark which the operator answered"
  key_run
  check "a key in a link the line already held, now followed by '$mark', is carried: passes" "$(is "$status" 0)"
  carry_commit docs/notes.md "Tracked as $planted_key today." "Now $planted_key$mark as before"
  key_run
  check "a key the line already held, now followed by '$mark', is carried: passes" "$(is "$status" 0)"
done

echo "case: a key one commit removes and a later one puts back is carried across the commits"
# two_base: docs/a.md, written before the cutoff, holds the key on its second line.
two_base() {
  new_text
  pr_write docs/a.md "line one" "Tracked as $planted_key."
  pr_commit_as - "$before_cutoff" "docs: the note"
}
two_base
pr_write docs/a.md "line one"
pr_commit_as first "$after_cutoff" "refactor: take the note out"
pr_write docs/b.md "Tracked as $planted_key."
pr_commit_as second "$later_after" "refactor: put the note back"
pr_push
key_run
check "removed by the first commit, put back by the second: passes" "$(is "$status" 0)"
two_base
pr_write docs/b.md "Tracked as $planted_key."
pr_commit_as first "$after_cutoff" "refactor: put the note in"
pr_write docs/a.md "line one"
pr_commit_as second "$later_after" "refactor: take the old one out"
pr_push
key_run
check "put in by the first commit, its old copy removed by the second: passes" "$(is "$status" 0)"
two_base
pr_write docs/a.md "line one"
pr_commit_as first "$after_cutoff" "refactor: take the note out"
pr_write docs/b.md "Tracked as $planted_key." "Tracked as $planted_key."
pr_commit_as second "$later_after" "refactor: put it back twice"
pr_push
key_run
check "put back twice, one removal carries one copy: fails" "$(is "$status" 1)"
check "names the second copy's line" "$(contains "$out" "commit:${short[second]}:docs/b.md:2: $key_refused")"
check "and not the carried one's" "$(is "$(contains "$out" "commit:${short[second]}:docs/b.md:1:")" false)"

echo "case: a merge commit's own diff is not read, and the pull request's net diff is, once"
# A forward merge's diff against its first parent is everything the base branch changed since the
# branch left it: other pull requests' text, and often large files. The net diff is the lines the
# pull request adds to its base, a line typed while resolving a conflict among them. The three
# controls a review asked for: the branch's clean commit alone; plus a merge whose own diff adds
# another pull request's key; plus a merge whose own diff holds a large file.
# branch_commit: the pull request's clean commit after the cutoff, adding docs/notes.md's line 2.
branch_commit() {
  pr_write docs/notes.md "# Notes" "clean text" "" "Nothing private here."
  pr_commit_as new "$after_cutoff" "fix: keep the order"
}
# merge_branch [message] [main's path] [main's line]...: new_text and branch_commit, then main
# moved on by another pull request's change (docs/other-pr.md by default) and merged forward with
# that message (Merge main forward by default); GitHub's totals count the net diff's one line.
merge_branch() {
  local message=${1:-Merge main forward}
  new_text
  branch_commit
  if [ $# -gt 1 ]; then main_change "${@:2}"; else main_change docs/other-pr.md "other text"; fi
  merge_main merge "$message"
  pr_push
  totals 1 1
}
new_text
branch_commit
pr_push
key_run
check "control 1, the branch's own clean commit alone, exits 0" "$(is "$status" 0)"
merge_branch "Merge main forward" docs/other-pr.md "other $planted_key line"
key_run
check "control 2, a merge whose own diff adds another pull request's key, exits 0" "$(is "$status" 0)"
check "names nothing of the merge's own diff" "$(is "$(contains "$out" 'other-pr')" false)"
check "and asks GitHub for no commit's files and no pull request's files" "$(is "$(other_calls)" '')"
mapfile -t big_lines < <(seq 1 5000)
merge_branch "Merge main forward" docs/big.md "${big_lines[@]}"
key_run
check "control 3, a merge whose own diff holds a large file, exits 0" "$(is "$status" 0)"
check "and says nothing UNKNOWN" "$(is "$(contains "$out" 'UNKNOWN')" false)"
new_text
branch_commit
main_change docs/other-pr.md "other text"
merge_main merge "Merge main forward" docs/notes.md "# Notes" "clean text" "resolved as $planted_key said" "" \
  "Nothing private here."
pr_push
totals 1 2
key_run
check "a key typed while resolving a conflict, in the net diff, fails" "$(is "$status" 1)"
check "names the net diff's file and line" "$(contains "$out" "files:docs/notes.md:3: $key_refused")"
check "prints no key" "$(is "$(contains "$out" "$planted_key")" false)"
merge_branch "Merge main forward, as $planted_key asked"
key_run
check "a merge's message is still read" "$(is "$status" 1)"
check "names the merge's message" "$(contains "$out" "commit:${short[merge]}:1: $key_refused")"
# A forward merge's message names the pull request's branch, and an issue branch is named after its
# key: the branch is not read through the message. A key the message names some other way still is.
# forward_merge <message> [head branch]: a pull request from that branch (legion/<key> by default)
# whose second commit is a merge with that message.
forward_merge() {
  new_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "${2:-legion/$planted_key}"
  branch_commit
  main_change docs/other-pr.md "other text"
  merge_main merge "$1"
  pr_push
  totals 1 1
}
forward_merge "Merge main into legion/$planted_key"
key_run
check "the worker skill's 'Merge main into <branch>': passes" "$(is "$status" 0)"
forward_merge "Merge branch 'main' into legion/$planted_key"
key_run
check "GitHub's update-branch message: passes" "$(is "$status" 0)"
forward_merge "Merge remote-tracking branch 'origin/main' into legion/$planted_key"
key_run
check "git's message for a merge of origin/main: passes" "$(is "$status" 0)"
forward_merge "Merge main into legion/$planted_key, as $key_project-""77 asked"
key_run
check "the same message naming another key: fails" "$(is "$status" 1)"
check "names the merge's message" "$(contains "$out" "commit:${short[merge]}:1: $key_refused")"
# A stacked pull request's base is another issue branch, which its forward merge names too.
forward_merge "Merge legion/$key_project-""77 into legion/$planted_key"
git_fixture "$pr_remote" branch -f "legion/$key_project-""77" main
jq --arg base "legion/$key_project-""77" '.base.ref = $base' "$work/pull" > "$work/pull.next"
mv "$work/pull.next" "$work/pull"
key_run
check "a stacked pull request's merge of its base issue branch: passes" "$(is "$status" 0)"
forward_merge "Merge branch legion/$planted_key into legion/$key_project-""12" "legion/$key_project-""12"
key_run
check "head legion/<key>-12, a message naming the branch legion/<key>-123: fails" "$(is "$status" 1)"
check "names the merge's message" "$(contains "$out" "commit:${short[merge]}:1: $key_refused")"
forward_merge "Merge main into legion/$key_project-""12" "legion/$key_project-""12"
key_run
check "the same head's own forward merge still passes" "$(is "$status" 0)"
new_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "$planted_key"
pr_write docs/notes.md "# Notes" "clean text" "" "Nothing private here."
pr_commit_as new "$after_cutoff" "fix: close the order, as $planted_key asked"
pr_push
key_run
check "head named exactly the key, a commit (no merge) naming it: fails" "$(is "$status" 1)"
check "names that commit's message" "$(contains "$out" "commit:${short[new]}:1: $key_refused")"

echo "case: a net diff git cannot read, or one GitHub counts otherwise at the same head, is UNKNOWN"
merge_branch
failing_git "$work/merge-base-fails" merge-base
PATH="$work/merge-base-fails:$PATH" key_run
check "a net diff whose fork point git cannot find exits 2" "$(is "$status" 2)"
check "says UNKNOWN for the net diff" \
  "$(contains "$out" "UNKNOWN: git could not read #7's net diff (fatal: the case refuses this read)")"
merge_branch
jq '.changed_files = 3001' "$work/pull" > "$work/pull.next" && mv "$work/pull.next" "$work/pull"
key_run
check "a net diff git lists other than GitHub's totals at the same head exits 2" "$(is "$status" 2)"
check "says UNKNOWN, naming the counts" \
  "$(contains "$out" "UNKNOWN: git's net diff of #7 holds 1 files, 1 added and 0 removed lines, and GitHub counts 3001 files, 1 added and 0 removed at the same head")"
# Each total is compared on its own: an added line GitHub counts as a removed one leaves the sum
# the same, and is refused all the same.
merge_branch
totals 1 0 1
key_run
check "GitHub's additions and deletions swapped at the same head, their sum the same, exits 2" "$(is "$status" 2)"
check "says UNKNOWN, naming each count" \
  "$(contains "$out" "UNKNOWN: git's net diff of #7 holds 1 files, 1 added and 0 removed lines, and GitHub counts 1 files, 0 added and 1 removed at the same head")"
merge_branch
jq '.changed_files = 3001 | .head.sha = "ffffffffffffffffffffffffffffffffffffffff"' "$work/pull" > "$work/pull.next"
mv "$work/pull.next" "$work/pull"
key_run
check "the same totals, once a push has moved GitHub's head past the event's, are not compared: passes" \
  "$(is "$status" 0)"
check "says why" \
  "$(contains "$out" "^check-pr-text: #7's head is now ffffffffffffffffffffffffffffffffffffffff, not the event's [0-9a-f]\{40\}, so GitHub's totals count another diff")"

echo "case: a diff past the 3000 files GitHub's API lists is read whole from git"
# GitHub's REST routes list no more than 3000 files of a commit or of a pull request; git lists
# every one. The pull request's one new commit adds 3001 files, the last holding a key, and a
# forward merge has the net diff read too. GitHub counts all 3001 in its totals.
new_text
mkdir -p "$pr_src/docs/many"
for n in $(seq -w 1 3000); do printf 'neutral line %s\n' "$n" > "$pr_src/docs/many/f$n.md"; done
printf 'Tracked as %s.\n' "$planted_key" > "$pr_src/docs/many/f3001.md"
pr_git add docs/many
pr_commit_as many "$after_cutoff" "docs: three thousand and one files"
main_change docs/other-pr.md "other text"
merge_main merge "Merge main forward"
pr_push
totals 3001 3001
key_run
check "a key in the 3001st file fails" "$(is "$status" 1)"
check "names its line in the commit" "$(contains "$out" "commit:${short[many]}:docs/many/f3001.md:1: $key_refused")"
check "and in the net diff" "$(contains "$out" "files:docs/many/f3001.md:1: $key_refused")"
check "says git lists the commit's 3001 files, past the 3000 GitHub's API lists" \
  "$(contains "$out" "^check-pr-text: git lists 3001 files in commit ${short[many]}, past the 3000 that GitHub.s API lists of a diff; every one is read\$")"
check "and the net diff's" \
  "$(contains "$out" "^check-pr-text: git lists 3001 files in #7.s net diff, past the 3000 that GitHub.s API lists of a diff; every one is read\$")"
check "and nothing is UNKNOWN" "$(is "$(contains "$out" 'UNKNOWN')" false)"
check "in no API call but PrText and the releases" "$(is "$(other_calls)" '')"

echo "case: a commit dated before the cutoff is read after all when the pull request holds a forward merge"
new_text
pr_write docs/notes.md "# Notes" "old $planted_key line" "" "Nothing private here."
pr_commit_as old "$before_cutoff" "fix: keep the order"
pr_push
key_run
check "D1, the old commit alone, is not read: exits 0" "$(is "$status" 0)"
new_text
pr_write docs/notes.md "# Notes" "old $planted_key line" "" "Nothing private here."
pr_commit_as old "$before_cutoff" "fix: keep the order"
main_change docs/other-pr.md "other text"
merge_main merge "Merge main forward"
pr_push
totals 1 1
key_run
check "D2, the same branch with a clean forward merge, is read through its net diff: exits 1" "$(is "$status" 1)"
check "names the net diff's line" "$(contains "$out" "files:docs/notes.md:2: $key_refused")"

echo "case: the tree outside a pull request's new text is not held to the issue-key rule"
root=$(fixture key-tree)
printf 'From before the rule: %s.\n' "$planted_key" > "$root/docs/notes.md"
run_check_as pull_request "$key_terms" "$root"
check "a key in a tree file passes the repository scan" "$(is "$status" 0)"
check "and its count line says the key is read but not checked" \
  "$(contains "$out" '^check-private-names: PRIVATE_NAME_TERMS: 3 terms read; 1 issue key not checked: rule 6 runs only with PRIVATE_NAME_RULES=keys$')"
check "and does not count the key beside the terms it checks" "$(is "$(contains "$out" 'and 1 issue key read')" false)"
set +e
out=$(cd "$root" && PRIVATE_NAME_TERMS=$key_terms GITHUB_EVENT_NAME=pull_request PRIVATE_NAME_RULES=keys \
  .github/scripts/check-private-names.sh docs 2>&1)
status=$?
set -e
check "the same file fails a keys run" "$(is "$status" 1)"
check "names its line" "$(contains "$out" "docs/notes.md:1: $key_refused")"
check "and the keys run counts the key it checks" \
  "$(contains "$out" '^check-private-names: PRIVATE_NAME_TERMS: 3 terms and 1 issue key read$')"

keys_run_in() {
  local root=$1 list=$2
  shift 2
  set +e
  out=$(cd "$root" && PRIVATE_NAME_TERMS=$list GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_RULES=keys \
    .github/scripts/check-private-names.sh "$@" 2>&1)
  status=$?
  set -e
}

echo "case: a keys run passes a file that holds only a Dispatch link"
root=$(fixture key-link)
printf 'Decided at %sexample/ask/1.\n' "$link" > "$root/docs/notes.md"
keys_run_in "$root" "$key_terms" docs
check "exits 0" "$(is "$status" 0)"
check "says no text names a key" \
  "$(contains "$out" "^check-private-names: no text names an issue key of the deployment's own projects (1 keys;")"
printf 'Tracked as %s.\n' "$planted_key" >> "$root/docs/notes.md"
keys_run_in "$root" "$key_terms" docs
check "the same file with a key on its next line exits 1" "$(is "$status" 1)"
check "names the key's line alone" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "names line 2" "$(contains "$out" "docs/notes.md:2: $key_refused")"

echo "case: a key beside a \"_\" is a key, in a line and in a path"
# GNU grep's \b counts "_" as a word character, so a key glued to a "_" passed a \b pattern.
root=$(fixture key-underscore)
printf 'Moved under fix_%s now.\n' "$planted_key" > "$root/docs/notes.md"
mkdir -p "$root/docs/plans"
printf 'clean text\n' > "$root/docs/plans/${planted_key}_plan.md"
keys_run_in "$root" "$key_terms" docs
check "exits 1" "$(is "$status" 1)"
check "names the line where the key follows a \"_\"" "$(contains "$out" "docs/notes.md:1: $key_refused")"
check "names the path where the key comes before a \"_\", masked" \
  "$(contains "$out" "^::error::docs/plans/<name>: $key_refused .* in its path\$")"
check "prints no key" "$(is "$(contains "$out" "$planted_key")" false)"
root=$(fixture key-underscore-lower)
printf 'Runs as fix_%s now.\n' "${planted_key,,}" > "$root/docs/notes.md"
keys_run_in "$root" "$key_terms" docs
check "the same line in lower case still passes" "$(is "$status" 0)"

echo "case: a keys run under a list with terms and no key: line fails, rather than checking no project"
root=$(fixture key-no-key-line)
printf 'Tracked as %s.\n' "$planted_key" > "$root/docs/notes.md"
keys_run_in "$root" "$planted_terms" docs
check "exits 2" "$(is "$status" 2)"
check "says the list holds no key: line" \
  "$(contains "$out" '^::error::check-private-names: PRIVATE_NAME_TERMS holds no key: line')"
keys_run_in "$root" "$(printf '%s\n' "$planted_terms" key:LEGION)" docs
check "a key: line for Legion's own project alone counts as none: exits 2" "$(is "$status" 2)"
keys_run_in "$root" "$key_terms" docs
check "the same run with the project's key: line finds the key: exits 1" "$(is "$status" 1)"
run_check_as merge_group "$planted_terms" "$root"
check "a names run of the tree, which reads no key, still passes with no key: line" "$(is "$status" 0)"
# A fork's pull request runs with no list at all, which its event allows: a keys run then reads no
# project, and says that it checked nothing rather than that no text names a key.
PRIVATE_NAME_RULES=keys run_check_as pull_request '' "$root" docs
check "a keys run under no list on a pull_request event exits 0" "$(is "$status" 0)"
check "warns that no issue key was checked" \
  "$(contains "$out" '^::warning::check-private-names: PRIVATE_NAME_TERMS is unset or empty, so no issue key')"
check "and its last line says it checked none" \
  "$(contains "${out##*$'\n'}" '^check-private-names: no issue key was checked: PRIVATE_NAME_TERMS is unset or empty')"
check "and never that no text names a key" "$(is "$(contains "$out" 'no text names an issue key')" false)"
PRIVATE_NAME_RULES=keys run_check_as pull_request "key:$key_project" "$root" docs
check "a keys run under a list of key: lines alone finds the key: exits 1" "$(is "$status" 1)"
check "and warns of nothing" "$(is "$(contains "$out" '^::warning::')" false)"

echo "case: no issue key's project reaches a command's arguments"
root=$(fixture key-argv)
printf 'Tracked as %s.\n' "$planted_key" > "$root/docs/notes.md"
mkdir -p "$root/docs/$planted_key"
printf 'clean\n' > "$root/docs/$planted_key/notes.md"
argv_dir="$work/key-argv-grep"
argv_log="$work/key-argv-grep.log"
mkdir -p "$argv_dir"
: > "$argv_log"
argv_grep "$argv_dir/grep" "$argv_log"
PATH="$argv_dir:$PATH" keys_run_in "$root" "$key_terms" docs
check "the keys run still finds the key: fails" "$(is "$status" 1)"
check "the path's report is masked" "$(contains "$out" "docs/<name>/notes.md: $key_refused")"
check "the run's search grep, its pattern from a file, reached the fake grep" \
  "$(contains "$(< "$argv_log")" '^<search grep -f>$')"
check "no grep was handed the project's key in its arguments" "$(is "$(contains "$(< "$argv_log")" "$key_project")" false)"

finish_self_log
summary "check-private-names.sh's issue-key rule"
