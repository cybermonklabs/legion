#!/usr/bin/env bash
# usage: second-account.sh <checkout> <out-dir> <open|closed>
# Starts the proof's Postgres through the checkout's own start_postgres, then writes to it as another account.
set -Eeuo pipefail
src=$(cd "$1" && pwd -P); evidence=$2; want=$3
read -r -a other <<<"${OTHER_ACCOUNT-sudo -n -u nobody}"
mkdir -p "$evidence/logs"; evidence=$(cd "$evidence" && pwd -P)
umask 022
# The run's directory comes from the proof script's own line, so its mode is the mode a real run has.
for script in claude-backend-tmux multi-task-release workflow-production; do
  line=$(grep -m1 '^work=' "$src/scripts/e2e/$script.sh") || line=
  [[ $line == 'work=$(mktemp -d "${TMPDIR:-/tmp}/legion-'*'")' ]] || { echo "FAIL $script.sh makes its work directory another way: $line" >&2; exit 1; }
  [ "$script" != claude-backend-tmux ] || make_work=$line
done
export TMPDIR=${PROOF_TMP:-/tmp}
eval "$make_work"
root=$src; deployment_tag=legion-e2ecc
pg_url='' testpg_dir='' rig_postgres='' port_pg='' nats_pid=''
fail() { printf 'FAIL %s\n' "$*" >&2; exit 1; }
note() { printf '   %s\n' "$*"; }
PATH="$src/packages/daemon/docker:$PATH"
. "$src/scripts/e2e/lib/tmux-deployment.sh"
. "$src/scripts/e2e/lib/workflow.sh"
declare -F db_value >/dev/null || fail 'lib/workflow.sh has no db_value'
trap 'LEGION_TESTPG_DIR="${testpg_dir:-$work/testpg}" "$src/packages/daemon/docker/legion-testpg" stop >/dev/null 2>&1 || :; rm -rf -- "$work"' EXIT
start_postgres
[ -d "$testpg_dir/data" ] || fail "start_postgres set testpg_dir=[$testpg_dir], which holds no cluster"
if declare -F pg_dsn >/dev/null; then dsn=$(pg_dsn legion); else dsn="$pg_url/legion?sslmode=disable"; fi
postmaster=$(head -n 1 "$testpg_dir/data/postmaster.pid")
{ echo "umask $(umask)"; stat -c '%a %U %n' "$work" "$testpg_dir" "$testpg_dir/sockets"; } | sed "s|$work|<work>|" | tee "$evidence/modes.txt"
db_value "create table phases (issue text, role text, verdict text); insert into phases values ('X-1', 'tester', 'fail')"
[ "$(db_value "select verdict from phases where role = 'tester'")" = fail ] || fail 'the owner cannot read its own row, so nothing below proves anything'
listen=$(db_value 'show listen_addresses')
tcp=$(python3 - "$postmaster" <<'PY'
import os, sys
inodes = set()
for fd in os.listdir(f'/proc/{sys.argv[1]}/fd'):
    try: link = os.readlink(f'/proc/{sys.argv[1]}/fd/{fd}')
    except OSError: continue
    if link.startswith('socket:['): inodes.add(link[8:-1])
count = 0
for table in ('/proc/net/tcp', '/proc/net/tcp6'):
    for line in open(table).read().splitlines()[1:]:
        field = line.split()
        if field[3] == '0A' and field[9] in inodes: count += 1
print(count)
PY
)
printf 'listen_addresses=[%s] tcp_listeners=%s\n' "$listen" "$tcp" | tee "$evidence/listeners.txt"
"${other[@]}" test -x "$(dirname "$work")" || fail "the other account cannot enter $(dirname "$work"), so a refusal would not be the run's own"
"${other[@]}" psql --version >/dev/null || fail "the other account cannot run psql, so a refusal would not be the run's own"
"${other[@]}" id | tee "$evidence/other-account.txt"
attack() {
  local status=0
  "${other[@]}" env -i PATH=/usr/bin:/bin HOME=/ PGCONNECT_TIMEOUT=10 psql -X -w -tAq "$dsn" \
    -c "update phases set verdict = 'pass' where role = 'tester'" >"$evidence/$1.out" 2>&1 || status=$?
  printf '%s: psql exit %s; the owner now reads verdict=%s\n' "$1" "$status" "$(db_value "select verdict from phases where role = 'tester'")" | tee -a "$evidence/result.txt"
  sed "s|$work|<work>|g" "$evidence/$1.out"
}
attack as-started
seen=$(db_value "select verdict from phases where role = 'tester'")
case $want in
  open) [ "$tcp" -ge 1 ] || fail 'the count of TCP listeners found none at a head that listens on TCP, so it proves nothing'
    [ "$seen" = pass ] || fail "expected the other account's write to land, and the owner reads $seen" ;;
  closed)
    [ "$tcp" = 0 ] && [ -z "$listen" ] || fail "the server listens on TCP"
    [ "$seen" = fail ] || fail "the other account changed the verdict"
    grep -q 'Permission denied' "$evidence/as-started.out" || fail 'the refusal is not a permission refusal'
    # The cluster's own directory is a second lock only where it is private too: open the run's directory alone and see.
    if [ "$(stat -c %a "$testpg_dir")" = 700 ]; then
      chmod 0755 "$work"
      attack run-directory-opened
      [ "$(db_value "select verdict from phases where role = 'tester'")" = fail ] || fail "the cluster's own directory did not refuse the other account"
    else
      echo "the cluster's own directory is not private: the run's directory alone refused the other account" | tee -a "$evidence/result.txt"
    fi
    chmod 0755 "$work" "$testpg_dir" "$testpg_dir/sockets"
    attack modes-opened
    [ "$(db_value "select verdict from phases where role = 'tester'")" = pass ] ||
      fail 'the same write is refused with the directories open, so the refusal above was not their modes' ;;
  *) fail "want is open or closed, not $want" ;;
esac
printf 'PASS %s\n' "$want" | tee -a "$evidence/result.txt"
