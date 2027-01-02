#!/usr/bin/env bash
set -euo pipefail
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
runfiles=$scratch/runfiles
mkdir -p "$runfiles/_main/pkg"
ln -s "$TEST_SRCDIR/$BUN_TMPDIR_TEST_BUN" "$runfiles/bun"
runner="$TEST_SRCDIR/_main/bazel/bun/runner.sh"

cat > "$runfiles/_main/pkg/tmpdir-probe.ts" <<'EOF'
import { chmodSync, rmSync, writeFileSync } from 'node:fs';
const [status, leave] = process.argv.slice(2);
writeFileSync(process.env.CASE_TMPDIR_SEEN, process.env.TMPDIR);
writeFileSync(`${process.env.TMPDIR}/probe-leftover`, '');
if (leave === undefined) rmSync(`${process.env.TMPDIR}/probe-leftover`);
if (leave === 'leave-more') {
  for (const name of ['a', 'b', 'c\n']) writeFileSync(`${process.env.TMPDIR}/${name.repeat(60)}`, '');
}
if (leave === 'leave-unreadable') chmodSync(process.env.TMPDIR, 0);
process.exit(Number(status));
EOF
roots=$scratch/roots
root=$roots/client-tmp
mkdir -p "$root"
printf kept > "$root/sentinel"

strict=--tmpdir-left-empty
tmpdir_run() (
  want=$1 name=$2 tmpdir=$3
  shift 3
  export TEST_SRCDIR=$runfiles TEST_TMPDIR=$scratch/$name CASE_TMPDIR_SEEN=$scratch/$name.seen
  mkdir "$TEST_TMPDIR"
  cd "$roots"
  status=0
  env "$tmpdir" bash "$runner" bun - pkg ${strict:+"$strict"} -- bun tmpdir-probe.ts "$@" > "$scratch/$name.log" 2>&1 || status=$?
  if [ "$status" != "$want" ]; then
    printf '%s: the runner exited %s, not %s:\n' "$name" "$status" "$want" >&2
    cat "$scratch/$name.log" >&2
    exit 1
  fi
)
ran_in() {
  local seen
  seen=$(cat "$scratch/$1.seen")
  if [ "${seen%/*}" != "$2" ] || [ -z "${seen##*/}" ] || [ -e "$seen" ]; then
    printf '%s: the command ran with TMPDIR=%s, not in a new directory of %s that the runner then removed\n' "$1" "$seen" "$2" >&2
    exit 1
  fi
}
kept() {
  if [ "$(ls -A "$root")" != sentinel ] || [ "$(cat "$root/sentinel")" != kept ]; then
    printf '%s: %s no longer holds only its sentinel:\n' "$1" "$root" >&2
    ls -A "$root" >&2 || :
    exit 1
  fi
}
refused() {
  tmpdir_run 2 "$1" "TMPDIR=$2" 0
  if [ -e "$scratch/$1.seen" ] || ! grep -qF -- "$2" "$scratch/$1.log"; then
    printf '%s: the runner ran the command under TMPDIR=%s, or refused it without naming it:\n' "$1" "$2" >&2
    cat "$scratch/$1.log" >&2
    exit 1
  fi
}

tmpdir_run 0 supplied "TMPDIR=$root//" 0
ran_in supplied "$root"
kept supplied
tmpdir_run 7 supplied-failure "TMPDIR=$root" 7 leave
ran_in supplied-failure "$root"
kept supplied-failure
tmpdir_run 1 supplied-leftover "TMPDIR=$root" 0 leave
ran_in supplied-leftover "$root"
kept supplied-leftover
grep -F probe-leftover "$scratch/supplied-leftover.log"

tmpdir_run 0 unset --unset=TMPDIR 0
ran_in unset /tmp
tmpdir_run 0 empty TMPDIR= 0
ran_in empty /tmp

real_rm=$(type -P rm)
export REAL_RM=$real_rm REMOVALS_TO_REFUSE=$scratch/removals-to-refuse
mkdir "$scratch/rm-bin"
cat > "$scratch/rm-bin/rm" <<'EOF'
#!/usr/bin/env bash
left=$(cat "$REMOVALS_TO_REFUSE")
if [ "$left" -gt 0 ]; then
  printf '%s' "$((left - 1))" > "$REMOVALS_TO_REFUSE"
  echo "rm: cannot remove '${!#}': Directory not empty" >&2
  exit 1
fi
exec "$REAL_RM" "$@"
EOF
chmod +x "$scratch/rm-bin/rm"
still_held() {
  local seen said
  seen=$(cat "$scratch/$1.seen")
  said=$(grep -F 'could not remove' "$scratch/$1.log") || said=
  if [ ! -d "$seen" ] || [[ $said != *"$seen"*"it holds: $2" || $said == *$'\n'* ]]; then
    printf '%s: the runner did not say in one line that %s is left and holds "%s":\n' "$1" "$seen" "$2" >&2
    cat "$scratch/$1.log" >&2
    exit 1
  fi
  chmod u+rwx "$seen"
  "$real_rm" -rf -- "$seen"
}
repeated() { printf "$1%.0s" $(seq 60); }
search_path=$PATH
printf 2 > "$REMOVALS_TO_REFUSE"
PATH=$scratch/rm-bin:$PATH
tmpdir_run 0 removed-late "TMPDIR=$root" 0
ran_in removed-late "$root"
kept removed-late
if grep -F 'could not remove' "$scratch/removed-late.log"; then
  echo 'removed-late: the runner removed the directory and still said that it could not' >&2
  exit 1
fi
printf 1000 > "$REMOVALS_TO_REFUSE"
tmpdir_run 1 never-removed "TMPDIR=$root" 0
still_held never-removed ''
printf 1000 > "$REMOVALS_TO_REFUSE"
strict= tmpdir_run 0 never-removed-allowed "TMPDIR=$root" 0 leave
still_held never-removed-allowed '"probe-leftover"'
printf 1000 > "$REMOVALS_TO_REFUSE"
tmpdir_run 7 never-removed-failure "TMPDIR=$root" 7 leave-more
still_held never-removed-failure "\"$(repeated a)\", \"$(repeated b)\", \"$(repeated 'c\\n')\", \"probe-leftover\""
kept never-removed
PATH=$search_path
if [ "$(id -u)" = 0 ]; then
  echo 'unreadable, locked: root reads and writes a directory whatever its mode, so these cases need an unprivileged user' >&2
  exit 1
fi
tmpdir_run 1 unreadable "TMPDIR=$root" 0 leave-unreadable
still_held unreadable 'an unreadable directory'

refused relative client-tmp
kept relative
refused absent "$roots/absent"
[ ! -e "$roots/absent" ] || { echo 'absent: the runner made the TMPDIR it refused' >&2; exit 1; }
printf file > "$roots/plain"
refused plain "$roots/plain"
[ "$(cat "$roots/plain")" = file ] || { echo 'plain: the runner changed the file it refused as TMPDIR' >&2; exit 1; }
mkdir "$roots/locked"
chmod a-w "$roots/locked"
refused locked "$roots/locked"
if [ ! -d "$roots/locked" ] || [ -n "$(ls -A "$roots/locked")" ]; then
  echo 'locked: the runner removed or wrote the directory it refused as TMPDIR' >&2
  exit 1
fi
