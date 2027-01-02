#!/bin/sh
# Runs codegraph-query test files with Node's test runner: the files named as arguments (each Bazel target
# //packages/daemon:codegraph_query_<file>_test names one), else every test/*.test.mjs. Runs from any directory.
# The stock CodeGraph the tests compare with: under Bazel, the worker image's pin from its declared install
# (CODEGRAPH_CLI_MEMBERS, the runfiles path of @codegraph_cli_checkout//:members.txt); by hand,
# CODEGRAPH_QUERY_TEST_ENGINE, else /opt/codegraph.
set -eu
cd -- "$(dirname -- "$0")"
if [ -n "${CODEGRAPH_CLI_MEMBERS:-}" ]; then
  if ! marker=$(readlink -e "${TEST_SRCDIR:?}/${CODEGRAPH_CLI_MEMBERS%/*}/store/.root"); then
    echo "run.sh: no declared install beside $CODEGRAPH_CLI_MEMBERS" >&2
    exit 2
  fi
  case $(uname -m) in
    x86_64) bundle=codegraph-linux-x64 ;;
    aarch64 | arm64) bundle=codegraph-linux-arm64 ;;
    *)
      echo "run.sh: the install holds no CodeGraph bundle for $(uname -m)" >&2
      exit 2
      ;;
  esac
  CODEGRAPH_QUERY_TEST_ENGINE=${marker%/*}/node_modules/@colbymchenry/$bundle
  export CODEGRAPH_QUERY_TEST_ENGINE
fi
if [ -n "${TEST_TMPDIR:-}" ]; then
  TMPDIR=$TEST_TMPDIR
  export TMPDIR
fi
[ "$#" -gt 0 ] || set -- ./*.test.mjs
exec node --test --test-concurrency=4 "$@"
