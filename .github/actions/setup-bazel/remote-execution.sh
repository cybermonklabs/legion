#!/usr/bin/env bash
# setup-bazel's remote execution on BuildBuddy: whether the job uses it, and the ~/.bazelrc lines
# that turn it on. Writes use=true or use=false to GITHUB_OUTPUT.
#
# A run from a fork, or a job given no key, uses none, says why and fails nothing: setup-bazel then
# decides on its own remote cache as it does for any job. Otherwise every Bazel command of the job
# that builds (build, test, run, cquery, info) reads .bazelrc's `rbe-<the runner's CPU>` config,
# BuildBuddy's executor and cache, and the key reaches Bazel through a credential helper alone:
# never through an option, which a job's build-event file records and its artifact publishes, and
# never through the environment of a later step, which Bazel records there too. The key's file is
# blocked inside the sandbox, so no test that runs on the runner reads it.
#
# Usage: BUILDS=true|false REPOSITORY=<owner/name> [HEAD_REPOSITORY=<owner/name>]
#        BUILDBUDDY_API_KEY=<key> HOME=<home> RUNNER_TEMP=<dir> GITHUB_OUTPUT=<file>
#        bash remote-execution.sh
set -euo pipefail

: "${GITHUB_OUTPUT:?}" "${RUNNER_TEMP:?}" "${HOME:?}" "${REPOSITORY:?}"

none() {
  echo "setup-bazel: no remote execution: $1"
  echo "use=false" >> "$GITHUB_OUTPUT"
  exit 0
}

[ "${BUILDS:-}" = true ] || none "this job runs no Bazel build or test"
if [ -n "${HEAD_REPOSITORY:-}" ] && [ "$HEAD_REPOSITORY" != "$REPOSITORY" ]; then
  none "this pull request is from a fork"
fi
[ -n "${BUILDBUDDY_API_KEY:-}" ] || none "the job was given no BuildBuddy key"
# The helper prints the key inside a JSON string, so it must need no escaping there. BuildBuddy's
# keys are letters and digits.
[[ $BUILDBUDDY_API_KEY =~ ^[A-Za-z0-9]+$ ]] ||
  { echo "::error::setup-bazel: the BuildBuddy key holds a character other than a letter or a digit" >&2; exit 1; }

case "$(uname -m)" in
  x86_64) config=rbe-x86_64 ;;
  aarch64 | arm64) config=rbe-aarch64 ;;
  *) none "BuildBuddy's executors run x86_64 and aarch64 alone, and this runner is $(uname -m)" ;;
esac

dir="$RUNNER_TEMP/buildbuddy"
mkdir -p "$dir"
chmod 0700 "$dir"
(umask 077 && printf '%s' "$BUILDBUDDY_API_KEY" > "$dir/key")
# Bazel's credential helper protocol: Bazel runs the helper with the argument `get` and a request on
# standard input, and reads the request's headers from its standard output.
helper="$dir/credential-helper"
cat > "$helper" << EOF
#!/bin/sh
cat > /dev/null
printf '{"headers":{"x-buildbuddy-api-key":["%s"]}}\n' "\$(cat '$dir/key')"
EOF
chmod 0700 "$helper"

# After the sandbox's lines, which name the strategies without `remote`: Bazel takes the last value
# of an option, so remote execution comes first and an action it may not run (a local or
# no-remote-exec target's) runs in linux-sandbox as before.
{
  echo "build --credential_helper=remote.buildbuddy.io=$helper"
  echo "build --sandbox_block_path=$dir"
  echo "build --spawn_strategy=remote,worker,linux-sandbox,local"
  echo "build --config=$config"
} >> "$HOME/.bazelrc"
echo "use=true" >> "$GITHUB_OUTPUT"
echo "setup-bazel: remote execution on BuildBuddy, --config=$config, key through $helper"
