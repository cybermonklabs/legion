#!/usr/bin/env bash
# setup-bazel's sandbox, in a job that builds or tests: allows unprivileged user namespaces, fails
# where the job gets none, a container job's included, and otherwise adds the option lines of
# sandbox.bazelrc to ~/.bazelrc, so the sandboxed actions of the job's Bazel commands run under
# linux-sandbox, with a digest of the lines in each test's key (LEGION_TEST_SANDBOX). bazel-diff's
# commands over the base commit read them too, harmlessly: they are plain options that a Bazel
# over any tree accepts, and `info`, `query` and `mod` run no sandboxed action.
#
# sandbox.bazelrc runs every sandboxed action under linux-sandbox and makes Bazel refuse to start
# where linux-sandbox is not registered (.github/ci-notes/ci-caches.md#the-sandbox). Bazel
# registers it only where the job gets unprivileged user namespaces, which Ubuntu 24.04's
# AppArmor refuses until the sysctl below (a container job reaches the host's sysctl only when its
# container is privileged), so the step fails first, and says why, where it cannot get one, and
# adds the lines only once it has one. sandbox-rc.sh adds LEGION_TEST_SANDBOX beside them, a
# digest of the option lines, so a result made under other options is never served to this
# job's tests.
#
# In a job whose `test-docker` input is 'true' (a job that runs requires-docker tests), it also
# starts the Docker those tests get, with the network around it closed (test-docker.sh), and
# exports LEGION_TEST_DOCKER_HOST, LEGION_TEST_NET_CGROUP and LEGION_TEST_DOCKER_SERVER.
#
# Usage (the action's sandbox step, after install.sh and home-rc.sh, with TEST_DOCKER the
# test-docker input): bash sandbox.sh
set -euo pipefail
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
sudo -n sysctl -w kernel.apparmor_restrict_unprivileged_userns=0 || true
if ! unshare --user --map-root-user true; then
  echo "::error::setup-bazel: this job gets no unprivileged user namespace, so Bazel cannot run linux-sandbox and block-network would block nothing" >&2
  exit 1
fi
bash "$script_dir/sandbox-rc.sh" >> "$HOME/.bazelrc"
# linux-sandbox mounts all but an action's own directories read-only. A test that runs go
# writes the build and module caches export-go-env passes it (bazel/rc/ci-test-env.bazelrc's
# GOCACHE and GOMODCACHE, which are in each test's key); those writes reach no result, since go
# keys each entry by its inputs.
for cache in "${GOCACHE:-}" "${GOMODCACHE:-}"; do
  if [ -n "$cache" ]; then
    mkdir -p "$cache"
    echo "build --sandbox_writable_path=$cache" >> "$HOME/.bazelrc"
  fi
done
echo "setup-bazel: user namespaces allowed for linux-sandbox"
# The Docker a requires-docker test gets, the cgroup whose network the rules close and the identity
# of that Docker (test-docker.sh says what each of them is), in a job that runs such tests. A runner
# without dockerd gets none and runs no such test. The cgroup is a writable path of the
# sandbox, since the test joins it from inside (bazel/tools/with-tools.sh); the three settings,
# which the test inherits, are in its key, and its images are its declared inputs.
if [ "${TEST_DOCKER:-false}" = true ]; then
  settings=$(bash "$script_dir/test-docker.sh" start)
  if [ -n "$settings" ]; then
    printf '%s\n' "$settings" >> "$GITHUB_ENV"
    cgroup=$(printf '%s\n' "$settings" | sed -n 's/^LEGION_TEST_NET_CGROUP=//p')
    echo "build --sandbox_writable_path=/sys/fs/cgroup$cgroup" >> "$HOME/.bazelrc"
    printf 'setup-bazel: the test Docker answers on %s; %s\n' \
      "$(printf '%s\n' "$settings" | sed -n 's/^LEGION_TEST_DOCKER_HOST=//p')" \
      "$(printf '%s\n' "$settings" | sed -n 's/^LEGION_TEST_NET_CGROUP=/a requires-docker test joins the cgroup /p')"
  fi
fi
