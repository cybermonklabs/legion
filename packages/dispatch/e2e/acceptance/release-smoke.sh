#!/usr/bin/env bash
set -uo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
self=$script_dir/${BASH_SOURCE[0]##*/}
dispatch_dir=$(cd "$script_dir/../.." && pwd)
root=$(cd "$dispatch_dir/../.." && pwd)
readonly script_dir self dispatch_dir root
readonly digest_shape='^sha256:[0-9a-f]{64}$'
readonly row_shape='^(e2e/[^:]+\.e2e\.ts)(:(.+))?$'
readonly entry_shape='<script type="module" crossorigin src="(/assets/[^"]+\.js)"></script>'
readonly schema_manifest=pmdoc/schema/blocks.json
readonly page_check="the page of Dispatch B is the earlier build's, and sends no capability"
readonly schema_check="the processes and page of Dispatch B have a readable schema pair"

# A child gets only the variables its call names, so no token or database URL in this shell's
# environment reaches a child that does not need it. Each child needs these.
child_env=()
for name in PATH HOME TMPDIR SSL_CERT_FILE SSL_CERT_DIR; do
  [[ -z ${!name+set} ]] || child_env+=("$name=${!name}")
done
readonly child_env
registry_env=("${child_env[@]}")
for name in DOCKER_CONFIG HTTPS_PROXY HTTP_PROXY NO_PROXY https_proxy http_proxy no_proxy; do
  [[ -z ${!name+set} ]] || registry_env+=("$name=${!name}")
done
readonly registry_env

usage() {
  cat >&2 <<'USAGE'
usage: release-smoke.sh <tag> <row>... [--earlier <server directory> [--earlier-page <page directory>] [--no-earlier-page]]
                        [--serve-digest <sha256:…>]

  <tag>              a legion-envoy-vX.Y.Z tag of this checkout.
  <row>              <spec>[:<grep>], a spec file from packages/dispatch and a Playwright --grep.
  --earlier          a build directory of an earlier release (envoy-dispatch, web/, COMMIT and
                     pmdoc/schema/blocks.json), run as Dispatch B of the two-process harness.
                     This checkout must hold both commits and the tag's schema manifest.
                     A row runs only when both earlier-page checks passed and the live schema
                     pair still matches the readings for the two checked processes.
  --earlier-page     a web-only build directory (web/, COMMIT and blocks.json).
                     With no separate directory, Dispatch B uses the server release’s own page.
  --no-earlier-page  a negative control: Dispatch B serves Dispatch A's page.
  --serve-digest     a negative control: the stack runs the image of this digest.

With --earlier, set RELEASE_SMOKE_EXPECTED_SERVER_COMMIT to the full commit of the
selected Dispatch B server release. With --earlier-page, also set
RELEASE_SMOKE_EXPECTED_PAGE_COMMIT to the earlier release that supplies the page.
Use the commits from the smoke's release selection record.

Each row's JSON record includes its schema_pair reading and its document socket readings.

exit statuses: 0 every reading matches and every row passed; 1 another image served, or a row
failed; 2 nothing is proved.
USAGE
}

refuse() {
  printf 'release-smoke: %s\n\n' "$*" >&2
  usage
  exit 2
}

tag_digest() {
  local answer status
  answer=$(env -i "${registry_env[@]}" crane digest "$1" 2>"$2")
  status=$?
  cat -- "$2" >&2
  if ((status == 0)) && [[ $answer =~ $digest_shape ]]; then
    printf '%s' "$answer"
  elif ((status != 0)) && grep -q MANIFEST_UNKNOWN "$2"; then
    printf absent
  else
    printf UNKNOWN
  fi
}

verdict() {
  local report=$1 status=$2
  if [[ ! -s $report ]]; then
    jq -n --arg detail "Playwright exited $status and wrote no report" '{result: "UNKNOWN", detail: $detail}'
    return
  fi
  jq -c --argjson status "$status" '
    [.. | objects | select(has("specs")) | .specs[] | .tests[]] as $cases
    | ($cases | map(.status)) as $tests
    | ([.. | objects | select(has("message")) | .message | strings
        | gsub("\u001b\\[[0-9;]*m"; "")] | first // "" | .[0:600]) as $error
    | (if $error == "" then "" else ": \($error)" end) as $said
    | ($tests | group_by(.) | map("\(length) \(.[0])") | join(", ")) as $counts
    | if ($tests | length) == 0 then {result: "UNKNOWN", detail: "the run matched no test\($said)"}
      elif all($cases[]; .status == "expected" or
        (.status == "unexpected" and any(.results[]?; (.error.message // "") | test("^(Error: )?UNKNOWN:"))))
        and any($cases[]; .status == "unexpected")
      then {result: "UNKNOWN", detail: "\($counts)\($said)"}
      elif any($tests[]; . != "expected") then {result: "FAIL", detail: "\($counts)\($said)"}
      elif $status != 0 then {result: "UNKNOWN", detail: "\($counts), and Playwright exited \($status)\($said)"}
      else {result: "PASS", detail: $counts} end' "$report" 2>/dev/null ||
    jq -n --arg detail "$report is no Playwright JSON report" '{result: "UNKNOWN", detail: $detail}'
}

# Prints {pair, reason}: the schema-pair reading, or "UNKNOWN" with the reason it is unusable.
schema_pair_of() {
  local report=$1 reading errors=$1.errors
  if [[ ! -s $report ]]; then
    jq -cn --arg reason "Playwright wrote no report to $report" '{pair: "UNKNOWN", reason: $reason}'
    return
  fi
  if reading=$(jq -cs '
      def positive_integer: type == "number" and isfinite and . > 0 and . == floor;
      def valid_readings($version; $creatable):
        ($version | positive_integer) and ($creatable | positive_integer) and $creatable <= $version;
      def valid_live:
        type == "array" and length == 2
        and all(.[]; type == "object"
          and (.instance | type == "string" and test("\\A[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\\z"))
          and (.commit | type == "string" and test("\\A[0-9a-f]{40}\\z"))
          and valid_readings(.schema_version; .schema_creatable))
        and .[0].instance != .[1].instance and .[0].commit != .[1].commit;
      def valid_page: type == "object" and valid_readings(.version; .creatable);
      def unknown($reason): {pair: "UNKNOWN", reason: $reason};

      if length != 1 then unknown("the report holds \(length) JSON documents, not one")
      else [.[0].suites[]? | recurse(.suites[]?) | .specs[]? | .tests[]?
          | .annotations[]? | select(.type? == "schema-pair")] as $annotations
        | if ($annotations | length) != 1
          then unknown("the report holds \($annotations | length) schema-pair annotations, not one")
          else $annotations[0].description
            | try {read: fromjson} catch {unread: "its schema-pair annotation is no JSON: \(.)"}
            | if has("unread") then unknown(.unread)
              else .read
              | if type != "object" or (.reason | type != "string" or length == 0)
                then unknown("its schema-pair annotation is no object with a reason")
                elif .verdict == "UNKNOWN" then {pair: ., reason: null}
                elif .verdict != "writable" and .verdict != "read-only"
                then unknown("its schema-pair annotation has the verdict \(.verdict | tojson), not writable, read-only or UNKNOWN")
                elif (.live | valid_live) and (.page | valid_page) then {pair: ., reason: null}
                else unknown("its \(.verdict) schema-pair annotation does not hold two valid live readings and a valid page")
                end
              end
          end
      end' "$report" 2>"$errors"); then
    printf '%s' "$reading"
  else
    jq -cn --rawfile error "$errors" \
      '{pair: "UNKNOWN", reason: ("the report could not be read: " + ($error | rtrimstr("\n")))}'
  fi
}

named_preconditions_passed() {
  jq -e --arg page "$page_check" --arg schema "$schema_check" '
    def passed($title):
      map(select(.title == $title))
      | length == 1 and (.[0].tests | length == 1
        and (.[0] | .status == "expected" and .expectedStatus == "passed"
          and (.results | length == 1 and .[0].status == "passed")));
    [.suites[]? | recurse(.suites[]?) | .specs[]?]
    | passed($page) and passed($schema)' "$1" >/dev/null 2>&1
}

registered_instance() {
  local log_dir=$1 pid=$2 log said status
  local -a lines
  local uuid='[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}'
  [[ $pid =~ ^[0-9]+$ ]] || return 1
  log=$log_dir/$pid.log
  [[ -f $log ]] || return 1
  said=$(grep -Fzxq -- "DISPATCH_E2E_RELEASE_LOG=$log" "/proc/$pid/environ" 2>&1)
  status=$?
  if ((status == 1)); then
    printf 'release-smoke: process %s does not name %s in its environment\n' "$pid" "$log" >&2
    return 1
  elif ((status != 0)); then
    printf 'release-smoke: the environment of process %s could not be read: %s\n' "$pid" \
      "${said:-grep exited $status}" >&2
    return 1
  fi
  mapfile -t lines < <(grep -F 'msg="dispatch: registered this server process"' "$log")
  ((${#lines[@]} == 1)) &&
    [[ ${lines[0]} =~ [[:space:]]msg=\"dispatch:\ registered\ this\ server\ process\"[[:space:]]instance=($uuid)($|[[:space:]]) ]] ||
    return 1
  printf '%s' "${BASH_REMATCH[1]}"
}

readings() {
  local port=$1 host=$2 build=$3 log_dir=${4:-} page_build=${5:-$3} pids answer page
  local pid=UNKNOWN exe=UNKNOWN commit=UNKNOWN entry=UNKNOWN entry_sum=UNKNOWN instance=UNKNOWN
  local file_exe=UNKNOWN file_commit=UNKNOWN page_commit=UNKNOWN file_entry=UNKNOWN file_entry_sum=UNKNOWN
  local selected=${6-} needs_selection=$(( $# >= 6 ))
  mapfile -t pids < <(
    printf '%s\0' /proc/[0-9]*/environ | uniq -z |
      xargs -0 grep -lsz -x -e "DISPATCH_PORT=$port" -- 2>/dev/null |
      xargs -r grep -lsz -e '^DISPATCH_WEB_DIST=' -- 2>/dev/null |
      sed -e 's#^/proc/##' -e 's#/environ$##'
  )
  ((${#pids[@]} != 1)) || pid=${pids[0]}
  if [[ $pid != UNKNOWN ]] && answer=$({ sha256sum <"/proc/$pid/exe"; } 2>/dev/null | cut -d ' ' -f 1); then
    exe=${answer:-UNKNOWN}
  fi
  if [[ -n $log_dir ]] && answer=$(registered_instance "$log_dir" "$pid"); then
    instance=$answer
  fi
  if answer=$(curl -fsS --max-time 60 -H "Host: $host" "http://127.0.0.1:$port/healthz" | jq -r '.commit // empty'); then
    commit=${answer:-UNKNOWN}
  fi
  if page=$(curl -fsS --max-time 60 -H "Host: $host" "http://127.0.0.1:$port/") && [[ $page =~ $entry_shape ]]; then
    entry=${BASH_REMATCH[1]}
    if answer=$(curl -fsS --max-time 60 -H "Host: $host" "http://127.0.0.1:$port$entry" | sha256sum | cut -d ' ' -f 1); then
      entry_sum=$answer
    fi
  fi
  file_exe=$(sha256sum <"$build/envoy-dispatch" | cut -d ' ' -f 1)
  [[ ! -f $build/COMMIT ]] || file_commit=$(<"$build/COMMIT")
  [[ ! -f $page_build/COMMIT ]] || page_commit=$(<"$page_build/COMMIT")
  if [[ $(<"$page_build/web/index.html") =~ $entry_shape ]]; then
    file_entry=${BASH_REMATCH[1]}
    [[ ! -f $page_build/web$file_entry ]] || file_entry_sum=$(sha256sum <"$page_build/web$file_entry" | cut -d ' ' -f 1)
  fi
  jq -n --arg port "$port" --arg count "${#pids[@]}" --arg pid "$pid" --arg exe "$exe" \
    --arg commit "$commit" --arg entry "$entry" --arg entry_sum "$entry_sum" --arg file_exe "$file_exe" \
    --arg instance "$instance" --arg file_commit "$file_commit" --arg file_entry "$file_entry" \
    --arg page_commit "$page_commit" --arg file_entry_sum "$file_entry_sum" \
    --arg selected "$selected" --argjson needs_selection "$needs_selection" '
    {served: {pid: $pid, instance: $instance, exe_sha256: $exe, healthz_commit: $commit,
              entry_chunk: $entry, entry_chunk_sha256: $entry_sum},
     files: {exe_sha256: $file_exe, commit: $file_commit, page_commit: $page_commit, entry_chunk: $file_entry,
             entry_chunk_sha256: $file_entry_sum}}
    | def differs(a; b): a == "UNKNOWN" or b == "UNKNOWN" or a != b;
      def selection_error:
        if $needs_selection == 0 then null
        else (try ($selected | fromjson) catch null) as $build
          | if ($build | type != "object")
              or ($build.server_exe_sha256 | type != "string" or (test("\\A[0-9a-f]{64}\\z") | not))
              or ($build.server_commit | type != "string" or (test("\\A[0-9a-f]{40}\\z") | not))
              or ($build.page_commit | type != "string" or (test("\\A[0-9a-f]{40}\\z") | not))
            then "the selected server release and page for Dispatch B could not be read"
            elif .served.exe_sha256 != $build.server_exe_sha256
              or .served.healthz_commit != $build.server_commit
              or .files.page_commit != $build.page_commit
            then "Dispatch B does not match the selected server release and page"
            else null end
        end;
      ([if .served.pid == "UNKNOWN"
         then "\($count) processes name DISPATCH_PORT=\($port) and a DISPATCH_WEB_DIST" else empty end,
       selection_error,
       if differs(.served.exe_sha256; .files.exe_sha256)
         then "executable SHA-256 \(.served.exe_sha256), the build \(.files.exe_sha256)" else empty end,
       if differs(.served.healthz_commit; .files.commit)
         then "/healthz commit \(.served.healthz_commit), the build \(.files.commit)" else empty end,
       if differs(.served.entry_chunk; .files.entry_chunk)
          or differs(.served.entry_chunk_sha256; .files.entry_chunk_sha256)
         then "entry chunk \(.served.entry_chunk) (SHA-256 \(.served.entry_chunk_sha256)), the build \(.files.entry_chunk) (SHA-256 \(.files.entry_chunk_sha256))"
         else empty end] | map(select(. != null))) as $differences
    | .matches = ($differences == [])
    | .detail = if .matches
        then "process \(.served.pid) on port \($port) runs the build envoy-dispatch, reports its commit and serves its entry chunk"
        else "on port \($port): \($differences | join("; "))" end'
}

precondition() {
  local work=$1 number=$2 earlier=$3 status said pair pair_read pair_reason tag_commit
  local earlier_commit tag_instance earlier_instance manifest_sha page_build page_commit page_path
  local page_sha unbound="" result schema_verdict check_status check_detail
  local report=$work/precondition-$number.json
  tag_commit=$(<"$work/tag-commit")
  earlier_commit=$(jq -r .files.commit "$work/b.json")
  tag_instance=$(jq -r .served.instance "$work/a.json")
  earlier_instance=$(jq -r .served.instance "$work/b.json")
  manifest_sha=$(env -i "${child_env[@]}" \
    git -C "$root" show "$earlier_commit:packages/envoy/internal/dispatch/$schema_manifest" |
    sha256sum | cut -d ' ' -f 1) || manifest_sha=""
  page_build=$(<"$work/earlier-page")
  page_commit=$(jq -r .files.page_commit "$work/b.json")
  page_path="" page_sha=""
  if [[ $page_build != "$earlier" ]]; then
    page_path=$(<"$work/earlier-page-schema")
    page_sha=$(env -i "${child_env[@]}" \
      git -C "$root" show "$page_commit:packages/envoy/internal/dispatch/$schema_manifest" |
      sha256sum | cut -d ' ' -f 1) || page_sha=""
  fi
  (cd "$dispatch_dir" &&
    env -i "${stack_env[@]}" \
      RELEASE_SMOKE_EARLIER_WEB="$page_build/web" RELEASE_SMOKE_EARLIER_DIR="$earlier" \
      RELEASE_SMOKE_EARLIER_PAGE_MANIFEST="$page_path" \
      RELEASE_SMOKE_EARLIER_PAGE_MANIFEST_SHA256="$page_sha" \
      RELEASE_SMOKE_TAG_COMMIT="$tag_commit" RELEASE_SMOKE_TAG_INSTANCE="$tag_instance" \
      RELEASE_SMOKE_TAG_MANIFEST="$work/tag-manifest.json" \
      RELEASE_SMOKE_EARLIER_INSTANCE="$earlier_instance" \
      RELEASE_SMOKE_EARLIER_MANIFEST_SHA256="$manifest_sha" PLAYWRIGHT_JSON_OUTPUT_NAME="$report" \
      bunx playwright test e2e/acceptance/release-smoke-precondition.spec.ts --workers=1 \
      --retries=0 --reporter=list,json --output "$work/precondition-$number") >&2
  status=$?
  said=$(verdict "$report" "$status")
  result=$(jq -r .result <<<"$said")
  pair_read=$(schema_pair_of "$report")
  pair=$(jq -c .pair <<<"$pair_read")
  pair_reason=$(jq -r '.reason | strings' <<<"$pair_read")
  schema_verdict=$(jq -r 'objects | .verdict' <<<"$pair")
  if [[ $schema_verdict == writable || $schema_verdict == read-only ]]; then
    if [[ ! $manifest_sha =~ ^[0-9a-f]{64}$ || $tag_commit == "$earlier_commit" ||
      $tag_instance == "$earlier_instance" ]] ||
      ! jq -e --arg ac "$tag_commit" --arg bc "$earlier_commit" \
        --arg ai "$tag_instance" --arg bi "$earlier_instance" --arg separate "$page_path" '
          ([.live[] | [.commit, .instance]] | sort) == ([[$ac, $ai], [$bc, $bi]] | sort)
          and ($separate != "" or (.page as $page | any(.live[];
            .instance == $bi and .schema_version == $page.version
            and .schema_creatable == $page.creatable)))' <<<"$pair" >/dev/null; then
      unbound="the schema-pair readings do not match the checked processes or earlier manifest"
    elif [[ $result == PASS ]] && ! named_preconditions_passed "$report"; then
      unbound="the report does not contain one passed test for each required check: $page_check; $schema_check"
    else
      check_detail=$(cd "$dispatch_dir" &&
        env -i "${child_env[@]}" DATABASE_URL="${DATABASE_URL:-}" \
          bun e2e/acceptance/release-smoke-check-pair.ts <<<"$pair" 2>&1)
      check_status=$?
      case "$check_status:$schema_verdict" in
        0:writable | 3:read-only) ;;
        *) unbound="the schema-pair recheck failed: ${check_detail:-the recheck exited $check_status}" ;;
      esac
    fi
  fi
  [[ -z $unbound ]] || pair='"UNKNOWN"'
  printf '%s\n' "$pair" >"$work/schema-pair-$number.json"
  if [[ -n $unbound ]]; then
    said=$(jq -cn --arg detail "$unbound" '{detail: $detail}')
  elif [[ $result == PASS ]]; then
    if [[ $schema_verdict == writable || $schema_verdict == read-only ]]; then return 0; fi
    said=$(jq -c --arg why "$pair_reason" '{detail:
      (if type == "object" then "schema-pair verdict \(.verdict): \(.reason)"
       else "the report did not contain exactly one usable schema-pair annotation: \($why)" end)}' \
      <<<"$pair")
  fi
  jq '{result: "UNKNOWN", detail: "the earlier-page precondition did not pass, so the row did not run: \(.detail)"}' \
    <<<"$said" >"$work/rows.d/$number"
  return 1
}

play() {
  local work=$1 number=$2 row=$3 status args
  local -a schema_env=()
  local report=$work/row-$number.json
  [[ $row =~ $row_shape ]]
  args=(--config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0
    "--reporter=list,json" "${BASH_REMATCH[1]}")
  [[ -z ${BASH_REMATCH[3]} ]] || args+=(--grep "${BASH_REMATCH[3]}")
  if [[ -s $work/tag-manifest.json &&
    (${BASH_REMATCH[1]} == e2e/cross-build*.multiprocess.e2e.ts || -n $(<"$work/earlier")) ]]; then
    schema_env+=("RELEASE_SMOKE_TAG_MANIFEST=$work/tag-manifest.json")
  fi
  (cd "$dispatch_dir" && env -i "${stack_env[@]}" "${schema_env[@]}" \
    RELEASE_SMOKE_TAG_COMMIT="$(<"$work/tag-commit")" \
    PLAYWRIGHT_JSON_OUTPUT_NAME="$report" bunx playwright test "${args[@]}") >&2
  status=$?
  if [[ ! -s $report ]]; then
    verdict "$report" "$status" >"$work/rows.d/$number"
    return
  fi
  local socket_errors=$work/socket-errors-$number
  verdict "$report" "$status" | jq -c --slurpfile report "$report" \
    --slurpfile phases "$script_dir/release-smoke-phases.json" '
    # The phases a test must read, null for a title not in the table, or a string naming why
    # the readings do not decide whether the table entry requires its writable phase.
    def required_phases:
      . as $test
      | [$phases[0] | to_entries[] | .key as $title | select(
          if .value.prefix then $test.title | startswith($title)
          else $test.title == $title end
        ) | .value] as $matches
      | if ($matches | length) != 1 then null
        elif $matches[0].whenWritable == null then $matches[0].phases
        else $matches[0] as $entry
        | [$test.sockets[] | select(.phase == $entry.whenWritable.phase) | .expected] as $scopes
        | if $scopes == ["read-write"] then $entry.phases + [$entry.whenWritable.require]
          elif $scopes == ["readonly"] then $entry.phases
          else "\($test.title): the socket readings at \($entry.whenWritable.phase) give the scopes \($scopes | tojson), not one read-write or readonly scope, so whether \($entry.whenWritable.require[0]) is required is UNKNOWN"
          end
        end;
    def schema_pair($version; $creatable):
      ($version | type == "number" and . == floor)
      and ($creatable | type == "number" and . == floor and . >= 1)
      and ($version >= $creatable);
    def valid_socket:
      type == "object"
      and (.phase | type == "string" and length > 0)
      and (.document | type == "string" and length > 0)
      and (.pageBuild == "a" or .pageBuild == "b")
      and (.server == "a" or .server == "b")
      and (.page | type == "object" and schema_pair(.version; .creatable))
      and (.live | type == "array" and length > 0 and all(.[];
        type == "object" and schema_pair(.schema_version; .schema_creatable)
        and (.instance | type == "string" and length > 0)
        and (.commit | type == "string")))
      and (. as $socket | any(.live[];
        .commit == $socket.servingCommit and .instance == $socket.servingInstance))
      and (
        (.observed.kind == "authenticated" and (.expected == "read-write" or .expected == "readonly")
          and .observed.scope == .expected)
        or (.observed.kind == "upgrade-refused" and .expected == null and .observed.status == 409
          and .observed.code == "EARLIER_PAGE_REFUSED")
        or (.observed.kind == "closed-before-authentication" and .expected == null
          and .observed.authenticated == false
          and (.observed.code | type == "number" and . >= 4000 and . < 5000))
      );
    [$report[] | .suites[]? | recurse(.suites[]?) | .specs[]? | .title as $title
      | .tests[]? | {
        title: $title,
        unknown: [.annotations[]? | select(.type == "socket-schema-unknown") | .description],
        sockets: [.annotations[]? | select(.type == "socket-schema") | .description | try fromjson catch null]
      } | .required = required_phases] as $tests
    | .socket_schema = [$tests[].sockets[]]
    | [$tests[].unknown[]] as $unknown
    | ([$tests[] | select(.required == null) | .title] | unique) as $unlisted
    | [$tests[] | .required | strings] as $undecided
    | [$tests[] | . as $test | (.required | arrays | .[]) as $phase
      | select(([$test.sockets[] | [.phase, .pageBuild, .server, .observed.kind] | select(. == $phase)] | length) != 1)
      | $phase[0]] as $missing
    | any($tests[]; (.required | type == "array" and length > 0) and ([.sockets[].document] | unique | length) > 1) as $mixed_documents
    | if ($unlisted | length) > 0
      then {result: "UNKNOWN", detail: ("no socket-phase table entry for " + ($unlisted | join(", "))), socket_schema}
      elif ($unknown | length) > 0
      then {result: "UNKNOWN", detail: ($unknown | join(", ")), socket_schema}
      elif .result == "PASS" and ($undecided | length) > 0
      then {result: "UNKNOWN", detail: ($undecided | join("; ")), socket_schema}
      elif .result == "PASS" and ($missing | length) > 0
      then {result: "UNKNOWN", detail: ("missing socket readings for " + ($missing | join(", "))), socket_schema}
      elif .result == "PASS" and ($mixed_documents or any(.socket_schema[]; valid_socket | not))
      then {result: "UNKNOWN", detail: "the row has an invalid socket reading", socket_schema}
      else . end' >"$work/rows.d/$number" 2>"$socket_errors" ||
    jq -cn --rawfile error "$socket_errors" \
      '{result: "UNKNOWN", detail: ("the Playwright socket readings could not be read" +
        (if ($error | length) > 0 then ": " + ($error | rtrimstr("\n")) else "" end))}' \
      >"$work/rows.d/$number"
}

in_stack() {
  local work=$1 earlier earlier_page selected digest_wanted host number=0 row
  earlier=$(<"$work/earlier")
  earlier_page=$(<"$work/earlier-page")
  selected=""
  digest_wanted=$(<"$work/digest-wanted")
  host=127.0.0.1:${DISPATCH_E2E_PORT:-}
  if [[ -z $earlier ]]; then
    readings "${DISPATCH_E2E_PORT:-}" "$host" "$work/image" >"$work/a.json"
  else
    selected=$(<"$work/build-b.json") || selected=""
    readings "${DISPATCH_E2E_PORT_A:-}" "$host" "$work/image" "$work/server-logs" >"$work/a.json"
    readings "${DISPATCH_E2E_PORT_B:-}" "$host" "$earlier" "$work/server-logs" "$earlier_page" "$selected" >"$work/b.json"
  fi
  jq -e .matches "$work/a.json" >/dev/null && [[ $(<"$work/image/DIGEST") == "$digest_wanted" ]] ||
    return 0
  [[ -z $earlier ]] || jq -e .matches "$work/b.json" >/dev/null || return 0
  while IFS= read -r -d '' row; do
    number=$((number + 1))
    if [[ -n $earlier ]] && ((number > 1)); then
      # A preceding row can stop and restart a process. Do not carry its old registry receipt.
      readings "${DISPATCH_E2E_PORT_A:-}" "$host" "$work/image" "$work/server-logs" >"$work/a.json"
      readings "${DISPATCH_E2E_PORT_B:-}" "$host" "$earlier" "$work/server-logs" "$earlier_page" "$selected" >"$work/b.json"
      jq -se 'length == 2 and all(.[]; .matches == true)' "$work/a.json" "$work/b.json" >/dev/null ||
        return 0
    fi
    if [[ -z $earlier ]] || precondition "$work" "$number" "$earlier"; then
      play "$work" "$number" "$row"
    fi
  done <"$work/rows"
}

if [[ ${1:-} == --in-stack ]]; then
  stack_env=("${child_env[@]}")
  for name in PLAYWRIGHT_BROWSERS_PATH XDG_CACHE_HOME DISPATCH_E2E_PG_BIN DISPATCH_E2E_PG_IMAGE DOCKER_HOST \
    DISPATCH_E2E_SERVER_BIN DISPATCH_E2E_WEB_DIST DISPATCH_E2E_REAL_BROKER DISPATCH_E2E_RELEASE_LOG_DIR \
    DISPATCH_E2E_PROCESSES DISPATCH_E2E_EMBEDDER DISPATCH_E2E_NO_TEST_HOOKS DISPATCH_E2E_BINARY_B DISPATCH_E2E_WEB_DIST_B \
    DISPATCH_E2E_REUSE_SERVERS DISPATCH_E2E_STACK_COUNT DISPATCH_E2E_CONTROL_PORT DISPATCH_E2E_PROCESS_LOG_DIR \
    DISPATCH_E2E_NATS_URLS DISPATCH_E2E_FILE_STORE_BUCKET DISPATCH_E2E_GITHUB_LINK_CLIENT_SECRET \
    DEV_OIDC_ISSUER_PORT DISPATCH_E2E_PORT DISPATCH_E2E_PORT_A DISPATCH_E2E_PORT_B FAKE_BROKER_PORT \
    FAKE_EMBEDDER_PORT FAKE_ENVOY_PORT FAKE_GITHUB_PORT DISPATCH_E2E_GITHUB_LISTENER_PORT \
    DISPATCH_E2E_PG_RELAY_PORT FAKE_MODEL_PORT PLAIN_HTTP_PORT REAL_BROKER_PORT DISPATCH_E2E_SIGNIN_ISSUER_PORT; do
    [[ -z ${!name+set} ]] || stack_env+=("$name=${!name}")
  done
  if [[ -v DATABASE_URL ]]; then stack_env+=("DATABASE_URL=$DATABASE_URL"); fi
  readonly stack_env
  in_stack "$2"
  exit 0
fi

tag="" earlier="" earlier_page="" serve_digest="" no_earlier_page=0
earlier_page_schema=""
rows=()
while (($# > 0)); do
  case $1 in
    --earlier | --earlier-page | --serve-digest)
      (($# >= 2)) || refuse "$1 takes a value"
      case $1 in
        --earlier) earlier=$2 ;;
        --earlier-page) earlier_page=$2 ;;
        --serve-digest) serve_digest=$2 ;;
      esac
      shift 2
      ;;
    --no-earlier-page) no_earlier_page=1 && shift ;;
    -h | --help) usage && exit 0 ;;
    -*) refuse "unknown option $1" ;;
    *)
      if [[ -z $tag ]]; then tag=$1; else rows+=("$1"); fi
      shift
      ;;
  esac
done
[[ -n $tag ]] || refuse "no tag"
[[ $tag =~ ^legion-envoy-v[0-9]+\.[0-9]+\.[0-9]+$ ]] || refuse "the tag $tag is no legion-envoy-vX.Y.Z"
((${#rows[@]} > 0)) || refuse "no row"
for row in "${rows[@]}"; do
  [[ $row =~ $row_shape ]] || refuse "the row $row is no <spec>[:<grep>] with a spec e2e/<file>.e2e.ts"
done
[[ -z $serve_digest || $serve_digest =~ $digest_shape ]] || refuse "--serve-digest $serve_digest is no sha256:<64 hex>"
((no_earlier_page == 0)) || [[ -n $earlier ]] || refuse "--no-earlier-page needs --earlier"
[[ -z $earlier_page || -n $earlier ]] || refuse "--earlier-page needs --earlier"
if [[ -n $earlier ]]; then
  [[ -d $earlier ]] || refuse "--earlier $earlier is no directory"
  earlier=$(cd "$earlier" && pwd -P)
  [[ -x $earlier/envoy-dispatch && -f $earlier/web/index.html && -f $earlier/COMMIT &&
    $(<"$earlier/COMMIT") =~ ^[0-9a-f]{40}$ ]] ||
    refuse "--earlier $earlier holds no build: an executable envoy-dispatch, web/index.html and a COMMIT"
  earlier_server_commit=${RELEASE_SMOKE_EXPECTED_SERVER_COMMIT:-}
  [[ $earlier_server_commit =~ ^[0-9a-f]{40}$ ]] ||
    refuse "--earlier needs RELEASE_SMOKE_EXPECTED_SERVER_COMMIT with a full commit"
  [[ $(<"$earlier/COMMIT") == "$earlier_server_commit" ]] ||
    refuse "Dispatch B's server commit differs from RELEASE_SMOKE_EXPECTED_SERVER_COMMIT ($earlier_server_commit)"
  earlier_page_commit=$earlier_server_commit
  if [[ -n $earlier_page ]]; then
    [[ -d $earlier_page ]] || refuse "--earlier-page $earlier_page is no directory"
    earlier_page=$(cd "$earlier_page" && pwd -P)
    earlier_page_schema=$earlier_page/blocks.json
    if [[ ! -s $earlier_page_schema ]]; then
      earlier_page_schema=$earlier_page/src/packages/envoy/internal/dispatch/$schema_manifest
    fi
    [[ -s $earlier_page/COMMIT && $(<"$earlier_page/COMMIT") =~ ^[0-9a-f]{40}$ &&
      -s $earlier_page_schema && -s $earlier_page/web/index.html && ! -e $earlier_page/envoy-dispatch ]] ||
      refuse "--earlier-page must name a web-only build with COMMIT, a source manifest and web/index.html"
    earlier_page_commit=${RELEASE_SMOKE_EXPECTED_PAGE_COMMIT:-}
    [[ $earlier_page_commit =~ ^[0-9a-f]{40}$ ]] ||
      refuse "--earlier-page needs RELEASE_SMOKE_EXPECTED_PAGE_COMMIT with a full commit"
    [[ $(<"$earlier_page/COMMIT") == "$earlier_page_commit" ]] ||
      refuse "Dispatch B's page commit differs from RELEASE_SMOKE_EXPECTED_PAGE_COMMIT ($earlier_page_commit)"
    floor=$(awk -F= '$1 == "ROLLBACK_FLOOR_COMMIT" { print $2 }' "$root/packages/envoy/scripts/dispatch-build-pins.txt")
    [[ $floor =~ ^[0-9a-f]{40}$ ]] &&
      env -i "${child_env[@]}" git -C "$root" merge-base --is-ancestor "$floor" "$earlier_server_commit" ||
      refuse "Dispatch B's server commit cannot be proved at or above the rollback floor"
  else
    earlier_page=$earlier
  fi
  if [[ ! -f $earlier/$schema_manifest ]]; then
    printf -v repair 'mkdir -p -- %q && git show %s:packages/envoy/internal/dispatch/%s > %q' \
      "$earlier/${schema_manifest%/*}" "$(<"$earlier/COMMIT")" "$schema_manifest" "$earlier/$schema_manifest"
    refuse "--earlier $earlier is missing $schema_manifest; from this checkout run:
  $repair"
  fi
fi
for command in git crane jq curl sha256sum cmp tar bun bunx; do
  command -v "$command" >/dev/null || refuse "the command $command is needed"
done

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/rows.d"
printf '%s\0' "${rows[@]}" >"$work/rows"
printf '%s' "$earlier" >"$work/earlier"
printf '%s' "$earlier_page" >"$work/earlier-page"
printf '%s' "$earlier_page_schema" >"$work/earlier-page-schema"
if [[ -n $earlier ]]; then
  server_sha=$(sha256sum <"$earlier/envoy-dispatch" | cut -d ' ' -f 1)
  [[ $server_sha =~ ^[0-9a-f]{64}$ ]] || refuse "cannot read Dispatch B's executable digest"
  build_b=$(jq -cn --arg server_commit "$earlier_server_commit" --arg server_exe_sha256 "$server_sha" \
    --arg page_commit "$earlier_page_commit" \
    '{server_commit: $server_commit, server_exe_sha256: $server_exe_sha256, page_commit: $page_commit}') ||
    refuse "cannot record Dispatch B's selected release and page"
else
  build_b=null
fi
printf '%s\n' "$build_b" >"$work/build-b.json" || refuse "cannot save Dispatch B's selected release and page"

rows_commit=$(git -C "$root" rev-parse --verify --quiet HEAD) || rows_commit=UNKNOWN
if tracked_changes=$(git -C "$root" status --porcelain --untracked-files=no); then
  rows_dirty=false
  [[ -z $tracked_changes ]] || rows_dirty=true
else
  rows_dirty='"UNKNOWN"'
fi

image=$(bash "$root/.github/scripts/repo-paths.sh" envoy_image)
commit=$(git -C "$root" rev-parse --verify --quiet "refs/tags/$tag^{commit}") ||
  printf 'release-smoke: this checkout holds no tag %s: fetch it with git fetch origin tag %s\n' "$tag" "$tag" >&2
printf '%s' "$commit" >"$work/tag-commit"
if [[ -n $commit ]] &&
  ! env -i "${child_env[@]}" \
    git -C "$root" show "$commit:packages/envoy/internal/dispatch/$schema_manifest" >"$work/tag-manifest.json" &&
  [[ -n $earlier ]]; then
  refuse "the tag $tag at $commit does not supply packages/envoy/internal/dispatch/$schema_manifest"
fi
version_reference=$image:${tag#legion-envoy-v}
version_tag_digest=$(tag_digest "$version_reference" "$work/crane-version")
commit_tag_digest=UNKNOWN
[[ -z $commit ]] || commit_tag_digest=$(tag_digest "$image:$commit" "$work/crane-commit")
digest_wanted="" digest_wanted_from=UNKNOWN
if [[ $version_tag_digest =~ $digest_shape &&
  ($commit_tag_digest == absent || $commit_tag_digest == "$version_tag_digest") ]]; then
  digest_wanted=$version_tag_digest digest_wanted_from=$version_reference
elif [[ $version_tag_digest == absent && $commit_tag_digest =~ $digest_shape ]]; then
  digest_wanted=$commit_tag_digest digest_wanted_from=$image:$commit
fi
printf '%s' "$digest_wanted" >"$work/digest-wanted"

stopped=""
if [[ -z $digest_wanted ]]; then
  stopped="the digest wanted is UNKNOWN: $version_reference reads $version_tag_digest, and the tag's commit tag reads $commit_tag_digest"
elif ! (cd "$dispatch_dir" && env -i "${child_env[@]}" bun run build:contracts) >&2; then
  stopped="bun run build:contracts failed, and the rows' Playwright imports @legion/contracts from that build"
elif ! env -i "${registry_env[@]}" EXTRACT_TOOL=crane bash "$root/packages/envoy/scripts/extract-envoy-image.sh" \
  --image "$image@${serve_digest:-$digest_wanted}" --out "$work/image" >&2; then
  stopped="the files of $image@${serve_digest:-$digest_wanted} could not be copied"
else
  stack=(DISPATCH_E2E_SERVER_BIN="$work/image/envoy-dispatch" DISPATCH_E2E_WEB_DIST="$work/image/web"
    DISPATCH_E2E_REAL_BROKER=0 DISPATCH_E2E_EMBEDDER=1 DISPATCH_E2E_NO_TEST_HOOKS=1)
  if [[ -n $earlier ]]; then
    mkdir -p -- "$work/server-logs" || refuse "cannot make the stack's server log directory"
    stack+=(DISPATCH_E2E_RELEASE_LOG_DIR="$work/server-logs")
    stack+=(DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_BINARY_B="$earlier/envoy-dispatch")
    if ((!no_earlier_page)); then
      stack+=(DISPATCH_E2E_WEB_DIST_B="$earlier_page/web")
    fi
  fi
  # The stack's inputs beside PATH, HOME and TMPDIR: where Playwright finds its browsers, and the
  # database its harness empties and serves (DATABASE_URL, a PostgreSQL this run may truncate, or a
  # provider of one: Postgres binaries, or an image on the docker host).
  for name in PLAYWRIGHT_BROWSERS_PATH XDG_CACHE_HOME DISPATCH_E2E_PG_BIN \
    DISPATCH_E2E_PG_IMAGE DOCKER_HOST; do
    [[ -z ${!name+set} ]] || stack+=("$name=${!name}")
  done
  if [[ -v DATABASE_URL ]]; then stack+=("DATABASE_URL=$DATABASE_URL"); fi
  (cd "$dispatch_dir" &&
    env -i "${child_env[@]}" "${stack[@]}" \
      bash e2e/acceptance/with-harness.sh bash "$self" --in-stack "$work") >&2
  [[ -s $work/a.json ]] || stopped="the stack did not come up, or ended before its readings"
fi

digest_served=UNKNOWN served=null image_files=null served_detail="no reading: $stopped"
if [[ -s $work/a.json ]]; then
  served=$(jq -c .served "$work/a.json")
  image_files=$(jq -c .files "$work/a.json")
  served_detail=$(jq -r .detail "$work/a.json")
  ! jq -e .matches "$work/a.json" >/dev/null || digest_served=$(<"$work/image/DIGEST")
fi
if [[ -z $digest_wanted || $digest_served == UNKNOWN ]]; then
  digest_step=UNKNOWN
elif [[ $digest_served == "$digest_wanted" ]]; then
  digest_step=PASS
else
  digest_step=FAIL
fi

earlier_commit=null earlier_served=null earlier_files=null earlier_detail=null earlier_matches=true
if [[ -n $earlier ]]; then
  earlier_matches=false
  earlier_commit='"UNKNOWN"'
  earlier_detail=$(jq -n --arg detail "no reading: $stopped" '$detail')
  if [[ -s $work/b.json ]]; then
    earlier_served=$(jq -c .served "$work/b.json")
    earlier_files=$(jq -c .files "$work/b.json")
    earlier_commit=$(jq -c .served.healthz_commit "$work/b.json")
    earlier_detail=$(jq -c .detail "$work/b.json")
    ! jq -e .matches "$work/b.json" >/dev/null || earlier_matches=true
  fi
fi

if [[ -n $stopped ]]; then
  unrun="not run: $stopped"
elif [[ $digest_step != PASS ]]; then
  unrun="not run: the digest step did not pass"
elif [[ $earlier_matches != true ]]; then
  unrun="not run: Dispatch B does not run the earlier build: $(jq -r . <<<"$earlier_detail")"
else
  unrun="not run: the stack ended before this row"
fi

results=()
for ((number = 1; number <= ${#rows[@]}; number++)); do
  file=$work/rows.d/$number
  row=${rows[number - 1]}
  if [[ ! -s $file ]]; then
    entry=$(jq -cn --arg row "$row" --arg detail "$unrun" '{row: $row, result: "UNKNOWN", detail: $detail}')
  elif ! entry=$(jq -ce --arg row "$row" \
    'select(type == "object" and (.result | type) == "string") | {row: $row} + .' "$file" 2>/dev/null); then
    entry=$(jq -cn --arg row "$row" '{row: $row, result: "UNKNOWN", detail: "its result could not be read"}')
  fi
  report=$work/schema-pair-$number.json
  if [[ -s $report ]]; then
    entry=$(jq -c --argjson schema_pair "$(<"$report")" '.schema_pair = $schema_pair' <<<"$entry")
  fi
  results+=("$entry")
done
rows_json=$(printf '%s\n' "${results[@]}" | jq -cs 'map(.schema_pair //= "UNKNOWN")')

if [[ $digest_step == FAIL ]] || jq -e 'any(.[]; .result == "FAIL")' <<<"$rows_json" >/dev/null; then
  result=FAIL status=1
elif [[ $digest_step == PASS && $earlier_matches == true ]] &&
  jq -e --argjson count "${#rows[@]}" 'length == $count and $count > 0 and all(.[]; .result == "PASS")' \
    <<<"$rows_json" >/dev/null; then
  result=PASS status=0
else
  result=UNKNOWN status=2
fi

jq -cn --arg tag "$tag" --arg commit "${commit:-UNKNOWN}" --arg rows_commit "$rows_commit" \
  --argjson rows_dirty "$rows_dirty" --arg image "$image" \
  --arg digest_wanted "${digest_wanted:-UNKNOWN}" --arg digest_wanted_from "$digest_wanted_from" \
  --arg version_tag_digest "$version_tag_digest" --arg commit_tag_digest "$commit_tag_digest" \
  --arg digest_served "$digest_served" --arg digest_served_detail "$served_detail" \
  --argjson served "$served" --argjson image_files "$image_files" \
  --argjson earlier_commit "$earlier_commit" --argjson earlier_served "$earlier_served" \
  --argjson earlier_files "$earlier_files" --argjson earlier_detail "$earlier_detail" \
  --argjson build_b "$build_b" \
  --argjson rows "$rows_json" --arg result "$result" \
  '{tag: $tag, commit: $commit, rows_commit: $rows_commit, rows_dirty: $rows_dirty, image: $image,
    digest_wanted: $digest_wanted, digest_wanted_from: $digest_wanted_from,
    version_tag_digest: $version_tag_digest, commit_tag_digest: $commit_tag_digest,
    digest_served: $digest_served, digest_served_detail: $digest_served_detail,
    served: $served, image_files: $image_files, earlier_commit: $earlier_commit,
    build_b: $build_b,
    earlier_served: $earlier_served, earlier_files: $earlier_files, earlier_detail: $earlier_detail,
    rows: $rows, result: $result}' || {
  printf 'release-smoke: the record could not be written\n' >&2
  exit 2
}
exit "$status"
