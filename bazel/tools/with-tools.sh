#!/usr/bin/env bash
# The program of a with_tools_test (bazel/tools/defs.bzl): resolve tool_attributes' runfiles, then
# replace this process with the wrapped test, LEGION_WRAPPED_TEST, run with this target's args;
# with shfmt_proxy, run that test as this process's child while the two replays below serve it.
set -euo pipefail

runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
resolve() {
  if [ -z "$runfiles" ] || [ ! -e "$runfiles/$1" ]; then
    echo "with-tools.sh: no runfile $1 under ${runfiles:-an unset runfiles directory}" >&2
    exit 2
  fi
  printf '%s/%s' "$runfiles" "$1"
}

if [ -n "${LEGION_TOOL_PATH:-}" ]; then
  read -ra tools <<<"$LEGION_TOOL_PATH"
  first=
  for tool in "${tools[@]}"; do
    file=$(resolve "$tool")
    first+="${file%/*}:"
    # A host GOROOT from --test_env must not redirect the declared SDK's go.
    if [ "${file##*/}" = go ]; then
      real=$(readlink -f "$file")
      export GOROOT=${real%/bin/go}
    fi
  done
  export PATH="$first$PATH"
fi
for variable in ${LEGION_TOOL_FILES:-}; do
  file=$(resolve "${!variable}")
  export "$variable=$file"
done
for variable in ${LEGION_TOOL_DIRS:-}; do
  file=$(resolve "${!variable}")
  export "$variable=${file%/*}"
done

if [ -n "${LEGION_BUN_CHECKOUT_INSTALL:-}" ]; then
  # The checkout this test reads: runfiles link its files, .bazelrc among them. The same
  # publisher a workflow step runs as `bazel run //bazel/tools:publish_bun_checkout` publishes
  # missing members and verifies an existing install before the test runs.
  root=$(dirname "$(readlink -f "$runfiles/_main/.bazelrc")")
  bash "${LEGION_BUN_CHECKOUT_TOOL:?bun_checkout names its publisher in LEGION_BUN_CHECKOUT_TOOL}" \
    publish "$LEGION_BUN_CHECKOUT_INSTALL" "$root"
fi

# exec keeps this process's environment (XML_OUTPUT_FILE, the test.log on standard output and
# --test_env's variables) and its working directory, so the wrapped test runs as Bazel would run it.
# A child keeps them too, and this process's group, which Bazel signals at a timeout.
wrapped=$(resolve "${LEGION_WRAPPED_TEST:?with_tools_test names the wrapped test in LEGION_WRAPPED_TEST}")

if [ -n "${LEGION_PROXY_REPLAY:-}" ]; then
  # Keep the test in Bazel's signal group: nested replays kill their own child groups on
  # cancellation. Their publisher instead holds both listeners until this wrapper closes stdin.
  # Each replay exits 1 when asked for a path its record lacks, so their status, read after the
  # test, fails even a passing test. GOSUMDB keeps the name sum.golang.org, so go checks each
  # answer with that database's own key. Resolve the real tree because proxy-replay's os.Root
  # refuses escaping runfiles symlinks.
  proxy=$(readlink -f "${LEGION_SHFMT_PROXY_RECORD:?shfmt_proxy names the proxy record in LEGION_SHFMT_PROXY_RECORD}")
  sumdb=$(readlink -f "${LEGION_SHFMT_SUMDB_RECORD:?shfmt_proxy names the checksum-database record in LEGION_SHFMT_SUMDB_RECORD}")
  mkdir "$TEST_TMPDIR/gopath" "$TEST_TMPDIR/gomod"
  export GOPATH="$TEST_TMPDIR/gopath" GOMODCACHE="$TEST_TMPDIR/gomod"
  unset GONOPROXY GOPRIVATE GOINSECURE GONOSUMDB
  coproc "$LEGION_PROXY_REPLAY" --record "$proxy" --bodies "${proxy%/*}/bodies" --env GOPROXY -- \
    "$LEGION_PROXY_REPLAY" --record "$sumdb" --bodies "${sumdb%/*}/bodies" \
    --env GOSUMDB --env-prefix "sum.golang.org " -- \
    "$BASH" -c 'printf "%s\n%s\n" "$GOPROXY" "$GOSUMDB" && exec cat >/dev/null'
  replays=$!
  addresses=${COPROC[0]:-}
  hold=${COPROC[1]:-}
  if [ -z "$addresses" ] || [ -z "$hold" ] ||
    ! { read -r -u "$addresses" goproxy && read -r -u "$addresses" gosumdb; }; then
    status=0
    wait "$replays" || status=$?
    echo "with-tools.sh: the shfmt replays ended with status $status before serving the test" >&2
    exit $((status == 0 ? 1 : status))
  fi
  export GOPROXY="$goproxy" GOSUMDB="$gosumdb"
  # The test must not hold the replays' input open, or closing it below would not end them.
  status=0
  "$wrapped" "$@" {addresses}<&- {hold}>&- || status=$?
  exec {hold}>&-
  replayed=0
  wait "$replays" || replayed=$?
  if [ "$replayed" -ne 0 ]; then
    exit "$replayed"
  fi
  exit "$status"
fi
exec "$wrapped" "$@"
