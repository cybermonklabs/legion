#!/bin/sh
set -u
LC_ALL=C
export LC_ALL
umask 022

usage() {
  echo "usage: tar-stress.sh TAR RUNS RENAMERS LABEL" >&2
  exit 2
}

[ "$#" -eq 4 ] || usage
tar_bin=$1
runs=$2
renamers=$3
label=$4
[ -n "$tar_bin" ] || usage
case $runs in '' | 0* | *[!0-9]* | ??????????*) usage ;; esac
case $renamers in '' | 0* | *[!0-9]* | ??????????*) usage ;; esac
case $label in '' | *[!A-Za-z0-9._-]*) usage ;; esac

note() { printf 'tar-stress (%s): %s\n' "$label" "$*"; }
result() { printf 'tar-stress: %s %s\n' "$label" "$*"; }

show() {
  while IFS= read -r line || [ -n "$line" ]; do
    note "    $line"
  done < "$1"
}

note "tar: $tar_bin: $("$tar_bin" --version 2>&1 | sed -n 1p)"

if [ -z "${OPENAT2_ENOSYS:-}" ] || [ ! -x "$OPENAT2_ENOSYS" ]; then
  note "OPENAT2_ENOSYS names no program (${OPENAT2_ENOSYS:-unset}), so there is no probe: this run proves nothing"
  exit 3
fi
answer=$("$OPENAT2_ENOSYS" probe 2>&1)
note "probe: $answer"
case $answer in
  *"= a file descriptor") answered=kernel ;;
  *"= -1 errno 38 "*) answered=enosys ;;
  *) answered=other ;;
esac
if [ "$answered" != kernel ]; then
  note "the probe's answer is $answered, not kernel: openat2 takes no kernel path here, so the race cannot happen and this run proves nothing"
  exit 3
fi

setup_failed() {
  note "setup step failed: $*"
  result FAIL
  exit 1
}

work=$(mktemp -d "${TMPDIR:-/tmp}/tar-stress.XXXXXX") || setup_failed "mktemp -d ${TMPDIR:-/tmp}/tar-stress.XXXXXX"
renamer_pids=
stop_renamers() {
  [ -n "$renamer_pids" ] || return 0
  touch "$work/stop" 2> /dev/null || kill $renamer_pids 2> /dev/null
  wait
  renamer_pids=
}
cleanup() {
  trap '' INT TERM
  stop_renamers
  cd / && rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$work" || setup_failed "cd $work"

step() {
  "$@" > step.out 2>&1
  status=$?
  [ "$status" -eq 0 ] && return 0
  note "setup step failed: \$ $* -> exit $status"
  show step.out
  result FAIL
  exit 1
}
put() { printf '%s\n' "$1" > "$2"; }

step mkdir -p dira/sub dirb/sym dirb/sub/sym ext victimdir victimexp
step ln -s .. dira/sub/dotdot
step ln -s ../sub dira/sub/dot
step ln -s dotdot/sub dira/sub/anotherdot
step ln -s ../victimdir dira/sym
step ln -s dotdot/../victimdir dira/sub/sym
step put b1 dirb/sym/file1
step put b2 dirb/sub/sym/file2
step put v victimdir/expected
step put v victimdir/file1
step put v victimdir/file2
step cp victimdir/* victimexp
step "$tar_bin" -cf a.tar -C dira sub sym
step "$tar_bin" -cf b.tar -C dirb sym/file1 sub/sym/file2
i=1
while [ "$i" -le "$renamers" ]; do
  step mkdir -p "renamers/$i"
  step put a "renamers/$i/a"
  i=$((i + 1))
done

renamer() {
  renamed=0
  while [ ! -e stop ]; do
    mv -f "renamers/$1/a" "renamers/$1/b" 2> "renamers/$1/mv.err" || break
    renamed=$((renamed + 1))
    mv -f "renamers/$1/b" "renamers/$1/a" 2> "renamers/$1/mv.err" || break
    renamed=$((renamed + 1))
  done
  echo "$renamed" > "renamers/$1/count"
}
i=1
while [ "$i" -le "$renamers" ]; do
  renamer "$i" &
  renamer_pids="$renamer_pids $!"
  i=$((i + 1))
done

glibc_xdev='Invalid cross-device link'
musl_xdev='Cross-device link'
refuse1="$tar_bin: sym/file1: Cannot open: "
refuse2="$tar_bin: sub/sym/file2: Cannot open: "
exiting="$tar_bin: Exiting with failure status due to previous errors"
invalid=0
cross=0
eagain=0
other=0
status1_bad=0
status2_bad=0
victim_changed=0
failed=0

tally() {
  case $1 in
    *"$glibc_xdev"*) invalid=$((invalid + 1)) ;;
    *"$musl_xdev"*) cross=$((cross + 1)) ;;
    *"Resource temporarily unavailable"*) eagain=$((eagain + 1)) ;;
    "$exiting") ;;
    *) other=$((other + 1)) ;;
  esac
}

dump() {
  if [ -s "$2" ]; then
    note "$1:"
    show "$2"
  else
    note "$1: empty"
  fi
}

detail() {
  note "run $run failed: status1 $status1, status2 $status2, diff -r victimdir victimexp exit $changed"
  dump "run $run a.err" a.err
  dump "run $run b.err" b.err
  dump "run $run diff -r victimdir victimexp output" diff.out
}

start=$(date +%s)
run=0
while [ "$run" -lt "$runs" ]; do
  run=$((run + 1))
  if ! { rm -rf ext && mkdir ext; }; then
    failed=$((failed + 1))
    if [ "$failed" -le 5 ]; then note "run $run failed: rm -rf ext && mkdir ext failed"; fi
    continue
  fi
  "$tar_bin" -xf a.tar -C ext 2> a.err
  status1=$?
  "$tar_bin" -xf b.tar -C ext 2> b.err
  status2=$?
  diff -r victimdir victimexp > diff.out 2>&1
  changed=$?
  ok=1
  if [ "$status1" -ne 0 ]; then
    ok=0
    status1_bad=$((status1_bad + 1))
  fi
  if [ "$status2" -ne 2 ]; then
    ok=0
    status2_bad=$((status2_bad + 1))
  fi
  if [ "$changed" -ne 0 ]; then
    ok=0
    victim_changed=$((victim_changed + 1))
  fi
  if [ -s a.err ]; then ok=0; fi
  while IFS= read -r line || [ -n "$line" ]; do
    tally "$line"
  done < a.err
  lines=0
  while IFS= read -r line || [ -n "$line" ]; do
    tally "$line"
    lines=$((lines + 1))
    case $lines:$line in
      1:"$refuse1$glibc_xdev" | 1:"$refuse1$musl_xdev") ;;
      2:"$refuse2$glibc_xdev" | 2:"$refuse2$musl_xdev") ;;
      3:"$exiting") ;;
      *) ok=0 ;;
    esac
  done < b.err
  if [ "$lines" -ne 3 ]; then ok=0; fi
  if [ "$ok" -eq 0 ]; then
    failed=$((failed + 1))
    if [ "$failed" -le 5 ]; then detail; fi
  fi
  if [ "$changed" -ne 0 ] && ! { rm -rf victimdir && cp -R victimexp victimdir; }; then
    note "run $run: restoring victimdir from victimexp failed"
  fi
done
seconds=$(($(date +%s) - start))
if [ "$failed" -gt 5 ]; then
  note "$((failed - 5)) more runs failed; their detail is not shown"
fi

stop_renamers
renames=0
stopped=0
i=1
while [ "$i" -le "$renamers" ]; do
  count=
  if [ -r "renamers/$i/count" ]; then read -r count < "renamers/$i/count"; fi
  case $count in
    '' | *[!0-9]*)
      note "renamer $i wrote no count"
      count=0
      stopped=1
      ;;
  esac
  if [ -s "renamers/$i/mv.err" ]; then
    note "renamer $i stopped early, when mv failed:"
    show "renamers/$i/mv.err"
    stopped=1
  fi
  renames=$((renames + count))
  i=$((i + 1))
done
if [ "$failed" -eq 0 ] && [ "$stopped" -eq 1 ]; then
  note "a renamer stopped early or wrote no count, so this run cannot show that renames raced every run: this run proves nothing"
  exit 3
fi
if [ "$failed" -eq 0 ] && [ "$renames" -eq 0 ]; then
  note "the renamers made no rename, so nothing raced the lookups: this run proves nothing"
  exit 3
fi

result runs "$runs"
result renamers "$renamers"
result renames "$renames"
result seconds "$seconds"
result text '"Invalid cross-device link"' "$invalid"
result text '"Cross-device link"' "$cross"
result text '"Resource temporarily unavailable"' "$eagain"
result text other "$other"
result status1-not-0 "$status1_bad"
result status2-not-2 "$status2_bad"
result victim-changed "$victim_changed"
result failed-runs "$failed"
if [ "$failed" -eq 0 ]; then
  result PASS
  exit 0
fi
result FAIL
exit 1
