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
fi
