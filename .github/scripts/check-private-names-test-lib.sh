#!/usr/bin/env bash
# Sourced by the harnesses of the private-name check: check-private-names.test.sh (the rules the
# script spells and its modes), check-private-names-pr-{text,lists,reads}.test.sh (a pull request's
# text through check-pr-text.sh), check-private-names-terms.test.sh (the deployment's own term
# list, PRIVATE_NAME_TERMS) and check-private-names-audited.test.sh (the audited upstream files):
# what they read in common. It creates the run's temporary directory, tees the harness's own output
# to a log that finish_self_log scans with the guard at the end, sources bazel/sh/test-lib.sh, and
# holds the name pieces, the placeholder terms, the fixture repository and the stand-in GitHub API
# the cases share.
#
# Each case builds a miniature git repository under that directory and symlinks the real script
# into it, so the script under test is the file CI runs: it resolves its root from its own path,
# which the symlink puts at the fixture root. The names it hunts are assembled from pieces below,
# so neither this file nor a harness holds one and the check scans them like any other file.
#
# Not executable: a harness sources it after its own `set -euo pipefail` and `set +x`.
# shellcheck disable=SC2034 # the pieces, terms and paths below are the harnesses' to read

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-private-names.sh"
pr_text_script="$script_dir/check-pr-text.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Every case's stdout (echoed "case:" lines and `check`'s PASS/FAIL lines) is the harness's own
# output — the log of its Bazel target, which the ci job prints — so it is also teed to self_log,
# which finish_self_log, the last case of each harness, scans with the guard itself: a future case
# that prints an assembled form or a placeholder term turns red there, in the suite, before it ever
# reaches a real job log. `exec 3>&1 4>&2` keeps the real terminal fds reachable so the redirection
# can be undone before reading the file: a process substitution's write end must close (and its
# process be waited on) before its output is guaranteed to be flushed to disk.
self_log="$work/suite-output.log"
exec 3>&1 4>&2
exec > >(tee "$self_log") 2>&1
tee_pid=$!

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

# Scratch measurement (row 337), not for merging. --row337-hogs=<n> starts n busy loops on the
# harness's CPUs, each ending with the harness; every case, and every call of the helpers wrapped at
# the end of this file, writes a ROW337 line to the real stderr (fd 4: the test's log, not the self
# log); --row337-trace traces each bash script started after this point into
# $TEST_TMPDIR/row337-trace, and the exit writes the time, shell, line and first word of each traced
# command, gzipped and base64-encoded, on one ROW337Z line.
row337_hogs=0 row337_trace=no
for row337_arg in "$@"; do
  case $row337_arg in
    --row337-hogs=*) row337_hogs=${row337_arg#*=} ;;
    --row337-trace) row337_trace=yes ;;
  esac
done
row337_line() {
  local IFS=$'\t'
  printf 'ROW337\t%s\n' "$*" >&4
}
row337_snap() {
  local f l
  row337_t=$EPOCHREALTIME
  read -r -a f < "/proc/$$/stat"
  row337_c=$((f[15] + f[16])) row337_s=$((f[13] + f[14]))
  read -r _ _ _ _ l < /proc/loadavg
  row337_p=$l
}
row337_cpus=$(sed -n 's/^Cpus_allowed_list:[[:space:]]*//p' /proc/self/status)
row337_pids=()
for ((row337_i = 0; row337_i < row337_hogs; row337_i++)); do
  sh -c 'while kill -0 "$PPID" 2> /dev/null; do :; done' < /dev/null > /dev/null 2>&1 3>&- 4>&- &
  row337_pids+=("$!")
done
(
  while sleep 5 4>&-; do
    read -r row337_l1 _ < /proc/loadavg
    row337_line loadavg "$EPOCHREALTIME" "$row337_l1"
  done
) < /dev/null > /dev/null 2>&1 3>&- &
row337_sampler=$!
if [ "$row337_trace" = yes ]; then
  export ROW337_TRACE_DIR="$TEST_TMPDIR/row337-trace"
  mkdir -p "$ROW337_TRACE_DIR"
  cat > "$TEST_TMPDIR/row337-env.sh" << 'ENV'
exec {ROW337_FD}>> "$ROW337_TRACE_DIR/$BASHPID"
BASH_XTRACEFD=$ROW337_FD
PS4='+@${EPOCHREALTIME}@${BASHPID}@${BASH_SOURCE[0]##*/}:${LINENO}@ '
set -x
ENV
  export BASH_ENV="$TEST_TMPDIR/row337-env.sh"
fi
row337_snap
row337_line start "$row337_t" "hogs:$row337_hogs" "cpus:$row337_cpus" "$(< /proc/loadavg)" "trace:$row337_trace" \
  "self:$row337_s" "children:$row337_c" "lastpid:$row337_p" "$(getconf CLK_TCK)"
row337_exit() {
  set +e
  kill "${row337_pids[@]}" "$row337_sampler" 2> /dev/null
  row337_snap
  row337_line end "$row337_t" "$(< /proc/loadavg)" "self:$row337_s" "children:$row337_c" "lastpid:$row337_p"
  if [ "$row337_trace" = yes ]; then
    unset BASH_ENV
    row337_line trace-files "$(find "$ROW337_TRACE_DIR" -type f | wc -l)"
    printf 'ROW337Z\t' >&4
    find "$ROW337_TRACE_DIR" -type f -exec cat {} + |
      awk -F'@' '/^\++@[0-9]/ { cmd = $5; sub(/^ +/, "", cmd); split(cmd, w, " "); print $2 "\t" $3 "\t" $4 "\t" w[1] }' |
      gzip -c | base64 -w0 >&4
    printf '\n' >&4
  fi
}
trap 'row337_exit; rm -rf "$work"' EXIT
echo() {
  case ${1-} in
    "case: "*)
      row337_snap
      row337_line case "${BASH_SOURCE[1]##*/}:${BASH_LINENO[0]}" "$row337_t" "$row337_c" "$row337_s" "$row337_p" "${1#case: }"
      ;;
  esac
  builtin echo "$@"
}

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

# The term list every case runs the guard under, unless a case sets its own: placeholder terms
# standing in for the deployment's own list (PRIVATE_NAME_TERMS, an Actions secret), on a pull
# request's event. One holds regex characters, to show a term is a fixed string, and one a "/",
# standing in for an owner/repository form. Whatever list or event the job's own environment
# holds is replaced, never read: no test leg of ci.yaml holds the deployment's list.
planted="zephyr-orchard"
planted_dotted="copper.kettle"
planted_owner="lanternfish/harbor-map"
planted_terms=$(printf '%s\n' "$planted" "$planted_dotted" "$planted_owner")
export GITHUB_EVENT_NAME=pull_request
export PRIVATE_NAME_TERMS=$planted_terms
# gh-read.sh's knob for the waits of its ladder, which check-pr-text.sh also waits by before it
# reads a list again: no case waits for a read again unless it sets its own.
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

# run_check_as <event> <terms> <root> [path...]: run_check under that GITHUB_EVENT_NAME and
# PRIVATE_NAME_TERMS, where `-` leaves the variable unset (a run outside Actions, a job that maps
# no secret). With stdout_only=yes in its environment, `out` holds the script's stdout alone: the
# verdict a caller reads there, apart from the notice or warning on stderr.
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

# argv_grep <file> <log>: writes a grep for a case's PATH that appends to <log> each pattern it is
# handed on its command line (an -e or --regexp value, or the first operand when it has neither -e
# nor -f), never a file's path, then runs the grep that PATH named when argv_grep ran, with the
# same arguments. A call shaped as check-private-names.sh's search runs grep (-o and -Z) also
# appends one line, `<search grep -f>` when its patterns came from a file and `<search grep -e>`
# otherwise, so a case sees that the search itself reached this grep: the masking's own greps fill
# the log too. Both paths are written into the script as it is made, before the case puts it on
# PATH, so it never finds itself as the grep it runs.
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

# failing_git <dir> <word>...: writes <dir>/git, a git that fails as a read that breaks does when
# its arguments hold every <word>, and runs the git that PATH named when failing_git ran otherwise.
# short_git <dir>: writes <dir>/git, a git whose `log -z` exits 0 with its first record alone, as a
# read that comes back short does, and that runs that git otherwise. A case puts <dir> first on
# PATH for one run.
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

# THE PULL REQUEST'S HISTORY, for a case whose script reads git: a commit list GraphQL answers
# short. The bare repository pr_remote (`$work/remote/example/repo`, the GITHUB_SERVER_URL
# run_pr_text names) holds main and refs/pull/7/head, as GitHub's does, and serves a partial clone
# (uploadpack.allowFilter) and a commit fetched by its id (uploadpack.allowAnySHA1InWant). A case
# builds commits with git itself in the work tree pr_src, on the branch `pr`, which pr_start puts
# back on main (made, with docs/notes.md of three lines, the first time): pr_git_commit commits,
# pr_many adds many commits at once, and pr_push pushes main and the head, names the head in the
# event and in the pull request as GitHub has it now, and writes the comparison GraphQL answers
# (`$work/compare`, a page of 100 a JSON object, and `$work/pr-commits`) from git's own list of
# main..head.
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
# pr_git_commit <message>: commits what is staged, or nothing, with that message, at the date
# pr_many writes too.
pr_git_commit() {
  GIT_AUTHOR_DATE=2026-11-01T00:00:00Z GIT_COMMITTER_DATE=2026-11-01T00:00:00Z \
    pr_git commit -q --allow-empty -m "$1"
}
# pr_many <n> <message>: n more commits on the branch, each changing nothing, with that message,
# written by one git fast-import; the first names the branch's tip as its parent.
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

# write_pr_text <title> <body> <commit message> [branch] [author email] [committer email]: writes
# the fixture check-pr-text.sh reads as CI runs it. A pull_request event payload carries the head
# the run checks (its base and head sha, and its one commit). The stand-in `gh` stands in for
# GitHub's GraphQL server for the script's two queries (`gh api graphql --input -`: PrText, and
# ThreadComments for a review thread's comments past its first 20, or from their first page when
# it names no cursor, which it answers as PrText answers that page). It answers only the fields a
# round asks for (each `@include` flag), in GraphQL's own shapes, so the real filters that feed the
# required check run for real, rather than filters the stub fakes; it refuses a read of another
# repository or pull request, or one not sent as --input -. The files it answers from keep the
# REST shapes the cases write. The pull request as it is now is `$work/pull` (the event's own
# unless a case rewrites it): title, body, head.ref, base.ref and updated_at. The comparison of
# the base branch
# with the head the query names comes from `$work/compare` (one REST compare page a JSON object,
# as `gh api --paginate` prints them: each a GraphQL page, the first's total_commits the
# totalCount) when that head is the event's, and from `$work/pr-commits`, whatever head the pull
# request has by then, when it is not: a run that asked for the pull request's head rather than
# the event's would read the later commit the mid-run-push case appends there. Each commit is
# answered with its message, its author and its committer, though PrText asks for its message
# alone: a case shows the script reads neither of the others. The issue comments, reviews and
# review threads come a page of
# 100 at a time: page N of each is `$work/<list>.N` (`comments`, `reviews` or `review-comments`;
# each item in the REST shape, its id GraphQL's fullDatabaseId), the totalCount is the items of
# every page a case wrote, a next page follows while page N+1 exists, and page N's cursor is "N".
# An item of a `review-comments` page is a review thread holding that one comment or, when the
# item is a list, those comments: on the thread's first page as many as PrText asks for, then 100 a
# page. A page that is not a list is answered as it is. `$work/cut.<list>` (commits, comments,
# reviews, threads, or thread for each thread's comments) holding N makes page N say no more
# follow while the totalCount still counts every page, as GitHub's comparison does at 1000
# commits; `$work/miscount.<list>` (comments, reviews, threads, or thread for each thread's
# comments) holding N makes the first N
# answers that carry that list (for thread, PrText's that ask for the threads and every
# ThreadComments answer) report a totalCount one fewer than the items the list holds across its
# pages, as GitHub's answer did on #5960 (5 counted, 6 listed); `$work/null.thread` holding N
# answers every review thread's comments as null, no page, in the Nth answer that carries them
# (counted as for miscount.thread); `$work/base-gone` answers no base
# branch; `$work/compare-not-found` answers the comparison as GitHub answers one it cannot make,
# null with a NOT_FOUND error at its path, on which gh fails; `$work/graphql-fails` holding N
# fails the Nth GraphQL call as gh fails on an answer that carries an error; and
# `$work/graphql-rate-limited` holding `N SECONDS` answers the Nth GraphQL call as GraphQL answers
# a spent budget (HTTP 200, an error of type RATE_LIMITED, "API rate limit already exceeded", gh
# failing on it), the budget back SECONDS later, and with `N SECONDS type` the same error with
# words that name no rate limit (gh-read.sh reads neither: the rate_limit route decides). GET
# /rate_limit (`gh api rate_limit --jq <filter>`, as gh-read.sh reads it) answers that reset for
# the graphql budget at 0 until it passes, and both budgets whole otherwise. Any other call, a REST
# read among them, it refuses. A case rewrites those files, then calls run_pr_text, which runs the
# script and sets `out` and `status`; the stub logs each call it is handed to `$work/calls`, a
# GraphQL call as `graphql <operation> <variables>`. It answers only the pull request's scalar
# fields the query selects, so a field the script stops asking for is absent, as GitHub leaves it.
# The repository's history, which the script reads with git, is a bare repository under
# `$work/remote` (THE PULL REQUEST'S HISTORY above), which run_pr_text names as GITHUB_SERVER_URL.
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
  number=$(jq -r '.number // empty' <<< "$variables")
  if [ -e "$dir/compare-not-found" ] && [ "$operation" = PrText ] && [ "$(jq -r '.commits' <<< "$variables")" = true ]; then
    echo '{"data": {"repository": {"pullRequest": {"baseRef": {"compare": null}}}}, "errors": [{"type": "NOT_FOUND", "path": ["repository", "pullRequest", "baseRef", "compare"], "message": "Could not resolve to a commit."}]}'
    echo 'gh: Could not resolve to a commit.' >&2
    exit 1
  fi
  if [ "$operation" = PrText ] &&
    { [ "$(jq -c '[.owner, .repo]' <<< "$variables")" != '["example","repo"]' ] || [ "$number" != 7 ]; }; then
    echo '{"data": {"repository": null}, "errors": [{"type": "NOT_FOUND", "message": "Could not resolve to a PullRequest."}]}'
    echo 'gh: Could not resolve to a PullRequest.' >&2
    exit 1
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
# pr_commit <message> [author email] [committer email]: one commit as both routes list it.
pr_commit() {
  jq -nc --arg msg "$1" --arg author_email "${2:-dev@example.com}" \
    --arg committer_email "${3:-dev@example.com}" \
    '{commit: {message: $msg, author: {name: "Dev", email: $author_email},
               committer: {name: "Dev", email: $committer_email}}}'
}
# write_pr_event <title> <body> [branch]: the event payload and the pull request as GitHub has it
# now, with the placeholder head event-head-sha until pr_push names a commit, and no list, cut or
# failure a case wrote before.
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
# The script's git runs under no configuration of this machine (a URL rewrite, a signing
# setting), as on a runner.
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
# run_pr_text_in_job <minutes>: run_pr_text as a job's step, under a job limit of that many
# minutes (JOB_TIMEOUT_MINUTES, no step limit) and a stand-in Runner.Worker (bash under the name
# GitHub's runner starts each job as), whose start gh-read.sh reads as the job's: the job starts
# when the case does. Also sets `seconds`, the run's wall time.
mkdir -p "$work/job"
ln -s "$(command -v bash)" "$work/job/Runner.Worker"
run_pr_text_in_job() {
  local started
  : > "$work/calls"
  started=$(date +%s)
  set +e
  # `; exit $?` keeps the worker from replacing itself with the script, which would take it out
  # of the process tree the helper reads.
  out=$(env -u STEP_TIMEOUT_MINUTES JOB_TIMEOUT_MINUTES="$1" GITHUB_EVENT_PATH="$work/event.json" \
    GITHUB_REPOSITORY=example/repo GITHUB_SERVER_URL="file://$work/remote" PR_TEXT_TEST_DIR="$work" \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    PATH="$work/bin:$PATH" "$work/job/Runner.Worker" -c '"$@"; exit $?' worker "$pr_text_script" 2>&1)
  status=$?
  set -e
  seconds=$(($(date +%s) - started))
}
# app: who posted an item a case writes, unless the case says otherwise: an App installed on the
# repository, which posts as a Bot, with the association every Legion App's comments carry here.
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
# receipt <output>: the JSON object of a run's PR_TEXT_RECEIPT line.
receipt() { sed -n 's/^PR_TEXT_RECEIPT //p' <<< "$1"; }
# receipt_is <output> <mode> <rules> <updated_at>: true when the run printed one receipt, and it is
# exactly that mode's, with those rules (a JSON list), for #7 at the event's head, with that
# updated_at; false otherwise.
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
# receipts <output>: how many PR_TEXT_RECEIPT lines the run printed, so a run that must print none
# is told from one that printed one.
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

# Scratch measurement (row 337): each call of these helpers writes a ROW337 call line: its name,
# the caller's file:line, then before and after it the time, the main shell's waited children's
# CPU ticks, its own CPU ticks and the last PID the kernel gave out.
row337_wrap() {
  local name=$1
  eval "$(declare -f "$name" | sed "1s/^$name /row337_orig_$name /")"
  eval "$name() {
    local row337_at=\"\${BASH_SOURCE[1]##*/}:\${BASH_LINENO[0]}\" row337_bt row337_bc row337_bs row337_bp row337_rc
    row337_snap
    row337_bt=\$row337_t row337_bc=\$row337_c row337_bs=\$row337_s row337_bp=\$row337_p
    row337_orig_$name \"\$@\"
    row337_rc=\$?
    row337_snap
    row337_line call $name \"\$row337_at\" \"\$row337_bt\" \"\$row337_bc\" \"\$row337_bs\" \"\$row337_bp\" \\
      \"\$row337_t\" \"\$row337_c\" \"\$row337_s\" \"\$row337_p\"
    return \$row337_rc
  }"
}
for row337_f in run_pr_text run_pr_text_in_job run_check run_check_as write_pr_text pr_push pr_start pr_many \
  pr_git_commit fixture items finish_self_log; do
  row337_wrap "$row337_f"
done
