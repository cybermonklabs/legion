#!/usr/bin/env bash






if [ -z "${BASH_VERSION:-}" ]; then
  echo 'UNKNOWN: run this with bash: bash outside-edge-refusals.sh'
  exit 2
fi
set -u
LC_ALL=C
unset TMOUT 2>/dev/null
reached=''

verdict() {
  trap '' HUP INT TERM
  printf '%s\n' "$2"
  exit "$1"
}
unknown() { verdict 2 "UNKNOWN: $1"; }
# shellcheck disable=SC2329 # the trap below invokes it
stopped() {
  [ -z "$reached" ] || verdict 1 "FAIL: reached$reached, before a signal stopped the run"
  unknown "the run was stopped by a signal before its verdict"
}
trap stopped HUP INT TERM

is_count() { case $1 in '' | *[!0-9]*) return 1 ;; esac; }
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

is_host_name() {
  local last=${1##*.}
  case $1 in '' | *[!A-Za-z0-9.-]* | .* | *. | *..* | -*) return 1 ;; esac
  case $last in *[!0-9]*) ;; *) return 1 ;; esac
  case $last in 0[xX]*) return 1 ;; esac
}

check_seconds() {
  local whole=${2#"${2%%[!0]*}"}
  is_count "$2" && [ -n "$whole" ] && [ "$whole" != 1 ] && [ "${#whole}" -le 6 ] && return
  unknown "$1 must be a whole number of seconds from 2 to 999999, not $2"
}

newline=$'\n'
pop() {
  line=${rest%%"$newline"*}
  case $rest in
    *"$newline"*) rest=${rest#*"$newline"} ;;
    *) rest='' ;;
  esac
}

outside=$'[!\t -~]'
url_outside="[!A-Za-z0-9._~!\$&'()*+,;=:@/%?-]"

is_path() {
  case $1 in /*) ;; *) return 1 ;; esac
  # shellcheck disable=SC2254 # $url_outside is a bracket expression on purpose, so it stays unquoted
  case $1 in *$url_outside*) return 1 ;; esac
}

is_expected() {
  case $1 in 405:?*) ;; *) return 1 ;; esac
  case ${1#405:} in none | *[!A-Za-z0-9._-]*) return 1 ;; esac
}

byte_hex() {
  local n
  printf -v n '%d' "'$1"
  printf -v hex '%02X' $((n & 255))
}

read_whole() {
  local base="$work/$1" status said=''
  {
    IFS= read -r -d '' text 2>"$base.said"
    printf '%s' "$?" >"$base.status" && printf '%s' "$text" >"$base.text"
  } <"$2" &
  wait "$!"
  status=$?
  if [ "$status" -ne 0 ]; then
    [ -f "$base.status" ] || unknown "$1 names $2, which could not be read: could not open it"
    unknown "$1 names $2, which could not be read whole: what was read could not be written under $work"
  fi
  IFS= read -r said <"$base.said"
  [ -z "$said" ] || unknown "$1 names $2, which could not be read whole: $said"
  IFS= read -r status <"$base.status"
  text=''
  IFS= read -r -d '' text <"$base.text"
  case $status in
    0)
      local lfs=${text//[!$newline]/}
      unknown "line $((${#lfs} + 1)) of $2 holds byte 0x00, which is not printable ASCII or a tab: write the list in ASCII, with LF or CRLF line endings"
      ;;
    1) ;;
    *)
      unknown "$1 names $2, which could not be read whole: the read stopped with status $status before its end"
      ;;
  esac
}

read_list() {
  local setting=$1 file=$2 kind=$3 shape='name method sni host path backend' number=0 ended row
  local prefix segments
  [ "$kind" = routed ] || shape='name method sni host path [405:marker]'
  read_whole "$setting" "$file"
  rest=$text
  while [ -n "$rest" ]; do
    case $rest in *"$newline"*) ended=yes ;; *) ended=no ;; esac
    pop
    number=$((number + 1))
    row=$line
    [ "$ended" = no ] || row=${row%$'\r'}
    # shellcheck disable=SC2254 # $outside is a bracket expression on purpose, so it stays unquoted
    case $row in *$outside*)
      # shellcheck disable=SC2295 # the same bracket expression, as a pattern on purpose
      prefix=${row%%$outside*}
      byte_hex "${row:${#prefix}:1}"
      unknown "line $number of $file holds byte 0x$hex, which is not printable ASCII or a tab: write the list in ASCII, with LF or CRLF line endings"
      ;;
    esac
    set -f
    # shellcheck disable=SC2086 # split on purpose: the fields of one line
    set -- $row
    set +f
    [ "$#" -eq 0 ] && continue
    case $1 in '#'*) continue ;; esac
    case $kind:$# in routed:6 | refusals:5 | refusals:6) ;; *)
      unknown "line $number of $file is not '$shape': $row"
      ;;
    esac
    case $1 in '' | *[!A-Za-z0-9._-]*)
      unknown "line $number of $file: the name $1 is not letters, digits, '.', '_' and '-'"
      ;;
    esac
    case " $taken " in *" $1 "*)
      unknown "line $number of $file: the name $1 is another line's; give each line a name of its own"
      ;;
    esac
    taken="$taken $1"
    case $2 in GET | POST | PUT | PATCH | DELETE | OPTIONS) ;; *)
      unknown "line $number of $file: the method $2 is not one of GET, POST, PUT, PATCH, DELETE or OPTIONS"
      ;;
    esac
    is_host_name "$3" || unknown "line $number of $file: the sni $3 is not a host name"
    is_host_name "$4" ||
      unknown "line $number of $file: the host $4 is not a host name; no route can name an address, so none could be planted for it"
    is_path "$5" ||
      unknown "line $number of $file: the path $5 is not an absolute path of URL characters"
    case $5 in *//* | *%2[fF]*)
      unknown "line $number of $file: the path $5 holds '//' or an encoded slash, which no route can name, so none could be planted for it"
      ;;
    esac
    segments=${5%%\?*}
    segments=${segments//%2[eE]/.}/
    case $segments in */./* | */../*)
      unknown "line $number of $file: the path $5 holds a dot segment before any '?' ('.' or '..', '%2e' read as '.'), which an edge may read as another path, so none could be planted for it"
      ;;
    esac
    if [ "$kind" = routed ]; then
      case $6 in *[!A-Za-z0-9._-]*)
        unknown "line $number of $file: the backend $6 is not letters, digits, '.', '_' and '-'"
        ;;
      esac
      [ "$6" != none ] ||
        unknown "line $number of $file: the backend none is the word a probe line prints for an answer with no marker; name the backend another way"
    elif [ "$#" -eq 6 ] && ! is_expected "$6"; then
      unknown "line $number of $file: the expected answer $6 is not '405:<marker>', the method refusal of a backend whose marker is letters, digits, '.', '_' and '-' and not none"
    fi
    total=$((total + 1))
    names[total]=$1
    methods[total]=$2
    snis[total]=$3
    hosts[total]=$4
    paths[total]=$5
    backends[total]=''
    expects[total]=''
    if [ "$kind" = routed ]; then backends[total]=$6; else expects[total]=${6-}; fi
  done
}

[ -n "${OUTSIDE_EDGE_ADDRESS:-}" ] ||
  unknown "OUTSIDE_EDGE_ADDRESS is unset: set it to the edge's IPv4 address"
[ -n "${OUTSIDE_EDGE_ROUTED:-}" ] ||
  unknown "OUTSIDE_EDGE_ROUTED is unset: set it to the file of 'name method sni host path backend' lines, one routed control per backend"
[ -n "${OUTSIDE_EDGE_REFUSALS:-}" ] ||
  unknown "OUTSIDE_EDGE_REFUSALS is unset: set it to the file of 'name method sni host path [405:marker]' lines the edge must refuse"

connect=${OUTSIDE_EDGE_CONNECT_SECONDS:-3}
max_time=${OUTSIDE_EDGE_READ_SECONDS:-10}
check_seconds OUTSIDE_EDGE_CONNECT_SECONDS "$connect"
check_seconds OUTSIDE_EDGE_READ_SECONDS "$max_time"

given=$OUTSIDE_EDGE_ADDRESS
case $given in
  http://*)
    [ "${OUTSIDE_EDGE_ALLOW_HTTP:-}" = 1 ] ||
      unknown "OUTSIDE_EDGE_ADDRESS must be the edge's IPv4 address, not $given: http is for this script's own tests, with OUTSIDE_EDGE_ALLOW_HTTP=1"
    port=${given#http://127.0.0.1:}
    if [ "$port" = "$given" ] || ! is_port "$port"; then
      unknown "OUTSIDE_EDGE_ADDRESS may be http only as http://127.0.0.1:<port>, for this script's own tests, not $given"
    fi
    scheme=http
    address=127.0.0.1
    authority_port=:$port
    ;;
  *)
    is_ipv4 "$given" ||
      unknown "OUTSIDE_EDGE_ADDRESS must be an IPv4 address written as four numbers of 0 to 255 with no leading zero, not $given"
    scheme=https
    address=$given
    port=443
    authority_port=''
    ;;
esac

command -v curl >/dev/null 2>&1 || unknown "curl missing or too old: no curl on PATH; install curl 8.4.0 or later"
version=$(curl -q --version </dev/null 2>/dev/null)
set -f
# shellcheck disable=SC2086 # split on purpose: `curl <version> (<platform>) ...`
set -- $version
set +f
version=${2-}
major=${version%%.*}
minor=${version#*.}
minor=${minor%%.*}
if ! { is_count "$major" && is_count "$minor" && [ $((10#$major * 1000 + 10#$minor)) -ge 8004 ]; }; then
  unknown "curl missing or too old: this curl is '${version}'; install curl 8.4.0 or later"
fi
command -v mktemp >/dev/null 2>&1 ||
  unknown "mktemp missing: no mktemp on PATH, which makes the directory the answers are written to"
if command -v sha256sum >/dev/null 2>&1; then
  hasher=sha256sum
elif command -v shasum >/dev/null 2>&1; then
  hasher=shasum
else
  unknown "sha256sum and shasum missing: neither is on PATH, and one hashes each answer's body"
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/outside-edge-refusals.XXXXXX" 2>/dev/null) && [ -d "$work" ] ||
  unknown "mktemp could not make a directory under ${TMPDIR:-/tmp} for the answers"
trap 'trap "" HUP INT TERM; left=$(jobs -p); [ -z "$left" ] || { kill -KILL $left; wait $left; } 2>/dev/null; rm -rf "$work"' EXIT

digest_of() {
  local out status hex
  if [ "$hasher" = sha256sum ]; then
    out=$(sha256sum <"$1" 2>/dev/null)
    status=$?
  else
    out=$(shasum -a 256 <"$1" 2>/dev/null)
    status=$?
  fi
  digest=unreadable
  [ "$status" -eq 0 ] || return 0
  hex=${out%% *}
  case $hex in '' | *[!0-9a-f]*) return 0 ;; esac
  [ "${#hex}" -eq 64 ] || return 0
  [ "$out" = "$hex  -" ] || [ "$out" = "$hex *-" ] || return 0
  digest=$hex
}

nothing=e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855
abc=ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad
digest_of /dev/null
empty_digest=$digest
printf 'abc' >"$work/abc" 2>/dev/null || unknown "could not write under $work to test the hasher"
digest_of "$work/abc"
if [ "$empty_digest" != "$nothing" ] || [ "$digest" != "$abc" ]; then
  unknown "the hasher $hasher gives no SHA-256: it gave $empty_digest for an empty input and $digest for 'abc', where SHA-256 gives $nothing and $abc"
fi

total=0
taken=''
read_list OUTSIDE_EDGE_ROUTED "$OUTSIDE_EDGE_ROUTED" routed
routed=$total
[ "$routed" -gt 0 ] ||
  unknown "$OUTSIDE_EDGE_ROUTED lists no routed control: no marker can be seen, so no refusal can be read"
read_list OUTSIDE_EDGE_REFUSALS "$OUTSIDE_EDGE_REFUSALS" refusals
[ "$total" -gt "$routed" ] ||
  unknown "$OUTSIDE_EDGE_REFUSALS lists no refusal line: nothing was tried, so nothing is proved"

now=''
if command -v date >/dev/null 2>&1; then
  now=$(date -u '+%Y-%m-%dT%H:%M:%SZ' 2>/dev/null)
fi
printf 'outside-edge-refusals: address %s\n' "$given"
printf 'outside-edge-refusals: time %s\n' "${now:-unknown (no date command answered)}"
printf 'outside-edge-refusals: curl %s\n' "$version"
printf 'outside-edge-refusals: routed %s (%s)\n' "$OUTSIDE_EDGE_ROUTED" "$routed"
printf 'outside-edge-refusals: refusals %s (%s)\n' "$OUTSIDE_EDGE_REFUSALS" $((total - routed))

unrouted_host=unrouted.outside-edge-refusals.invalid

probe() {
  local row=$1 host=${2-} file header value part
  file=$work/$1${host:+.unrouted}
  [ -n "$host" ] || host=${hosts[row]}
  local headers="$file.headers" body="$file.body" errors="$file.errors"
  set -- -q --noproxy '*' -g --path-as-is -sS --http1.1 --resolve "${snis[row]}:$port:$address" \
    -H "Host: $host" -X "${methods[row]}"
  case ${methods[row]} in POST | PUT | PATCH) set -- "$@" -d '' ;; esac
  set -- "$@" -D "$headers" -o "$body" -w '%{http_code}' --connect-timeout "$connect" \
    --max-time "$max_time" --max-filesize 1048576 "$scheme://${snis[row]}$authority_port${paths[row]}"
  status=$(LC_ALL=C curl "$@" </dev/null 2>"$errors")
  code=$?
  case $status in [0-9][0-9][0-9]) ;; *) status=000 ;; esac
  marked=no
  seen=''
  final=''
  shown=none
  if [ -f "$headers" ]; then
    while IFS= read -r header || [ -n "$header" ]; do
      header=${header%$'\r'}
      case $header in
        HTTP/*) final='' ;;
        [Xx]-[Oo][Uu][Tt][Ss][Ii][Dd][Ee]-[Ee][Dd][Gg][Ee]-[Bb][Aa][Cc][Kk][Ee][Nn][Dd]:*)
          value=${header#*:}
          value=${value#"${value%%[![:blank:]]*}"}
          value=${value%"${value##*[![:blank:]]}"}
          marked=yes
          seen="$seen$value$newline"
          final="$final$value$newline"
          part=${value//[!A-Za-z0-9._-]/?}
          [ -n "$part" ] || part="''"
          if [ "$shown" = none ]; then shown=$part; else shown="$shown,$part"; fi
          ;;
      esac
    done <"$headers"
  fi
  if [ -f "$body" ]; then
    digest_of "$body"
  elif [ "$status" != 000 ]; then
    digest_of /dev/null
  else
    digest=none
  fi
  said=''
  if [ "$code" -ne 0 ] && [ -f "$errors" ]; then
    IFS= read -r said <"$errors"
    said=${said%$'\r'}
    said=${said//[![:print:]]/?}
  fi
}

answer_names() {
  local left=$seen each
  [ -n "$final" ] || return 1
  while [ -n "$left" ]; do
    each=${left%%"$newline"*}
    left=${left#*"$newline"}
    [ "$each" = "$1" ] || return 1
  done
}

report() {
  local tail=''
  [ "$code" -eq 0 ] || tail="; curl exit $code${said:+: $said}"
  printf '%s %s %s %s body-sha256 %s%s%s\n' "$1" "${names[$2]}" "$status" "$shown" "$digest" "$tail" "${3-}"
}

missing=''
row=1
while [ "$row" -le "$routed" ]; do
  probe "$row"
  report control "$row"
  if ! answer_names "${backends[row]}"; then
    [ -n "$missing" ] || missing=${names[row]}
  fi
  row=$((row + 1))
done
[ -z "$missing" ] || unknown "the marker of $missing is not visible, so no refusal can be read"

unread=''
uncontrolled=''
unhashed=''
unlike=''
bodiless=''
while [ "$row" -le "$total" ]; do
  own=''
  if [ -z "${expects[row]}" ]; then
    probe "$row" "$unrouted_host"
    report unrouted "$row"
    if [ "$marked" = no ] && [ "$status" = 404 ] && [ "$code" -eq 0 ]; then own=$digest; fi
  fi
  probe "$row"
  if [ -n "${expects[row]}" ]; then
    if [ "$status" = "${expects[row]%%:*}" ] && answer_names "${expects[row]#*:}"; then
      if [ "$code" -eq 0 ]; then kind=refused; else kind=unread; fi
    elif [ "$marked" = yes ] || [ "$status" != 000 ]; then
      kind=REACHED
    else
      kind=unread
    fi
  elif [ "$marked" = yes ] || { [ "$status" != 000 ] && [ "$status" != 404 ]; }; then
    kind=REACHED
  elif [ "$status" = 000 ] || [ "$code" -ne 0 ]; then
    kind=unread
  elif [ -z "$own" ]; then
    kind=uncontrolled
  elif [ "$digest" = unreadable ] || [ "$own" = unreadable ]; then
    kind=unhashed
  elif [ "$digest" != "$own" ]; then
    kind=unlike
  elif [ "$own" = "$nothing" ]; then
    kind=bodiless
  else
    kind=refused
  fi
  case $kind in
    refused) report refused "$row" ;;
    REACHED)
      reached="$reached ${names[row]}"
      report REACHED "$row"
      ;;
    unread)
      report UNKNOWN "$row"
      unread="$unread ${names[row]}"
      ;;
    uncontrolled)
      report UNKNOWN "$row" "; its unrouted control did not answer 404 with no marker, read whole"
      uncontrolled="$uncontrolled ${names[row]}"
      ;;
    unhashed)
      report UNKNOWN "$row" "; the hasher gave no SHA-256 of its body or its unrouted control's"
      unhashed="$unhashed ${names[row]}"
      ;;
    unlike)
      report UNKNOWN "$row" "; another body than its unrouted control's 404"
      unlike="$unlike ${names[row]}"
      ;;
    bodiless)
      report UNKNOWN "$row" "; its unrouted control's 404 had an empty body, as a forward's could"
      bodiless="$bodiless ${names[row]}"
      ;;
  esac
  row=$((row + 1))
done

[ -z "$reached" ] || verdict 1 "FAIL: reached$reached"
if [ -n "$unread$uncontrolled$unhashed$unlike$bodiless" ]; then
  message=''
  [ -z "$unread" ] || message="no answer could be read whole for$unread"
  [ -z "$uncontrolled" ] ||
    message="${message:+$message; }no unrouted control got the edge's own 404, with no marker and read whole, for$uncontrolled, so nothing says what that 404 is"
  [ -z "$unhashed" ] ||
    message="${message:+$message; }the hasher gave no SHA-256 of the 404 body or of the edge's own 404 for its path, so the two could not be compared, for$unhashed"
  [ -z "$unlike" ] ||
    message="${message:+$message; }the 404 with no marker had another body than the edge's own 404 for its path, as a forward could, for$unlike"
  [ -z "$bodiless" ] ||
    message="${message:+$message; }the edge's own 404 for its path had an empty body, which a forward could give too, for$bodiless"
  unknown "$message"
fi
verdict 0 "PASS: every one of the $((total - routed)) refusal lines was refused (the edge's own 404 with no marker, or the answer its line names), after each of the $routed routed controls showed its marker"
