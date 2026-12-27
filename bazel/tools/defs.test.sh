#!/usr/bin/env bash
set -euo pipefail

root=${TEST_SRCDIR:?}/_main
host=${TEST_TMPDIR:?}/host
mkdir "$host"
cat >"$host/tar" <<'EOF'
#!/bin/sh
printf 'host tar ran\n'
EOF
chmod +x "$host/tar"

[ "$(PATH="$host:/usr/bin:/bin" tar --version)" = 'host tar ran' ]
status=0
output=$(PATH="/__legion_ci__:$host:/usr/bin:/bin" bash "$root/bazel/sh/test-path.sh" /bin/bash -c 'tar --version' 2>&1) || status=$?
if [ "$status" != 127 ] || [[ $output != 'tar: declare this tool in the Bazel test'* ]]; then
  printf 'expected the undeclared tar refusal (127), got %s: %s\n' "$status" "$output" >&2
  exit 1
fi

case $(command -v tar) in
  "$TEST_SRCDIR"/*) ;;
  *)
    echo 'declared tar did not resolve to a runfile' >&2
    exit 1
    ;;
esac
printf 'archive payload\n' >"$TEST_TMPDIR/payload"
tar -C "$TEST_TMPDIR" -cf "$TEST_TMPDIR/check.tar" payload
[ "$(tar -xOf "$TEST_TMPDIR/check.tar" payload)" = 'archive payload' ]

bunx=$(command -v bunx) || {
  echo 'declared Bun did not provide bunx' >&2
  exit 1
}
case "$bunx" in
  "$TEST_SRCDIR"/*) ;;
  *)
    echo 'declared bunx did not resolve to a runfile' >&2
    exit 1
    ;;
esac
[ "$(readlink -f -- "$bunx")" = "$(readlink -f -- "$(command -v bun)")" ]
bunx --help >/dev/null

if [ "$(uname -s)" = Linux ]; then
  runtime_work=$(mktemp -d "$TEST_TMPDIR/bash-runtime.XXXXXX")
  declared_bash=("$TEST_SRCDIR"/*dispatch_script_shells/root/usr/bin/bash)
  [ "${#declared_bash[@]}" = 1 ]
  EXPECTED_BASH_ELF=${declared_bash[0]}
  [ -x "$EXPECTED_BASH_ELF" ]
  runtime_bash=$root/bazel/sh/runtime/bin/bash
  mkdir "$runtime_work/named"
  ln -s "$runtime_bash" "$runtime_work/named/Runner.Worker"
  cp "$runtime_bash" "$runtime_work/named/Copied.Worker"
  for name in Runner.Worker Copied.Worker; do
    [ "$(env -i PATH= "$runtime_work/named/$name" -c \
      'read -r comm </proc/$$/comm; printf "%s|%s|<%s>\n" "$comm" "$0" "$1"' 'named zero' '')" = "$name|named zero|<>" ]
  done
  [ "$runtime_bash" -ef "$EXPECTED_BASH_ELF" ]
  status=0
  env -i PATH= "$runtime_bash" -c 'kill -TERM $$' || status=$?
  [ "$status" = 143 ]
  [ "$(env -i --ignore-signal=INT PATH= "$runtime_bash" -c \
    'kill -INT $$; printf "ignored INT\n"')" = 'ignored INT' ]
  BASH_RUNTIME_LOG="$runtime_work/interpreters"
  runtime_bash_env="$runtime_work/bash-env"
  cat >"$runtime_bash_env" <<'EOF'
if [ ! /proc/$$/exe -ef "$EXPECTED_BASH_ELF" ]; then
  printf 'unexpected Bash interpreter for %s: %s\n' "$0" "$(readlink /proc/$$/exe)" >&2
  exit 91
fi
printf '%s\n' "$0" >>"$BASH_RUNTIME_LOG"
EOF
  mkdir "$runtime_work/runfiles"
  for entry in "$TEST_SRCDIR"/*; do
    ln -s "$entry" "$runtime_work/runfiles/${entry##*/}"
  done
  cat >"$runtime_work/runfiles/payload" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$@"
bash -c ':'
EOF
  chmod +x "$runtime_work/runfiles/payload"
  runtime_entry() {
    env -i PATH=/usr/bin:/bin TEST_SRCDIR="$runtime_work/runfiles" \
      RUNFILES_DIR="$runtime_work/runfiles" TEST_TMPDIR="$runtime_work" \
      EXPECTED_BASH_ELF="$EXPECTED_BASH_ELF" BASH_ENV="$runtime_bash_env" \
      BASH_RUNTIME_LOG="$BASH_RUNTIME_LOG" "$@"
  }
  status=0
  runtime_entry /usr/bin/bash -c ':' >"$runtime_work/control" 2>&1 || status=$?
  [ "$status" = 91 ]
  mkdir "$runtime_work/missing-runfiles"
  status=0
  runtime_entry TEST_SRCDIR="$runtime_work/missing-runfiles" \
    "$root/bazel/sh/deadline.sh" 10 /bin/true >"$runtime_work/missing" 2>&1 || status=$?
  [ "$status" != 0 ]
  grep -qF 'runtime.sh' "$runtime_work/missing"
  status=0
  runtime_entry "$root/bazel/sh/deadline.sh" 10 bash -c 'exit 7' || status=$?
  [ "$status" = 7 ]
  [ "$(env -i PATH=/usr/bin:/bin "$root/bazel/sh/deadline.sh" 10 \
    /bin/sh -c 'printf "%s\n" "direct argument"')" = 'direct argument' ]
  [ "$(env -i PATH=/usr/bin:/bin "$root/bazel/sh/test-path.sh" \
    /bin/sh -c 'printf "%s\n" "direct path"')" = 'direct path' ]
  for path in /usr/bin:/bin /__legion_ci__:/usr/bin:/bin; do
    [ "$(runtime_entry PATH="$path" "$root/bazel/sh/test_path_ci" \
      "$runtime_work/runfiles/payload" 'public argument')" = 'public argument' ]
  done
  [ "$(runtime_entry "$root/bazel/sh/test_path_ci" /bin/sh -c \
    'printf "%s|%s\n" "${LD_LIBRARY_PATH+x}" "${LD_LIBRARY_PATH-}"')" = '|' ]
  [ "$(runtime_entry LD_LIBRARY_PATH= "$root/bazel/sh/test_path_ci" /bin/sh -c \
    'printf "%s|%s\n" "${LD_LIBRARY_PATH+x}" "${LD_LIBRARY_PATH-}"')" = 'x|' ]
  [ "$(runtime_entry LD_LIBRARY_PATH='/caller/a path:/caller/b' \
    "$root/bazel/sh/test_path_ci" /bin/sh -c \
    'printf "%s|%s\n" "${LD_LIBRARY_PATH+x}" "${LD_LIBRARY_PATH-}"')" = 'x|/caller/a path:/caller/b' ]
  [ "$(runtime_entry "$root/bazel/sh/deadline.sh" 10 \
    "$runtime_work/runfiles/payload" 'deadline argument')" = 'deadline argument' ]
  [ "$(runtime_entry LEGION_WRAPPED_TEST=payload \
    "$root/bazel/tools/with-tools.sh" 'tools argument')" = 'tools argument' ]
  [ "$(runtime_entry SERVICE_TEST_INNER=payload \
    "$root/bazel/go/service-test-run.sh" 'service argument')" = 'service argument' ]
  [ "$(runtime_entry SERVICE_TEST_INNER=payload SERVICE_TEST_TOOLS=_main/bazel/tools/with-tools.sh \
    "$root/bazel/go/service-test-run.sh" 'service tools argument')" = 'service tools argument' ]
  [ "$(runtime_entry "$root/bazel/postgres/pg_ready.sh" 12345 payload)" = '-h
127.0.0.1
-p
12345
-U
postgres' ]
  status=0
  runtime_entry PORT=invalid POSTGRES=unused LOCALE_CTYPE=unused \
    "$root/bazel/postgres/pg_server.sh" >"$runtime_work/server" 2>&1 || status=$?
  [ "$status" = 2 ]
  grep -qF 'PORT=invalid is no port number' "$runtime_work/server"
  for entry in "$root/bazel/sh/test_path_ci" "$root/bazel/sh/deadline.sh" \
    "$root/bazel/tools/with-tools.sh" "$root/bazel/go/service-test-run.sh" \
    "$root/bazel/postgres/pg_ready.sh" "$root/bazel/postgres/pg_server.sh"; do
    grep -qxF "$entry" "$BASH_RUNTIME_LOG"
  done

  runner_work=$(mktemp -d "$TEST_TMPDIR/bash-runner.XXXXXX")
  runner_runfiles=$runner_work/runfiles
  mkdir -p "$runner_runfiles/_main/bazel/sh/runtime/bin" "$runner_runfiles/count-bin" "$runner_runfiles/dev-bin"
  ln -s "$(command -v bun)" "$runner_runfiles/bun"
  ln -s "$runtime_bash" "$runner_runfiles/_main/bazel/sh/runtime/bin/bash"
  for entry in "$TEST_SRCDIR"/*; do
    name=${entry##*/}
    [ "$name" = _main ] && continue
    ln -s "$entry" "$runner_runfiles/$name"
  done
  for tool in readlink dirname; do
    real_tool=$(command -v "$tool")
    cat >"$runner_runfiles/count-bin/$tool" <<EOF
#!/bin/sh
printf '%s\n' '$tool' >>"\$BASH_DISCOVERY_LOG"
exec '$real_tool' "\$@"
EOF
    chmod +x "$runner_runfiles/count-bin/$tool"
  done
  cat >"$runner_runfiles/_main/probe.bash" <<'EOF'
set -euo pipefail
printf 'zero=<%s>\n' "$0"
printf 'arg=<%s>\n' "$@"
printf 'ld=<%s|%s>\n' "${LD_LIBRARY_PATH+x}" "${LD_LIBRARY_PATH-}"
printf 'err=<%s>\n' "$2" >&2
bash -c '[ /proc/$$/exe -ef "$EXPECTED_BASH_ELF" ] && printf "nested-ok\n"'
bash -c 'printf "bash=<%s>\nc0=<%s>\n" "$BASH" "$0"'
bash -c 'no-such-bash-command' 2>&1 || true
exit "${PROBE_EXIT:-0}"
EOF
  cat >"$runner_runfiles/_main/standin" <<'EOF'
#!/bin/sh
exec "$(command -v bash)" "$0.bash" "$@"
EOF
  chmod +x "$runner_runfiles/_main/standin"
  cp "$runner_runfiles/_main/probe.bash" "$runner_runfiles/_main/standin.bash"

  run_bun_runner() {
    local dir=$1 path_in=$2
    mkdir -p "$runner_work/$dir"
    env -i PATH="$path_in" TEST_SRCDIR="$runner_runfiles" RUNFILES_DIR="$runner_runfiles" \
      TEST_TMPDIR="$runner_work/$dir" EXPECTED_BASH_ELF="$EXPECTED_BASH_ELF" \
      BASH_ENV="$runtime_bash_env" BASH_RUNTIME_LOG="$runner_work/$dir/starts" \
      BASH_DISCOVERY_LOG="$runner_work/$dir/discovery" \
      BASH_DEVELOPER_LOG="$runner_work/dev.log" \
      LD_LIBRARY_PATH='/caller/a path:/caller/b' PROBE_EXIT=7 \
      "$root/bazel/bun/runner.sh" bun - . -- \
      bun -e '
        const { writeFileSync } = require("node:fs");
        writeFileSync(process.env.BASH_DISCOVERY_LOG, "");
        writeFileSync(process.env.BASH_RUNTIME_LOG, "");
        writeFileSync(process.env.BASH_DEVELOPER_LOG, "");
        const args = ["", "a space", "single\x27quote", "*.go"];
        const first = Bun.spawnSync(["bash", "probe.bash", ...args], { env: process.env });
        const second = Bun.spawnSync(["./standin", ...args], { env: process.env });
        process.stdout.write(first.stdout);
        process.stdout.write("---STANDIN---\n");
        process.stdout.write(second.stdout);
        process.stderr.write(first.stderr);
        if (first.exitCode !== 7 || second.exitCode !== 7) process.exit(99);
        process.exit(7);
      '
  }

  runner_bash=$runner_runfiles/_main/bazel/sh/runtime/bin/bash
  runner_path="${runner_bash%/*}:$runner_runfiles/count-bin:/usr/bin:/bin"
  status=0
  run_bun_runner ordinary "$runner_path" >"$runner_work/ordinary.out" 2>"$runner_work/ordinary.err" || status=$?
  [ "$status" = 7 ]
  [ ! -s "$runner_work/ordinary/discovery" ]
  [ "$(wc -l <"$runner_work/ordinary/starts")" = 8 ]
  cat >"$runner_work/expected.out" <<EOF
zero=<probe.bash>
arg=<>
arg=<a space>
arg=<single'quote>
arg=<*.go>
ld=<x|/caller/a path:/caller/b>
nested-ok
bash=<$runner_bash>
c0=<bash>
bash: line 1: no-such-bash-command: command not found
---STANDIN---
zero=<./standin.bash>
arg=<>
arg=<a space>
arg=<single'quote>
arg=<*.go>
ld=<x|/caller/a path:/caller/b>
nested-ok
bash=<$runner_bash>
c0=<bash>
bash: line 1: no-such-bash-command: command not found
EOF
  printf 'err=<a space>\n' >"$runner_work/expected.err"
  cmp "$runner_work/expected.out" "$runner_work/ordinary.out"
  cmp "$runner_work/expected.err" "$runner_work/ordinary.err"
  grep -qF 'ld=<x|/caller/a path:/caller/b>' "$runner_work/ordinary.out"

  cat >"$runner_runfiles/dev-bin/bash" <<EOF
#!/bin/sh
printf 'dev-wrapper\n' >>'$runner_work/dev.log'
exec '$EXPECTED_BASH_ELF' "\$@"
EOF
  chmod +x "$runner_runfiles/dev-bin/bash"
  status=0
  run_bun_runner dev "$runner_runfiles/dev-bin:$runner_path" >"$runner_work/dev.out" 2>"$runner_work/dev.err" || status=$?
  [ "$status" = 7 ]
  [ "$(grep -cxF 'dev-wrapper' "$runner_work/dev.log")" = 8 ]

  declared_bash_relative=${EXPECTED_BASH_ELF#"$TEST_SRCDIR/"}
  for damage in none runtime-sh path-entry elf; do
    bad_rf="$runner_work/bad-$damage"
    mkdir -p "$bad_rf/_main/bazel/sh/runtime/bin" "$bad_rf/${declared_bash_relative%/*}"
    ln -s "$(command -v bun)" "$bad_rf/bun"
    if [ "$damage" != path-entry ]; then
      ln -s "$EXPECTED_BASH_ELF" "$bad_rf/_main/bazel/sh/runtime/bin/bash"
    fi
    if [ "$damage" != elf ]; then
      ln -s "$EXPECTED_BASH_ELF" "$bad_rf/$declared_bash_relative"
    fi
    if [ "$damage" != runtime-sh ]; then
      ln -s "$TEST_SRCDIR/_main/bazel/sh/runtime.sh" "$bad_rf/_main/bazel/sh/runtime.sh"
    fi
    mkdir -p "$runner_work/bad-tmp-$damage"
    status=0
    env -i PATH="$bad_rf/_main/bazel/sh/runtime/bin:/usr/bin:/bin" TEST_SRCDIR="$bad_rf" \
      RUNFILES_DIR="$bad_rf" TEST_TMPDIR="$runner_work/bad-tmp-$damage" \
      BASH_PAYLOAD_MARKER="$runner_work/payload-$damage" \
      "$root/bazel/sh/test_path_ci" "$root/bazel/bun/runner.sh" bun - . -- \
      bun -e 'require("node:fs").writeFileSync(process.env.BASH_PAYLOAD_MARKER, "ran")' \
      >"$runner_work/bad-$damage.out" 2>"$runner_work/bad-$damage.err" || status=$?
    if [ "$damage" = none ]; then
      [ "$status" = 0 ]
      [ "$(cat "$runner_work/payload-$damage")" = ran ]
    elif [ "$damage" = runtime-sh ]; then
      [ "$status" = 2 ]
      grep -qF 'runtime.sh' "$runner_work/bad-$damage.err"
      [ ! -e "$runner_work/payload-$damage" ]
    elif [ "$damage" = path-entry ]; then
      [ "$status" = 2 ]
      grep -qF "Bash runtime: missing declared interpreter $bad_rf/_main/bazel/sh/runtime/bin/bash" "$runner_work/bad-$damage.err"
      [ ! -e "$runner_work/payload-$damage" ]
    else
      [ "$status" = 2 ]
      grep -qF "Bash runtime: missing declared interpreter $bad_rf/$declared_bash_relative" "$runner_work/bad-$damage.err"
      [ ! -e "$runner_work/payload-$damage" ]
    fi
  done
fi
