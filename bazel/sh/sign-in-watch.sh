# shellcheck shell=bash

watch_sign_in() {
  watch=$1
  mkdir -p "$watch"/{bin,given,kept/tmp,kept/home,kept/work}
  sign_in=watched-$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
  printf '%s\n' "$sign_in" >"$watch/given/token"
  : >"$watch/calls"
  export TMPDIR=$watch/kept/tmp HOME=$watch/kept/home PATH=$watch/bin:$PATH
}

stand_in() {
  {
    printf '#!%s\nwatch=%q\nkept=(%s)\n' "$(command -v bash)" "$watch" "\"\$watch/kept\" ${watch_also:-}"
    cat <<'STANDIN'
sign_in=$(<"$watch/given/token")
{
  grep -rlF -- "$sign_in" "${kept[@]}" 2>/dev/null | sed 's/^/kept /'
  for word; do [[ $word != *"$sign_in"* ]] || echo "argument of ${0##*/}"; done
  grep -rlF -- "$sign_in" /dev/shm 2>/dev/null | cut -d/ -f1-4 | sort -u |
    while read -r private; do stat -c 'private %a %n' "$private"; done
} >>"$watch/calls"
STANDIN
    cat
  } >"$watch/bin/$1"
  chmod 0755 "$watch/bin/$1"
}

stand_in_curl() {
  stand_in curl <<'STANDIN'
out=/dev/stdout format='' signed=''
while (($#)); do
  text=''
  case $1 in
    -o | --output) out=$2; shift ;;
    -D | --dump-header) : >"$2"; shift ;;
    -w | --write-out) format=$2; shift ;;
    -H | --header) if [[ $2 == @- ]]; then text=$(cat); elif [[ $2 == @* ]]; then text=$(<"${2#@}"); fi; shift ;;
    -K | --config) if [[ $2 == - ]]; then text=$(cat); else text=$(<"$2"); fi; shift ;;
  esac
  [[ $text != *"$sign_in"* ]] || signed=1
  shift
done
[[ -z $signed ]] || echo signed >>"$watch/calls"
code=$(cat "$watch/given/status" 2>/dev/null) || code=200
[[ $signed || ! -e $watch/given/refuse-unsigned ]] || code=401
answer=$watch/given/answer
[[ -z $signed || ! -e $watch/given/signed-answer ]] || answer=$watch/given/signed-answer
cat "$answer" >"$out" 2>/dev/null || true
format=${format//'%{http_code}'/$code}
format=${format//'%{content_type}'/application/json}
format=${format//'%{time_total}'/0.010}
printf '%b' "$format"
STANDIN
}

end_by_term() {
  printf 'handler=$(trap -p TERM)\n[ -z "$handler" ] || echo ended >>%q\n' "$watch/calls"
  printf '%s\n' 'eval "set -- $handler"' 'eval "$3"' 'exit 1'
}

want_ended_by_term() {
  check "$1: its SIGTERM handler ran after the sign-in" \
    "$(sed '/^ended$/q' "$watch/calls" | tr '\n' ' ' | grep -qE '(^| )signed .*ended $' && echo true || echo false)"
}

want_no_sign_in_kept() {
  local what=$1 folders=$2 private modes gone=true
  check "$what: the program got the sign-in" "$(grep -qx signed "$watch/calls" && echo true || echo false)"
  check "$what: no argument and no saved file held it" \
    "$([ -z "$(grep -E '^(kept|argument) ' "$watch/calls"; grep -rlF -- "$sign_in" "$watch/kept")" ] && echo true || echo false)"
  private=$(sed -n 's/^private //p' "$watch/calls" | sort -u)
  modes=$(cut -d' ' -f1 <<<"$private" | sort -u)
  if [ "$folders" = folder ]; then
    check "$what: its folder in /dev/shm had mode 0700" "$(is "$modes" 700)"
  else
    check "$what: no file in /dev/shm held it" "$(is "$private" '')"
  fi
  while read -r _ private; do [ -z "$private" ] || [ ! -e "$private" ] || gone=false; done <<<"$private"
  check "$what: nothing is left in /dev/shm" "$gone"
}
