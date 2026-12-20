#!/usr/bin/env bash
# Prints the path of the test list a test job runs in <mode>, from this directory.
#
#   choose-list.sh stub|member|port
#
# member: own-tests.txt, or candidate-tests.txt until own-tests.txt exists. port: port-tests.txt. stub:
# candidate-tests.txt whatever other list this directory holds, since a stub run tests BUN-REL's own tree. The list
# chosen must exist and hold at least one entry (a line that is neither blank nor a "#" comment).
set -euo pipefail

die() {
  echo "choose-list.sh: $*" >&2
  exit 1
}

[ $# -eq 1 ] || die "usage: choose-list.sh stub|member|port"
here=$(cd "$(dirname "$0")" && pwd)
case $1 in
  member)
    list=$here/own-tests.txt
    [ -e "$list" ] || list=$here/candidate-tests.txt
    ;;
  port) list=$here/port-tests.txt ;;
  stub) list=$here/candidate-tests.txt ;;
  *) die "mode is stub, member or port, not '$1'" ;;
esac
[ -f "$list" ] || die "mode $1 runs $list, and there is no such file"
sed -e 's/#.*//' "$list" | grep -q '[^[:space:]]' || die "$list holds no entry"
echo "$list"
