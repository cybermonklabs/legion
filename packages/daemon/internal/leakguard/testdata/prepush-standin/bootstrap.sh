#!/usr/bin/env bash
# The setup-bazel bootstrap of the push step harness's mechanism cases
# (packages/daemon/internal/leakguard/prepush_step_test.go): every commit of such a case holds it as
# .github/actions/setup-bazel/bootstrap.sh, which the commit's own bazel/prepush.sh sources and
# calls, as it sources and calls the real one:
#   setup_bazel_install <checkout root> <bin dir> <bazelisk cache dir>
# It refuses any other count of arguments with the real one's usage line and status 2. It installs
# the commit's stand-in Bazel (standin/bazel) as <bin dir>/bazel, renamed into place so a run
# beside it never meets half a file, and exports what the real one exports. A commit that holds
# PREPFAIL is a preparation that cannot finish: it installs nothing and returns 7.
setup_bazel_install() {
  if [ "$#" -ne 3 ]; then
    echo 'setup-bazel: usage: setup_bazel_install <checkout root> <bin dir> <bazelisk cache dir>' >&2
    return 2
  fi
  if [ -e "$1/PREPFAIL" ]; then
    echo "setup-bazel: the harness's PREPFAIL refuses this preparation" >&2
    return 7
  fi
  mkdir -p -- "$2" "$3" || return 1
  cp -- "$1/standin/bazel" "$2/bazel.$$" && chmod +x -- "$2/bazel.$$" && mv -f -- "$2/bazel.$$" "$2/bazel" || return 1
  export PATH="$2:$PATH" BAZELISK_HOME="$3" BAZELISK_VERIFY_SHA256=prepush-harness-stand-in
  echo "setup-bazel: the harness's stand-in Bazel as bazel"
}
