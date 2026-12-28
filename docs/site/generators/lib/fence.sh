# shellcheck shell=bash

fence() {
  local longest
  longest=$(awk '{ while (match($0, /`+/)) { if (RLENGTH > n) n = RLENGTH; $0 = substr($0, RSTART + RLENGTH) } } END { print n + 0 }')
  [ "$longest" -ge 3 ] || longest=2
  printf '%*s' $((longest + 1)) '' | tr ' ' '`'
}
