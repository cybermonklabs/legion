#!/usr/bin/env bash
# The smoke of one released Dispatch build: the server image a legion-envoy tag published, run on
# the test stack of e2e/acceptance/with-harness.sh, with named Playwright rows run against it.
#
# Usage, from a checkout that holds the rows (normally the tag's own commit):
#
#   DATABASE_URL=<a PostgreSQL this run may empty> \
#     packages/dispatch/e2e/acceptance/release-smoke.sh <tag> <row>... [--earlier <build directory>]
#
# <tag> is a legion-envoy-vX.Y.Z tag of this checkout. The digest wanted is what `crane digest`
# reads for <envoy image>:X.Y.Z, the tag release-envoy-listener.yaml writes only once it has
# checked that it names the index that run built and attested; the envoy image is
# .github/scripts/repo-paths.sh's. A release from before that tag was written, legion-envoy-v37.0.0
# among them, has none: the registry answers MANIFEST_UNKNOWN, and the digest wanted is that of
# <envoy image>:<the tag's commit>. The commit tag is read in both cases, since a later run can
# push another image under it. Where both tags name digests and they differ, or a read gives
# neither a digest nor MANIFEST_UNKNOWN, the digest wanted is UNKNOWN and no stack starts.
#
# Each <row> is <spec>[:<grep>]: a spec file from packages/dispatch and a Playwright --grep, as
# `bun run e2e -- <spec> -g <grep>` takes them, or every test of the spec where no grep is given. A
# row passes when it matched a test and every test it matched passed. A skipped test fails it, and
# a row that matched no test is UNKNOWN.
#
# Before the stack starts, `bun run build:contracts` builds @legion/contracts: the rows' Playwright
# configuration imports it from its build, and e2e/global-setup.ts leaves that build to whoever
# starts Playwright.
#
# The stack runs the image's own files, copied out of the image by its digest with
# packages/envoy/scripts/extract-envoy-image.sh, since no container may run where the e2e harness
# runs: its envoy-dispatch is the harness's Dispatch (DISPATCH_E2E_SERVER_BIN), and its web app is
# the page that server serves and the rows read (DISPATCH_E2E_WEB_DIST). Three readings of the
# running Dispatch process tie it to the image: the SHA-256 of its executable (/proc/<pid>/exe),
# its /healthz commit, and the entry chunk it serves with that chunk's SHA-256. Each is taken
# whatever the others gave, and compared with the image's envoy-dispatch, revision label and
# entry chunk. Where all three match, the digest served is the image's; otherwise it is UNKNOWN.
# The rows run only once the digest served is the digest wanted.
#
# --earlier <build directory>: a build of an earlier release, as
# packages/envoy/scripts/build-dispatch-build.sh or extract-envoy-image.sh writes one
# (envoy-dispatch, web/ and COMMIT). The stack is then the two-process harness that
# `bun run e2e:multiprocess` runs, with Dispatch B on that build (DISPATCH_E2E_BINARY_B and
# DISPATCH_E2E_WEB_DIST_B). The same three readings of Dispatch B must match the build directory,
# or no row runs. Before each row, e2e/acceptance/release-smoke-precondition.spec.ts checks the
# earlier-page precondition: build B's page, loaded through the stack's proxy, sends no
# Dispatch-Web-Capabilities and loads build B's entry chunk. A row whose precondition fails does
# not run, and is UNKNOWN.
#
# Two inputs are a negative control's alone:
#
#   --serve-digest <sha256:…>  the stack runs the image of that digest in place of the tag's,
#                              and the digest wanted stays the tag's: the run fails the digest step.
#   --no-earlier-page          with --earlier, Dispatch B runs the earlier build's server with no
#                              DISPATCH_E2E_WEB_DIST_B, so it serves Dispatch A's page: B's entry
#                              chunk reading differs, and each row is UNKNOWN. It can fail only
#                              where the tag's page differs from the earlier build's.
#
# It prints one JSON record on stdout, and everything else on stderr: tag and commit (the tag's);
# rows_commit and rows_dirty (the checkout the row specs come from, and whether its tracked files
# differ from that commit); image; digest_wanted, digest_wanted_from (the reference that gave it),
# version_tag_digest and commit_tag_digest (each a digest, absent or UNKNOWN); digest_served and
# digest_served_detail; served and image_files (Dispatch A's readings and the image's values);
# earlier_commit, earlier_served, earlier_files and earlier_detail (Dispatch B's, null without
# --earlier); rows (each with its result, PASS, FAIL or UNKNOWN, and a detail); and result. A read
# that returned nothing prints UNKNOWN.
#
# Exit statuses: 0 every reading matches, the digest served is the tag's, and every requested row
# passed with no skip; 1 the stack served another image, or a row failed or skipped; 2 nothing is
# proved: a usage error, a read that returned nothing, a reading that does not match, a stack that
# did not come up, a failed precondition, or a row that matched no test or has no result.
#
# Needs git, crane, jq, curl, sha256sum, cmp, tar, bun, Playwright's Chromium and the harness's own
# input, DATABASE_URL or DISPATCH_E2E_PG_BIN (e2e/acceptance/with-harness.sh). Everything it
# writes goes under one mktemp directory, which it removes.
set -uo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
self=$script_dir/${BASH_SOURCE[0]##*/}
dispatch_dir=$(cd "$script_dir/../.." && pwd)
root=$(cd "$dispatch_dir/../.." && pwd)
readonly script_dir self dispatch_dir root
readonly digest_shape='^sha256:[0-9a-f]{64}$'
readonly row_shape='^(e2e/[^:]+\.e2e\.ts)(:(.+))?$'
readonly entry_shape='<script type="module" crossorigin src="(/assets/[^"]+\.js)"></script>'

usage() {
  cat >&2 <<'USAGE'
usage: release-smoke.sh <tag> <row>... [--earlier <build directory> [--no-earlier-page]]
                        [--serve-digest <sha256:…>]

  <tag>              a legion-envoy-vX.Y.Z tag of this checkout.
  <row>              <spec>[:<grep>], a spec file from packages/dispatch and a Playwright --grep.
  --earlier          a build directory of an earlier release (envoy-dispatch, web/, COMMIT), run
                     as Dispatch B of the two-process harness.
  --no-earlier-page  a negative control: Dispatch B serves Dispatch A's page.
  --serve-digest     a negative control: the stack runs the image of this digest.

exit statuses: 0 every reading matches and every row passed; 1 another image served, or a row
failed; 2 nothing is proved.
USAGE
}

refuse() {
  printf 'release-smoke: %s\n\n' "$*" >&2
  usage
  exit 2
}

# tag_digest <reference> <file>: what `crane digest` reads for <reference>: its digest, `absent`
# where the registry answers MANIFEST_UNKNOWN, or UNKNOWN where it answers neither. crane's stderr
# goes to <file>, and then to this script's stderr.
tag_digest() {
  local answer status
  answer=$(crane digest "$1" 2>"$2")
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

# verdict <report> <exit status>: a row's result and detail, as one JSON object, from Playwright's
# JSON report and its exit status. Every test the run matched must be expected, and Playwright must
# exit 0.
verdict() {
  local report=$1 status=$2
  if [[ ! -s $report ]]; then
    jq -n --arg detail "Playwright exited $status and wrote no report" '{result: "UNKNOWN", detail: $detail}'
    return
  fi
  jq -c --argjson status "$status" '
    [.. | objects | select(has("specs")) | .specs[] | .tests[] | .status] as $tests
    | ([.. | objects | select(has("message")) | .message | strings
        | gsub("\u001b\\[[0-9;]*m"; "")] | first // "" | .[0:600]) as $error
    | (if $error == "" then "" else ": \($error)" end) as $said
    | ($tests | group_by(.) | map("\(length) \(.[0])") | join(", ")) as $counts
    | if ($tests | length) == 0 then {result: "UNKNOWN", detail: "the run matched no test\($said)"}
      elif any($tests[]; . != "expected") then {result: "FAIL", detail: "\($counts)\($said)"}
      elif $status != 0 then {result: "UNKNOWN", detail: "\($counts), and Playwright exited \($status)\($said)"}
      else {result: "PASS", detail: $counts} end' "$report" 2>/dev/null ||
    jq -n --arg detail "$report is no Playwright JSON report" '{result: "UNKNOWN", detail: $detail}'
}

# readings <port> <host> <build directory>: one JSON object. `served` holds what the Dispatch
# process serving <port> runs and serves: its pid, the SHA-256 of its executable, its /healthz
# commit, and the entry chunk its page names with the SHA-256 of that chunk as it serves it. Each
# is taken whatever the others gave, and is UNKNOWN where it could not be. `files` holds the same
# values of <build directory>: its envoy-dispatch, its COMMIT and its web app. `matches` is true
# only where every pair was read and is equal, and `detail` says what differed.
readings() {
  local port=$1 host=$2 build=$3 pids answer page
  local pid=UNKNOWN exe=UNKNOWN commit=UNKNOWN entry=UNKNOWN entry_sum=UNKNOWN
  local file_exe=UNKNOWN file_commit=UNKNOWN file_entry=UNKNOWN file_entry_sum=UNKNOWN
  mapfile -t pids < <(
    printf '%s\0' /proc/[0-9]*/environ |
      xargs -0 grep -lsz -x -e "DISPATCH_PORT=$port" -- 2>/dev/null |
      xargs -r grep -lsz -e '^DISPATCH_WEB_DIST=' -- 2>/dev/null |
      sed -e 's#^/proc/##' -e 's#/environ$##'
  )
  ((${#pids[@]} != 1)) || pid=${pids[0]}
  if [[ $pid != UNKNOWN ]] && answer=$({ sha256sum <"/proc/$pid/exe"; } 2>/dev/null | cut -d ' ' -f 1); then
    exe=${answer:-UNKNOWN}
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
  if [[ $(<"$build/web/index.html") =~ $entry_shape ]]; then
    file_entry=${BASH_REMATCH[1]}
    [[ ! -f $build/web$file_entry ]] || file_entry_sum=$(sha256sum <"$build/web$file_entry" | cut -d ' ' -f 1)
  fi
  jq -n --arg port "$port" --arg count "${#pids[@]}" --arg pid "$pid" --arg exe "$exe" \
    --arg commit "$commit" --arg entry "$entry" --arg entry_sum "$entry_sum" --arg file_exe "$file_exe" \
    --arg file_commit "$file_commit" --arg file_entry "$file_entry" --arg file_entry_sum "$file_entry_sum" '
    {served: {pid: $pid, exe_sha256: $exe, healthz_commit: $commit, entry_chunk: $entry,
              entry_chunk_sha256: $entry_sum},
     files: {exe_sha256: $file_exe, commit: $file_commit, entry_chunk: $file_entry,
             entry_chunk_sha256: $file_entry_sum}}
    | def differs(a; b): a == "UNKNOWN" or b == "UNKNOWN" or a != b;
      [if .served.pid == "UNKNOWN"
         then "\($count) processes name DISPATCH_PORT=\($port) and a DISPATCH_WEB_DIST" else empty end,
       if differs(.served.exe_sha256; .files.exe_sha256)
         then "executable SHA-256 \(.served.exe_sha256), the build \(.files.exe_sha256)" else empty end,
       if differs(.served.healthz_commit; .files.commit)
         then "/healthz commit \(.served.healthz_commit), the build \(.files.commit)" else empty end,
       if differs(.served.entry_chunk; .files.entry_chunk)
          or differs(.served.entry_chunk_sha256; .files.entry_chunk_sha256)
         then "entry chunk \(.served.entry_chunk) (SHA-256 \(.served.entry_chunk_sha256)), the build \(.files.entry_chunk) (SHA-256 \(.files.entry_chunk_sha256))"
         else empty end] as $differences
    | .matches = ($differences == [])
    | .detail = if .matches
        then "process \(.served.pid) on port \($port) runs the build envoy-dispatch, reports its commit and serves its entry chunk"
        else "on port \($port): \($differences | join("; "))" end'
}

# precondition <work> <row number> <earlier>: whether build B's page sends no capability and loads
# build B's entry chunk. Where it does not, the row's result is written as UNKNOWN.
precondition() {
  local work=$1 number=$2 earlier=$3 status said
  local report=$work/precondition-$number.json
  (cd "$dispatch_dir" &&
    RELEASE_SMOKE_EARLIER_WEB=$earlier/web PLAYWRIGHT_JSON_OUTPUT_NAME=$report \
      bunx playwright test e2e/acceptance/release-smoke-precondition.spec.ts --workers=1 \
      --retries=0 --reporter=list,json --output "$work/precondition-$number") >&2
  status=$?
  said=$(verdict "$report" "$status")
  [[ $(jq -r .result <<<"$said") != PASS ]] || return 0
  jq '{result: "UNKNOWN", detail: "the earlier-page precondition did not pass, so the row did not run: \(.detail)"}' \
    <<<"$said" >"$work/rows.d/$number"
  return 1
}

# play <work> <row number> <row>: the row's Playwright run against the stack, and its result.
play() {
  local work=$1 number=$2 row=$3 status args
  local report=$work/row-$number.json
  [[ $row =~ $row_shape ]]
  args=(--config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0
    "--reporter=list,json" "${BASH_REMATCH[1]}")
  [[ -z ${BASH_REMATCH[3]} ]] || args+=(--grep "${BASH_REMATCH[3]}")
  (cd "$dispatch_dir" && PLAYWRIGHT_JSON_OUTPUT_NAME=$report bunx playwright test "${args[@]}") >&2
  status=$?
  verdict "$report" "$status" >"$work/rows.d/$number"
}

# in_stack <work>: the part that runs inside the stack, with its variables exported: the readings
# of Dispatch A against the image (a.json) and of Dispatch B against the earlier build (b.json),
# and each row, once both match and the image is the one wanted.
in_stack() {
  local work=$1 earlier digest_wanted host number=0 row
  earlier=$(<"$work/earlier")
  digest_wanted=$(<"$work/digest-wanted")
  host=127.0.0.1:${DISPATCH_E2E_PORT:-}
  if [[ -z $earlier ]]; then
    readings "${DISPATCH_E2E_PORT:-}" "$host" "$work/image" >"$work/a.json"
  else
    readings "${DISPATCH_E2E_PORT_A:-}" "$host" "$work/image" >"$work/a.json"
    readings "${DISPATCH_E2E_PORT_B:-}" "$host" "$earlier" >"$work/b.json"
  fi
  jq -e .matches "$work/a.json" >/dev/null && [[ $(<"$work/image/DIGEST") == "$digest_wanted" ]] ||
    return 0
  [[ -z $earlier ]] || jq -e .matches "$work/b.json" >/dev/null || return 0
  while IFS= read -r -d '' row; do
    number=$((number + 1))
    if [[ -z $earlier ]] || precondition "$work" "$number" "$earlier"; then
      play "$work" "$number" "$row"
    fi
  done <"$work/rows"
}

if [[ ${1:-} == --in-stack ]]; then
  in_stack "$2"
  exit 0
fi

tag="" earlier="" serve_digest="" no_earlier_page=0
rows=()
while (($# > 0)); do
  case $1 in
    --earlier | --serve-digest)
      (($# >= 2)) || refuse "$1 takes a value"
      if [[ $1 == --earlier ]]; then earlier=$2; else serve_digest=$2; fi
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
if [[ -n $earlier ]]; then
  [[ -d $earlier ]] || refuse "--earlier $earlier is no directory"
  earlier=$(cd "$earlier" && pwd -P)
  [[ -x $earlier/envoy-dispatch && -f $earlier/web/index.html && -f $earlier/COMMIT &&
    $(<"$earlier/COMMIT") =~ ^[0-9a-f]{40}$ ]] ||
    refuse "--earlier $earlier holds no build: an executable envoy-dispatch, web/index.html and a COMMIT"
fi
for command in git crane jq curl sha256sum cmp tar bun bunx; do
  command -v "$command" >/dev/null || refuse "the command $command is needed"
done

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/rows.d"
printf '%s\0' "${rows[@]}" >"$work/rows"
printf '%s' "$earlier" >"$work/earlier"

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
elif ! (cd "$dispatch_dir" && bun run build:contracts) >&2; then
  stopped="bun run build:contracts failed, and the rows' Playwright imports @legion/contracts from that build"
elif ! EXTRACT_TOOL=crane bash "$root/packages/envoy/scripts/extract-envoy-image.sh" \
  --image "$image@${serve_digest:-$digest_wanted}" --out "$work/image" >&2; then
  stopped="the files of $image@${serve_digest:-$digest_wanted} could not be copied"
else
  stack=(DISPATCH_E2E_SERVER_BIN="$work/image/envoy-dispatch" DISPATCH_E2E_WEB_DIST="$work/image/web"
    DISPATCH_E2E_REAL_BROKER=0)
  if [[ -n $earlier ]]; then
    stack+=(DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_EMBEDDER=1 DISPATCH_E2E_BINARY_B="$earlier/envoy-dispatch")
    ((no_earlier_page)) || stack+=(DISPATCH_E2E_WEB_DIST_B="$earlier/web")
  fi
  # A caller's deployed-run or two-process settings would point the rows elsewhere.
  (cd "$dispatch_dir" &&
    env -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS -u DISPATCH_E2E_PROCESSES \
      -u DISPATCH_E2E_EMBEDDER -u DISPATCH_E2E_BINARY_B -u DISPATCH_E2E_WEB_DIST_B "${stack[@]}" \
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

# One entry for each requested row, whatever its file holds.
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
  results+=("$entry")
done
rows_json=$(printf '%s\n' "${results[@]}" | jq -cs .)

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
  --argjson rows "$rows_json" --arg result "$result" \
  '{tag: $tag, commit: $commit, rows_commit: $rows_commit, rows_dirty: $rows_dirty, image: $image,
    digest_wanted: $digest_wanted, digest_wanted_from: $digest_wanted_from,
    version_tag_digest: $version_tag_digest, commit_tag_digest: $commit_tag_digest,
    digest_served: $digest_served, digest_served_detail: $digest_served_detail,
    served: $served, image_files: $image_files, earlier_commit: $earlier_commit,
    earlier_served: $earlier_served, earlier_files: $earlier_files, earlier_detail: $earlier_detail,
    rows: $rows, result: $result}' || {
  printf 'release-smoke: the record could not be written\n' >&2
  exit 2
}
exit "$status"
