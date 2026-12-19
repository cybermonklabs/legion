#!/usr/bin/env bash
# Exercise setup-bazel's downloader config with the repository's pinned Bazel: home-rc.sh writes a
# fixture home's ~/.bazelrc and config, and Bazel fetches a fixture registry's modules through a
# stand-in proxy for mirror.bazel.build and github.com, in a fixture repository's checkout and in a
# detached worktree of its older commit, each case with a repository cache of its own: the mirror
# serving the rules_jvm_external 6.3 archive, its fallback to the GitHub URL, neither serving it,
# other bytes under its name, and other URLs fetched from their own source alone.
# It needs `bazel` on PATH: the declared release .bazelversion pins (the bazel tool of
# //.github/actions/setup-bazel:downloader_config_test), or setup-bazel's bazelisk, which reads the
# fixture's .bazelversion. It needs no network beyond its own loopback: the fixture's registry holds
# a stub of each module the pinned Bazel's built-in modules depend on, so no case reads the Bazel
# Central Registry.
# The file-only test imports the standard library alone, so it builds outside every module
# (GOWORK=off). Its go test bound is under the target's deadline (deadline = 900 in this
# directory's BUILD.bazel), so a stalled case is named by go's timeout rather than lost with it.
set -euo pipefail

# The fixture repository's git commands act on the repository in their own directory alone: every
# git variable the environment sets goes first, since an inherited GIT_DIR names another repository
# whatever the directory, and git reads no configuration file of the machine or of the user.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
HOME_RC_SCRIPT="$script_dir/home-rc.sh" BAZEL_VERSION_FILE="$script_dir/../../../.bazelversion" \
  GOWORK=off GOFLAGS="${GOFLAGS:--p=1}" \
  go test -count=1 -v -timeout 10m "$script_dir/testdata/downloader-config_test.go"
