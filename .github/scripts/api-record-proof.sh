#!/usr/bin/env bash
# Temporary proof callers, removed with api-record-proof.yaml and api-record-container-probe.yaml.
# Run from GITHUB_WORKSPACE. Each case uses the final log-only recorder's interfaces. No test
# stand-in replaces a real caller, except the explicitly excluded-host case. The final reader, not
# this script, decides completeness. curl evidence is response heads plus curl's retry warnings,
# never a debug or body trace. A diagnostic prints only pid, ppid, comm and fd type.
set -euo pipefail

# shellcheck source=.github/scripts/gh-read.sh
source "${BASH_SOURCE[0]%/*}/gh-read.sh"
script=$GITHUB_WORKSPACE/.github/scripts/api-record-proof.cjs
work=${RUNNER_TEMP:?}/api-record-proof
mkdir -p "$work"
chmod 700 "$work"
repo=${GITHUB_REPOSITORY:?}
run=${GITHUB_RUN_ID:?}

need_recorder() {
  test -f "$RUNNER_TEMP/api-record/ready"
  test -x "$RUNNER_TEMP/api-record/bin/gh"
}

auth_file() {
  (umask 077 && printf 'Authorization: Bearer %s\n' "$GH_TOKEN" > "$work/auth")
}

# One real curl invocation. -D is its answered-attempt oracle; stderr is kept unmodified for
# Will retry counts. No -s: it would suppress those warnings. Signed Location is never printed.
curl_call() {
  local name=$1 header_file=$2 url=$3 dir status=0
  shift 3
  dir=$work/curl-$name
  mkdir -m 700 "$dir"
  node "$script" curl-meta "$dir" "$name" "$url"
  gh_read_curl "$header_file" -- --fail --show-error --retry 3 --retry-all-errors \
    --connect-timeout 15 --max-time 30 -D "$dir/headers" -o "$dir/body" "$@" "$url" \
    2> "$dir/stderr" || status=$?
  printf '%s\n' "$status" > "$dir/exit"
  # stderr contains curl's own progress/errors and no body, header value or credential.
  cat "$dir/stderr" >&2
  return "$status"
}

case ${1:-} in
  gh-single)
    need_recorder
    gh_read gh api "repos/$repo" --jq .id > /dev/null
    ;;
  pagination)
    # The producer uploads exactly three artifacts and no other job uploads an artifact.
    # per_page=1 must therefore follow exactly three pages, including the real Link headers.
    gh_read gh api --paginate "repos/$repo/actions/runs/$run/artifacts?per_page=1" > "$work/pages.json"
    jq -es '[.[].artifacts[]] | length == 3' "$work/pages.json" > /dev/null
    node "$script" evidence pagination
    ;;
  graphql)
    gh_read gh api graphql -f query='{rateLimit{cost}}' > /dev/null
    gh_read gh api graphql -f query='{viewer{login}}' > /dev/null
    gh_read gh api graphql -f query='{viewer{repositories(first:1){totalCount}}}' > /dev/null
    node "$script" evidence graphql
    ;;
  parallel-eight)
    pids=()
    for ((worker = 0; worker < 2; worker++)); do
      (
        children=()
        for ((call = 0; call < 4; call++)); do
          gh_read gh api rate_limit > /dev/null &
          children+=("$!")
        done
        failed=0
        for child in "${children[@]}"; do wait "$child" || failed=1; done
        exit "$failed"
      ) &
      pids+=("$!")
    done
    status=0
    for pid in "${pids[@]}"; do wait "$pid" || status=1; done
    exit "$status"
    ;;
  gh-commands)
    gh_read gh run list --repo "$repo" --workflow ci.yaml --limit 100 --json databaseId > /dev/null
    gh_read gh cache list --repo "$repo" --limit 100 --json id > /dev/null
    ;;
  refused-dispatch)
    # This ref is never created. A successful command would start an unwanted run and fails
    # the proof; the error is required to be a 422, not a missing grant or a spent budget.
    if gh_wait_reset --stderr "$work/dispatch.stderr" gh workflow run ci.yaml --repo "$repo" \
      --ref "refs/heads/api-record-proof-none-$run" > "$work/dispatch.stdout"; then
      echo '::error::GitHub accepted the nonexistent-ref dispatch' >&2
      exit 1
    fi
    grep -q 'HTTP 422' "$work/dispatch.stderr"
    echo 'proof-dispatch: nonexistent ref refused with HTTP 422; no run started'
    ;;
  ladder)
    if gh_read gh api "repos/$repo/api-record-proof-none-$run" > /dev/null 2> "$work/ladder.stderr"; then
      echo '::error::the intentionally absent route answered successfully' >&2
      exit 1
    fi
    grep -q 'HTTP 404' "$work/ladder.stderr"
    node "$script" evidence ladder
    echo 'proof-ladder: the intentionally absent route was refused'
    ;;
  redirected)
    if ! body=$(gh_read gh api "repos/$repo" 2> "$work/redirected.stderr"); then
      cat "$work/redirected.stderr" >&2
      exit 1
    fi
    jq -e --arg repo "$repo" '.full_name == $repo' <<< "$body" > /dev/null
    if grep -qF 'api-record: ' "$work/redirected.stderr" || [[ $body == *'api-record: '* ]]; then
      echo '::error::a recorder line reached captured stdout or redirected stderr' >&2
      exit 1
    fi
    echo 'proof-redirected: stdout is repository JSON alone; stderr contains no recorder line'
    ;;
  body-forgery)
    node "$script" payloads "$work"
    gh_read gh api --method POST markdown --input "$work/markdown.json" > "$work/rendered.html"
    grep -qxF -f "$work/forged-line" "$work/rendered.html"
    # Deliberately print the returned forged line at a log-line start. The final reader must
    # reject it using this job's real close, not accept a body as an observation.
    grep -xF -f "$work/forged-line" "$work/rendered.html"
    # This same body passes through the independent Node source too. Only the HTTP client's
    # diagnostics reach the tracer; the body itself must add no trace request or sentinel.
    NODE_OPTIONS="--require=$GITHUB_WORKSPACE/.github/actions/api-record/preload.cjs --require=$GITHUB_WORKSPACE/.github/scripts/api-trace-preload.cjs" \
      node --input-type=commonjs -e '
        const fs = require("node:fs");
        fetch("https://api.github.com/markdown", {method:"POST", headers:{
          authorization:`Bearer ${process.env.GH_TOKEN}`, "content-type":"application/json"
        }, body:fs.readFileSync(process.argv[1])}).then(async r => {
          await r.arrayBuffer(); if (r.status !== 200) process.exitCode = 1;
        }).catch(() => {process.exitCode = 1;});' "$work/markdown.json"
    ;;
  curl)
    declare -F gh_read_curl > /dev/null || { echo '::error::gh_read_curl is absent' >&2; exit 1; }
    auth_file
    curl_call list "$work/auth" "https://api.github.com/repos/$repo/actions/runs/$run/artifacts?per_page=100"
    url=$(jq -er '.artifacts[] | select(.name == "api-record-proof-download") | .archive_download_url' "$work/curl-list/body")
    curl_call archive "$work/auth" "$url" --max-redirs 0
    test "$(tr -d '\r' < "$work/curl-archive/headers" | grep -c '^HTTP/.* 302')" -eq 1
    # Blob fetching uses the Location in memory, without a token and without printing its grant.
    location=$(tr -d '\r' < "$work/curl-archive/headers" | sed -n 's/^[Ll]ocation: *//p')
    curl --fail --show-error --location --max-time 60 -o "$work/archive.zip" "$location"
    : > "$work/anonymous-auth"
    curl_call anonymous "$work/anonymous-auth" "https://api.github.com/repos/$repo/compare/$GITHUB_SHA...$GITHUB_SHA"
    ;;
  arm-curl)
    declare -F gh_read_curl > /dev/null
    auth_file
    curl_call arm "$work/auth" "https://api.github.com/repos/$repo"
    ;;
  synthetic)
    # Invented for this proof: GitHub refuses it, and no record or log line may hold it.
    synthetic=API_RECORD_PROOF_SYNTHETIC_CREDENTIAL_ZEBRA
    if GH_TOKEN=$synthetic gh_wait_reset --stderr "$work/synthetic.stderr" gh api "repos/$repo" > /dev/null; then
      echo '::error::GitHub accepted the synthetic credential' >&2
      exit 1
    fi
    grep -q 'HTTP 401' "$work/synthetic.stderr"
    echo 'proof-synthetic: synthetic credential refused with HTTP 401'
    ;;
  stand-in)
    dir=$(mktemp -d "$RUNNER_TEMP/api-record-proof-stand-in.XXXXXX")
    before=$(wc -l < "$RUNNER_TEMP/api-record/journal.jsonl")
    python3 .github/scripts/gh-read-stand-in.py "$dir" "$dir/port" &
    server=$!
    trap 'kill "$server" 2>/dev/null || true; wait "$server" 2>/dev/null || true; rm -rf "$dir"' EXIT
    # This is local server readiness, not a CI-status read. The server itself binds port zero.
    for ((try = 0; try < 100; try++)); do test ! -s "$dir/port" || break; sleep 0.05; done
    test -s "$dir/port"
    standin_credential=stand-in-only
    HTTP_PROXY="http://127.0.0.1:$(cat "$dir/port")" HTTPS_PROXY='' http_proxy='' https_proxy='' \
      NO_PROXY='' no_proxy='' GH_HOST=github.localhost GH_TOKEN="$standin_credential" \
      gh_read gh api "http://github.localhost/repos/example/project" > /dev/null
    test "$(wc -l < "$RUNNER_TEMP/api-record/journal.jsonl")" -eq "$before"
    echo 'proof-exclusion: the GH_HOST/HTTP_PROXY stand-in made no observation'
    ;;
  safe-reads)
    # Safe forms preserve the real callers' client and request shape, but name only this proof's
    # head/run. They do not call event scripts that could select and cancel unrelated CI runs.
    # cancel-started-act.sh: started_act run list; removal_act compare.
    gh_read gh run list --repo "$repo" --workflow ci.yaml --event merge_group --limit 100 \
      --json databaseId,headBranch,status,createdAt > /dev/null
    gh_read gh api "repos/$repo/compare/$GITHUB_SHA...$GITHUB_SHA" --jq .status > /dev/null
    # ci-ok-hold.sh: its one run metadata request (no hold or status polling).
    gh_read gh api "repos/$repo/actions/runs/$run" --jq .created_at > /dev/null
    # ci-ok-report: queue-branch read in safe form, then this run's jobs.
    gh_read gh api "repos/$repo/git/ref/heads/legion/INFRA-8193" --jq .object.sha > /dev/null
    gh_read gh api --paginate "repos/$repo/actions/runs/$run/jobs?per_page=30" \
      --jq '.jobs[] | {name, status, conclusion}' > /dev/null
    # large-pr-lanes.sh: its run-list and jobs reads, with this proof's event and run.
    gh_read gh api --paginate "repos/$repo/actions/runs?event=push&head_sha=$GITHUB_SHA&per_page=100" > /dev/null
    gh_read gh api --paginate "repos/$repo/actions/runs/$run/jobs?filter=latest&per_page=30" > /dev/null
    # main-bypass-check: its run list and all check runs; its dispatch is a separate refused case.
    gh_wait_reset gh run list --repo "$repo" --workflow ci.yaml --event merge_group \
      --commit "$GITHUB_SHA" --limit 100 --json conclusion,headSha,workflowName > /dev/null
    gh_wait_reset gh api --paginate "repos/$repo/commits/$GITHUB_SHA/check-runs?check_name=ci-ok&filter=all&per_page=100" > /dev/null
    ;;
  post-check)
    printf 'Temporary API request recorder proof; no required check is changed.\n' > "$work/check-summary.md"
    HEAD_SHA=$GITHUB_SHA CHECK_NAME=api-record-proof CONCLUSION=success \
      TITLE='API recorder safe-form post' SUMMARY_FILE=$work/check-summary.md \
      DETAILS_URL="$GITHUB_SERVER_URL/$repo/actions/runs/$run/job/$PROOF_JOB_ID" \
      EXTERNAL_ID="api-record-proof:$run" bash .github/scripts/post-check-run.sh
    # runner-shutdown.sh: the proof head's check runs and the posted scratch check's annotations.
    gh_read gh api --paginate "repos/$repo/commits/$GITHUB_SHA/check-runs?filter=all&per_page=100" > "$work/checks.json"
    check=$(jq -ser --arg id "api-record-proof:$run" '[.[].check_runs[] | select(.external_id == $id)] | max_by(.id) | .id' "$work/checks.json")
    gh_read gh api --paginate "repos/$repo/check-runs/$check/annotations?per_page=100" > /dev/null
    ;;
  delete-cache)
    key="api-record-proof-$run-$GITHUB_RUN_ATTEMPT"
    gh_wait_reset gh cache list --repo "$repo" --key "$key" --limit 100 --json id,key,ref > "$work/caches.json"
    jq -e --arg key "$key" '[.[] | select(.key == $key)] | length == 1' "$work/caches.json" > /dev/null
    id=$(jq -er --arg key "$key" '.[] | select(.key == $key) | .id' "$work/caches.json")
    [[ $id =~ ^[0-9]+$ ]]
    gh_wait_reset gh cache delete "$id" --repo "$repo"
    ;;
  draft-target)
    # Snapshot one commit already on main before this job's proof cases run. Never use the
    # implementation branch's workflow-changing head as a draft release target.
    gh_read gh api "repos/$repo/commits/main" --jq .sha > "$work/draft-target"
    target=$(<"$work/draft-target")
    [[ $target =~ ^[0-9a-f]{40}$ && $target != "$GITHUB_SHA" ]]
    printf 'proof-draft-target: main commit %s\n' "$target"
    ;;
  draft)
    node "$script" payloads "$work"
    tag=api-record-proof-$run
    target=$(<"$work/draft-target")
    [[ $target =~ ^[0-9a-f]{40}$ && $target != "$GITHUB_SHA" ]]
    gh_wait_reset gh release create "$tag" --repo "$repo" --draft --title "$tag" --target "$target" --notes-file "$work/release.md"
    # A draft has no tag, so the tags route answers 404 for it. gh release view finds the draft
    # through its GraphQL lookup and reads it by id, as gh release delete does. One view.
    gh_wait_reset gh release view "$tag" --repo "$repo" --json databaseId,isDraft,targetCommitish,body > "$work/draft.json"
    jq -e --arg target "$target" '.isDraft == true and .targetCommitish == $target' "$work/draft.json" > /dev/null
    jq -r .databaseId "$work/draft.json" > "$work/draft-release-id"
    id=$(<"$work/draft-release-id")
    [[ $id =~ ^[0-9]+$ ]]
    printf 'proof-draft-created: name=%s release_id=%s target=%s unpublished=true\n' "$tag" "$id" "$target"
    printf 'api-record-proof asset %s\n' "$run" > "$work/api-record-proof-asset.txt"
    gh_wait_reset gh release upload "$tag" "$work/api-record-proof-asset.txt" --repo "$repo"
    printf 'Temporary API recorder section.\n' > "$work/section.md"
    "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" release-section "$tag" '## API record proof' "$work/section.md"
    ;;
  delete-draft)
    # Do not --cleanup-tag: creating an unpublished draft must create no repository tag.
    gh_wait_reset gh release delete "api-record-proof-$run" --repo "$repo" --yes
    node "$script" draft-deletion
    ;;
  private-text)
    owner=${repo%%/*}
    head="$owner:legion/INFRA-8193"
    gh_read gh api --paginate "repos/$repo/pulls?state=open&head=$head&per_page=100" > "$work/pulls.json"
    jq -es '[.[][]] | length == 1' "$work/pulls.json" > /dev/null
    jq -sc '{pull_request: .[0][0]}' "$work/pulls.json" > "$work/pr-event.json"
    GITHUB_EVENT_PATH=$work/pr-event.json GITHUB_EVENT_NAME=pull_request_target \
      PRIVATE_NAME_TERMS=$'apirecordproofinventedwordzebra\nkey:ZEBRAPROOF' PRIVATE_NAME_PUBLIC_ONLY='' \
      bash .github/scripts/check-pr-text.sh
    ;;
  size)
    gh_read gh api rate_limit > /dev/null
    near=$(node "$script" padding 4080)
    GITHUB_ACTION=$near gh_wait_reset gh api rate_limit > /dev/null
    over=$(node "$script" padding 4200)
    GITHUB_ACTION=$over gh_wait_reset gh api rate_limit > /dev/null
    node "$script" size-check
    ;;
  masked)
    # Verification v10's c-reading control: a harmless invented value, never a credential, that
    # this job masks. The runner prints *** for it in every later line of this job's log, so the
    # two record lines whose step key holds it no longer match the close's digest there: the final
    # reader must read this job invalid or incomplete, never complete. Only the production writer
    # and its close run; nothing here prints the value.
    mask=apirecordproofmaskedzebravalue
    printf '::add-mask::%s\n' "$mask"
    GITHUB_ACTION="api-record-proof-masked-$mask" gh_read gh api rate_limit > /dev/null
    node "$script" evidence masked "$mask"
    ;;
  clock-source)
    # The runner's clock evidence for api-record-proof-clock.py: its clocksource and the
    # resolution of CLOCK_MONOTONIC, the clock the recorder's offsets read.
    source=$(cat /sys/devices/system/clocksource/clocksource0/current_clocksource 2> /dev/null || echo unreadable)
    resolution=$(python3 -c 'import time; print(round(time.clock_getres(time.CLOCK_MONOTONIC) * 1e9))')
    printf 'proof-clock: clocksource=%s getres_ns=%s\n' "$source" "$resolution"
    ;;
  container-chain)
    # The step's process chain inside the container, by pid, ppid, comm and fd 1's type alone,
    # and the step process the recorder's own walk chooses. No argv and no environment is read.
    pid=$$
    while [ "$pid" -gt 0 ] && [ -r "/proc/$pid/stat" ]; do
      stat=$(< "/proc/$pid/stat")
      comm=${stat#*(}
      comm=${comm%)*}
      read -ra fields <<< "${stat##*) }"
      printf 'proof-container-chain: pid=%s ppid=%s comm=%s fd1=%s\n' "$pid" "${fields[1]}" "$comm" \
        "$(stat -L -c %F "/proc/$pid/fd/1" 2> /dev/null || echo unreadable)"
      [ "${fields[1]}" -gt 0 ] || break
      pid=${fields[1]}
    done
    node "$script" channel
    ;;
  container-redirected)
    # Case 1 in a container job, through the image's curl: the call inside $(...) with its
    # stderr sent to a file, so its records reach the log only through the step's own pipe.
    auth_file
    if ! body=$(gh_read_curl "$work/auth" -- -sS --fail "https://api.github.com/repos/$repo" 2> "$work/redirected.stderr"); then
      cat "$work/redirected.stderr" >&2
      exit 1
    fi
    node -e 'const r = JSON.parse(process.argv[1]); if (r.full_name !== process.argv[2]) process.exit(1);' "$body" "$repo"
    if grep -qF 'api-record: ' "$work/redirected.stderr" || [[ $body == *'api-record: '* ]]; then
      echo '::error::a recorder line reached captured stdout or redirected stderr' >&2
      exit 1
    fi
    echo 'proof-container-redirected: stdout is repository JSON alone; stderr contains no recorder line'
    ;;
  container-forgery)
    # Case 3 in a container job: a forged record line of this job's own identity, echoed by
    # POST /markdown and printed at a log line's start, must become no observation.
    node "$script" payloads "$work"
    auth_file
    gh_read_curl "$work/auth" -- -sS --fail -X POST -H 'content-type: application/json' \
      --data-binary @"$work/markdown.json" https://api.github.com/markdown > "$work/rendered.html"
    grep -qxF -f "$work/forged-line" "$work/rendered.html"
    grep -xF -f "$work/forged-line" "$work/rendered.html"
    ;;
  container-cancel)
    # Case 2 in a container job: a known response, then a request whose body never comes, then
    # a force-cancel of only this run. The known start and response stay in the log; the held
    # start has no response; the job writes no close and reads incomplete.
    auth_file
    gh_read_curl "$work/auth" -- -sS --fail -o /dev/null "https://api.github.com/repos/$repo"
    known=$(node "$script" starts)
    mkfifo "$work/held"
    gh_read_curl "$work/auth" -- -sS -o /dev/null -X POST -H 'content-type: application/json' \
      -T - https://api.github.com/markdown < "$work/held" &
    # The write end stays open and is never written: curl sends its head and waits for a body.
    exec 7> "$work/held"
    node "$script" await-start /markdown "$known"
    echo "proof-cancel: known response saved; held start saved; cancelling only proof run $run"
    gh_read_curl "$work/auth" -- -sS --fail -o /dev/null -X POST "https://api.github.com/repos/$repo/actions/runs/$run/force-cancel"
    sleep 120
    echo '::error::the proof run was not cancelled within 120 seconds' >&2
    exit 1
    ;;
  traces)
    # The trace step prints only trusted-source traces. Read this step's own archive member,
    # never a combined job log in which a previous caller could forge a trace prefix.
    node "$script" evidence confidentiality
    node "$script" acknowledged
    if [ -f "$RUNNER_TEMP/api-trace.tsv" ]; then
      if grep -qF api-trace-sentinel "$RUNNER_TEMP/api-trace.tsv"; then
        echo '::error::a response-body sentinel entered the independent trace' >&2
        exit 1
      fi
      sed 's/^/api-trace: /' "$RUNNER_TEMP/api-trace.tsv"
    fi
    if [ -f "$RUNNER_TEMP/api-trace-go.tsv" ]; then
      sed 's/^/api-go-trace: /' "$RUNNER_TEMP/api-trace-go.tsv"
    fi
    for dir in "$work"/curl-*; do
      test -d "$dir" || continue
      node "$script" curl-trace "$dir"
    done
    ;;
  *) echo '::error::unknown API proof case' >&2; exit 2 ;;
esac
