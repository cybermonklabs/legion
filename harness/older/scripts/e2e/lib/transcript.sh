# shellcheck shell=bash
transcript_to() {
  : >>"$1" || return
  exec > >(trap '' HUP INT TERM PIPE && exec tee -a "$1" /dev/null) 2>&1
  transcript_pid=$!
}

transcript_close() {
  exec >&- 2>&-
  wait "$transcript_pid" || :
}
