#!/usr/bin/env bash
# shellcheck disable=SC2034 # the pieces, terms and paths below are the harnesses' to read

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-private-names.sh"
pr_text_script="$script_dir/check-pr-text.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

self_log="$work/suite-output.log"
exec 3>&1 4>&2
exec > >(tee "$self_log") 2>&1
tee_pid=$!

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

command -v git > /dev/null || { echo "  FAIL: git is required" >&2; exit 1; }

repo="agent""-c"
repo_snake="agent""_c"
repo_joined="agent""c"
repo_spaced="agent"" c"
repo_en_dash="agent""–c"
repo_nonbreaking_hyphen="agent""‑c"
repo_percent_hyphen="agent""%2Dc"
nbsp=$'\xc2\xa0'
en_dash=$'\xe2\x80\x93'
key="AGENT""C"
company="traj""ectory"
company_proper="T""rajectory"
labs="labs"
internal="internal"
private_host_suffix="private.example"
example_host_suffix="example"
vendored_nats="packages/claude-envoy/dist/envoy-channel.js"
tailnet_suffix="ts.net"
tailnet_label="realtailnet"

planted="zephyr-orchard"
planted_dotted="copper.kettle"
planted_owner="lanternfish/harbor-map"
planted_terms=$(printf '%s\n' "$planted" "$planted_dotted" "$planted_owner")
export GITHUB_EVENT_NAME=pull_request
export PRIVATE_NAME_TERMS=$planted_terms
export GH_RETRY_SECONDS=0

names_planted() {
  local term
  for term in "$planted" "$planted_dotted" "$planted_owner" "${planted_owner%%/*}" "${planted_owner#*/}"; do
    if grep -q -i -F -- "$term" <<< "$1"; then
      echo true
      return
    fi
  done
  echo false
}

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/docs"
  ln -s "$check_script" "$root/.github/scripts/check-private-names.sh"
  printf '# Notes\n\nNothing private here.\n' > "$root/docs/notes.md"
  git -C "$root" init -q
  git -C "$root" add docs/notes.md
  echo "$root"
}

run_check() {
  local root=$1
  shift
  set +e
  out=$(cd "$root" && .github/scripts/check-private-names.sh "$@" 2>&1)
  status=$?
  set -e
}

run_check_as() {
  local event=$1 list=$2 root=$3
  shift 3
  set +e
  out=$(
    if [ "$event" = - ]; then unset GITHUB_EVENT_NAME; else export GITHUB_EVENT_NAME=$event; fi
    if [ "$list" = - ]; then unset PRIVATE_NAME_TERMS; else export PRIVATE_NAME_TERMS=$list; fi
    if [ "${stdout_only:-no}" = yes ]; then exec 2> /dev/null; else exec 2>&1; fi
    cd "$root" && .github/scripts/check-private-names.sh "$@"
  )
  status=$?
  set -e
}

argv_grep() {
  {
    printf '#!/usr/bin/env bash\nREAL_GREP=%q\nARGV_LOG=%q\n' "$(command -v grep)" "$2"
    cat <<'GREP'
skip=no explicit=no operand=no only=no null=no from=-e
for a in "$@"; do
  if [ "$skip" = pattern ]; then printf '%s\n' "$a" >> "$ARGV_LOG"; skip=no; continue; fi
  if [ "$skip" = yes ]; then skip=no; continue; fi
  case $a in
    -e | --regexp) skip=pattern; explicit=yes ;;
    --regexp=*) printf '%s\n' "${a#--regexp=}" >> "$ARGV_LOG"; explicit=yes ;;
    -f | --file) skip=yes; explicit=yes; from=-f ;;
    --file=*) explicit=yes; from=-f ;;
    -m | -A | -B | -C) skip=yes; explicit=yes ;;
    -o) only=yes ;;
    -Z) null=yes ;;
    -*) ;;
    *) if [ "$explicit" = no ] && [ "$operand" = no ]; then printf '%s\n' "$a" >> "$ARGV_LOG"; fi; operand=yes ;;
  esac
done
if [ "$only" = yes ] && [ "$null" = yes ]; then printf '<search grep %s>\n' "$from" >> "$ARGV_LOG"; fi
exec "$REAL_GREP" "$@"
GREP
  } > "$1"
  chmod +x "$1"
}

failing_git() {
  local dir=$1
  shift
  mkdir -p "$dir"
  {
    printf '#!/usr/bin/env bash\nREAL_GIT=%q\nWORDS=(' "$(command -v git)"
    printf ' %q' "$@"
    printf ' )\n'
    cat <<'GIT'
for word in "${WORDS[@]}"; do
  found=no
  for a in "$@"; do if [ "$a" = "$word" ]; then found=yes; fi; done
  [ "$found" = yes ] || exec "$REAL_GIT" "$@"
done
echo "fatal: the case refuses this read" >&2
exit 128
GIT
  } > "$dir/git"
  chmod +x "$dir/git"
}
short_git() {
  mkdir -p "$1"
  {
    printf '#!/usr/bin/env bash\nREAL_GIT=%q\n' "$(command -v git)"
    cat <<'GIT'
log=no null=no
for a in "$@"; do case $a in log) log=yes ;; -z) null=yes ;; esac; done
[ "$log" = yes ] && [ "$null" = yes ] || exec "$REAL_GIT" "$@"
"$REAL_GIT" "$@" | { IFS= read -r -d '' record; printf '%s\0' "$record"; cat > /dev/null; }
GIT
  } > "$1/git"
  chmod +x "$1/git"
}

pr_src="$work/pr-src"
pr_remote="$work/remote/example/repo"
pr_git() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -C "$pr_src" -c user.name=Dev \
    -c user.email=dev@example.com "$@"
}
pr_init() {
  [ ! -d "$pr_src/.git" ] || return 0
  mkdir -p "$pr_src/docs" "$work/remote/example"
  pr_git init -q -b main
  printf '# Notes\n\nNothing private here.\n' > "$pr_src/docs/notes.md"
  pr_git add docs/notes.md
  pr_git_commit "main, its tip"
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git clone -q --bare "$pr_src" "$pr_remote"
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -C "$pr_remote" config uploadpack.allowFilter true
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -C "$pr_remote" config uploadpack.allowAnySHA1InWant true
}
pr_start() {
  pr_init
  pr_git checkout -q -f -B pr main
  pr_git clean -q -f -d -x
}
pr_git_commit() {
  GIT_AUTHOR_DATE=2026-11-01T00:00:00Z GIT_COMMITTER_DATE=2026-11-01T00:00:00Z \
    pr_git commit -q --allow-empty -m "$1"
}
pr_many() {
  local n=$1 message=$2 i bytes when parent
  bytes=$(printf '%s\n' "$message" | LC_ALL=C wc -c)
  when=$(date -u -d 2026-11-01T00:00:00Z +%s)
  parent=$(pr_git rev-parse HEAD)
  for ((i = 0; i < n; i++)); do
    printf 'commit refs/heads/pr\ncommitter Dev <dev@example.com> %s +0000\ndata %d\n%s\n' \
      "$when" "$bytes" "$message"
    if [ "$i" -eq 0 ]; then printf 'from %s\n' "$parent"; fi
    printf '\n'
  done | pr_git fast-import --quiet
  pr_git reset -q --hard pr
}
pr_push() {
  local head
  head=$(pr_git rev-parse HEAD)
  pr_git push -q --force "$pr_remote" main HEAD:refs/pull/7/head
  jq --arg head "$head" '.pull_request.head.sha = $head' "$work/event.json" > "$work/event.next"
  mv "$work/event.next" "$work/event.json"
  jq --arg head "$head" '.head.sha = $head' "$work/pull" > "$work/pull.next"
  mv "$work/pull.next" "$work/pull"
  pr_git log -z --reverse --format='%B' main..HEAD > "$work/git-log"
  jq -R -s 'def chomp: if endswith("\n") then .[:-1] | chomp else . end;
    [split("\u0000")[:-1][] | {commit: {message: chomp, author: {name: "Dev", email: "dev@example.com"},
      committer: {name: "Dev", email: "dev@example.com"}}}]' "$work/git-log" > "$work/pr-commits"
  jq -c '. as $all | [range(0; ([length, 1] | max); 100) as $i
    | {total_commits: ($all | length), commits: $all[$i:$i + 100]}][]' "$work/pr-commits" \
    > "$work/compare"
}

mkdir -p "$work/bin"
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
dir=$PR_TEXT_TEST_DIR
if [ "$1 $2" = "api graphql" ]; then
  # gh-read.sh calls once more after a wait, so the script sends the request as a file; `-` (one
  # stdin, read once) is answered too, so a script from before that reads the same rows.
  [ "$3" = --input ] && [ $# -eq 4 ] || { echo "graphql read not sent as --input <file>: $*" >&2; exit 3; }
  if [ "$4" = - ]; then request=$(cat); else request=$(cat "$4"); fi
  operation=$(jq -r '.operationName' <<< "$request")
  variables=$(jq -c '.variables' <<< "$request")
  printf 'graphql %s %s\n' "$operation" "$variables" >> "$dir/calls"
  if [ -e "$dir/graphql-fails" ] && [ "$(grep -c '^graphql ' "$dir/calls")" -eq "$(< "$dir/graphql-fails")" ]; then
    echo '{"data": null, "errors": [{"message": "Something went wrong while executing your query."}]}'
    echo 'gh: Something went wrong while executing your query.' >&2
    exit 1
  fi
  if [ -e "$dir/graphql-rate-limited" ]; then
    read -r nth seconds words < "$dir/graphql-rate-limited"
    if [ "$(grep -c '^graphql ' "$dir/calls")" -eq "$nth" ]; then
      echo $(($(date +%s) + seconds)) > "$dir/rate-reset"
      message='API rate limit already exceeded for installation ID 1.'
      [ "${words:-}" != type ] || message='Something went wrong while executing your query.'
      jq -nc --arg message "$message" '{data: null, errors: [{type: "RATE_LIMITED", message: $message}]}'
      echo "gh: $message" >&2
      exit 1
    fi
  fi
  # A read of a pull request other than #7, N, is answered from `$dir/pr.N`, which a case lays out
  # as it lays out `$dir` for #7 (event.json, pull, compare, pr-commits and the lists); the call is
  # logged in `$dir/calls` above all the same. A read of any other pull request is refused.
  number=$(jq -r '.number // empty' <<< "$variables")
  if [ -n "$number" ] && [ "$number" != 7 ] && [ -d "$dir/pr.$number" ]; then
    dir="$dir/pr.$number"
  fi
  if [ -e "$dir/compare-not-found" ] && [ "$operation" = PrText ] && [ "$(jq -r '.commits' <<< "$variables")" = true ]; then
    echo '{"data": {"repository": {"pullRequest": {"baseRef": {"compare": null}}}}, "errors": [{"type": "NOT_FOUND", "path": ["repository", "pullRequest", "baseRef", "compare"], "message": "Could not resolve to a commit."}]}'
    echo 'gh: Could not resolve to a commit.' >&2
    exit 1
  fi
  if { [ "$operation" = PrText ] || [ "$operation" = QueuedPull ]; } &&
    { [ "$(jq -c '[.owner, .repo]' <<< "$variables")" != '["example","repo"]' ] ||
      { [ "$number" != 7 ] && [ "$dir" = "$PR_TEXT_TEST_DIR" ]; }; }; then
    echo '{"data": {"repository": null}, "errors": [{"type": "NOT_FOUND", "message": "Could not resolve to a PullRequest."}]}'
    echo 'gh: Could not resolve to a PullRequest.' >&2
    exit 1
  fi
  # find-pr-payload.sh's read of a pull request a merge group lands: its number and the base and
  # head sha of its event.
  if [ "$operation" = QueuedPull ]; then
    jq -c --argjson number "$number" \
      '{data: {repository: {pullRequest: {number: $number, baseRefOid: .pull_request.base.sha,
        headRefOid: .pull_request.head.sha}}}}' "$dir/event.json"
    exit
  fi
  # The fixtures go to jq as files: a list of 1000 commits is longer than one argument may be.
  answer_dir=$(mktemp -d)
  trap 'rm -rf "$answer_dir"' EXIT
  # pages <list>: the pages a case wrote for that list, <list>.1, <list>.2, …, as one JSON list.
  pages() {
    local n=1
    while [ -e "$dir/$1.$n" ]; do cat "$dir/$1.$n"; n=$((n + 1)); done | jq -s '.'
  }
  for list in comments reviews review-comments; do pages "$list" > "$answer_dir/$list"; done
  cuts='{}'
  for list in commits comments reviews threads thread; do
    if [ -e "$dir/cut.$list" ]; then
      cuts=$(jq -c --arg list "$list" --argjson n "$(< "$dir/cut.$list")" '.[$list] = $n' <<< "$cuts")
    fi
  done
  # The lists whose totals this answer counts one short (miscount.<list>), by the answers that
  # carry each so far, this one included: the call is logged above before it is answered.
  miscounts='{}'
  for list in comments reviews threads thread; do
    [ -e "$dir/miscount.$list" ] || continue
    if [ "$list" = thread ]; then
      answers=$(grep -c -e '^graphql PrText .*"threads":true' -e '^graphql ThreadComments ' \
        "$dir/calls")
    else
      answers=$(grep -c "^graphql PrText .*\"$list\":true" "$dir/calls")
    fi
    if [ "$answers" -le "$(< "$dir/miscount.$list")" ]; then
      miscounts=$(jq -c --arg list "$list" '.[$list] = true' <<< "$miscounts")
    fi
  done
  # Whether this answer gives each review thread's comments as null (null.thread), counted by the
  # answers that carry them as miscount.thread counts them.
  null_thread=false
  if [ -e "$dir/null.thread" ] && [ "$(grep -c -e '^graphql PrText .*"threads":true' \
    -e '^graphql ThreadComments ' "$dir/calls")" -eq "$(< "$dir/null.thread")" ]; then
    null_thread=true
  fi
  if [ "$(jq -r '.head' <<< "$variables")" = "$(jq -r '.pull_request.head.sha' "$dir/event.json")" ]; then
    jq -s '.' "$dir/compare" > "$answer_dir/compare"
  else
    jq -s '[{total_commits: (.[0] | length), commits: .[0]}]' "$dir/pr-commits" > "$answer_dir/compare"
  fi
  # The size of a review thread's first page of comments is the one PrText asks for, kept for the
  # ThreadComments reads that follow it.
  if [ "$operation" = PrText ]; then
    jq -r '[.query | capture("reviewThreads\\((.|\\n)*?comments\\(first: (?<n>[0-9]+)\\)")][0].n // "100"' \
      <<< "$request" > "$dir/thread-first"
  fi
  jq -n --argjson v "$variables" --arg operation "$operation" --slurpfile pull "$dir/pull" \
    --arg q "$(jq -r '.query' <<< "$request")" \
    --slurpfile compare "$answer_dir/compare" \
    --slurpfile comments "$answer_dir/comments" --slurpfile reviews "$answer_dir/reviews" \
    --slurpfile threads "$answer_dir/review-comments" --argjson cut "$cuts" \
    --argjson miscount "$miscounts" \
    --argjson null_thread "$null_thread" \
    --argjson first "$(cat "$dir/thread-first" 2> /dev/null || echo 100)" \
    --argjson base_gone "$([ -e "$dir/base-gone" ] && echo true || echo false)" '
    def item: {fullDatabaseId: (.id | if type == "number" then tostring else . end), body,
      authorAssociation: .author_association,
      author: (if .user == null then null else {__typename: .user.type, login: .user.login} end)};
    def commit: {message: .commit.message, author: (.commit.author | {name, email}),
      committer: (.commit.committer | {name, email})};
    # page($pages; $after; $cut; $total; f): the page after cursor $after of $pages, each node
    # mapped by f.
    def page($pages; $after; $cut; $total; f):
      (if $after == null then 1 else ($after | tonumber) + 1 end) as $n
      | ($pages[$n - 1] // []) as $nodes
      | {totalCount: $total,
         pageInfo: {hasNextPage: ($n < ($pages | length) and ($cut == null or $n < $cut)), endCursor: "\($n)"},
         nodes: (if ($nodes | type) == "array" then [$nodes[] | f] else $nodes end)};
    def total($pages): [$pages[] | if type == "array" then length else 0 end] | add // 0;
    # miscounted($list): a total, one fewer where this answer counts that list short.
    def miscounted($list): if $miscount[$list] then . - 1 else . end;
    # thread_pages: the comments of a thread as GitHub pages them for the script: as many as PrText
    # asks for on its first page ($first), then 100 a page.
    def thread_pages: [.[0:$first]] + [range($first; length; 100) as $i | .[$i:$i + 100]];
    def thread_comments: if type == "array" then . else [.] end;
    $compare[0] as $compare | $comments[0] as $comments
    | $reviews[0] as $reviews | $threads[0] as $threads
    | ($threads | to_entries | map((.key + 1) as $n | .value
      | if type == "array" then
          [to_entries[] | .key as $i | .value | thread_comments as $all
            | {id: "thread-\($n)-\($i)", comments: (if $null_thread then null else
                page($all | thread_pages; null; $cut.thread; $all | length | miscounted("thread"); item)
              end)}]
        else . end)) as $thread_pages
    | if $operation == "ThreadComments" then
        ($v.thread | capture("^thread-(?<n>[0-9]+)-(?<i>[0-9]+)$")? // null) as $t
        | if $t == null then {data: {node: null}} else
            ($threads[($t.n | tonumber) - 1][$t.i | tonumber] | thread_comments) as $all
            | {data: {node: {comments: (if $null_thread then null else
                page($all | thread_pages; $v.after; $cut.thread; $all | length | miscounted("thread"); item)
              end)}}}
          end
      else
        $pull[0] as $pull
        | {data: {repository: {pullRequest: (
    (if $v.full then {title: $pull.title, body: ($pull.body // ""), headRefName: $pull.head.ref,
                baseRefName: ($pull.base.ref // "main"), updatedAt: $pull.updated_at}
                | with_entries(select(.key as $k | $q | test("(^|[^A-Za-z])" + $k + "([^A-Za-z]|$)")))
              else {} end)
            + {baseRef: (if $base_gone then null else
                (if $v.commits then {compare:
                    {commits: page([$compare[] | .commits]; $v.commitsAfter; $cut.commits;
                      $compare[0].total_commits; commit)}} else {} end)
              end)}
            + (if $v.comments then {comments: page($comments; $v.commentsAfter; $cut.comments;
                total($comments) | miscounted("comments"); item)}
              else {} end)
            + (if $v.reviews then {reviews: page($reviews; $v.reviewsAfter; $cut.reviews;
                total($reviews) | miscounted("reviews"); item)}
              else {} end)
            + (if $v.threads then {reviewThreads: page($thread_pages; $v.threadsAfter; $cut.threads;
                total($threads) | miscounted("threads"); .)}
              else {} end)
          )}}}
      end'
  exit
fi
printf '%s\n' "$*" >> "$dir/calls"
case "$1 $2" in
  "api rate_limit")
    [ "$3" = --jq ] && [ $# -eq 4 ] || { echo "rate_limit read with no --jq filter: $*" >&2; exit 3; }
    now=$(date +%s) reset=$((now + 3600)) remaining=5000
    if [ -e "$dir/rate-reset" ] && [ "$(< "$dir/rate-reset")" -gt "$now" ]; then
      reset=$(< "$dir/rate-reset") remaining=0
    fi
    jq -n --argjson reset "$reset" --argjson remaining "$remaining" --argjson now "$now" \
      '{resources: {core: {limit: 15000, remaining: 15000, reset: ($now + 3600)},
        graphql: {limit: 10000, remaining: $remaining, reset: $reset}}}' | jq -r "$4" ;;
  *) echo "unexpected gh call: $*" >&2; exit 3 ;;
esac
GH
chmod +x "$work/bin/gh"
pr_commit() {
  jq -nc --arg msg "$1" --arg author_email "${2:-dev@example.com}" \
    --arg committer_email "${3:-dev@example.com}" \
    '{commit: {message: $msg, author: {name: "Dev", email: $author_email},
               committer: {name: "Dev", email: $committer_email}}}'
}
write_pr_event() {
  local title=$1 body=$2 branch=${3:-fix/keep-the-order}
  printf '%s' "$body" > "$work/pr-body"
  jq -n --arg title "$title" --arg branch "$branch" --rawfile body "$work/pr-body" \
    '{pull_request: {number: 7, title: $title, commits: 1,
                      head: {ref: $branch, sha: "event-head-sha"}, base: {sha: "base-sha"},
                      body: (if $body == "" then null else $body end),
                      updated_at: "2026-12-18T09:30:00Z"}}' \
    > "$work/event.json"
  jq '.pull_request' "$work/event.json" > "$work/pull"
  rm -f "$work"/comments.* "$work"/reviews.* "$work"/review-comments.* \
    "$work"/cut.* "$work/base-gone" "$work/compare" "$work/pr-commits" \
    "$work/compare-not-found" "$work/graphql-fails" "$work/graphql-rate-limited" \
    "$work/rate-reset" "$work"/miscount.* "$work/null.thread"
}
write_pr_text() {
  local commit
  write_pr_event "$1" "$2" "${4:-fix/keep-the-order}"
  commit=$(pr_commit "$3" "${5:-}" "${6:-}")
  jq -nc --argjson commit "$commit" '{total_commits: 1, commits: [$commit]}' > "$work/compare"
  jq -nc --argjson commit "$commit" '[$commit]' > "$work/pr-commits"
}
run_pr_text() {
  if [ $# -gt 0 ]; then write_pr_text "$@"; fi
  : > "$work/calls"
  set +e
  out=$(GITHUB_EVENT_PATH="$work/event.json" GITHUB_REPOSITORY=example/repo \
    GITHUB_SERVER_URL="file://$work/remote" PR_TEXT_TEST_DIR="$work" PATH="$work/bin:$PATH" \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 "$pr_text_script" 2>&1)
  status=$?
  set -e
}
mkdir -p "$work/job"
ln -s "$(command -v bash)" "$work/job/Runner.Worker"
run_pr_text_in_job() {
  local started
  : > "$work/calls"
  started=$(date +%s)
  set +e
  out=$(env -u STEP_TIMEOUT_MINUTES JOB_TIMEOUT_MINUTES="$1" GITHUB_EVENT_PATH="$work/event.json" \
    GITHUB_REPOSITORY=example/repo GITHUB_SERVER_URL="file://$work/remote" PR_TEXT_TEST_DIR="$work" \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    PATH="$work/bin:$PATH" "$work/job/Runner.Worker" -c '"$@"; exit $?' worker "$pr_text_script" 2>&1)
  status=$?
  set -e
  seconds=$(($(date +%s) - started))
}
app='{"user": {"login": "dev-app[bot]", "type": "Bot"}, "author_association": "CONTRIBUTOR"}'
items() {
  local list='[]'
  while [ $# -gt 0 ]; do
    list=$(jq -c --argjson id "$1" --arg body "$2" --argjson author "$app" \
      '. + [{id: $id, body: $body} + $author]' <<< "$list")
    shift 2
  done
  printf '%s\n' "$list"
}
by() {
  local filter='map(author)'
  if [ $# -gt 4 ]; then filter=".[$5] |= author"; fi
  jq -c --arg login "$1" --arg type "$2" --arg association "$3" \
    "def author: .user = {login: \$login, type: \$type} | .author_association = \$association; $filter" \
    "$4" > "$4.next"
  mv "$4.next" "$4"
}

clean_pr() { write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"; }
receipt() { sed -n 's/^PR_TEXT_RECEIPT //p' <<< "$1"; }
receipt_is() {
  if [ "$(grep -c '^PR_TEXT_RECEIPT ' <<< "$1" || true)" = 1 ] &&
    jq -e --arg mode "$2" --argjson rules "$3" --arg at "$4" \
      '. == {mode: $mode, rules: $rules, pull_request: 7, head_sha: "event-head-sha", updated_at: $at}' \
      <<< "$(receipt "$1")" > /dev/null 2>&1; then
    echo true
  else
    echo false
  fi
}
receipts() { grep -c '^PR_TEXT_RECEIPT ' <<< "$1" || true; }

finish_self_log() {
  local suite_status=0
  echo "case: the suite's own output never names a private thing"
  exec 1>&3 2>&4
  wait "$tee_pid" 2> /dev/null || true
  "$check_script" "$self_log" > /dev/null 2>&1 || suite_status=$?
  check "the suite's own PASS/FAIL log passes the guard, its placeholder terms included" \
    "$(is "$suite_status" 0)"
}
