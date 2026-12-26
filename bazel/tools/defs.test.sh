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
  runtime_wrapper=$(readlink -f "$root/bazel/sh/runtime/bin/bash")
  EXPECTED_BASH_ELF="${runtime_wrapper%/bin/bash}/root/usr/bin/bash"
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

  reuse_work=$(mktemp -d "$TEST_TMPDIR/reuse-bash.XXXXXX")
  reuse_runfiles=$reuse_work/runfiles
  mkdir -p "$reuse_runfiles/_main/bazel/sh/runtime/bin" "$reuse_runfiles/count-bin" "$reuse_runfiles/dev-bin"
  ln -s "$(command -v bun)" "$reuse_runfiles/bun"
  ln -s "$TEST_SRCDIR/_main/bazel/sh/runtime.sh" "$reuse_runfiles/_main/bazel/sh/runtime.sh"
  ln -s "$TEST_SRCDIR/_main/bazel/sh/runtime/bin/bash" "$reuse_runfiles/_main/bazel/sh/runtime/bin/bash"
  for entry in "$TEST_SRCDIR"/*; do
    name=${entry##*/}
    [ "$name" = _main ] && continue
    ln -s "$entry" "$reuse_runfiles/$name"
  done
  for tool in readlink dirname; do
    real_tool=$(command -v "$tool")
    cat >"$reuse_runfiles/count-bin/$tool" <<EOF
#!/bin/sh
printf '%s\n' '$tool' >>"\$REUSE_DISCOVERY_LOG"
exec '$real_tool' "\$@"
EOF
    chmod +x "$reuse_runfiles/count-bin/$tool"
  done
  cat >"$reuse_runfiles/_main/probe.bash" <<'EOF'
set -euo pipefail
printf 'zero=<%s>\n' "$0"
printf 'arg=<%s>\n' "$@"
printf 'ld=<%s|%s>\n' "${LD_LIBRARY_PATH+x}" "${LD_LIBRARY_PATH-}"
printf 'leaked=<%s|%s|%s>\n' "${legion_bash+x}" "${legion_bash_elf+x}" "${legion_bash_path+x}"
printf 'err=<%s>\n' "$2" >&2
bash -c '[ /proc/$$/exe -ef "$EXPECTED_BASH_ELF" ] && printf "nested-ok\n"'
bash -c 'printf "bash=<%s>\nc0=<%s>\n" "$BASH" "$0"'
bash -c 'no-such-reuse-command' 2>&1 || true
exit "${PROBE_EXIT:-0}"
EOF
  cat >"$reuse_runfiles/_main/standin" <<'EOF'
#!/bin/sh
exec "$(command -v bash)" "$0.bash" "$@"
EOF
  chmod +x "$reuse_runfiles/_main/standin"
  cp "$reuse_runfiles/_main/probe.bash" "$reuse_runfiles/_main/standin.bash"

  run_bun_runner() {
    local dir=$1 path_in=$2
    shift 2
    mkdir -p "$reuse_work/$dir"
    env -i PATH="$path_in" TEST_SRCDIR="$reuse_runfiles" RUNFILES_DIR="$reuse_runfiles" \
      TEST_TMPDIR="$reuse_work/$dir" EXPECTED_BASH_ELF="$EXPECTED_BASH_ELF" \
      BASH_ENV="$runtime_bash_env" BASH_RUNTIME_LOG="$reuse_work/$dir/starts" \
      REUSE_DISCOVERY_LOG="$reuse_work/$dir/discovery" \
      LD_LIBRARY_PATH='/caller/a path:/caller/b' PROBE_EXIT=7 \
      "$root/bazel/bun/runner.sh" bun - . "$@" -- \
      bun -e '
        const { writeFileSync } = require("node:fs");
        writeFileSync(process.env.REUSE_DISCOVERY_LOG, "");
        writeFileSync(process.env.BASH_RUNTIME_LOG, "");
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

  reuse_path="$reuse_runfiles/_main/bazel/sh/runtime/bin:$reuse_runfiles/count-bin:/usr/bin:/bin"
  status=0
  run_bun_runner control "$reuse_path" >"$reuse_work/control.out" 2>"$reuse_work/control.err" || status=$?
  [ "$status" = 7 ]
  [ -s "$reuse_work/control/discovery" ]

  status=0
  run_bun_runner enabled "$reuse_path" --reuse-bash >"$reuse_work/enabled.out" 2>"$reuse_work/enabled.err" || status=$?
  [ "$status" = 7 ]
  cmp "$reuse_work/control.out" "$reuse_work/enabled.out"
  cmp "$reuse_work/control.err" "$reuse_work/enabled.err"
  [ ! -s "$reuse_work/enabled/discovery" ]
  [ "$(wc -l <"$reuse_work/enabled/starts")" = 8 ]
  grep -qF 'ld=<x|/caller/a path:/caller/b>' "$reuse_work/enabled.out"
  grep -qF 'leaked=<||>' "$reuse_work/enabled.out"

  cat >"$reuse_runfiles/dev-bin/bash" <<EOF
#!/bin/sh
printf 'dev-wrapper\n' >>'$reuse_work/dev.log'
exec '$EXPECTED_BASH_ELF' "\$@"
EOF
  chmod +x "$reuse_runfiles/dev-bin/bash"
  status=0
  run_bun_runner dev "$reuse_runfiles/dev-bin:$reuse_path" --reuse-bash >"$reuse_work/dev.out" 2>"$reuse_work/dev.err" || status=$?
  [ "$status" = 7 ]
  grep -qxF 'dev-wrapper' "$reuse_work/dev.log"

  for damage in runtime-sh launcher elf; do
    bad_rf="$reuse_work/bad-$damage"
    mkdir -p "$bad_rf/_main/bazel/sh/runtime/bin" "$bad_rf/fake/bin" "$bad_rf/fake/root/usr/bin"
    ln -s "$(command -v bun)" "$bad_rf/bun"
    if [ "$damage" != launcher ]; then
      cp "$runtime_wrapper" "$bad_rf/fake/bin/bash"
      chmod +x "$bad_rf/fake/bin/bash"
      ln -s "$bad_rf/fake/bin/bash" "$bad_rf/_main/bazel/sh/runtime/bin/bash"
    fi
    if [ "$damage" != elf ]; then
      ln -s "$EXPECTED_BASH_ELF" "$bad_rf/fake/root/usr/bin/bash"
    fi
    if [ "$damage" != runtime-sh ]; then
      cat >"$bad_rf/_main/bazel/sh/runtime.sh" <<'EOF'
legion_bash="$legion_runfiles/fake/bin/bash"
legion_bash_elf="${legion_bash%/bin/bash}/root/usr/bin/bash"
legion_bash_path="$legion_runfiles/_main/bazel/sh/runtime/bin"
if [ ! -x "$legion_bash" ] || [ ! -x "$legion_runfiles/_main/bazel/sh/runtime/bin/bash" ]; then
  printf '%s\n' "Bash runtime: missing declared launcher $legion_bash" >&2
  exit 2
fi
EOF
    fi
    mkdir -p "$reuse_work/bad-tmp-$damage"
    status=0
    env -i PATH="$bad_rf/_main/bazel/sh/runtime/bin:/usr/bin:/bin" TEST_SRCDIR="$bad_rf" \
      RUNFILES_DIR="$bad_rf" TEST_TMPDIR="$reuse_work/bad-tmp-$damage" \
      "$EXPECTED_BASH_ELF" "$root/bazel/bun/runner.sh" bun - . --reuse-bash -- bun -e 'process.exit(0)' \
      >"$reuse_work/bad-$damage.out" 2>"$reuse_work/bad-$damage.err" || status=$?
    [ "$status" = 2 ]
  done
fi
