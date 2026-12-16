#!/usr/bin/env bash
# runner-tool-shims.sh DIR [EXTERNAL]: the guard that keeps a named runner tool out of the result of
# a test whose key does not hold it. A named tool (tools/bazelci/runtimeinputs/named_runner_tools.txt:
# node with npm, gh, yq, pulumi with its language hosts, helm, docker) moves in most runner image
# updates, so its bytes are not in LEGION_RUNNER_TOOLS, which every test holds: each has an
# identity of its own, LEGION_RUNNER_TOOL_<NAME>, which setup-bazel exports and only the targets
# that run the tool inherit (env_inherit). This script writes, in DIR, one shim for each program
# of each named tool found on PATH, and prints the one runtime.bazelrc line that puts DIR first on
# the PATH each test of the leg runs with:
#
#   test:ci --test_env=PATH=DIR:<this PATH>
#
# The shim runs the real program, found on this PATH when the script runs, where the test inherits
# the tool's variable, or where the test is external (its label, the TEST_TARGET Bazel gives it,
# is a line of the file EXTERNAL), whose result is never reused. Otherwise it fails with exit 127,
# naming the test, the program and the variable to inherit: a test whose result may be reused
# cannot run a named tool its key does not hold. A program of no named tool is no shim, and a
# named program that is not on PATH is none either: the test finds no such program, as the null in
# its identity says. A test that runs a program by its absolute path, or with a PATH of its own,
# passes the shim by, and names the variable all the same.
#
# ci-leg.sh's service step runs it (EXTERNAL: the part's external tests) and adds the line to the
# frozen runtime.bazelrc. Exit codes: 0 done, 1 a failure, 2 a usage error.
set -euo pipefail

if [ "$#" -lt 1 ] || [ "$#" -gt 2 ] || [ -z "$1" ]; then
  echo "usage: runner-tool-shims.sh DIR [EXTERNAL]" >&2
  exit 2
fi
dir=$1 external=${2:-/dev/null}
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
list=$script_dir/../../tools/bazelci/runtimeinputs/named_runner_tools.txt
[ -f "$list" ] || { echo "runner-tool-shims.sh: no list of named runner tools at $list" >&2; exit 1; }
case ":$PATH:" in
  *":$dir:"*) echo "runner-tool-shims.sh: $dir is on PATH already, so a shim would find itself" >&2; exit 1 ;;
esac
mkdir -p "$dir"

while read -r tool programs; do
  [ -n "$tool" ] || continue
  variable=LEGION_RUNNER_TOOL_${tool^^}
  for program in $programs; do
    real=$(type -P "$program" || true)
    [ -n "$real" ] || continue
    # shellcheck disable=SC2016 # the shim expands TEST_TARGET and the variable when it runs
    {
      printf '#!/usr/bin/env bash\n'
      printf '# The runner'\''s %s, for a test that inherits %s or is external\n' "$program" "$variable"
      printf '# (.github/scripts/runner-tool-shims.sh).\n'
      printf 'if [ -n "${%s:-}" ] || { [ -n "${TEST_TARGET:-}" ] && grep -qxF -- "$TEST_TARGET" %q 2> /dev/null; }; then\n' "$variable" "$external"
      printf '  exec %q "$@"\n' "$real"
      printf 'fi\n'
      printf 'echo "runner-tool-shims: ${TEST_TARGET:-a test} runs the runner'\''s %s, whose bytes its key does not hold: add %s to its env_inherit (tools/bazelci/runtimeinputs/named_runner_tools.txt)" >&2\n' "$program" "$variable"
      printf 'exit 127\n'
    } > "$dir/$program"
    chmod 0755 "$dir/$program"
  done
done < "$list"

printf 'test:ci --test_env=PATH=%s:%s\n' "$dir" "$PATH"
