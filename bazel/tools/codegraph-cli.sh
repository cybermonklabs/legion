#!/bin/sh
# codegraph on a test's PATH: the codegraph tool of bazel/tools/defs.bzl. It runs the CodeGraph CLI
# that packages/daemon/docker/codegraph pins, from its declared install, @codegraph_cli_checkout//:store.
# A caller can give the CLI an environment of its own (the workspace warm-up passes PATH, HOME and
# TMPDIR alone), so this launcher finds the install from its own path in the test's runfiles.
set -eu
suffix=/@SELF@
case $0 in
  *"$suffix") runfiles=${0%"$suffix"} ;;
  *)
    echo "codegraph: this launcher runs from a test's runfiles as .../@SELF@, not as $0" >&2
    exit 2
    ;;
esac
members=@MEMBERS@
if ! marker=$(readlink -e "$runfiles/${members%/*}/store/.root"); then
  echo "codegraph: no declared install beside $runfiles/$members" >&2
  exit 2
fi
case $(uname -m) in
  x86_64) bundle=codegraph-linux-x64 ;;
  aarch64 | arm64) bundle=codegraph-linux-arm64 ;;
  *)
    echo "codegraph: the install holds no CodeGraph bundle for $(uname -m)" >&2
    exit 2
    ;;
esac
cli=${marker%/*}/node_modules/@colbymchenry/$bundle/bin/codegraph
if [ ! -x "$cli" ]; then
  echo "codegraph: the declared install holds no $cli" >&2
  exit 2
fi
exec "$cli" "$@"
