#!/usr/bin/env bash

GH_WAIT_MARGIN=30
_GH_READ_SOURCE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")

gh_wait_reset() {
  local into='' dir status=0 kind reset=0 seconds until wake now pause limit deadline why failure=''
  if [ "${1:-}" = --stderr ]; then
    into=$2
    shift 2
  fi
  dir=$(mktemp -d) || return 1
  _gh_read_shim "$dir"
  _gh_read_run "$dir" "$@" || status=$?
  _gh_read_note "$dir" || :
  kind=$(_gh_read_refusal "$status" "$dir")
  if [ -n "$kind" ]; then
    case $kind in
      budget)
        if ! reset=$(_gh_read_reset 2> "$dir/probe"); then
          failure="GitHub refused this call for its API rate limit, and its rate_limit route did not say when the budget resets ($(head -n 1 "$dir/probe"))"
          reset=0
        fi
        ;;
      budget\ *) reset=${kind#budget } kind=budget ;;
      secondary\ *) seconds=${kind#secondary } kind=secondary ;;
    esac
    now=$(date +%s)
    wake=$now
    if [ "$kind" = budget ] && [ "$reset" -gt 0 ]; then
      wake=$((reset + 1 > now ? reset + 1 : now))
      until="the API budget is spent until $(_gh_read_utc "$reset")"
    elif [ "$kind" = secondary ]; then
      wake=$((now + seconds + 1))
      until="GitHub's secondary rate limit asks this call to wait $seconds s (its retry-after), until $(_gh_read_utc "$wake")"
    fi
    if [ -z "$failure" ] && [ "$wake" -gt "$now" ]; then
      if ! limit=$(_gh_read_deadline); then
        failure="$until, and $limit, so this step does not wait for it; re-run the job after that time"
      else
        deadline=${limit%% *} why=${limit#* }
        if [ $((wake + GH_WAIT_MARGIN)) -gt "$deadline" ]; then
          failure="$until, past this $why's limit at $(_gh_read_utc "$deadline"); re-run the job after that time"
        fi
      fi
    fi
    if [ -z "$failure" ]; then
      cat "$dir/err" >&2
      now=$(date +%s)
      pause=$((wake > now ? wake - now : 0))
      if [ "$pause" -gt 0 ]; then
        echo "::warning::$until; waiting $pause s for it, within this $why's limit at $(_gh_read_utc "$deadline"), then calling once more" >&2
        sleep "$pause"
      fi
      status=0
      _gh_read_run "$dir" "$@" || status=$?
      _gh_read_note "$dir" || :
      if [ -n "$(_gh_read_refusal "$status" "$dir")" ]; then
        if [ "$kind" = budget ] && [ "$reset" -gt 0 ]; then
          failure="the API budget is still spent after the wait for its reset at $(_gh_read_utc "$reset"); re-run the job once GitHub's rate_limit route shows it back"
        elif [ "$kind" = secondary ]; then
          failure="GitHub refused this call for its rate limit again after the wait ($until); re-run the job"
        else
          failure="GitHub refused this call for its API rate limit twice, and its rate_limit route showed neither the core nor the graphql budget at 0 between the two; re-run the job"
        fi
      fi
    fi
  fi
  if [ -n "$into" ]; then
    cat "$dir/err" > "$into"
  else
    cat "$dir/err" >&2
  fi
  if [ -n "$failure" ]; then
    echo "::error::$failure" >&2
    status=75
  elif [ "$status" -eq 0 ]; then
    cat "$dir/out" || {
      status=$?
      printf 'gh-read.sh: could not read the saved output of %s (exit %s)\n' "${1##*/}" "$status" >&2
    }
  elif [ ! -s "$dir/err" ]; then
    printf 'gh-read.sh: %s exited %s without writing to stderr. Its stdout is not passed on.\n' "${1##*/}" "$status" >&2
  fi
  rm -rf "$dir"
  return "$status"
}

gh_read() {
  local attempt output status permanent
  permanent=$(mktemp) || return 1
  for attempt in 1 2 3; do
    if output=$(GH_READ_PERMANENT=$permanent gh_wait_reset "$@"); then
      printf '%s' "$output"
      status=0
      break
    else
      status=$?
    fi
    if [ -s "$permanent" ]; then
      status=77
      break
    fi
    [ "$status" -eq 75 ] || status=1
    if [ "$status" -eq 75 ] && _gh_read_deadline > /dev/null; then
      break
    fi
    [ "$attempt" -eq 3 ] || sleep $((attempt * ${GH_RETRY_SECONDS:-10}))
  done
  rm -f "$permanent"
  return "$status"
}

_gh_read_shim() {
  local real=${GH_READ_GH:-}
  [ -n "$real" ] || real=$(type -P gh) || return 0
  mkdir -p "$1/bin" || return 0
  printf '%s\n' "$real" > "$1/gh"
  printf '#!/usr/bin/env bash\n_GH_READ_SHIM=yes\nsource %q && _gh_read_gh %q "$@"\n' "$_GH_READ_SOURCE" "$1/answer" > "$1/bin/gh"
  chmod +x "$1/bin/gh"
}

_gh_read_run() {
  local dir=$1 status=0
  shift
  : > "$dir/answer"
  if [ -x "$dir/bin/gh" ]; then
    GH_READ_GH=$(<"$dir/gh") PATH="$dir/bin:$PATH" "$@" > "$dir/out" 2> "$dir/err" || status=$?
  else
    "$@" > "$dir/out" 2> "$dir/err" || status=$?
  fi
  return "$status"
}

_gh_read_gh() {
  local answer=$1 status=0 arg traced='' opaque='' classify='' trace pid='' pending='' stdin='' budgets parsed=0
  shift
  PATH=${PATH#"${answer%/answer}/bin:"}
  budgets=$(_gh_read_budgets "$@")
  if [ "${1:-}" = api ]; then
    traced=yes
    for arg in "$@"; do
      case $arg in --paginate | --paginate=*) opaque=yes ;; esac
    done
  elif [ "${1:-} ${2:-}" = "run list" ] && [ -n "${GH_READ_PERMANENT:-}" ]; then
    traced=yes
    opaque=yes
  fi
  if [ -z "$traced" ] || { [ -n "$opaque" ] && [ -z "${GH_READ_PERMANENT:-}" ]; } ||
    ! trace=$(mktemp "$answer.trace.XXXXXX"); then
    echo "unread $budgets" > "$answer"
    [ -z "${GH_READ_PERMANENT:-}" ] || : > "$GH_READ_PERMANENT"
    exec "$GH_READ_GH" "$@"
  fi
  { exec {stdin}<&0; } 2> /dev/null || stdin=''
  trap 'if [ -n "$pid" ]; then kill -s TERM "$pid" 2> /dev/null; else pending=TERM; fi' TERM
  trap 'if [ -n "$pid" ]; then kill -s INT "$pid" 2> /dev/null; else pending=INT; fi' INT
  trap 'if [ -n "$pid" ]; then kill -s HUP "$pid" 2> /dev/null; else pending=HUP; fi' HUP
  (
    export GH_DEBUG=api
    if [ -n "$stdin" ]; then
      exec "$GH_READ_GH" "$@" <&"$stdin" {stdin}<&- 2> "$trace"
    fi
    exec "$GH_READ_GH" "$@" <&- 2> "$trace"
  ) &
  pid=$!
  [ -z "$pending" ] || kill -s "$pending" "$pid" 2> /dev/null
  [ -z "$stdin" ] || exec {stdin}<&-
  while :; do
    status=0
    wait "$pid" || status=$?
    if [ "$status" -le 128 ] || ! kill -0 "$pid" 2> /dev/null; then
      break
    fi
  done
  trap - TERM INT HUP
  if [ "$status" -ne 0 ] && [ -n "${GH_READ_PERMANENT:-}" ]; then
    classify=yes
  fi
  _gh_read_answer "$trace" "$answer" "$budgets" "$classify" >&2 || parsed=$?
  if [ "$parsed" -eq 3 ] && [ -n "$classify" ]; then
    _gh_read_json_pages "$trace" "$answer" "$budgets"
  fi
  _gh_read_permanent "$answer" "$trace" "$status"
  if [ -n "$opaque" ] || [ "$parsed" -eq 3 ]; then
    echo "unread $budgets" > "$answer"
  fi
  _gh_read_observe "$answer"
  rm -f "$trace" "$answer.body" "$answer.evidence"
  return "$status"
}

_gh_read_budgets() {
  local arg skip='' route=''
  case ${1:-} in
    api) ;;
    run | cache)
      echo core
      return
      ;;
    workflow)
      if [ "${2:-}" = run ]; then
        for arg in "$@"; do
          case $arg in
            -r | -r?* | --ref | --ref=*)
              echo core
              return
              ;;
          esac
        done
        echo core graphql
      else
        echo core
      fi
      return
      ;;
    *)
      echo core graphql
      return
      ;;
  esac
  shift
  for arg in "$@"; do
    if [ -n "$skip" ]; then
      skip=''
      continue
    fi
    case $arg in
      -X | --method | -H | --header | -f | --raw-field | -F | --field | --input | -q | --jq | \
        -t | --template | -p | --preview | --hostname | --cache) skip=yes ;;
      -*) ;;
      *)
        route=$arg
        break
        ;;
    esac
  done
  if [ "$route" = graphql ]; then echo graphql; else echo core; fi
}

_gh_read_answer() {
  awk -v answer="$2" -v budgets="$3" -v classify="${4:-}" '
    BEGIN {
      if (classify != "") {
        printf "" > (answer ".evidence")
        if (budgets == "graphql") printf "" > (answer ".body")
      }
    }
    NR == FNR {
      if (/^\* Request at /) { if (!first) first = FNR; requests++ }
      if (/^\* Request took /) last = FNR
      next
    }
    !first || FNR < first || (last >= first && FNR > last) {
      print
      if (classify != "") print > (answer ".evidence")
      next
    }
    !code && /^\* Request to / { url = $4; next }
    !code && /^< HTTP\// { code = $3; next }
    code && !body && /^< / { headers = headers substr($0, 3) "\n"; next }
    code {
      body = 1
      if (classify != "" && requests == 1 && FNR < last) {
        print > (answer ".evidence")
        if (code == "200" && budgets == "graphql") print > (answer ".body")
      }
    }
    END {
      if (code == "" || url == "" || code ~ /^3/ || requests > 1) print "unread " budgets > answer
      else printf "%s\n%s\n%s", code, url, headers > answer
      if (requests > 1 && code ~ /^[23]/) exit 3
    }
  ' "$1" "$1"
}

_gh_read_json_pages() {
  python3 - "$1" "$2" "$3" 2> /dev/null <<'PY'
import re
import sys
from pathlib import Path

trace, answer, budgets = sys.argv[1:]
status_line = re.compile(r"< HTTP/\S+ ([0-9]{3})(?: |$)")
trailer = re.compile(r"\* Request took [^\r\n]+")
too_long = re.compile(
    r"\* body is too long, skipping \(contains more than [0-9]+ bytes\)"
    r"|\* body is too long \([0-9]+ bytes\) to print, skipping \(longer than [0-9]+ bytes\)"
)
body = None
evidence = None
try:
    with open(trace, encoding="utf-8") as stream:
        def take():
            line = stream.readline()
            if not line:
                raise ValueError("truncated SDK request")
            return line.rstrip("\r\n")

        line = take()
        while not line.startswith("* Request at "):
            line = take()
        while True:
            url = ""
            while True:
                line = take()
                if line.startswith("* Request to "):
                    url = line.removeprefix("* Request to ")
                status = status_line.match(line)
                if status:
                    code = status[1]
                    break
                if trailer.fullmatch(line):
                    raise ValueError("request got no answer")
            if not url:
                raise ValueError("no URL")
            headers = []
            line = take()
            while line.startswith("< "):
                headers.append(line[2:])
                line = take()
            if line:
                raise ValueError("no header/body separator")
            if code.startswith("3"):
                lengths = [header.split(":", 1)[1].strip() for header in headers
                           if header.split(":", 1)[0].lower() == "content-length"]
                if lengths != ["0"] or not trailer.fullmatch(take()):
                    raise ValueError("not a validated empty redirect")
                line = take()
                if not line.startswith("* Request at "):
                    raise ValueError("redirect has no next request")
                continue
            if not code.startswith("2"):
                # Everything after this separator belongs to this failed response, until the
                # real final trailer. None of it is read as another request/status/header.
                rest = stream.read().splitlines()
                ends = [i for i, item in enumerate(rest) if trailer.fullmatch(item)]
                if ends:
                    evidence = "\n".join(rest[:ends[-1]]) + "\n"
                break
            content_types = [header.split(":", 1)[1].removeprefix(" ")
                             for header in headers
                             if header.split(":", 1)[0].lower() == "content-type"]
            if content_types != ["application/json; charset=utf-8"]:
                raise ValueError("not the SDK JSON formatter")
            line = take()
            body = [] if budgets == "graphql" else None
            if line in ("{}", "[]", "{", "["):
                opening = line
                if body is not None:
                    body.append(line)
                line = take()
                if opening in ("{", "["):
                    while line.startswith(" "):
                        if body is not None:
                            body.append(line)
                        line = take()
                    if line != ("}" if opening == "{" else "]"):
                        raise ValueError("not SDK pretty-printed JSON")
                    if body is not None:
                        body.append(line)
                    line = take()
            elif too_long.fullmatch(line) or line == "* body contains binary data":
                body = None
                line = take()
            if line == "":
                line = take()
            if not trailer.fullmatch(line):
                raise ValueError("no SDK trailer after a formatted body")
            line = stream.readline().rstrip("\r\n")
            if not line.startswith("* Request at "):
                break
    if evidence is not None:
        with open(answer + ".evidence", "a", encoding="utf-8") as output:
            output.write(evidence)
    if budgets == "graphql" and code == "200":
        Path(answer + ".body").write_text("\n".join(body or []), encoding="utf-8")
    Path(answer).write_text(f"{code}\n{url}\n" + "".join(header + "\n" for header in headers),
                            encoding="utf-8")
except (OSError, ValueError, UnicodeError):
    # A failed write may have truncated metadata. Leave no partial status as evidence.
    try:
        Path(answer).write_text(f"unread {budgets}\n", encoding="utf-8")
    except OSError:
        pass
PY
}

_gh_read_permanent() {
  local into=${GH_READ_PERMANENT:-} code url first
  [ -n "$into" ] || return 0
  : > "$into"
  [ "$3" -ne 0 ] || return 0
  code=$(sed -n 1p "$1")
  url=$(sed -n 2p "$1")
  case $code in
    401 | 404 | 410) ;;
    403)
      [ -s "$1.evidence" ] || return 0
      grep -qE '^gh: .+ \(HTTP 403\)$|^(failed to get runs: )?HTTP 403: .+ ' \
        "$1.evidence" || return 0
      [ -z "$(_gh_read_limit "$1")" ] || return 0
      if grep -qiE 'secondary rate limit|rate limit exceeded' "$1.evidence"; then return 0; fi
      ;;
    200)
      [[ $url =~ ^https?://[^/]+(/api)?/graphql$ ]] || return 0
      jq -e '.errors | type == "array" and length > 0 and all(.[]; .type == "NOT_FOUND")' \
        "$1.body" > /dev/null 2>&1 || return 0
      ;;
    unread\ *)
      if grep -q '^\* Request at ' "$2"; then return 0; fi
      first=$(head -n 1 "$1.evidence" 2> /dev/null) || first=''
      [[ $first =~ ^(failed\ to\ get\ runs:\ )?HTTP\ (401|404|410):\  ]] || return 0
      ;;
    *) return 0 ;;
  esac
  printf 'permanent\n' > "$into"
}

_gh_read_refusal() {
  local code url path reset
  [ "$1" -ne 0 ] || return 0
  [ ! -s "${GH_READ_PERMANENT:-/dev/null}" ] || return 0
  code=$(sed -n 1p "$2/answer")
  url=$(sed -n 2p "$2/answer")
  path=${url#*://}
  path=/${path#*/}
  path=${path%%\?*}
  case $code in
    unread\ *)
      # shellcheck disable=SC2086
      if [ "$1" -eq 1 ] && reset=$(_gh_read_reset ${code#unread } 2> /dev/null) && [ "$reset" -gt 0 ]; then
        echo "budget $reset"
      fi
      return 0
      ;;
    403 | 429) ;;
    200) [ "$path" = /graphql ] || [ "$path" = /api/graphql ] || return 0 ;;
    *) return 0 ;;
  esac
  _gh_read_limit "$2/answer"
}

_gh_read_limit() {
  local retry
  retry=$(_gh_read_header retry-after "$1")
  if [[ $retry =~ ^[0-9]+$ ]]; then
    echo "secondary $retry"
  elif [ "$(_gh_read_header x-ratelimit-remaining "$1")" = 0 ]; then
    echo budget
  fi
}

_gh_read_header() {
  local value
  value=$(awk -F': *' -v name="$1" 'NR > 2 && tolower($1) == name { value = $2 } END { print value }' "$2")
  echo "${value%$'\r'}"
}

_gh_read_reset() {
  local reset budget picks=''
  [ "$#" -gt 0 ] || set -- core graphql
  for budget in "$@"; do
    picks+="${picks:+, }.resources.$budget"
  done
  reset=$(timeout 30 gh api rate_limit \
    --jq "[$picks | select(. != null and .remaining == 0) | .reset] | max // 0") ||
    return 1
  if ! [[ $reset =~ ^[0-9]+$ ]]; then
    echo "it answered '$reset', not an epoch" >&2
    return 1
  fi
  echo "$reset"
}

_gh_read_deadline() {
  local job=${JOB_TIMEOUT_MINUTES:-} step=${STEP_TIMEOUT_MINUTES:-} name value
  local pid=$$ child='' line comm worker='' boot ticks job_end step_end
  local -a fields
  if [ -z "$job" ] && [ -z "$step" ]; then
    echo "this step names no time limit to wait within (JOB_TIMEOUT_MINUTES is not set)"
    return 1
  fi
  for name in JOB_TIMEOUT_MINUTES STEP_TIMEOUT_MINUTES; do
    value=${!name:-}
    if [ -n "$value" ] && ! [[ $value =~ ^[0-9]+$ ]]; then
      echo "$name is '$value', not a whole number of minutes"
      return 1
    fi
  done
  while [ "$pid" -gt 1 ] && read -r line 2> /dev/null < "/proc/$pid/stat"; do
    comm=${line#*\(}
    comm=${comm%)*}
    read -ra fields <<< "${line##*) }"
    if [ "$comm" = Runner.Worker ]; then
      worker=$pid
      break
    fi
    child=$pid
    pid=${fields[1]}
  done
  if [ -z "$worker" ] || [ -z "$child" ]; then
    echo "this step's start cannot be read: no Runner.Worker process is among its parents"
    return 1
  fi
  boot=$(awk '$1 == "btime" { print $2 }' /proc/stat)
  ticks=$(getconf CLK_TCK)
  read -ra fields <<< "$(_gh_read_stat_after_comm "$worker")"
  job_end=$((boot + fields[19] / ticks + ${job:-0} * 60))
  read -ra fields <<< "$(_gh_read_stat_after_comm "$child")"
  step_end=$((boot + fields[19] / ticks + ${step:-0} * 60))
  if [ -n "$job" ] && { [ -z "$step" ] || [ "$job_end" -le "$step_end" ]; }; then
    echo "$job_end job"
  else
    echo "$step_end step"
  fi
}

_gh_read_stat_after_comm() {
  local line
  read -r line < "/proc/$1/stat"
  echo "${line##*) }"
}

_gh_read_utc() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }

_gh_read_observe() {
  local answer=$1 code='' line name value limit='' remaining='' used='' reset='' resource=''
  local date='' at='' percent=${GH_READ_WARN_PERCENT:-}
  [ -s "$answer" ] || return 0
  {
    IFS= read -r code
    IFS= read -r line
    while IFS= read -r line; do
      name=${line%%:*}
      value=${line#*:}
      value=${value%$'\r'}
      value=${value#"${value%%[! ]*}"}
      case ${name,,} in
        x-ratelimit-limit) limit=$value ;;
        x-ratelimit-remaining) remaining=$value ;;
        x-ratelimit-used) used=$value ;;
        x-ratelimit-reset) reset=$value ;;
        x-ratelimit-resource) resource=$value ;;
        date) date=$value ;;
      esac
    done
  } < "$answer" || return 0
  [[ $code =~ ^[0-9]{3}$ && $limit =~ ^[1-9][0-9]{0,8}$ && $remaining =~ ^(0|[1-9][0-9]{0,8})$ &&
    $used =~ ^(0|[1-9][0-9]{0,8})$ && $reset =~ ^[1-9][0-9]{0,11}$ && $resource =~ ^[A-Za-z0-9_]+$ ]] ||
    return 0
  if [ -z "$date" ] || ! at=$(date -u -d "$date" +%s 2> /dev/null) || ! [[ $at =~ ^[0-9]+$ ]]; then
    at=$(date +%s)
  fi
  while [[ $percent == 0?* ]]; do percent=${percent#0}; done
  if ! [[ $percent =~ ^[0-9]+$ ]]; then
    percent=20
  elif [ "${#percent}" -gt 3 ] || [ "$percent" -gt 100 ]; then
    percent=100
  elif [ "$percent" -lt 20 ]; then
    percent=20
  fi
  printf '%s %s %s %s %s %s %s %s\n' "$at" "$(_gh_read_budget)" "$resource" "$limit" "$remaining" \
    "$used" "$reset" "$(((limit * percent + 99) / 100))" >> "${answer%/answer}/rate"
}

_gh_read_budget() {
  local -
  set +x
  local token=${GH_TOKEN:-${GITHUB_TOKEN:-}}
  if [ -n "${GH_READ_APP_INSTALLATION:-}${GH_READ_APP_TOKEN:-}" ]; then
    if [ -n "$token" ] && [ "$token" = "${GH_READ_APP_TOKEN:-}" ] &&
      [[ ${GH_READ_APP_INSTALLATION:-} =~ ^[0-9]+$ ]]; then
      echo "app-installation-$GH_READ_APP_INSTALLATION"
    else
      echo UNKNOWN
    fi
  elif [ -n "$token" ] && [ "${GITHUB_ACTIONS:-}" = true ]; then
    echo actions-token
  else
    echo UNKNOWN
  fi
}

_gh_read_note() {
  local rate=$1/rate marks mark at budget resource limit remaining used reset threshold
  [ -s "$rate" ] || return 0
  [ -z "${_GH_READ_RUN:-}" ] || cat "$rate" 2> /dev/null >> "$_GH_READ_RUN/answers"
  marks=${RUNNER_TEMP:+$RUNNER_TEMP/gh-read-warned}
  marks=${marks:-${_GH_READ_RUN:+$_GH_READ_RUN/warned}}
  [ -z "$marks" ] || mkdir -p "$marks" 2> /dev/null
  while read -r at budget resource limit remaining used reset threshold; do
    [ "$remaining" -lt "$threshold" ] || continue
    mark=$marks/$budget.$resource.$reset
    if [ -n "$marks" ] && ! mkdir "$mark" 2> /dev/null && [ -d "$mark" ]; then
      continue
    fi
    printf 'gh-read.sh: rate warning: budget=%s resource=%s remaining=%s limit=%s used=%s threshold=%s reset=%s at=%s\n' \
      "$budget" "$resource" "$remaining" "$limit" "$used" "$threshold" "$(_gh_read_utc "$reset")" \
      "$(_gh_read_utc "$at")" >&"${_GH_READ_LOG:-2}"
  done < "$rate"
  rm -f "$rate"
}

_gh_read_report() {
  local status=$?
  if [ "$BASHPID" = "${_GH_READ_OWNER:-}" ] && [ -z "${_GH_READ_REPORTED:-}" ]; then
    _GH_READ_REPORTED=yes
    _gh_read_report_lines || :
  fi
  return "$status"
}

_gh_read_report_lines() {
  local run=${_GH_READ_RUN:-} hour budget resource remaining limit used threshold reset at
  [ -n "$run" ] || return 0
  if [ -s "$run/answers" ]; then
    while read -r hour budget resource remaining limit used threshold reset at; do
      printf 'gh-read.sh: rate report: budget=%s resource=%s hour=%s lowest_remaining=%s limit=%s used=%s threshold=%s reset=%s at=%s\n' \
        "$budget" "$resource" "$(date -u -d "@$hour" +%Y-%m-%dT%H:00Z)" "$remaining" "$limit" "$used" \
        "$threshold" "$(_gh_read_utc "$reset")" "$(_gh_read_utc "$at")" >&"${_GH_READ_LOG:-2}"
    done < <(awk '{
        hour = int($1 / 3600) * 3600
        key = $2 " " $3 " " hour
        if (!(key in low) || $5 + 0 < low[key]) {
          low[key] = $5 + 0
          row[key] = hour " " $2 " " $3 " " $5 " " $4 " " $6 " " $8 " " $7 " " $1
        }
      }
      END { for (key in row) print row[key] }' "$run/answers" | LC_ALL=C sort -k1,1n -k2,2 -k3,3)
  fi
  rm -rf "$run"
}

_gh_read_exit() {
  if [ -z "$1" ]; then
    builtin trap -- '_gh_read_report || :' EXIT
  else
    builtin trap -- "if _gh_read_report; then
$1
else
$1
fi" EXIT
  fi
}

_gh_read_held() {
  local -a words=()
  local head=$'if _gh_read_report; then\n' mid=$'\nelse\n' tail=$'\nfi' action='' inner size
  [ -z "$1" ] || eval "words=($1)"
  [ "${#words[@]}" -lt 3 ] || action=${words[2]}
  size=$(((${#action} - ${#head} - ${#mid} - ${#tail}) / 2))
  if [ "$action" = '_gh_read_report || :' ]; then
    action=''
  elif [ "$size" -ge 0 ]; then
    inner=${action:${#head}:size}
    [ "$head$inner$mid$inner$tail" != "$action" ] || action=$inner
  fi
  _GH_READ_ACTION=$action
}

trap() {
  local status=0 held
  # shellcheck disable=SC2064 # the caller's own words, passed on as they came
  builtin trap "$@" || status=$?
  if [ "$BASHPID" = "${_GH_READ_OWNER:-}" ] && [ -z "${_GH_READ_REPORTED:-}" ]; then
    held=$(builtin trap -p EXIT)
    _gh_read_held "$held"
    _gh_read_exit "$_GH_READ_ACTION"
  fi
  return "$status"
}

_gh_read_begin() {
  local held all probe='' sig
  _GH_READ_OWNER=$BASHPID _GH_READ_SHELL=$$ _GH_READ_REPORTED='' _GH_READ_LOG=''
  _GH_READ_RUN=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/gh-read-run.XXXXXX" 2> /dev/null) ||
    _GH_READ_RUN=''
  exec {_GH_READ_LOG}>&2 || _GH_READ_LOG=''
  held=$(builtin trap -p EXIT)
  if [ -n "$held" ] && [ "$BASHPID" != "$$" ]; then
    all=$'\n'$(builtin trap -p)$'\n'
    for sig in USR2 USR1 SYS; do
      [[ $all == *" SIG$sig"$'\n'* ]] || { probe=$sig; break; }
    done
    if [ -n "$probe" ]; then
      builtin trap - "$probe"
      [ "$(builtin trap -p EXIT)" = "$held" ] || held=''
    else
      held=''
    fi
  fi
  _gh_read_held "$held"
  _gh_read_exit "$_GH_READ_ACTION"
}

if [ -z "${_GH_READ_SHIM:-}" ] && { [ -z "${_GH_READ_OWNER:-}" ] || [ "${_GH_READ_SHELL:-}" != "$$" ]; }; then
  _gh_read_begin
fi
