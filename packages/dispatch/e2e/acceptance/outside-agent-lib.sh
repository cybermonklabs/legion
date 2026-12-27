# shellcheck shell=bash

outside_issue_title() { printf '%s' 'Outside acceptance: the repository the edge relays to the project'; }

text_of() {
  local text
  text=$(tr '\n' ' ' <"$1" 2>/dev/null)
  printf '%s' "${text:0:300}"
}

cell() {
  local text=$1
  text=${text//$'\t'/ }
  text=${text//$'\n'/ }
  text=${text//$'\r'/ }
  printf '%s' "$text"
}

now() { date -u '+%s'; }

iso_seconds() {
  date -u -d "$1" '+%s' 2>/dev/null || date -u -j -f '%Y-%m-%dT%H:%M:%SZ' "$1" '+%s' 2>/dev/null
}

json_field() {
  local rest=${2#*\""$1"\":}
  [ "$rest" != "$2" ] || return 1
  case $rest in
    \"*)
      rest=${rest#\"}
      printf '%s' "${rest%%\"*}"
      ;;
    *) printf '%s' "${rest%%[,\}]*}" ;;
  esac
}

json_string() {
  local text=$1
  text=${text//\\/\\\\}
  text=${text//\"/\\\"}
  text=${text//$'\t'/\\t}
  text=${text//$'\n'/\\n}
  text=${text//$'\r'/\\r}
  printf '"%s"' "$text"
}

tool_problem() {
  local name out=''
  for name in "$@"; do
    command -v "$name" >/dev/null 2>&1 || out="${out:+$out, }$name"
  done
  [ -z "$out" ] || printf '%s not on PATH' "$out"
}

origin_problem() {
  local value
  eval "value=\${$1:-}"
  case $value in
    '') printf '%s is unset' "$1" ;;
    https://*/* | http://*/*) printf '%s must be an origin alone, with no path: %s' "$1" "$value" ;;
    https://?*) ;;
    http://127.0.0.1:* | http://localhost:*)
      [ "${allow_http:-}" = 1 ] || printf '%s may be http only with OUTSIDE_ALLOW_HTTP=1: %s' "$1" "$value"
      ;;
    *) printf '%s must be an https origin: %s' "$1" "$value" ;;
  esac
}

lacking() {
  local name value problem out=''
  for name in "$@"; do
    case $name in
      *_URL) problem=$(origin_problem "$name") ;;
      *)
        eval "value=\${$name:-}"
        problem=''
        [ -n "$value" ] || problem="$name is unset"
        ;;
    esac
    [ -z "$problem" ] || out="${out:+$out; }$problem"
  done
  printf '%s' "$out"
}

real_tools() {
  local dir=$1 name found why out=''
  shift
  if ! why=$(mkdir -p "$dir" 2>&1); then
    printf 'mkdir -p %s failed, so no program is linked there: %s' "$dir" "$why"
    return 1
  fi
  for name in "$@"; do
    found=''
    if command -v mise >/dev/null 2>&1; then found=$(mise which "$name" 2>/dev/null </dev/null); fi
    [ -n "$found" ] || found=$(command -v "$name" 2>/dev/null)
    case $found in
      /*)
        why=$(ln -sf "$found" "$dir/$name" 2>&1) ||
          out="${out:+$out; }$name ($found) was not linked into $dir: ${why:-ln failed}"
        ;;
    esac
  done
  printf '%s' "$out"
  [ -z "$out" ]
}


running_child() {
  local pid
  for pid in $(jobs -rp 2>/dev/null); do
    [ "$pid" != "$1" ] || return 0
  done
  return 1
}

worst_row() {
  local each worst='' rank best=-1 tab_=$'\t'
  [ -f "$1" ] || return 0
  while IFS= read -r each || [ -n "$each" ]; do
    case $each in "$2$tab_"*) ;; *) continue ;; esac
    case ${each##*"$tab_"} in
      FAIL) rank=2 ;;
      PASS) rank=0 ;;
      *) rank=1 ;;
    esac
    if [ "$rank" -gt "$best" ]; then
      best=$rank
      worst=$each
    fi
  done <"$1"
  printf '%s' "$worst"
}

forget() {
  local pid kept=''
  for pid in ${background:-}; do
    [ "$pid" = "$1" ] || kept="$kept $pid"
  done
  background=$kept
}


pause() { sleep 0.1; }

end_within() {
  local deadline
  deadline=$(($(now) + $2))
  end_within_exit=''
  while running_child "$1" && [ "$(now)" -lt "$deadline" ]; do pause; done
  running_child "$1" && return 0
  wait "$1" 2>/dev/null
  end_within_exit=$?
}

# shellcheck disable=SC2034 # child_exit is await_child's answer, which the leg that sources this file reads
await_child() {
  local end_within_exit
  end_within "$1" "$2"
  child_exit=$end_within_exit
  [ -z "$child_exit" ] || forget "$1"
}

kill_child() {
  running_child "$1" && kill -9 "$1" 2>/dev/null
  wait "$1" 2>/dev/null
}

stop_child() {
  local end_within_exit
  forget "$1"
  running_child "$1" || return 0
  kill "$1" 2>/dev/null
  end_within "$1" 10
  kill_child "$1"
  return 0
}

reap() {
  local pid live='' deadline end_within_exit
  [ -n "${background:-}" ] || return 0
  for pid in $background; do
    running_child "$pid" && live="$live $pid"
  done
  background=''
  [ -n "$live" ] || return 0
  for pid in $live; do kill "$pid" 2>/dev/null; done
  deadline=$(($(now) + 10))
  for pid in $live; do
    end_within "$pid" $((deadline - $(now)))
    kill_child "$pid"
  done
}

stop_tmux() {
  local pane deadline
  [ -S "$1" ] || return 0
  pane=$(tmux -S "$1" display-message -p '#{pane_pid}' 2>/dev/null)
  tmux -S "$1" kill-server 2>/dev/null
  [ -n "$pane" ] || return 0
  deadline=$(($(now) + 10))
  while kill -0 "$pane" 2>/dev/null && [ "$(now)" -lt "$deadline" ]; do pause; done
}

omp_clear_screens() {
  local checks=0 clear=0
  while :; do
    checks=$((checks + 1))
    case $(tmux -S "$1" capture-pane -p -t "$2" 2>/dev/null) in
      *'exit setup'*)
        tmux -S "$1" send-keys -t "$2" Escape
        clear=0
        ;;
      *'to skip'*)
        tmux -S "$1" send-keys -t "$2" Enter
        clear=0
        ;;
      *) clear=$((clear + 1)) ;;
    esac
    [ "$clear" -lt 3 ] && [ "$checks" -lt 20 ] || return 0
    sleep 2
  done
}
