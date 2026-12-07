#!/usr/bin/env bash
# Tests for `priority-conflicts.sh`: the check `.github/workflows/ci.yaml#priority-conflicts` job
# runs on every pull request and merge group, which fails a change that would land a conflict
# with an approved or queued pull request labelled priority.
#
# Each case runs the script with a stand-in `gh` first on PATH, which answers its GraphQL read of
# the priority pull requests with a fixture page in GraphQL's own shape (the page its `after`
# cursor asks for), refuses it when a case asks, and records each read. The repository it fetches
# is a fixture origin served over file://, which the script reaches as
# GITHUB_SERVER_URL/GITHUB_REPOSITORY.git, told to serve the filter and any commit by its sha as
# GitHub serves them, so the script's partial fetch and git merge-tree's fetch of the file contents
# it merges both run as they do in CI. The fixture's commits have the real shapes: a pull request's
# run commit is a merge of its head into main's tip with main first, a merge group is squash
# commits whose subjects end with (#<number>) on main's tip, each entry's on the one ahead of it,
# with the origin's main at that tip, and priority pull requests fork from main before later
# commits of main that conflict with them. The titles hold a percent sign,
# which an ::error:: line must escape.
#
# Every case writes the event it runs on (run_pr, run_group), and run_check sets the label read's
# answer back to the standard one after every run, so a case reads no other case's fixture.
#
# Run from anywhere: .github/scripts/priority-conflicts.test.sh
set -euo pipefail
shopt -s inherit_errexit

# The fixtures are judged on git's defaults wherever the harness runs, so every git variable the
# environment sets goes before any git runs (edited-migrations-base.test.sh says which ones a
# Legion pod sets).
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
# A replacement run's identity, which only a case of it sets (run_replacement, below).
unset REPLACES_RUN MERGE_GROUP_BASE MERGE_GROUP_EVENT_BASE

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/priority-conflicts.sh"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

has_line() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin" "$work/temp"

git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com "$@"
}

# The origin, at the path the script builds from GITHUB_SERVER_URL and GITHUB_REPOSITORY. A bare
# repository serves only its tips and ignores a filter unless told otherwise; GitHub serves both.
server="$work/server"
origin="$server/o/r.git"
mkdir -p "$server/o"
git_fixture init -q --bare "$origin"
git_fixture -C "$origin" config uploadpack.allowFilter true
git_fixture -C "$origin" config uploadpack.allowAnySHA1InWant true

fixture="$work/fixture"
git_fixture init -q -b main "$fixture"

# body <prefix> [<line> <text>]...: nine lines, <prefix>1 to <prefix>9, each line named replaced by
# its text. Two edits with two unchanged lines between them merge cleanly.
body() {
  local prefix=$1 i lines=()
  shift
  for i in 1 2 3 4 5 6 7 8 9; do
    lines[i]="$prefix$i"
  done
  while [ $# -gt 0 ]; do
    lines[$1]=$2
    shift 2
  done
  printf '%s\n' "${lines[@]}"
}

binary() {
  local script=''
  while [ $# -gt 0 ]; do
    script+="s/^$1\$/$2/;"
    shift 2
  done
  printf 'binary\0'
  seq 1 400 | sed "$script"
}

put() {
  mkdir -p "$(dirname "$1")"
  printf '%s\n' "$2" > "$1"
}

put_binary() {
  local file=$1
  shift
  binary "$@" > "$file"
}

on() {
  local parent=$1 message=$2
  shift 2
  git_fixture -C "$fixture" checkout -q --detach "$parent"
  (cd "$fixture" && "$@") > /dev/null
  git_fixture -C "$fixture" add -A
  git_fixture -C "$fixture" commit -q -m "$message"
  git_fixture -C "$fixture" rev-parse HEAD
}

# merge_of <base> <head>: GitHub's test merge of a pull request's head into its base, the base
# first; prints its sha.
merge_of() {
  git_fixture -C "$fixture" checkout -q --detach "$1"
  git_fixture -C "$fixture" merge -q --no-ff --no-edit "$2" > /dev/null
  git_fixture -C "$fixture" rev-parse HEAD
}

# r.txt's lines are long, so git finds its rename after a merge has added conflict markers to it;
# n.txt's are short, so git finds that one only at the script's looser second try. k.txt starts
# with a line that reads like a conflict marker.
rp=r-a-line-of-the-file-two-sides-rename-long-enough-for-git-to-find-the-rename-
for prefix in s t o q w x y n f; do
  body "$prefix" > "$fixture/$prefix.txt"
done
body "$rp" > "$fixture/r.txt"
body k 1 '<<<<<<< fixture' > "$fixture/k.txt"
binary > "$fixture/b.bin"
binary > "$fixture/v.bin"
git_fixture -C "$fixture" add -A
git_fixture -C "$fixture" commit -q -m "the first commit"
root=$(git_fixture -C "$fixture" rev-parse HEAD)
main=$(on "$root" "main edits t2" put t.txt "$(body t 2 't2 main')")
main=$(on "$main" "main sets w5 as #16 does" put w.txt "$(body w 5 'w5 shared')")
main=$(on "$main" "main edits r2" put r.txt "$(body "$rp" 2 "${rp}2 main")")
main=$(on "$main" "main edits k3" put k.txt "$(body k 1 '<<<<<<< fixture' 3 'k3 main')")
main=$(on "$main" "main edits y2" put y.txt "$(body y 2 'y2 main')")
main=$(on "$main" "main edits n2" put n.txt "$(body n 2 'n2 main')")
main=$(on "$main" "main edits f2" put f.txt "$(body f 2 'f2 main')")
main=$(on "$main" "main edits b" put_binary b.bin 100 main)
main=$(on "$main" "main edits v" put_binary v.bin 100 main)

p11=$(on "$main" "priority edits s5" put s.txt "$(body s 5 's5 priority')")
p12=$(on "$root" "stale priority edits t2 and t5" put t.txt "$(body t 2 't2 stale' 5 't5 stale')")
p13=$(on "$main" "unapproved priority edits o5" put o.txt "$(body o 5 'o5 unapproved')")
p14=$(on "$main" "queued priority edits q5" put q.txt "$(body q 5 'q5 queued')")
p15=$(on "$main" "priority adds a directory d" put d/inner.txt "inner")
p16=$(on "$root" "stale priority edits t2" put t.txt "$(body t 2 't2 sixteen')")
p16=$(on "$p16" "stale priority sets w5" put w.txt "$(body w 5 'w5 shared')")
p17=$(on "$root" "stale priority renames r to g" git_fixture mv r.txt g.txt)
p17=$(on "$p17" "stale priority edits r2" put g.txt "$(body "$rp" 2 "${rp}2 seventeen")")
p18=$(on "$root" "stale priority deletes k" git_fixture rm -q k.txt)
p19=$(on "$root" "stale priority edits b" put_binary b.bin 300 nineteen)
# #40 and #50 are stacked on x_one, a branch of the root that a pull request of its own lands: each
# edits x2 on top of x_one's x2. #40 edits y2 too, which main edits: it is stale; #50 is not.
x_one=$(on "$root" "a change #40 and #50 are stacked on edits x2" put x.txt "$(body x 2 'x2 one')")
p40=$(on "$x_one" "stacked priority edits x2" put x.txt "$(body x 2 'x2 two')")
p40=$(on "$p40" "stacked priority edits y2" put y.txt "$(body y 2 'y2 forty')")
p50=$(on "$x_one" "fresh stacked priority edits x2" put x.txt "$(body x 2 'x2 fifty')")
p41=$(on "$root" "stale priority renames v to z" git_fixture mv v.bin z.bin)
p41=$(on "$p41" "stale priority edits z" put_binary z.bin 300 forty-one)
# #60 forked there too, renames the short n.txt to p.txt and edits n2: it conflicts with main at n2
# of p.txt, and its copy of p.txt with conflict markers is too little like n.txt for git's 50%.
p60=$(on "$root" "stale priority renames n to p" git_fixture mv n.txt p.txt)
p60=$(on "$p60" "stale priority edits n2" put p.txt "$(body n 2 'n2 sixty')")
# #61 forked there too and edits f2 and f3: it conflicts with main at f2.
p61=$(on "$root" "stale priority edits f2 and f3" put f.txt "$(body f 2 'f2 sixty-one' 3 'f3 sixty-one')")
# #70 edits s5, as #11 does.
p70=$(on "$main" "another priority edits s5" put s.txt "$(body s 5 's5 seventy')")

# Pull request #20's heads, one per case, and the run commit of each: its merge into main.
m_conflict=$(merge_of "$main" "$(on "$main" "edit s5" put s.txt "$(body s 5 's5 mine')")")
x_conflict=$(git_fixture -C "$fixture" rev-parse "$m_conflict^2")
m_new=$(merge_of "$main" "$(on "$main" "add a file" put new.txt "new")")
m_far=$(merge_of "$main" "$(on "$main" "edit s1" put s.txt "$(body s 1 's1 mine')")")
m_apart=$(merge_of "$main" "$(on "$main" "edit t8" put t.txt "$(body t 2 't2 main' 8 't8 mine')")")
m_inside=$(merge_of "$main" "$(on "$main" "edit t5" put t.txt "$(body t 2 't2 main' 5 't5 mine')")")
m_moved=$(merge_of "$main" "$(on "$main" "take #12's t2, edit t5" put t.txt "$(body t 2 't2 stale' 5 't5 mine')")")
m_shared=$(merge_of "$main" "$(on "$main" "edit w5" put w.txt "$(body w 5 'w5 mine')")")
m_rename=$(merge_of "$main" "$(on "$main" "rename t to u" git_fixture mv t.txt u.txt)")
m_file=$(merge_of "$main" "$(on "$main" "add a file d" put d "a file")")
m_unapproved=$(merge_of "$main" "$(on "$main" "edit o5" put o.txt "$(body o 5 'o5 mine')")")
m_queue=$(merge_of "$main" "$(on "$main" "edit q5" put q.txt "$(body q 5 'q5 mine')")")
m_samename=$(merge_of "$main" "$(on "$main" "rename r to g, as #17 does" git_fixture mv r.txt g.txt)")
m_literal=$(merge_of "$main" "$(on "$main" "edit k5" put k.txt "$(body k 1 '<<<<<<< fixture' 3 'k3 main' 5 'k5 mine')")")
m_binary=$(merge_of "$main" "$(on "$main" "rename b to c" git_fixture mv b.bin c.bin)")
m_binedit=$(merge_of "$main" "$(on "$main" "edit b" put_binary b.bin 100 main 200 mine)")
m_binsame=$(merge_of "$main" "$(on "$main" "rename v to z, as #41 does" git_fixture mv v.bin z.bin)")
m_dep=$(merge_of "$main" "$x_one")
m_shortedit=$(merge_of "$main" "$(on "$main" "edit n8" put n.txt "$(body n 2 'n2 main' 8 'n8 mine')")")
m_shortsame=$(merge_of "$main" "$(on "$main" "rename n to p, as #60 does" git_fixture mv n.txt p.txt)")
m_shortinside=$(merge_of "$main" "$(on "$main" "edit n2" put n.txt "$(body n 2 'n2 mine')")")

# Merge groups: squash commits on main's tip, each entry's on the one ahead of it. q11 is #11's
# squash, an entry ahead of g21, g37 and g71; g30 and g31 are one group of two pull requests; g_dep
# lands x_one, which #40 and #50 are stacked on, as the queue squashes it; g32 is #32's squash on
# g20, #20's, which conflicts with #11; g33 and g34 each edit s5, which #11 edits; g35 adds a line
# after f2, and g36 makes that line a copy of f3.
g20=$(on "$main" "edit s5 (#20)" put s.txt "$(body s 5 's5 mine')")
q11=$(on "$main" "priority edits s5 (#11)" put s.txt "$(body s 5 's5 priority')")
g21=$(on "$q11" "edit s5 after the priority (#21)" put s.txt "$(body s 5 's5 mine after')")
g22=$(on "$main" "a commit that names no pull request" put new.txt "new")
g30=$(on "$main" "add a file (#30)" put thirty.txt "thirty")
g31=$(on "$g30" "edit s5 (#31)" put s.txt "$(body s 5 's5 mine')")
g32=$(on "$g20" "add a file (#32)" put thirty-two.txt "thirty-two")
g33=$(on "$main" "edit s5 (#33)" put s.txt "$(body s 5 's5 thirty-three')")
g34=$(on "$g33" "edit s5 again (#34)" put s.txt "$(body s 5 's5 thirty-four')")
g35=$(on "$main" "add a line after f2 (#35)" put f.txt "$(printf '%s\n' f1 'f2 main' 'a line #35 adds' f3 f4 f5 f6 f7 f8 f9)")
g36=$(on "$g35" "make that line a copy of f3 (#36)" put f.txt "$(printf '%s\n' f1 'f2 main' f3 f3 f4 f5 f6 f7 f8 f9)")
g37=$(on "$q11" "edit s5 after the priority (#37)" put s.txt "$(body s 5 's5 thirty-seven')")
g71=$(on "$q11" "add a file (#71)" put seventy-one.txt "seventy-one")
g_dep=$(on "$main" "a change #40 and #50 are stacked on edits x2 (#20)" put x.txt "$(body x 2 'x2 one')")

for sha in "$p11" "$p12" "$p13" "$p14" "$p15" "$p16" "$p17" "$p18" "$p19" "$p40" "$p41" "$p50" "$p60" \
  "$p61" "$p70" "$m_conflict" "$m_new" "$m_far" "$m_apart" "$m_inside" "$m_moved" "$m_shared" \
  "$m_rename" "$m_file" "$m_unapproved" "$m_queue" "$m_samename" "$m_literal" "$m_binary" \
  "$m_binedit" "$m_binsame" "$m_dep" "$m_shortedit" "$m_shortsame" "$m_shortinside" "$g20" "$g21" \
  "$g22" "$g31" "$g32" "$g34" "$g36" "$g37" "$g71" "$g_dep"; do
  git_fixture -C "$fixture" push -q "$origin" "$sha:refs/fixture/$sha"
done
git_fixture -C "$fixture" push -q "$origin" "$main:refs/heads/main"

cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
set -euo pipefail
[ "\$1 \$2 \$3" = "api graphql --input" ] && [ \$# -eq 4 ] || { echo "unexpected gh \$*" >&2; exit 2; }
echo "graphql \$(jq -r '.operationName' "\$4") \$(jq -c '.variables' "\$4")" >> "$work/gh-calls"
if [ -e "$work/gh-refuses" ]; then
  echo 'HTTP 502: Bad Gateway (https://api.github.com/graphql)' >&2
  exit 1
fi
cat "$work/answer-\$(jq -r '.variables.after // "first"' "\$4").json"
GH
chmod +x "$work/bin/gh"

# pull <number> <head> <reviewDecision as JSON> <isInMergeQueue>: one node of the label read.
pull() {
  jq -n --argjson number "$1" --arg head "$2" --argjson decision "$3" --argjson queued "$4" \
    '{number: $number, title: "priority work \($number) at 100%", headRefOid: $head,
      reviewDecision: $decision, isInMergeQueue: $queued}'
}

page() {
  local file=$1 next=$2 cursor=$3
  shift 3
  printf '%s\n' "$@" | jq -s --argjson next "$next" --argjson cursor "$cursor" \
    '{data: {repository: {pullRequests: {pageInfo: {hasNextPage: $next, endCursor: $cursor}, nodes: .}}}}' \
    > "$work/$file"
}

answer() { page answer-first.json false null "$@"; }

standard=("$(pull 11 "$p11" '"APPROVED"' false)" "$(pull 12 "$p12" '"APPROVED"' false)"
  "$(pull 13 "$p13" '"REVIEW_REQUIRED"' false)" "$(pull 14 "$p14" null true)"
  "$(pull 15 "$p15" '"APPROVED"' false)" "$(pull 16 "$p16" '"APPROVED"' false)"
  "$(pull 17 "$p17" '"APPROVED"' false)" "$(pull 18 "$p18" '"APPROVED"' false)"
  "$(pull 19 "$p19" '"APPROVED"' false)" "$(pull 40 "$p40" '"APPROVED"' false)"
  "$(pull 41 "$p41" '"APPROVED"' false)" "$(pull 50 "$p50" '"APPROVED"' false)"
  "$(pull 60 "$p60" '"APPROVED"' false)")
answer "${standard[@]}"

# run_check <event name> <sha>: runs the script over $work/event.json with GITHUB_SHA <sha>; sets
# out (stdout), err (stderr) and status, then sets the label read's answer back to the standard
# one and lets gh answer again. Every case runs it under `timeout`, so a fetch that hung would fail
# its case instead of hanging the job. Git runs on its defaults here too, with the file protocol
# allowed to the fetches git merge-tree makes.
run_check() {
  rm -rf "$work/gh-calls" "$work/temp"/*
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GH_RETRY_SECONDS=0 GITHUB_REPOSITORY=o/r \
    GITHUB_SERVER_URL="file://$server" RUNNER_TEMP="$work/temp" GITHUB_EVENT_NAME="$1" \
    GITHUB_EVENT_PATH="$work/event.json" GITHUB_SHA="$2" GIT_CONFIG_GLOBAL=/dev/null \
    GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=protocol.file.allow \
    GIT_CONFIG_VALUE_0=always timeout 120 "$script" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
  answer "${standard[@]}"
  rm -f "$work"/answer-c*.json "$work/gh-refuses"
}

run_pr() {
  jq -n '{pull_request: {number: 20, base: {ref: "main"}}}' > "$work/event.json"
  run_check pull_request "$1"
}

run_group() {
  jq -n --arg ref "${4:-refs/heads/gh-readonly-queue/main/pr-$1-$2}" --arg base "$2" \
    '{merge_group: {head_ref: $ref, base_sha: $base, base_ref: "refs/heads/main"}}' > "$work/event.json"
  run_check merge_group "$3"
}

gh_calls() { cat "$work/gh-calls" 2> /dev/null || true; }
read_once='graphql PriorityPulls {"owner":"o","repo":"r","after":null}'
fetched() { compgen -G "$work/temp/priority-conflicts.*/repo.git" > /dev/null && echo yes || echo no; }
# clean_line <number> <change>: the regex of the line naming a priority pull request that merges
# cleanly with the change; the seconds it took vary.
clean_line() { echo "^#$1: no conflict with $2 ([0-9]* s)\.\$"; }
remedy_pr="A priority pull request merges first: wait for #%s to merge, then merge main into this pull request's branch and resolve the conflict there."
conflict_line() {
  # shellcheck disable=SC2059 # the remedy is the format
  echo "::error::pull request #20 conflicts with priority pull request #$1 (priority work $1 at 100%25) in $2. $(printf "$remedy_pr" "$1")"
}
group_line() {
  echo "::error::the merge group of #20 conflicts with priority pull request #$1 (priority work $1 at 100%25) in $2. A priority pull request merges first: wait for #$1 to merge, then merge main into #20's branch, resolve the conflict and queue #20 again."
}

echo "case: a dispatched run lands nothing, so it reads nothing"
echo '{}' > "$work/event.json"
run_check workflow_dispatch "$main"
check "it passes" "$(is "$status" 0)"
check "it says why" "$(has_line "$out" "A workflow_dispatch run lands nothing on a branch, so it cannot land ahead of a priority pull request: nothing to check.")"
check "it reads no route" "$(is "$(gh_calls)" "")"

echo "case: a pull request that edits the lines an approved priority pull request edits fails"
run_pr "$m_conflict"
check "it fails" "$(is "$status" 1)"
check "it names the priority pull request, its title escaped, the file and the remedy" \
  "$(has_line "$err" "$(conflict_line 11 s.txt)")"
check "it names no other" "$(is "$(grep -c '^::error::' <<<"$err")" 1)"
check "it reads the priority pull requests once" "$(is "$(gh_calls)" "$read_once")"
check "it says the stale one already conflicts with the base" \
  "$(has_line "$out" "#12 already conflicts with the base of pull request #20 in 1 file(s): those are its own to resolve, and count against pull request #20 only where pull request #20 adds a conflict.")"
check "and that it is no conflict of the pull request's" "$(contains "$out" "$(clean_line 12 "pull request #20")")"
check "it does not check the one that is neither approved nor queued" "$(is "$(contains "$out$err" "#13")" false)"
check "it writes no title on stdout" "$(is "$(contains "$out" "priority work")" false)"

echo "case: a pull request that edits no file a priority pull request edits passes"
run_pr "$m_new"
check "it passes" "$(is "$status" 0)"
check "it merged each" "$(contains "$out" "$(clean_line 11 "pull request #20")")"
check "it counts the twelve it checked" \
  "$(has_line "$out" "pull request #20 lands no conflict on an approved or queued priority pull request: 12 checked.")"
check "it writes no error" "$(is "$err" "")"

echo "case: a pull request that edits a priority pull request's file away from its lines passes"
run_pr "$m_far"
check "it passes" "$(is "$status" 0)"
check "it says so" "$(contains "$out" "$(clean_line 11 "pull request #20")")"

echo "case: an edit apart from a stale priority pull request's own conflict with the base passes"
run_pr "$m_apart"
check "it passes" "$(is "$status" 0)"
check "it says whose conflict it is" "$(contains "$out" "^#12 already conflicts with the base")"
check "and that the pull request adds none" "$(contains "$out" "$(clean_line 12 "pull request #20")")"

echo "case: a new conflict in a file a stale priority pull request already conflicts on fails"
run_pr "$m_inside"
check "it fails" "$(is "$status" 1)"
check "it names #12 and the file" "$(has_line "$err" "$(conflict_line 12 t.txt)")"

echo "case: a conflict moved to another place of a file a stale priority pull request conflicts on fails"
run_pr "$m_moved"
check "it fails" "$(is "$status" 1)"
check "it names #12 and the file" "$(has_line "$err" "$(conflict_line 12 t.txt)")"

echo "case: an edit of text the base and a stale priority pull request each added alike fails"
# main and #16 both set w5 to the same text, which merges cleanly, while #16 conflicts with main
# elsewhere; the pull request edits w5, which #16 would then have to resolve.
run_pr "$m_shared"
check "it fails" "$(is "$status" 1)"
check "it names #16 and the file" "$(has_line "$err" "$(conflict_line 16 w.txt)")"
check "it names no other" "$(is "$(grep -c '^::error::' <<<"$err")" 1)"

echo "case: a rename of the file a stale priority pull request conflicts on is not a conflict"
run_pr "$m_rename"
check "it passes" "$(is "$status" 0)"
check "it merged #12 through the rename" "$(contains "$out" "$(clean_line 12 "pull request #20")")"

echo "case: a rename to where a stale priority pull request renamed the same file is not a conflict"
run_pr "$m_samename"
check "it passes" "$(is "$status" 0)"
check "it merged #17 through both renames" "$(contains "$out" "$(clean_line 17 "pull request #20")")"

echo "case: an edit of a small file a stale priority pull request renamed and conflicts in passes"
# #60 renamed the short n.txt to p.txt and conflicts with main at n2; the pull request edits n8.
# Step 2's p.txt holds conflict markers and is under git's 50% likeness to n.txt, so only the
# looser second try of step 3 finds the rename.
run_pr "$m_shortedit"
check "it passes" "$(is "$status" 0)"
check "it merged #60 through the rename" "$(contains "$out" "$(clean_line 60 "pull request #20")")"

echo "case: a rename of a small file to where a stale priority pull request renamed it is not a conflict"
run_pr "$m_shortsame"
check "it passes" "$(is "$status" 0)"
check "it merged #60 through both renames" "$(contains "$out" "$(clean_line 60 "pull request #20")")"

echo "case: an edit of a small renamed file inside a stale priority pull request's conflict fails"
# The pull request edits n2, the line #60 already conflicts with main on: the looser try finds the
# rename and git still cannot apply the edit. The error names n.txt, the file the first try found
# the conflict in, not p.txt, the file the looser try paired it with.
run_pr "$m_shortinside"
check "it fails" "$(is "$status" 1)"
check "it names #60 and the first try's file" "$(has_line "$err" "$(conflict_line 60 n.txt)")"
check "it names no other" "$(is "$(grep -c '^::error::' <<<"$err")" 1)"

echo "case: an edit of a file a stale priority pull request deletes fails, though the file reads like it holds a marker"
run_pr "$m_literal"
check "it fails" "$(is "$status" 1)"
check "it names #18 and the file" "$(has_line "$err" "$(conflict_line 18 k.txt)")"

echo "case: an edit of a binary file a stale priority pull request conflicts on fails"
# #19 and main each edit b.bin, a binary conflict; the pull request edits b.bin again. git names a
# binary conflict as a contents one too, and writes no markers in it: only its stages tell the
# pull request's edit apart.
run_pr "$m_binedit"
check "it fails" "$(is "$status" 1)"
check "it names #19 and the file" "$(has_line "$err" "$(conflict_line 19 b.bin)")"

echo "case: a rename of a binary file a stale priority pull request conflicts on is not a conflict"
run_pr "$m_binary"
check "it passes" "$(is "$status" 0)"
check "it merged #19 through the rename" "$(contains "$out" "$(clean_line 19 "pull request #20")")"

echo "case: a rename of a binary file to where a stale priority pull request renamed it is not a conflict"
run_pr "$m_binsame"
check "it passes" "$(is "$status" 0)"
check "it merged #41 through both renames" "$(contains "$out" "$(clean_line 41 "pull request #20")")"

echo "case: a pull request priority pull requests are stacked on gets its merge group's verdict"
# #40 and #50 are stacked on x_one and edit x2 again; the pull request lands x_one, which the queue
# squashes, so each would then have to resolve x2. The test merge keeps x_one's own commit, which
# both share, so a merge of it with #50, which is not stale, is clean: the check judges the squash.
run_pr "$m_dep"
check "it fails" "$(is "$status" 1)"
check "it names #40, which is stale, and the file" "$(has_line "$err" "$(conflict_line 40 x.txt)")"
check "it names #50, which is not, and the file" "$(has_line "$err" "$(conflict_line 50 x.txt)")"
check "it names no other" "$(is "$(grep -c '^::error::' <<<"$err")" 2)"

echo "case: the merge group of a pull request priority pull requests are stacked on fails alike"
run_group 20 "$main" "$g_dep"
check "it fails" "$(is "$status" 1)"
check "it names #40 and the file" "$(has_line "$err" "$(group_line 40 x.txt)")"
check "and #50" "$(has_line "$err" "$(group_line 50 x.txt)")"

echo "case: a file where a priority pull request adds a directory fails"
run_pr "$m_file"
check "it fails" "$(is "$status" 1)"
check "it names #15 and the path, without the name git moves the file aside to" \
  "$(has_line "$err" "$(conflict_line 15 d)")"

echo "case: a priority pull request that is neither approved nor queued is not checked against"
run_pr "$m_unapproved"
check "it passes, though the two edit one line" "$(is "$status" 0)"
check "it names it nowhere" "$(is "$(contains "$out$err" "#13")" false)"

echo "case: a priority pull request in the merge queue counts as an approved one"
run_pr "$m_queue"
check "it fails" "$(is "$status" 1)"
check "it names the queued one" "$(has_line "$err" "$(conflict_line 14 q.txt)")"

echo "case: a pull request labelled priority passes, and fetches nothing"
answer "${standard[@]}" "$(pull 20 "$x_conflict" null false)"
run_pr "$m_conflict"
check "it passes" "$(is "$status" 0)"
check "it says why" "$(has_line "$out" "#20 carries the label priority, and priority pull requests are not held to each other: nothing to check.")"
check "it fetches nothing" "$(is "$(fetched)" no)"

echo "case: a label read GitHub refuses fails the check rather than pass it"
touch "$work/gh-refuses"
run_pr "$m_new"
check "it fails" "$(is "$status" 1)"
check "it says it could not read" \
  "$(has_line "$err" "::error::GitHub's GraphQL API refused the read of the open pull requests labelled priority at every attempt, so this check cannot tell whether pull request #20 conflicts with a priority pull request, and fails rather than pass unread")"
check "it tried three times" "$(is "$(gh_calls | wc -l)" 3)"
check "it fetches nothing" "$(is "$(fetched)" no)"

echo "case: a priority pull request on the label read's second page is checked against"
page answer-first.json true '"c1"' "$(pull 11 "$p11" '"APPROVED"' false)"
page answer-c1.json false null "$(pull 14 "$p14" null true)"
run_pr "$m_queue"
check "it fails" "$(is "$status" 1)"
check "it names the one on the second page" "$(has_line "$err" "$(conflict_line 14 q.txt)")"
check "it read both pages" \
  "$(is "$(gh_calls)" "$read_once"$'\n''graphql PriorityPulls {"owner":"o","repo":"r","after":"c1"}')"

echo "case: a page that says another follows and names no cursor fails the check"
page answer-first.json true null "$(pull 11 "$p11" '"APPROVED"' false)"
run_pr "$m_new"
check "it fails" "$(is "$status" 1)"
check "it says so" "$(contains "$err" "^::error::GitHub's GraphQL API said another page of the open pull requests labelled priority follows, and named no new cursor for it, ")"

echo "case: an answer of another shape fails the check"
echo '{"data": null, "errors": [{"message": "Something went wrong"}]}' > "$work/answer-first.json"
run_pr "$m_new"
check "it fails" "$(is "$status" 1)"
check "it says it could not read the answer" \
  "$(contains "$err" "^::error::GitHub's GraphQL API answered the read of the open pull requests labelled priority in a shape this check does not read, ")"

echo "case: a priority head git cannot fetch fails the check rather than pass it"
answer "$(pull 11 1111111111111111111111111111111111111111 '"APPROVED"' false)"
run_pr "$m_new"
check "it fails" "$(is "$status" 1)"
check "it says it could not fetch" "$(contains "$err" "^::error::git could not fetch the commit of pull request #20 and the heads of the priority pull requests it is checked against from file://")"

echo "case: a pull request run whose commit is no merge fails"
run_pr "$x_conflict"
check "it fails" "$(is "$status" 1)"
check "it says why" "$(contains "$err" "^::error::GITHUB_SHA $x_conflict is no merge commit")"

echo "case: a merge group that edits an approved priority pull request's lines fails"
run_group 20 "$main" "$g20"
check "it fails" "$(is "$status" 1)"
check "it names the group's pull request, the priority one, the file and the remedy" \
  "$(has_line "$err" "$(group_line 11 s.txt)")"

# The queue builds #32's group on #20's, so the event names g20 as #32's base_sha. #20 edits s5,
# which #11 edits too; #32 adds a file. The range from main's tip holds both entries, and the queue
# lands #20 with #32's group when that group passes, so the group is checked for #20's conflict,
# and the remedy names #20, whose commit adds it, not #32.
echo "case: a merge group behind an entry that conflicts with an approved priority pull request fails, naming that entry"
run_group 32 "$g20" "$g32"
check "it fails" "$(is "$status" 1)"
check "it names #32's group, #11, the file, #20's commit and #20's remedy" \
  "$(has_line "$err" "::error::the merge group of #32 conflicts with priority pull request #11 (priority work 11 at 100%25) in s.txt, through the commit of #20. A priority pull request merges first: wait for #11 to merge, then merge main into #20's branch, resolve the conflict and queue #20 again.")"
check "it names no other conflict" "$(is "$(grep -c '^::error::' <<<"$err")" 1)"
check "it reads the range from main's tip, not from #20's squash" \
  "$(contains "$out" "^edited-migrations base: $main, the merge base of HEAD $g32 with main $main: ")"

echo "case: a merge group whose one pull request is labelled priority passes"
answer "${standard[@]}" "$(pull 20 "$x_conflict" '"APPROVED"' true)"
run_group 20 "$main" "$g20"
check "it passes" "$(is "$status" 0)"
check "it says why" "$(has_line "$out" "Every pull request of the merge group of #20 (#20) carries the label priority, and priority pull requests are not held to each other: nothing to check.")"

echo "case: a priority pull request whose squash is an entry ahead in the group's range lands with the group, queued or not"
answer "$(pull 11 "$p11" '"APPROVED"' true)" "${standard[@]:1}"
run_group 21 "$q11" "$g21"
check "queued: it passes" "$(is "$status" 0)"
check "queued: it says why" "$(has_line "$out" "#11 is a pull request of the merge group of #21 itself.")"
run_group 21 "$q11" "$g21"
check "approved and not queued: it passes" "$(is "$status" 0)"
check "approved and not queued: it says why" "$(has_line "$out" "#11 is a pull request of the merge group of #21 itself.")"

# #11, a priority pull request, is the entry ahead of #71 and edits s5, which #70, another approved
# priority pull request, edits too; #71 adds a file. Priority pull requests are not held to each
# other, so the conflict of #11's own commit with #70 is not counted against #71's group, which
# adds none of its own.
echo "case: a priority entry ahead that conflicts with another priority pull request does not fail the group behind it"
answer "${standard[@]}" "$(pull 70 "$p70" '"APPROVED"' false)"
run_group 71 "$q11" "$g71"
check "it passes" "$(is "$status" 0)"
check "it says that only #11's commit adds the conflict with #70, which is not counted" \
  "$(contains "$out" "^#70: a conflict with the merge group of #71 that only the commits of priority pull requests add (#11), and priority pull requests are not held to each other: not counted ([0-9]* s)\.\$")"
check "it passes #11 over as a pull request of the group" "$(has_line "$out" "#11 is a pull request of the merge group of #71 itself.")"
check "it writes no error" "$(is "$err" "")"

# #37 edits s5 again on #11's squash, so its own commit adds a conflict with #70 too: the group
# fails, and the remedy names #37 and not #11.
echo "case: a group whose priority entry and own entry each add a conflict names only the one not labelled priority"
answer "${standard[@]}" "$(pull 70 "$p70" '"APPROVED"' false)"
run_group 37 "$q11" "$g37"
check "it fails" "$(is "$status" 1)"
check "it names #37's group, #70, the file and #37's remedy, and not #11" \
  "$(has_line "$err" "::error::the merge group of #37 conflicts with priority pull request #70 (priority work 70 at 100%25) in s.txt. A priority pull request merges first: wait for #70 to merge, then merge main into #37's branch, resolve the conflict and queue #37 again.")"
check "it names no other conflict" "$(is "$(grep -c '^::error::' <<<"$err")" 1)"

echo "case: a group whose two entries each add a conflict with a priority pull request names both"
run_group 34 "$g33" "$g34"
check "it fails" "$(is "$status" 1)"
check "it names both commits, oldest first, and asks each to merge main" \
  "$(has_line "$err" "::error::the merge group of #34 conflicts with priority pull request #11 (priority work 11 at 100%25) in s.txt, through the commits of #33 and #34. A priority pull request merges first: wait for #11 to merge, then merge main into the branch of each of #33 and #34, resolve the conflict and queue each again.")"
check "it names no other conflict" "$(is "$(grep -c '^::error::' <<<"$err")" 1)"

# #61 is stale: it edits f2 and f3, and main edits f2. #35 adds a line after f2, and #36 makes that
# line a copy of f3. Each commit, applied on its own base to #61 merged into that base, leaves f2
# and f3 as they are, so neither adds the conflict; the group's diff from main reads #36's copy
# as a line added after f3, beside #61's edit of it, so the group does.
echo "case: a group whose conflict no one commit adds alone names every pull request of it"
answer "${standard[@]}" "$(pull 61 "$p61" '"APPROVED"' false)"
run_group 36 "$g35" "$g36"
check "it fails" "$(is "$status" 1)"
check "it says no one commit adds it, and asks each pull request of the group to merge main" \
  "$(has_line "$err" "::error::the merge group of #36 conflicts with priority pull request #61 (priority work 61 at 100%25) in f.txt, which no one commit of its pull requests adds alone. A priority pull request merges first: wait for #61 to merge, then merge main into the branch of each of #35 and #36, resolve the conflict and queue each again.")"
check "it names no other conflict" "$(is "$(grep -c '^::error::' <<<"$err")" 1)"

echo "case: a group of two pull requests, one of them labelled priority, is checked"
answer "${standard[@]}" "$(pull 30 "$g30" null false)"
run_group 31 "$main" "$g31"
check "it fails" "$(is "$status" 1)"
check "it names the group by the pull request its branch names, and #31, whose commit adds the conflict, in the remedy" \
  "$(has_line "$err" "::error::the merge group of #31 conflicts with priority pull request #11 (priority work 11 at 100%25) in s.txt. A priority pull request merges first: wait for #11 to merge, then merge main into #31's branch, resolve the conflict and queue #31 again.")"

echo "case: a group of two pull requests, both labelled priority, passes"
answer "${standard[@]}" "$(pull 30 "$g30" null false)" "$(pull 31 "$g31" null false)"
run_group 31 "$main" "$g31"
check "it passes" "$(is "$status" 0)"
check "it names both, oldest first" "$(has_line "$out" "Every pull request of the merge group of #31 (#30 #31) carries the label priority, and priority pull requests are not held to each other: nothing to check.")"

echo "case: a merge group commit that names no pull request fails"
run_group 22 "$main" "$g22"
check "it fails" "$(is "$status" 1)"
check "it names the commit" "$(contains "$err" "^::error::commit $g22 of the merge group of #22 names no pull request: ")"
check "it prints no subject" "$(is "$(contains "$err" 'a commit that names no pull request')" false)"

echo "case: a merge group whose commits do not hold the pull request its branch names fails"
run_group 23 "$main" "$g20"
check "it fails" "$(is "$status" 1)"
check "it names both" "$(contains "$err" "^::error::the commits of the merge group of #23 name #20 and not #23, ")"

echo "case: a merge group branch that names no pull request fails before any read"
run_group 20 "$main" "$g20" refs/heads/main
check "it fails" "$(is "$status" 1)"
check "it names the ref" "$(contains "$err" "^::error::merge_group.head_ref 'refs/heads/main' names no queued pull request ")"
check "it reads no route" "$(is "$(gh_calls)" "")"

# The merge queue's replacement run of a group (plan of INFRA-7843, #replacement; spec v44, "The
# group's own entries"): a workflow_dispatch on the group's queue branch, whose ci.yaml job hands
# the script the group's identity that ci-replacement.sh accepted: REPLACES_RUN, the replaced
# merge_group run; MERGE_GROUP_BASE, main's commit under the group as that run recorded it; and
# MERGE_GROUP_EVENT_BASE, the group's event base, the head of the group ahead. The script judges it
# as that merge group, its branch read from GITHUB_REF and its range listed from the recorded base,
# which edited-migrations-base.sh prints for merge-group-entries.sh in place of finding it again;
# the group's own entry, the commits above the event base, must lie on that range and hold the
# pull request the branch names. With REPLACES_RUN empty a dispatch lands nothing, as before.
# run_replacement <number> <event base> <recorded base> <sha> [<GITHUB_REF>] [<script>]: the
# script (or a control's copy) on a workflow_dispatch at <sha> that replaces run 47251097814,
# GITHUB_REF the queue branch of #<number> on <event base> unless one is given; sets out, err and
# status, as run_check does.
run_replacement() {
  local ref=${5:-refs/heads/gh-readonly-queue/main/pr-$1-$2}
  jq -n '{inputs: {job: "priority-conflicts", "replaces-run": "47251097814", attempt: "1"}}' > "$work/event.json"
  rm -rf "$work/gh-calls" "$work/temp"/*
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GH_RETRY_SECONDS=0 GITHUB_REPOSITORY=o/r \
    GITHUB_SERVER_URL="file://$server" RUNNER_TEMP="$work/temp" GITHUB_EVENT_NAME=workflow_dispatch \
    GITHUB_EVENT_PATH="$work/event.json" GITHUB_SHA="$4" GITHUB_REF="$ref" REPLACES_RUN="${REPLACES-47251097814}" \
    MERGE_GROUP_BASE="$3" MERGE_GROUP_EVENT_BASE="$2" \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=protocol.file.allow \
    GIT_CONFIG_VALUE_0=always timeout 120 "${6:-$script}" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
  answer "${standard[@]}"
  rm -f "$work"/answer-c*.json "$work/gh-refuses"
}
# The control of most cases below: the script with REPLACES_RUN unset, a copy that reads no
# replacement and so takes the run for a dispatch that lands nothing, as the script did at
# 4e46160e.
printf '#!/usr/bin/env bash\nunset REPLACES_RUN\nexec %q "$@"\n' "$script" > "$work/no-replacement"
chmod +x "$work/no-replacement"
# The controls of the recorded range and the group's identity: copies of the scripts the check
# runs. found-again's edited-migrations-base.sh reads no recorded base and finds main's commit
# under the group again, as a merge group's own run does; no-own-entry's check reads no own entry
# of the group above its event base; unshaped's check takes any recorded base and event base.
for copy in found-again no-own-entry unshaped; do
  mkdir -p "$work/$copy"
  cp "$script_dir/priority-conflicts.sh" "$script_dir/gh-read.sh" "$script_dir/merge-group-entries.sh" \
    "$script_dir/edited-migrations-base.sh" "$script_dir/fetch-depth-if-shallow.sh" "$work/$copy/"
done
sed 's/^if \[ "\$event" = workflow_dispatch \] && \[ -n "\${REPLACES_RUN:-}" \]; then$/if false; then/' \
  "$script_dir/edited-migrations-base.sh" > "$work/found-again/edited-migrations-base.sh"
sed 's/^  if \[ -n "\$replacement" \]; then$/  if false; then/' "$script" > "$work/no-own-entry/priority-conflicts.sh"
sed -E 's/^  \[\[ \$\{MERGE_GROUP_(EVENT_)?BASE:-\} =~ .* \]\] \|\|$/  true ||/' "$script" > "$work/unshaped/priority-conflicts.sh"
chmod +x "$work/found-again/"*.sh "$work/no-own-entry/"*.sh "$work/unshaped/"*.sh
if cmp -s "$script_dir/edited-migrations-base.sh" "$work/found-again/edited-migrations-base.sh"; then
  check "the found-again control changes edited-migrations-base.sh" false
fi
for copy in no-own-entry unshaped; do
  if cmp -s "$script" "$work/$copy/priority-conflicts.sh"; then
    check "the $copy control changes priority-conflicts.sh" false
  fi
done

echo "case: a replacement of the merge group of #20 checks its queue branch from the recorded bases, and fails as that group does"
# Negative control: the copy that reads no replacement, which passes it as a dispatch.
run_replacement 20 "$main" "$main" "$g20"
replacement_fails=$( [ "$status" -eq 1 ] && [ "$(has_line "$err" "$(group_line 11 s.txt)")" = true ] && echo true || echo false)
check "it fails" "$(is "$status" 1)"
check "it names the group's pull request, the priority one, the file and the remedy" "$(has_line "$err" "$(group_line 11 s.txt)")"
check "it reads the priority pull requests once" "$(is "$(gh_calls)" "$read_once")"
run_replacement 20 "$main" "$main" "$g20" "" "$work/no-replacement"
check "negative control: the copy that reads no replacement passes it" \
  "$( [ "$replacement_fails" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"

echo "case: a replacement of #21's group, whose recorded range holds #11 ahead of it, passes as that group does"
# #11, an approved priority pull request, is the entry ahead of #21: the event base is #11's squash
# and main's commit under the group is main. Negative control: the copy that reads no
# replacement, which says the dispatch lands nothing.
answer "$(pull 11 "$p11" '"APPROVED"' true)" "${standard[@]:1}"
run_replacement 21 "$q11" "$main" "$g21"
own_says=$(has_line "$out" "#11 is a pull request of the merge group of #21 itself.")
check "it passes" "$(is "$status" 0)"
check "it says why" "$own_says"
answer "$(pull 11 "$p11" '"APPROVED"' true)" "${standard[@]:1}"
run_replacement 21 "$q11" "$main" "$g21" "" "$work/no-replacement"
check "negative control: the copy that reads no replacement does not say it" \
  "$( [ "$own_says" = true ] && [ "$(has_line "$out" "#11 is a pull request of the merge group of #21 itself.")" = false ] && echo true || echo false)"

echo "case: a replacement lists its group's pull requests from the recorded base, and never finds main's commit under the group again"
# #32's group stands on #20's, and its record names #20's squash as both bases (main under the
# group then held #20, as once #20's group merged). The range from that base holds #32 alone,
# which adds a file, so the replacement passes; main's commit under the group found now is main,
# whose range holds #20's conflict with #11 too. Negative control: the found-again copy, which
# reads that range and fails naming #20.
run_replacement 32 "$g20" "$g20" "$g32"
recorded_passes=$( [ "$status" -eq 0 ] && echo true || echo false)
check "it passes" "$(is "$status" 0)"
check "it says the range starts at the recorded base" \
  "$(contains "$out" "^edited-migrations base: $g20, the base the group of run 47251097814 recorded (MERGE_GROUP_BASE), ")"
check "it finds no merge base with main" "$(is "$(contains "$out" 'the merge base of HEAD')" false)"
run_replacement 32 "$g20" "$g20" "$g32" "" "$work/found-again/priority-conflicts.sh"
check "negative control: the found-again copy reads main's range and fails naming #20" \
  "$( [ "$recorded_passes" = true ] && [ "$status" -eq 1 ] && [ "$(contains "$err" '^::error::the merge group of #32 conflicts with priority pull request #11 .* through the commit of #20\.')" = true ] && echo true || echo false)"

echo "case: a replacement whose event base does not lie on its recorded range fails, naming the identity"
# #11's squash is on main, beside #32's group, not under it. Negative control: the no-own-entry
# copy, which fails on #20's conflict instead and never names the identity; and the same identity
# with #20's squash as the event base, which lies between main and #32's head and passes that test.
run_replacement 32 "$q11" "$main" "$g32"
identity_line="^::error::the event base $q11 of the merge group of #32 does not lie between main's commit under it, $main, and its head $g32, so the group that run 47251097814 recorded is not this one"
identity_named=$( [ "$status" -eq 1 ] && [ "$(contains "$err" "$identity_line")" = true ] && echo true || echo false)
check "it fails" "$(is "$status" 1)"
check "it says the event base does not lie on the range" "$(contains "$err" "$identity_line")"
run_replacement 32 "$q11" "$main" "$g32" "" "$work/no-own-entry/priority-conflicts.sh"
check "negative control: the no-own-entry copy does not name the identity" \
  "$( [ "$identity_named" = true ] && [ "$(contains "$err" "$identity_line")" = false ] && echo true || echo false)"
run_replacement 32 "$g20" "$main" "$g32"
check "an event base on the range passes that test, and fails on #20's conflict" \
  "$( [ "$(contains "$err" "does not lie between main's commit under it")" = false ] && [ "$(contains "$err" 'through the commit of #20\.')" = true ] && echo true || echo false)"

echo "case: a replacement whose own entry does not hold the pull request its branch names fails"
# The event base is #32's head itself, so no commit lies above it. Negative control: the
# no-own-entry copy, which never names it; and #20's squash as the event base, whose own entry is
# #32's commit.
own_line="^::error::no commit of the merge group of #32 above its event base $g32 names #32, the pull request its branch names"
run_replacement 32 "$g32" "$main" "$g32" "refs/heads/gh-readonly-queue/main/pr-32-$g20"
own_named=$( [ "$status" -eq 1 ] && [ "$(contains "$err" "$own_line")" = true ] && echo true || echo false)
check "it fails" "$(is "$status" 1)"
check "it names the pull request" "$(contains "$err" "$own_line")"
run_replacement 32 "$g32" "$main" "$g32" "refs/heads/gh-readonly-queue/main/pr-32-$g20" "$work/no-own-entry/priority-conflicts.sh"
check "negative control: the no-own-entry copy does not name it" \
  "$( [ "$own_named" = true ] && [ "$(contains "$err" "$own_line")" = false ] && echo true || echo false)"
run_replacement 32 "$g20" "$main" "$g32" "refs/heads/gh-readonly-queue/main/pr-32-$g20"
check "the event base under #32's commit holds it" \
  "$(is "$(contains "$err" "names #32, the pull request its branch names")" false)"

echo "case: a replacement with no recorded base, or no event base, fails before any read"
# Negative control: the unshaped copy, which takes either base and reads the priority pull
# requests; and the same run with main as both bases, which reads them.
run_replacement 20 "$main" "" "$g20"
no_base=$( [ "$status" -eq 1 ] && [ -z "$(gh_calls)" ] && echo true || echo false)
check "no recorded base: it fails" "$(is "$status" 1)"
check "no recorded base: it names the missing base" \
  "$(contains "$err" "^::error::MERGE_GROUP_BASE '', main's commit under the merge group of #20 as run 47251097814 recorded it, is no commit")"
check "no recorded base: it reads no route" "$(is "$(gh_calls)" "")"
run_replacement 20 "$main" "" "$g20" "" "$work/unshaped/priority-conflicts.sh"
check "negative control: the unshaped copy reads the priority pull requests with no recorded base" \
  "$( [ "$no_base" = true ] && [ "$(gh_calls)" = "$read_once" ] && echo true || echo false)"
run_replacement 20 "" "$main" "$g20" "refs/heads/gh-readonly-queue/main/pr-20-$main"
no_event_base=$( [ "$status" -eq 1 ] && [ -z "$(gh_calls)" ] && echo true || echo false)
check "no event base: it fails" "$(is "$status" 1)"
check "no event base: it names the missing base" \
  "$(contains "$err" "^::error::MERGE_GROUP_EVENT_BASE '', the event base of the merge group of #20 as run 47251097814 recorded it, is no commit")"
check "no event base: it reads no route" "$(is "$(gh_calls)" "")"
run_replacement 20 "" "$main" "$g20" "refs/heads/gh-readonly-queue/main/pr-20-$main" "$work/unshaped/priority-conflicts.sh"
check "negative control: the unshaped copy reads the priority pull requests with no event base" \
  "$( [ "$no_event_base" = true ] && [ "$(gh_calls)" = "$read_once" ] && echo true || echo false)"
run_replacement 20 "$main" "$main" "$g20"
check "with both bases it reads the priority pull requests" "$(is "$(gh_calls)" "$read_once")"

echo "case: a replacement whose GITHUB_REF names no queued pull request fails before any read"
# Negative control: the copy that reads no replacement, which passes it as a dispatch.
run_replacement 20 "$main" "$main" "$g20" refs/heads/feature
ref_refused=$( [ "$status" -eq 1 ] && [ "$(contains "$err" "^::error::GITHUB_REF 'refs/heads/feature' of the replacement of run 47251097814 names no queued pull request")" = true ] && echo true || echo false)
check "it fails" "$(is "$status" 1)"
check "it names the ref" "$(contains "$err" "^::error::GITHUB_REF 'refs/heads/feature' of the replacement of run 47251097814 names no queued pull request")"
check "it reads no route" "$(is "$(gh_calls)" "")"
run_replacement 20 "$main" "$main" "$g20" refs/heads/feature "$work/no-replacement"
check "negative control: the copy that reads no replacement passes it" \
  "$( [ "$ref_refused" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"

echo "case: a dispatch that replaces no run lands nothing, on a queue branch and beside the bases too"
REPLACES='' run_replacement 20 "$main" "$main" "$g20"
check "it passes" "$(is "$status" 0)"
check "it says why" "$(has_line "$out" "A workflow_dispatch run lands nothing on a branch, so it cannot land ahead of a priority pull request: nothing to check.")"
check "it reads no route" "$(is "$(gh_calls)" "")"

summary "the priority pull request conflict check"
