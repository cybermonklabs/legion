#!/usr/bin/env bash
# The smoke of one released Dispatch build: the server image a legion-envoy tag published, run on
# the test stack of e2e/acceptance/with-harness.sh, with named Playwright rows run against it.
#
# Usage, from a checkout that holds the rows (normally the tag's own commit):
#
#   DATABASE_URL=<a PostgreSQL this run may empty> \
#     packages/dispatch/e2e/acceptance/release-smoke.sh <tag> <row>... [--earlier <build directory>]
#
# <tag> is a legion-envoy-vX.Y.Z tag of this checkout. Its image is <envoy image>:<the tag's
# commit>, the index release-envoy-listener.yaml pushes and attests for that commit, which every
# release has: an older release, legion-envoy-v37.0.0 among them, has no envoy:X.Y.Z. The envoy
# image is .github/scripts/repo-paths.sh's. `crane digest` reads its digest: the digest wanted.
#
# Each <row> is <spec>[:<grep>]: a spec file from packages/dispatch and a Playwright --grep, as
# `bun run e2e -- <spec> -g <grep>` takes them, or every test of the spec where no grep is given. A
# row passes when it matched a test and every test it matched passed. A skipped test fails it, and
# a row that matched no test is UNKNOWN.
#
# The stack runs the image's own files, copied out of the image by its digest with
# packages/envoy/scripts/extract-envoy-image.sh, since no container may run where the e2e harness
# runs: its envoy-dispatch is the harness's Dispatch (DISPATCH_E2E_SERVER_BIN), and its web app is
# the page that server serves and the rows read (DISPATCH_E2E_WEB_DIST). The digest served is read
# from the running stack: it is the digest of the copied image whose envoy-dispatch the stack's
# Dispatch process executes (the SHA-256 of its /proc/<pid>/exe), whose revision label that
# process's /healthz reports as its commit, and whose entry chunk it serves byte for byte. Where
# any of the three does not hold, the digest served is UNKNOWN. The rows run only once the digest
# served is the digest wanted.
#
# --earlier <build directory>: a build of an earlier release, as
# packages/envoy/scripts/build-dispatch-build.sh or extract-envoy-image.sh writes one
# (envoy-dispatch, web/ and COMMIT). The stack is then the two-process harness that
# `bun run e2e:multiprocess` runs, with Dispatch B on that build (DISPATCH_E2E_BINARY_B and
# DISPATCH_E2E_WEB_DIST_B). Before each row, e2e/acceptance/release-smoke-precondition.spec.ts
# checks the earlier-page precondition: build B's page sends no Dispatch-Web-Capabilities and loads
# build B's entry chunk. A row whose precondition fails does not run, and is UNKNOWN. The earlier
# build's commit the record names is the one Dispatch B's /healthz reports.
#
# Two inputs are a negative control's alone:
#
#   --serve-digest <sha256:…>  the stack runs the image of that digest in place of the tag's,
#                              and the digest wanted stays the tag's: the run fails the digest step.
#   --no-earlier-page          with --earlier, Dispatch B runs the earlier build's server with no
#                              DISPATCH_E2E_WEB_DIST_B, so it serves Dispatch A's page: the
#                              precondition reports each row UNKNOWN.
#
# It prints one JSON record on stdout, and everything else on stderr: tag, commit (the tag's),
# image, digest_wanted, digest_served and digest_served_detail, earlier_commit (null without
# --earlier), rows (each with its result, PASS, FAIL or UNKNOWN, and a detail) and result. A read
# that returned nothing prints UNKNOWN.
#
# Exit statuses: 0 the digest served is the tag's and every row passed with no skip; 1 the stack
# served another image, or a row failed or skipped; 2 nothing is proved: a usage error, a read that
# returned nothing, a stack that did not come up, a failed precondition or a row that matched no
# test.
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

exit statuses: 0 the digest served is the tag's and every row passed; 1 another image served, or a
row failed; 2 nothing is proved.
USAGE
}

refuse() {
  printf 'release-smoke: %s\n\n' "$*" >&2
  usage
  exit 2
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

# served_by <work> <port> <host>: the digest of the copied image the Dispatch process serving <port>
# runs, into <work>/served-digest, and what was read, into <work>/served-detail.
served_by() {
  local work=$1 port=$2 host=$3 pids pid ran image_sum ran_sum commit page entry image_entry
  local image=$work/image
  read_as() {
    printf '%s' "$1" >"$work/served-digest"
    printf '%s' "$2" >"$work/served-detail"
  }
  mapfile -t pids < <(
    printf '%s\0' /proc/[0-9]*/environ |
      xargs -0 grep -lsz -x -e "DISPATCH_PORT=$port" -- 2>/dev/null |
      xargs -r grep -lsz -e '^DISPATCH_WEB_DIST=' -- 2>/dev/null |
      sed -e 's#^/proc/##' -e 's#/environ$##'
  )
  if ((${#pids[@]} != 1)); then
    read_as "" "${#pids[@]} processes name DISPATCH_PORT=$port and a DISPATCH_WEB_DIST: no one Dispatch process serves that port"
    return
  fi
  pid=${pids[0]}
  ran=$(readlink "/proc/$pid/exe")
  ran_sum=$(sha256sum <"/proc/$pid/exe" | cut -d ' ' -f 1)
  image_sum=$(sha256sum <"$image/envoy-dispatch" | cut -d ' ' -f 1)
  if [[ -z $ran_sum || $ran_sum != "$image_sum" ]]; then
    read_as "" "Dispatch's process $pid on port $port runs $ran, whose SHA-256 is ${ran_sum:-unread}, not the copied image's envoy-dispatch, $image_sum"
    return
  fi
  commit=$(curl -fsS --max-time 60 -H "Host: $host" "http://127.0.0.1:$port/healthz" | jq -r '.commit // empty')
  if [[ $commit != "$(<"$image/COMMIT")" ]]; then
    read_as "" "Dispatch's process $pid runs the image's envoy-dispatch, and its /healthz commit is ${commit:-unread}, not the image's revision label $(<"$image/COMMIT")"
    return
  fi
  page=$(curl -fsS --max-time 60 -H "Host: $host" "http://127.0.0.1:$port/")
  [[ $(<"$image/web/index.html") =~ $entry_shape ]] && image_entry=${BASH_REMATCH[1]}
  [[ $page =~ $entry_shape ]] && entry=${BASH_REMATCH[1]}
  if [[ -z ${entry:-} || ${entry:-} != "${image_entry:-}" ]] ||
    ! curl -fsS --max-time 60 -H "Host: $host" "http://127.0.0.1:$port$entry" | cmp -s - "$image/web$entry"; then
    read_as "" "Dispatch's process $pid runs the image's envoy-dispatch at its commit, and its page's entry chunk ${entry:-unread} is not the image's ${image_entry:-unread}, byte for byte"
    return
  fi
  read_as "$(<"$image/DIGEST")" "Dispatch's process $pid on port $port runs the image's envoy-dispatch (SHA-256 $ran_sum), reports its commit $commit and serves its entry chunk $entry"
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

# in_stack <work>: the part that runs inside the stack, with its variables exported: the digest
# served, the earlier build's commit, and each row.
in_stack() {
  local work=$1 earlier digest_wanted port host number=0 row
  earlier=$(<"$work/earlier")
  digest_wanted=$(<"$work/digest-wanted")
  host=127.0.0.1:${DISPATCH_E2E_PORT:-}
  port=${DISPATCH_E2E_PORT:-}
  [[ -z $earlier ]] || port=${DISPATCH_E2E_PORT_A:-}
  served_by "$work" "$port" "$host"
  if [[ -n $earlier ]]; then
    curl -fsS --max-time 60 -H "Host: $host" "http://127.0.0.1:${DISPATCH_E2E_PORT_B:-}/healthz" |
      jq -r '.commit // empty' >"$work/earlier-commit"
  fi
  [[ $(<"$work/served-digest") == "$digest_wanted" ]] || return 0
  mkdir -p "$work/rows.d"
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

image=$(bash "$root/.github/scripts/repo-paths.sh" envoy_image)
commit=$(git -C "$root" rev-parse --verify --quiet "refs/tags/$tag^{commit}") ||
  printf 'release-smoke: this checkout holds no tag %s: fetch it with git fetch origin tag %s\n' "$tag" "$tag" >&2
digest_wanted=""
if [[ -n $commit ]]; then
  digest_wanted=$(crane digest "$image:$commit")
  [[ $digest_wanted =~ $digest_shape ]] || digest_wanted=""
fi
printf '%s' "$digest_wanted" >"$work/digest-wanted"

served_detail="no stack started: the digest wanted is unknown"
if [[ -n $digest_wanted ]]; then
  served_detail="no stack came up"
  if ! EXTRACT_TOOL=crane bash "$root/packages/envoy/scripts/extract-envoy-image.sh" \
    --image "$image@${serve_digest:-$digest_wanted}" --out "$work/image" >&2; then
    served_detail="the files of $image@${serve_digest:-$digest_wanted} could not be copied"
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
  fi
fi

digest_served=$(cat "$work/served-digest" 2>/dev/null)
[[ ! -s $work/served-detail ]] || served_detail=$(<"$work/served-detail")
[[ $digest_served =~ $digest_shape ]] || digest_served=UNKNOWN
if [[ -z $digest_wanted || $digest_served == UNKNOWN ]]; then
  digest_step=UNKNOWN
elif [[ $digest_served == "$digest_wanted" ]]; then
  digest_step=PASS
else
  digest_step=FAIL
fi
unrun="not run: the digest step did not pass"
[[ $digest_step != PASS ]] || unrun="not run: the stack ended before this row"

earlier_commit=null
if [[ -n $earlier ]]; then
  earlier_commit=$(cat "$work/earlier-commit" 2>/dev/null)
  [[ $earlier_commit =~ ^[0-9a-f]{40}$ ]] || earlier_commit=UNKNOWN
  earlier_commit=$(jq -n --arg commit "$earlier_commit" '$commit')
fi

results=()
for ((number = 1; number <= ${#rows[@]}; number++)); do
  file=$work/rows.d/$number
  [[ -s $file ]] || jq -n --arg detail "$unrun" '{result: "UNKNOWN", detail: $detail}' >"$file"
  results+=("$(jq -c --arg row "${rows[number - 1]}" '{row: $row} + .' "$file")")
done
rows_json=$(printf '%s\n' "${results[@]}" | jq -cs .)

if [[ $digest_step == FAIL ]] || jq -e 'any(.[]; .result == "FAIL")' <<<"$rows_json" >/dev/null; then
  result=FAIL status=1
elif [[ $digest_step == UNKNOWN ]] || jq -e 'any(.[]; .result != "PASS")' <<<"$rows_json" >/dev/null; then
  result=UNKNOWN status=2
else
  result=PASS status=0
fi

jq -cn --arg tag "$tag" --arg commit "${commit:-UNKNOWN}" --arg image "$image" \
  --arg digest_wanted "${digest_wanted:-UNKNOWN}" --arg digest_served "$digest_served" \
  --arg digest_served_detail "$served_detail" --argjson earlier_commit "$earlier_commit" \
  --argjson rows "$rows_json" --arg result "$result" \
  '{tag: $tag, commit: $commit, image: $image, digest_wanted: $digest_wanted,
    digest_served: $digest_served, digest_served_detail: $digest_served_detail,
    earlier_commit: $earlier_commit, rows: $rows, result: $result}'
exit "$status"
