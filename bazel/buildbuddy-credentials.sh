#!/usr/bin/env bash
# The credential helper of .bazelrc's --config=buildbuddy (Bazel's --credential_helper, which
# follows https://github.com/EngFlow/credential-helper-spec): Bazel runs `<this> get` for each
# request to remote.buildbuddy.io, the helper's scope, and sends the header this prints with the
# remote cache, remote execution and build event service calls.
#
# The API key is read from the file BUILDBUDDY_API_KEY_FILE names, never from a variable that holds
# the key itself: Bazel writes its client's environment into its build events, which a CI job keeps
# as an artifact, and the helper's answer reaches no build event and no log. CI writes the file
# from the BUILDBUDDY_API_KEY secret; a developer points the variable at a file of their own key.
set -euo pipefail

if [ "${1:-}" != get ]; then
  echo "buildbuddy-credentials.sh: usage: buildbuddy-credentials.sh get (Bazel's credential helper protocol)" >&2
  exit 2
fi
# The request names the URI; the helper's scope in .bazelrc already holds it to BuildBuddy's host.
cat > /dev/null

file=${BUILDBUDDY_API_KEY_FILE:-}
if [ -z "$file" ] || [ ! -s "$file" ]; then
  echo "buildbuddy-credentials.sh: BUILDBUDDY_API_KEY_FILE names no file holding a BuildBuddy API key (got '${file}')" >&2
  exit 1
fi
key=$(tr -d '[:space:]' < "$file")
# The key goes into JSON as it is, so a character that JSON would need escaped is refused.
case $key in
  "" | *[!A-Za-z0-9_-]*)
    echo "buildbuddy-credentials.sh: the file $file holds no BuildBuddy API key (letters, digits, '_' and '-' alone)" >&2
    exit 1
    ;;
esac
printf '{"headers":{"x-buildbuddy-api-key":["%s"]}}\n' "$key"
