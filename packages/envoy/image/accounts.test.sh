#!/usr/bin/env bash
# packages/envoy/image/accounts.test.sh
#
# Tests the account layer //packages/envoy/image:accounts built with accounts.sh over the base's
# own account files, and accounts.sh's refusals:
#
#   1. the layer holds /etc/passwd, /etc/group, /etc/shadow and /etc/gshadow, each the base's file
#      with envoy's line appended (uid and gid 999, home /home/envoy, shell /bin/sh, a locked
#      password whose last change is the day of the base's root line), and each one's backup
#      (<file>-) the base's file, byte for byte; passwd and group at root's 0644, the shadow files
#      at root and the shadow group's 0640; and nothing else;
#   2. a base whose passwd already names the account, and 3. a shadow file with no root line: it
#      exits 1 naming the cause, and writes no layer;
#   4. a wrong number of arguments: it exits 2 with its usage.
#
# It prints a PASS: or FAIL: line per property and then `accounts.test.sh: passed` or
# `accounts.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/image/accounts.test.sh <layer> <base passwd> <base group> <base shadow> <base gshadow>
set -euo pipefail

if [ $# -ne 5 ]; then
  echo "usage: accounts.test.sh <layer> <base passwd> <base group> <base shadow> <base gshadow>" >&2
  exit 2
fi
layer=$1 passwd=$2 group=$3 shadow=$4 gshadow=$5
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="$here/accounts.sh"
work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/accounts-test.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

passed=0
failed=0
check() { # <property> <true|false> <what was seen>
  if [ "$2" = true ]; then
    passed=$((passed + 1))
    echo "PASS: $1"
  else
    failed=$((failed + 1))
    echo "FAIL: $1 ($3)"
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
holds() { case $1 in *"$2"*) echo true ;; *) echo false ;; esac; }

echo "case 1: the layer over the base's account files"
day=$(awk -F: '$1 == "root" { print $3 }' "$shadow")
shadow_gid=$(awk -F: '$1 == "shadow" { print $3 }' "$group")
entries=$(python3 - "$layer" "$work" <<'PY'
import sys, tarfile
layer, work = sys.argv[1:]
with tarfile.open(layer) as tar:
    for member in tar:
        print(member.name, "%d:%d" % (member.uid, member.gid), "%04o" % member.mode, "f" if member.isfile() else member.type)
        if member.isfile():
            with open(work + "/" + member.name.removeprefix("./").replace("/", "_"), "wb") as out:
                out.write(tar.extractfile(member).read())
PY
)
check "holds the eight files at their owners and modes, and nothing else" \
  "$(is "$entries" "$(printf '%s\n' \
    './etc/passwd 0:0 0644 f' './etc/passwd- 0:0 0644 f' './etc/group 0:0 0644 f' './etc/group- 0:0 0644 f' \
    "./etc/shadow 0:$shadow_gid 0640 f" "./etc/shadow- 0:$shadow_gid 0640 f" \
    "./etc/gshadow 0:$shadow_gid 0640 f" "./etc/gshadow- 0:$shadow_gid 0640 f")")" \
  "entries: $(tr '\n' ';' <<<"$entries")"
for file in passwd group shadow gshadow; do
  check "/etc/$file- is the base's /etc/$file" "$(cmp -s "$work/etc_$file-" "${!file}" && echo true || echo false)" "$(diff "${!file}" "$work/etc_$file-" | head -5 | tr '\n' ';')"
done
# with_line <file> <line>: true where the layer's file is the base's with that one line appended.
with_line() {
  cmp -s <(cat "${!1}"; printf '%s\n' "$2") "$work/etc_$1" && echo true || echo false
}
check "/etc/passwd is the base's with envoy's line" \
  "$(with_line passwd "envoy:x:999:999::/home/envoy:/bin/sh")" "its last line: $(tail -1 "$work/etc_passwd")"
check "/etc/group is the base's with envoy's group" \
  "$(with_line group "envoy:x:999:")" "its last line: $(tail -1 "$work/etc_group")"
check "/etc/shadow is the base's with envoy locked, last changed on the base root line's day ($day)" \
  "$(with_line shadow "envoy:!:$day::::::")" "its last line: $(tail -1 "$work/etc_shadow")"
check "/etc/gshadow is the base's with envoy's group locked" \
  "$(with_line gshadow "envoy:!::")" "its last line: $(tail -1 "$work/etc_gshadow")"

# refusal <case> <passwd> <shadow>: accounts.sh over those base files, with a bsdtar that must not run.
refusal() {
  set +e
  bash "$script" /bin/false envoy 999 999 /home/envoy /bin/sh "$2" "$group" "$3" "$gshadow" "$work/$1.tar" \
    >"$work/$1.out" 2>"$work/$1.err"
  status=$?
  set -e
  err=$(<"$work/$1.err")
}

echo "case 2: a base whose passwd already names the account"
cat "$passwd" >"$work/named-passwd"
echo "envoy:x:999:999::/home/envoy:/bin/sh" >>"$work/named-passwd"
refusal named "$work/named-passwd" "$shadow"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the account and the file" "$(holds "$err" "accounts.sh: the base's $work/named-passwd already names envoy")" "stderr $err"
check "writes no layer" "$(is "$([ -e "$work/named.tar" ] && echo written)" "")" "a layer was written"

echo "case 3: a shadow file with no root line"
grep -v '^root:' "$shadow" >"$work/rootless-shadow"
refusal rootless "$passwd" "$work/rootless-shadow"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the root line it reads" "$(holds "$err" "names no root line")" "stderr $err"
check "writes no layer" "$(is "$([ -e "$work/rootless.tar" ] && echo written)" "")" "a layer was written"

echo "case 4: a wrong number of arguments"
set +e
err=$(bash "$script" /bin/false envoy 2>&1)
status=$?
set -e
check "exits 2 with its usage" "$(is "$status $(holds "$err" "usage: accounts.sh")" "2 true")" "exit $status: $err"

if [ "$failed" -eq 0 ]; then
  echo "accounts.test.sh: passed"
else
  echo "accounts.test.sh: failed ($failed of $((passed + failed)))"
  exit 1
fi
