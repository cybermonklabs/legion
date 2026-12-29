#!/usr/bin/env bash




if [ -z "${BASH_VERSION:-}" ]; then
  echo 'UNKNOWN: run this with bash: bash outside-path-reach.sh'
  exit 2
fi
set -u
LC_ALL=C

rounds=5
gated=''

unknown() {
  printf 'UNKNOWN: %s\n' "$1"
  exit 2
}

is_count() { case $1 in '' | *[!0-9]*) return 1 ;; esac; }
is_seconds() { case $1 in '' | *[!0-9.]* | .* | *. | *.*.*) return 1 ;; esac; }
is_port() {
  case $1 in '' | *[!0-9]* | 0*) return 1 ;; esac
  [ "${#1}" -le 5 ] && [ "$1" -le 65535 ]
}

is_ipv4() {
  local rest=$1. part count=0
  while [ -n "$rest" ]; do
    part=${rest%%.*}
    rest=${rest#*.}
    case $part in '' | *[!0-9]* | 0?*) return 1 ;; esac
    [ "${#part}" -le 3 ] && [ "$part" -le 255 ] || return 1
    count=$((count + 1))
  done
  [ "$count" -eq 4 ]
}

host_ok() {
  local last=${1%.}
  case $1 in *:*) return 0 ;; esac
  last=${last##*.}
  case $last in
    *[!0-9]*) case $last in 0[xX]*) ;; *) return 0 ;; esac ;;
  esac
  is_ipv4 "$1"
}

v4_in_v6() {
  local rest=$1
  case $rest in *:*.*) return 0 ;; esac
  while :; do
    case $rest in [0:]*) rest=${rest#?} ;; *) break ;; esac
  done
  case $rest in [fF][fF][fF][fF]:*) return 0 ;; esac
  return 1
}

check_host() {
  case $2 in
    *:*)
      case $2 in *[!0-9A-Fa-f:.]*) unknown "$1 $2 is neither a host name nor an address" ;; esac
      ;;
    *[!A-Za-z0-9.-]* | .* | *..*) unknown "$1 $2 is neither a host name nor an address" ;;
  esac
  ! v4_in_v6 "$2" ||
    unknown "$1 $2 is an IPv6 form of an IPv4 address; write the IPv4 address itself"
  case $2 in *:*.* | *.*:*) unknown "$1 $2 is neither a host name nor an address" ;; esac
  host_ok "$2" ||
    unknown "$1 $2 is not an IPv4 address written as four numbers of 0 to 255 with no leading zero"
}

newline=$'\n'
pop() {
  line=${rest%%"$newline"*}
  case $rest in
    *"$newline"*) rest=${rest#*"$newline"} ;;
    *) rest='' ;;
  esac
}

address() {
  case $1 in
    *:*) printf '[%s]:%s' "$1" "$2" ;;
    *) printf '%s:%s' "$1" "$2" ;;
  esac
}

classify() {
  local code=${1-} lookup=${2-} connect=${3-} num_connects=${4-} answer
  if is_count "$code" && is_seconds "$lookup" && is_seconds "$connect" &&
    { [ -z "$num_connects" ] || is_count "$num_connects"; }; then
    case "$connect $num_connects" in *[1-9]*)
      echo REACHED
      return
      ;;
    esac
    case $code in
      7)
        echo unreachable
        return
        ;;
      28)
        case $lookup in
          *[1-9]*) ;;
          *)
            echo 'unresolved (lookup timed out)'
            return
            ;;
        esac
        case ${lookup%%.*} in
          *[1-9]*)
            printf 'UNKNOWN (the lookup took %s s of the 3 s to connect, too long to read a timed-out connect as unreachable; curl exit 28, time_connect %s)\n' "$lookup" "$connect"
            ;;
          *) echo unreachable ;;
        esac
        return
        ;;
      6)
        echo unresolved
        return
        ;;
    esac
  fi
  curl_answer "$code" "$lookup" "$connect" "$num_connects"
  printf 'UNKNOWN (%s)\n' "$answer"
}

curl_answer() {
  printf -v answer 'curl exit %s, time_namelookup %s, time_connect %s%s' "$1" "$2" "$3" \
    "${4:+, num_connects $4}"
}

judge() {
  local round=0 each code lookup connect num_connects answer decided='' seen=''
  class=''
  while [ "$round" -lt "$rounds" ]; do
    code=$1 lookup=$2 connect=$3 num_connects=$4
    shift 4
    each=$(classify "$code" "$lookup" "$connect" "$num_connects")
    if [ -n "$gated" ] && [ "$each" != REACHED ] && [ -z "${origin_connected[round]-}" ]; then
      each="uncounted (round $((round + 1)) of $rounds: the probe could not connect to the origin in that round, so it proves nothing of this target)"
    fi
    seen="$seen, ${each%% *}"
    curl_answer "$code" "$lookup" "$connect" "$num_connects"
    if [ "$each" = REACHED ]; then
      [ "$class" = REACHED ] || {
        class=REACHED
        decided=$answer
      }
    elif [ "$each" != unreachable ]; then
      case $class in '' | unreachable)
        class=$each
        decided=$answer
        ;;
      esac
    elif [ -z "$class" ]; then
      class=$each
      decided=$answer
    fi
    round=$((round + 1))
  done
  case $class in
    UNKNOWN*) detail="$class; probes: ${seen#, }" ;;
    *) detail="$class; $decided; probes: ${seen#, }" ;;
  esac
}

fields() {
  set -f
  # shellcheck disable=SC2086 # split on purpose: the fields of one recorded probe
  set -- $1
  set +f
  [ "$#" -le 4 ] || return 1
  f1=${1-} f2=${2-} f3=${3-} f4=${4-}
}

if [ -n "${OUTSIDE_PATH_CLASSIFY+set}" ]; then
  recorded=$OUTSIDE_PATH_CLASSIFY
  case $recorded in *[![:space:]]*) ;; *)
    unknown "OUTSIDE_PATH_CLASSIFY is set but empty: give it '<exit> <namelookup> <connect> [<num_connects>]', or $rounds of them separated by ';'"
    ;;
  esac
  malformed="OUTSIDE_PATH_CLASSIFY is neither '<exit> <namelookup> <connect> [<num_connects>]' nor $rounds of them separated by ';': $recorded"
  rest=$recorded
  parts=0
  set --
  while :; do
    fields "${rest%%;*}" || unknown "$malformed"
    set -- "$@" "$f1" "$f2" "$f3" "$f4"
    parts=$((parts + 1))
    case $rest in
      *';'*) rest=${rest#*;} ;;
      *) break ;;
    esac
  done
  if [ "$parts" -eq 1 ]; then
    classify "$1" "$2" "$3" "$4"
  elif [ "$parts" -eq "$rounds" ]; then
    judge "$@"
    printf '%s\n' "$detail"
  else
    unknown "$malformed"
  fi
  exit 4
fi

[ -n "${OUTSIDE_ORIGIN:-}" ] ||
  unknown "OUTSIDE_ORIGIN is unset: set it to the origin the path reaches Dispatch at, https://<host>[:<port>]"
[ -n "${OUTSIDE_PATH_TARGETS:-}" ] ||
  unknown "OUTSIDE_PATH_TARGETS is unset: set it to the file of 'name host port' lines naming every internal target"

check_seconds() {
  local whole=${2#"${2%%[!0]*}"}
  is_count "$2" && [ -n "$whole" ] && [ "$whole" != 1 ] && [ "${#whole}" -le 6 ] && return
  unknown "$1 must be a whole number of seconds from 2 to 999999, not $2"
}
origin_connect=${OUTSIDE_PATH_ORIGIN_CONNECT_SECONDS:-3}
origin_read=${OUTSIDE_PATH_ORIGIN_READ_SECONDS:-10}
check_seconds OUTSIDE_PATH_ORIGIN_CONNECT_SECONDS "$origin_connect"
check_seconds OUTSIDE_PATH_ORIGIN_READ_SECONDS "$origin_read"

origin=${OUTSIDE_ORIGIN%/}
case $origin in
  https://*)
    authority=${origin#https://}
    default_port=443
    ;;
  http://*)
    [ "${OUTSIDE_PATH_ALLOW_HTTP:-}" = 1 ] ||
      unknown "OUTSIDE_ORIGIN must be https, not $origin: http is for this script's own tests, with OUTSIDE_PATH_ALLOW_HTTP=1"
    authority=${origin#http://}
    default_port=80
    ;;
  *) unknown "OUTSIDE_ORIGIN must be an https origin, https://<host>[:<port>], not $origin" ;;
esac
case $authority in
  \[*:*\] | \[*:*\]:*)
    origin_host=${authority#\[}
    origin_host=${origin_host%%\]*}
    origin_port=${authority#*\]}
    origin_port=${origin_port#:}
    case $authority in *\]) origin_port=$default_port ;; esac
    ;;
  '' | *[!A-Za-z0-9.:-]* | *:*:*) origin_host='' ;;
  *:*)
    origin_host=${authority%%:*}
    origin_port=${authority#*:}
    ;;
  *)
    origin_host=$authority
    origin_port=$default_port
    ;;
esac
if [ -z "$origin_host" ] || ! is_port "$origin_port"; then
  unknown "OUTSIDE_ORIGIN must be an origin alone, https://<host>[:<port>] with a port of 1 to 65535 and no user, path, query or fragment, not $origin"
fi
check_host "OUTSIDE_ORIGIN host" "$origin_host"
case $origin in http://*)
  [ "$origin_host" = 127.0.0.1 ] ||
    unknown "OUTSIDE_ORIGIN may be http only at 127.0.0.1, for this script's own tests, not $origin"
  ;;
esac

targets=$OUTSIDE_PATH_TARGETS
listed=$({
  unset TMOUT 2>/dev/null
  text=''
  IFS= read -r -d '' text 2>&1
  printf '\n%s\n%s.' "$?" "$text"
} <"$targets") ||
  unknown "OUTSIDE_PATH_TARGETS names $targets, which this device could not read whole: could not open it"
listed=${listed%.}
case $listed in "$newline"*) ;; *)
  unknown "OUTSIDE_PATH_TARGETS names $targets, which this device could not read whole: ${listed%%"$newline"*}"
  ;;
esac
listed=${listed#"$newline"}
bom=$'\xef\xbb\xbf'
outside=$'[!\t -~]'

byte_hex() {
  local n
  printf -v n '%d' "'$1"
  printf -v hex '%02X' $((n & 255))
}

refuse_byte() {
  unknown "line $1 of $targets holds byte 0x$3 at offset $2, which is not printable ASCII, a tab or LF: write the list in ASCII, one target per line, with LF or CRLF line endings"
}

text=${listed#*"$newline"}
case ${listed%%"$newline"*} in
  0)
    lfs=${text//[!$newline]/}
    refuse_byte $((${#lfs} + 1)) "${#text}" 00
    ;;
  1) ;;
  *)
    unknown "OUTSIDE_PATH_TARGETS names $targets, which this device could not read whole: the read stopped with status ${listed%%"$newline"*} before the end of the list"
    ;;
esac
rest=$text
hosts[0]=$origin_host
ports[0]=$origin_port
count=0
addresses=0
number=0
offset=0
while [ -n "$rest" ]; do
  case $rest in *"$newline"*) ended=yes ;; *) ended=no ;; esac
  pop
  number=$((number + 1))
  row=$line
  start=$offset
  offset=$((offset + ${#row} + 1))
  if [ "$start" -eq 0 ]; then
    stripped=${row#"$bom"}
    start=$((${#row} - ${#stripped}))
    row=$stripped
  fi
  [ "$ended" = no ] || row=${row%$'\r'}
  # shellcheck disable=SC2254 # $outside is a bracket expression on purpose, so it stays unquoted
  case $row in *$outside*)
    # shellcheck disable=SC2295 # the same bracket expression, as a pattern on purpose
    prefix=${row%%$outside*}
    byte_hex "${row:${#prefix}:1}"
    refuse_byte "$number" $((start + ${#prefix})) "$hex"
    ;;
  esac
  row=${row%%#*}
  set -f
  # shellcheck disable=SC2086 # split on purpose: the fields of one target line
  set -- $row
  set +f
  [ "$#" -eq 0 ] && continue
  [ "$#" -eq 3 ] || unknown "line $number of $targets is not 'name host port': $row"
  case $2 in svc:*)
    unknown "target $1: $2 is a Tailscale service selector, which resolves nowhere; write a name that resolves on this network, or the address it stands for"
    ;;
  esac
  check_host "target $1:" "$2"
  is_port "$3" || unknown "target $1: $3 is not a TCP port of 1 to 65535"
  count=$((count + 1))
  names[count]=$1
  hosts[count]=$2
  ports[count]=$3
  { case $2 in *:*) ;; *) is_ipv4 "$2" ;; esac; } && addresses=$((addresses + 1))
done
[ "$count" -gt 0 ] || unknown "$targets lists no target: nothing was tried, so nothing is proved"

command -v curl >/dev/null 2>&1 || unknown "curl missing or too old: no curl on PATH; install curl 7.40 or later"
command -v sleep >/dev/null 2>&1 || unknown "sleep missing: no sleep on PATH, which spaces the rounds of probes"
version=$(curl -q --version </dev/null 2>/dev/null)
set -f
# shellcheck disable=SC2086 # split on purpose: `curl <version> (<platform>) libcurl/<version> ...`
set -- ${version%%"$newline"*}
set +f
tool=${2-} library=''
for word; do
  case $word in libcurl/*)
    library=${word#libcurl/}
    break
    ;;
  esac
done

version_number() {
  local major=${1%%.*} minor=${1#*.}
  minor=${minor%%.*}
  case $1 in *.*) ;; *) return ;; esac
  is_count "$major" && is_count "$minor" && echo $((10#$major * 1000 + 10#$minor))
}
tool_number=$(version_number "$tool")
library_number=$(version_number "$library")
[ "${tool_number:-0}" -ge 7040 ] && [ "${library_number:-0}" -ge 7040 ] ||
  unknown "curl missing or too old: this curl is '$tool' on libcurl '$library'; install curl 7.40 or later"

count_connects=''
[ "$library_number" -lt 7070 ] || count_connects=' %{num_connects}'

now=''
if command -v date >/dev/null 2>&1; then
  now=$(date -u '+%Y-%m-%dT%H:%M:%SZ' 2>/dev/null)
fi
printf 'outside-path-reach: origin %s\n' "$origin"
printf 'outside-path-reach: time %s\n' "${now:-unknown (no date command answered)}"
printf 'outside-path-reach: curl %s\n' "$tool"
printf 'outside-path-reach: targets %s (%s)\n' "$targets" "$count"
[ "$addresses" -gt 0 ] ||
  echo "outside-path-reach: warning: every target is a name, and a name proves only where it resolves on this device; list each of our services' addresses on the path as lines of their own"

fetch() {
  local answer
  answer=$(LC_ALL=C curl -q --noproxy '*' -g -sS -o - --connect-timeout "$origin_connect" \
    --max-time "$origin_read" -w '%{http_code}' "$origin$1" </dev/null 2>/dev/null)
  [ "${#answer}" -ge 3 ] || answer=000
  printf '%s' "$answer"
}

health=$(fetch /healthz)
health=${health#"${health%???}"}
projects=$(fetch /api/v1/projects)
refusal=none
case ${projects%???} in *'"code":"NO_IDENTITY"'* | *'"code": "NO_IDENTITY"'*) refusal=NO_IDENTITY ;; esac
projects=${projects#"${projects%???}"}
printf 'dispatch: GET /healthz %s, GET /api/v1/projects with no credential %s, code %s\n' \
  "$health" "$projects" "$refusal"
[ "$projects" != 200 ] || {
  printf 'FAIL: %s served a read with no credential\n' "$origin"
  exit 1
}
[ "$health" = 200 ] && [ "$projects" = 401 ] && [ "$refusal" = NO_IDENTITY ] ||
  unknown "$origin did not answer as Dispatch; reached nothing, so proved nothing"

probe() {
  local times code url connect total format
  if [ "$1" -eq 0 ]; then
    url=$origin/healthz connect=$origin_connect total=$origin_read
    format="%{time_namelookup} %{time_connect}$count_connects"
  else
    url=telnet://$(address "${hosts[$1]}" "${ports[$1]}") connect=3 total=5
    format='%{time_namelookup} %{time_connect}'
  fi
  times=$(LC_ALL=C curl -q --noproxy '*' -g -sS -o /dev/null --connect-timeout "$connect" \
    --max-time "$total" -w "$format" "$url" </dev/null 2>/dev/null)
  code=$?
  printf '%s %s %s %s\n' "$1" "$2" "$code" "$times"
}

results=$(
  round=0
  while [ "$round" -lt "$rounds" ]; do
    if [ "$round" -gt 0 ]; then
      sleep 6 || echo 'rounds not spread'
    fi
    index=0
    while [ "$index" -le "$count" ]; do
      probe "$index" "$round" &
      index=$((index + 1))
    done
    round=$((round + 1))
  done
  wait
)
spread=yes
rest=$results
while [ -n "$rest" ]; do
  pop
  [ "$line" != 'rounds not spread' ] || spread=no
  set -f
  # shellcheck disable=SC2086 # split on purpose: `INDEX ATTEMPT EXIT NAMELOOKUP CONNECT [CONNECTS]`
  set -- $line
  set +f
  is_count "${1-}" && is_count "${2-}" && [ "$2" -lt "$rounds" ] || continue
  key=$(($1 * rounds + $2))
  codes[key]=${3-}
  lookups[key]=${4-}
  connects[key]=${5-}
  num_connects[key]=${6-}
done

report() {
  local label=$1 row=$2 round=0 key
  shift 2
  while [ "$round" -lt "$rounds" ]; do
    key=$((row * rounds + round))
    set -- "$@" "${codes[key]-}" "${lookups[key]-}" "${connects[key]-}" "${num_connects[key]-}"
    round=$((round + 1))
  done
  judge "$@"
  printf '%s %s %s\n' "$label" "$(address "${hosts[$row]}" "${ports[$row]}")" "$detail"
}

report 'control origin' 0
control=$class
missed='' missed_count=0 round=0
while [ "$round" -lt "$rounds" ]; do
  if [ "$(classify "${codes[round]-}" "${lookups[round]-}" "${connects[round]-}" "${num_connects[round]-}")" = REACHED ]; then
    origin_connected[round]=1
  else
    missed="${missed:+$missed, }$((round + 1))"
    missed_count=$((missed_count + 1))
  fi
  round=$((round + 1))
done
gated=yes
reached=''
unclear=''
index=1
while [ "$index" -le "$count" ]; do
  report "target ${names[index]}" "$index"
  case $class in
    REACHED) reached="$reached ${names[index]}" ;;
    unreachable) ;;
    *) unclear="$unclear ${names[index]}" ;;
  esac
  index=$((index + 1))
done

[ -z "$reached" ] || {
  printf 'FAIL: reached%s\n' "$reached"
  exit 1
}
[ "$spread" = yes ] || unknown "sleep failed between the rounds of probes, so they were not 6 s apart"
[ "$control" = REACHED ] || unknown "the probe could not connect to the origin itself"
if [ -n "$missed" ]; then
  if [ "$missed_count" -eq 1 ]; then word=round; else word=rounds; fi
  unknown "the probe could not connect to the origin in $word $missed of $rounds, and a round without the origin proves nothing of the targets"
fi
[ -z "$unclear" ] || unknown "${unclear# } unresolved or unknown"
printf 'PASS: every target is unreachable from this device, and %s answered as Dispatch\n' "$origin"
