#!/usr/bin/env bash
set -eo pipefail

command_text() { local s=$1; s=${s//'%'/%25}; s=${s//$'\r'/%0D}; printf '%s' "${s//$'\n'/%0A}"; }
notice() { printf '::notice title=No Dispatch results::%s\n' "$(command_text "$1")"; }
stop() { notice "$1"; exit 0; }
error() { printf '::error title=Dispatch results not written::%s\n' "$(command_text "$1")"; }
fail() { error "$1"; exit 1; }
repo_file() { local path=${1#"$GITHUB_REPOSITORY/"}; path=${path%@*}; [ "$path" != "$1" ] && printf '%s' "$path"; }
trimmed() {
  local line
  while IFS= read -r line; do
    line=${line#"${line%%[![:space:]]*}"}
    line=${line%"${line##*[![:space:]]}"}
    [ -z "$line" ] || printf '%s\n' "$line"
  done <<<"$1"
}
# Build the reporting command with Bazel on its test legs, or with the calling job's Go caches.
build() {
  if [ "$USE_BAZEL_BUILD" = true ]; then
    bash "$GITHUB_ACTION_PATH/../../scripts/build-ci-report-tool.sh" "$1" "$work/bin"
  else
    bash "$GITHUB_ACTION_PATH/../../scripts/build-envoy-command.sh" \
      "$work/bin" "$(go env GOMODCACHE)" "$(go env GOCACHE)" "./cmd/$1"
  fi
}

# The same plan runs in a separate process group when Bazel needs a share of the step's time.
plan_spec() {
  local commit=$1 job_workflow_sha=$2 workflow_path=$3 name=$4 sha checks
  for sha in "$commit" "$job_workflow_sha"; do
    git cat-file -e "$sha^{commit}" 2>/dev/null || git fetch --quiet --no-tags --depth=1 origin "$sha" || {
      fail "the commit $sha is not in the checkout, and git cannot fetch it from origin"
    }
  done
  git show "$job_workflow_sha:$workflow_path" > "$work/workflow.yaml" ||
    fail "$workflow_path cannot be read at $job_workflow_sha"
  if ! git cat-file -e "$commit:.dispatch/spec" 2>/dev/null; then
    printf '%s' "no check of .dispatch/spec at $commit names the job of the check run $name, so nothing is written" > "$work/spec-stop"
    return
  fi
  git archive "$commit" .dispatch/spec | tar -x -C "$work/spec-tree"
  build spec-check
  checks=$("$work/bin/spec-check" checks --dir "$work/spec-tree/.dispatch/spec" --check-run-name "$name" --workflow "$work/workflow.yaml" 2>"$work/spec-check.stderr") || {
    cat "$work/spec-check.stderr" >&2
    fail "spec-check could not list the checks of the check run $name at $commit"
  }
  cat "$work/spec-check.stderr" >&2
  if [ "$checks" = '[]' ]; then
    if [ -s "$work/spec-check.stderr" ]; then
      printf '%s' "spec-check maps the check run $name to no job of $workflow_path at $job_workflow_sha, so nothing is written: $(<"$work/spec-check.stderr")"
    else
      printf '%s' "no check of .dispatch/spec at $commit names the job of the check run $name, so nothing is written"
    fi > "$work/spec-stop"
  fi
}

work=$RUNNER_TEMP/dispatch-results
if [ "${1:-}" = spec ]; then
  shift
  set -E
  # Keep annotations out of stdout captured by commands in the spec plan.
  trap 'error "Spec planning failed (exit $?): $BASH_COMMAND" >&2' ERR
  plan_spec "$@"
  exit
fi

# The report deadline counts from before any admission or preparation work.
started=$(date +%s)

if [ -n "$REPORT" ] && [ -n "$OUTCOMES" ]; then
  fail "the action takes the input report or the input outcomes, not both"
fi
if [ -n "$BAZEL_SELECTION" ] && [ -n "$REPORT$OUTCOMES$BAZEL_RESULTS" ]; then
  fail "the input bazel-selection takes no other input of report, outcomes and bazel-results"
fi
if [ -z "$REPORT$OUTCOMES$BAZEL_RESULTS$BAZEL_SELECTION" ]; then
  fail "the action takes the input report, outcomes, bazel-results or bazel-selection"
fi
if [ -n "$BAZEL_RESULTS" ] && [ -z "$UNIT" ]; then
  fail "the input bazel-results needs the input unit, the job whose invocations it names"
fi
if [ -n "$BAZEL_RESULTS$BAZEL_SELECTION" ] && ! [[ ${STEP_TIMEOUT_MINUTES:-} =~ ^[1-9][0-9]*$ ]]; then
  fail "bazel-results and bazel-selection need the calling step's timeout-minutes in STEP_TIMEOUT_MINUTES, from which ci-report's total deadline is set"
fi
case $GITHUB_EVENT_NAME in
pull_request | merge_group | schedule) ;;
push)
  case ${GITHUB_REF:-} in
  refs/heads/automation/merge-bot/*) ;;
  *) stop "this run is a push of ${GITHUB_REF:-no ref}, and Dispatch takes the results of a push of the merge bot's staging branches, refs/heads/automation/merge-bot/*, alone, so nothing is written" ;;
  esac
  ;;
*) stop "this run's event is $GITHUB_EVENT_NAME, and Dispatch takes the results of a pull_request, merge_group or schedule run, or a push of the merge bot's staging branches, alone, so nothing is written" ;;
esac
# A pull request's run tests its head merged into its base, and Dispatch takes the results
# of a pull request into the repository's default branch alone. The event's payload names
# both; a payload that names neither is no run of GitHub's.
if [ "$GITHUB_EVENT_NAME" = pull_request ]; then
  default_branch=$(jq -r '.repository.default_branch // empty' "$GITHUB_EVENT_PATH" 2>/dev/null) ||
    fail "the event payload at GITHUB_EVENT_PATH does not read as JSON"
  base=$(jq -r '.pull_request.base.ref // empty' "$GITHUB_EVENT_PATH")
  [ -n "$default_branch" ] || fail "the event payload names no default branch of the repository"
  [ -n "$base" ] || fail "the event payload names no base of the pull request"
  if [ "$base" != "$default_branch" ]; then
    stop "this pull request's base is $base, and Dispatch takes the results of a pull request into $default_branch, the repository's default branch, alone, so nothing is written"
  fi
fi
if [ -z "${ACTIONS_ID_TOKEN_REQUEST_URL:-}" ]; then
  stop "the runner gives this job no GitHub OIDC token (a fork's pull request, or a job without id-token: write), so nothing is written"
fi
# Each string value of a config that reads as JSON is masked, one line of it a mask, before
# any line that could print one, and so is its url with every trailing slash removed, the
# form the dispatch client may print on a failed write; jq's own words go nowhere, since
# they can quote the text it read. The config is checked only once something is due to be
# written (below), so a job with nothing to report stops whatever its caller passes.
if values=$(jq -r '.. | strings' <<<"$CONFIG" 2>/dev/null); then
  while IFS= read -r value; do
    [ -z "$value" ] || printf '::add-mask::%s\n' "$(command_text "$value")"
  done <<<"$values"
  url=$(jq -r '(try .url catch null) | strings' <<<"$CONFIG" 2>/dev/null) || url=
  masked_url=$url
  while [[ $masked_url == */ ]]; do masked_url=${masked_url%/}; done
  if [ -n "$masked_url" ] && [ "$masked_url" != "$url" ]; then
    printf '::add-mask::%s\n' "$(command_text "$masked_url")"
  fi
fi
if [ "$GITHUB_EVENT_NAME" = pull_request ]; then
  if [ "$(jq -r '.pull_request.head.repo.full_name // empty' "$GITHUB_EVENT_PATH")" != "$GITHUB_REPOSITORY" ]; then
    stop "the pull request head is not from this repository, so nothing is written"
  fi
  if [ "$(jq -r '.pull_request.draft' "$GITHUB_EVENT_PATH")" != false ]; then
    stop "the pull request is not ready for review, so nothing is written"
  fi
fi
check_run_unit_dirs=()
if [ -n "$BAZEL_RESULTS_CHECK_RUN_UNIT" ]; then
  mapfile -t bazel_dirs < <(trimmed "$BAZEL_RESULTS")
  mapfile -t check_run_unit_dirs < <(trimmed "$BAZEL_RESULTS_CHECK_RUN_UNIT")
  for directory in "${check_run_unit_dirs[@]}"; do
    for captured in "${bazel_dirs[@]}"; do
      if [ "$directory" = "$captured" ]; then
        continue 2
      fi
    done
    fail "bazel-results-check-run-unit names $directory, which is not in bazel-results"
  done
fi
rm -rf "$work"
mkdir -p "$work/spec-tree"
printf '%s' "$started" > "$work/started"
spec=false
# Each line of report is a path or a glob pattern, and each regular file it matches is one
# report, in the order of the lines and, within a pattern, in the order bash sorts its
# matches. A job that wrote no report has no spec result to write.
if [ -n "$REPORT" ]; then
  shopt -s nullglob
  # matches prints each regular file the pattern $1 matches, each ended by a NUL.
  matches() {
    local IFS= file
    for file in $1; do
      [ ! -f "$file" ] || printf '%s\0' "$file"
    done
  }
  patterns=() reports=()
  while IFS= read -r pattern; do
    patterns+=("$pattern")
    mapfile -d '' -t -O "${#reports[@]}" reports < <(matches "$pattern")
  done < <(trimmed "$REPORT")
  if [ "${#reports[@]}" -eq 0 ]; then
    printf -v listed '%s, ' "${patterns[@]}"
    printf '::warning title=No Dispatch results::%s\n' "$(command_text "no file matches the input report (${listed%, }), so this job wrote no go test report and no spec check result is written")"
    # A leg whose runs started no Bazel test names no invocation either: it stops here.
    [ -n "$(trimmed "$BAZEL_RESULTS")" ] || exit 0
  else
    printf '%s\0' "${reports[@]}" > "$work/reports"
    spec=true
  fi
elif [ -n "$OUTCOMES" ]; then
  spec=true
fi
bazel=false
if [ -n "$BAZEL_RESULTS" ]; then
  trimmed "$BAZEL_RESULTS" | tr '\n' '\0' > "$work/bazel-results"
  [ ! -s "$work/bazel-results" ] || bazel=true
fi
if [ "${#check_run_unit_dirs[@]}" -gt 0 ]; then
  printf '%s\0' "${check_run_unit_dirs[@]}" > "$work/bazel-results-check-run-unit"
fi
if [ -n "$BAZEL_SELECTION" ]; then
  if [ ! -f "$BAZEL_SELECTION" ]; then
    if [ -n "${SELECTION_DOWNLOAD_OUTCOME:-}" ] && [ "$SELECTION_DOWNLOAD_OUTCOME" != success ]; then
      fail "the download of this run's selection snapshot ended $SELECTION_DOWNLOAD_OUTCOME, so no snapshot is at $BAZEL_SELECTION and Dispatch gets none from this run"
    fi
    stop "the selection job wrote no snapshot at $BAZEL_SELECTION, so this run's selection made no nonselection claim and nothing is written"
  fi
  bazel=true
fi
# A caller whose expressions named no invocation (a leg whose part held no test, so no run
# started Bazel) and no spec check has nothing to write.
if [ "$spec" = false ] && [ "$bazel" = false ]; then
  stop "this job started no Bazel test and names no spec check report, so nothing is written"
fi
# The step reads only the token's claims, so it asks for GitHub's default audience: the
# config, which names the audience Dispatch takes, is checked only once something is due,
# and the step report asks for a token of that audience for the writes.
answer=$(curl --silent --show-error --fail-with-body --max-time 30 --retry 2 --header @- \
  "$ACTIONS_ID_TOKEN_REQUEST_URL" <<<"Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN") ||
  fail "GitHub's token endpoint refused the job's token: $answer"
token=$(jq -r '.value // empty' <<<"$answer")
[ -n "$token" ] || fail "GitHub's token endpoint answered no token"
echo "::add-mask::$token"
payload=$(cut -d. -f2 <<<"$token" | tr -- '-_' '+/')
case $((${#payload} % 4)) in 2) payload+='==' ;; 3) payload+='=' ;; esac
claims=$(base64 -d <<<"$payload") || fail "the job's token holds no payload GitHub writes"
# The run the token names, in one line and never the token.
run_named=$(jq -r '"event_name=\(.event_name) ref=\(.ref) base_ref=\(.base_ref) sha=\(.sha) workflow_ref=\(.workflow_ref) job_workflow_ref=\(.job_workflow_ref) job_workflow_sha=\(.job_workflow_sha) check_run_id=\(.check_run_id)"' <<<"$claims" 2>/dev/null) ||
  fail "the job's token holds no payload GitHub writes"
printf '::notice title=The run the job token names::%s\n' "$(command_text "$run_named")"
check_run=$(jq -r '.check_run_id // empty' <<<"$claims")
job_workflow_ref=$(jq -r '.job_workflow_ref // empty' <<<"$claims")
job_workflow_sha=$(jq -r '.job_workflow_sha // empty' <<<"$claims")
[[ $check_run =~ ^[1-9][0-9]*$ ]] || fail "the job's token names no check run ($check_run)"
commit_id='^([0-9a-f]{40}|[0-9a-f]{64})$'
[[ $job_workflow_sha =~ $commit_id ]] || fail "the job's token names no commit of its workflow file ($job_workflow_sha)"
workflow_path=$(repo_file "$job_workflow_ref") || fail "the job's workflow file, $job_workflow_ref, is no file of $GITHUB_REPOSITORY"
# Dispatch takes the results of a run that entered through ci.yaml at the run's own ref: a
# run of any other file that calls the job's file stops here, before any build, install or
# join.
ref=$(jq -r '.ref // empty' <<<"$claims")
workflow_ref=$(jq -r '.workflow_ref // empty' <<<"$claims")
if [ "$workflow_ref" != "$GITHUB_REPOSITORY/.github/workflows/ci.yaml@$ref" ]; then
  stop "this run entered through $workflow_ref, and Dispatch takes the results of a $GITHUB_EVENT_NAME run of $GITHUB_REPOSITORY/.github/workflows/ci.yaml@$ref alone, so nothing is written"
fi
run=$(curl --silent --show-error --fail-with-body --max-time 30 --retry 2 --header @- \
  --header 'Accept: application/vnd.github+json' "$GITHUB_API_URL/repos/$GITHUB_REPOSITORY/check-runs/$check_run" \
  <<<"Authorization: Bearer $GITHUB_TOKEN") || fail "GitHub's API refused the read of check run $check_run: $run"
name=$(jq -r '.name // empty' <<<"$run")
commit=$(jq -r '.head_sha // empty' <<<"$run")
[ -n "$name" ] && [[ $commit =~ $commit_id ]] || fail "GitHub's API gives check run $check_run no name and head_sha: $run"

spec_failed=false
if [ "$spec" = true ]; then
  spec_args=(bash "$GITHUB_ACTION_PATH/plan.sh" spec "$commit" "$job_workflow_sha" "$workflow_path" "$name")
  spec_status=0
  if [ "$bazel" = true ]; then
    remaining=$((started + STEP_TIMEOUT_MINUTES * 60 / 5 - $(date +%s) - 2))
    if [ "$remaining" -le 0 ]; then
      spec_status=124
    else
      timeout --kill-after=1s "${remaining}s" "${spec_args[@]}" || spec_status=$?
    fi
    if [ "$spec_status" -eq 124 ] || [ "$spec_status" -eq 137 ]; then
      error "spec planning exceeded its time budget or was killed"
    fi
  else
    "${spec_args[@]}" || spec_status=$?
  fi
  if [ "$spec_status" -ne 0 ]; then
    [ "$bazel" = true ] || exit "$spec_status"
    spec=false
    spec_failed=true
  elif [ -s "$work/spec-stop" ]; then
    spec_stop=$(<"$work/spec-stop")
    spec=false
    [ "$bazel" = true ] || stop "$spec_stop"
    notice "$spec_stop"
  fi
fi
# The staging branch can reach the configured URL even when no tailnet identity is available.
[ -n "$CONFIG" ] || fail "the input config is empty: the calling job passes no DISPATCH_RESULTS secret"
jq empty <<<"$CONFIG" >/dev/null 2>&1 || fail "the input config does not read as JSON"
jq -e 'type == "object"' <<<"$CONFIG" >/dev/null 2>&1 || fail "the input config is no JSON object"
# field is the string at the path $1 of the config, and nothing where the path holds none.
field() { jq -r --arg event "$GITHUB_EVENT_NAME" "(try ($1) catch null) | strings" <<<"$CONFIG" 2>/dev/null; }
project=$(field .project) url=$(field .url) audience=$(field .audience)
settings=("project=$project" "url=$url" "audience=$audience")
tailnet=false userspace=false client= tailnet_audience=
if [ "$JOIN_TAILNET" != true ] && [ "$JOIN_TAILNET" != userspace ]; then
  printf '::notice title=No tailnet join::%s\n' "$(command_text "the calling step joins no tailnet (join-tailnet is $JOIN_TAILNET), so it writes to the configured url without the tailnet")"
else
  client=$(field '.tailnet[$event].client_id') tailnet_audience=$(field '.tailnet[$event].audience')
  if [ "$GITHUB_EVENT_NAME" = push ] && { [ -z "$client" ] || [ -z "$tailnet_audience" ]; }; then
    printf '::error title=No tailnet identity for the staging push::%s\n' "$(command_text "the input config has no tailnet.push.client_id or tailnet.push.audience, so this staging push cannot join the tailnet; it still writes to the configured url, which may not answer it")"
  else
    settings+=("tailnet.$GITHUB_EVENT_NAME.client_id=$client" "tailnet.$GITHUB_EVENT_NAME.audience=$tailnet_audience")
    # A job container cannot start tailscaled as root (test-browser's has no NET_ADMIN, no
    # /dev/net/tun and no sudo), so its caller passes join-tailnet userspace: the report step
    # joins through userspace.sh, as the job's own user, in place of tailscale/github-action.
    if [ "$JOIN_TAILNET" = userspace ]; then userspace=true; else tailnet=true; fi
  fi
fi
for setting in "${settings[@]}"; do
  [ -n "${setting#*=}" ] || fail "the input config has no ${setting%%=*}, or it is empty or no string"
done
build ci-report
setup_bun=$spec
if [ "$spec" = true ] && [ "$bazel" = true ] && [ -r .bun-version ]; then
  # A test leg may already have installed the pinned Bun, but a leg with an empty part may not.
  pinned=$(tr -d '[:space:]' < .bun-version)
  if revision=$(timeout --kill-after=1s 1s bun --revision 2>/dev/null) && [ "${revision%%+*}" = "$pinned" ]; then
    setup_bun=false
  fi
fi
printf '%s' "$name" > "$work/check-run-name"
printf '%s' "$commit" > "$work/commit"
printf 'join=true\nspec=%s\nspec-failed=%s\nsetup-bun=%s\ntailnet=%s\nuserspace=%s\ntailnet-client-id=%s\ntailnet-audience=%s\n' \
  "$spec" "$spec_failed" "$setup_bun" "$tailnet" "$userspace" "$client" "$tailnet_audience" >> "$GITHUB_OUTPUT"
