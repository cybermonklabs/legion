#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

usage='usage: with-legion-base.sh <NAME> <command> [<argument>...]'
name=${1:?$usage}
shift
[ "$#" -gt 0 ] || { echo "$usage" >&2; exit 2; }
[[ $name =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || { echo "with-legion-base.sh: '$name' is no variable name; $usage" >&2; exit 2; }

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$script_dir/../.."

base=${LEGION_BASE_SHA:-}
if [ -n "${CI_COMPARISON_KIND+set}" ]; then
  if [ "$CI_COMPARISON_KIND" != none ] || [ -n "$base" ]; then
    echo "::error::CI_COMPARISON_KIND is '$CI_COMPARISON_KIND' and LEGION_BASE_SHA is '$base': a run with no base carries CI_COMPARISON_KIND=none and no LEGION_BASE_SHA, and a run with a base carries no CI_COMPARISON_KIND" >&2
    exit 2
  fi
  echo "with-legion-base.sh: no base (CI_COMPARISON_KIND=none), so $name is not set" >&2
  exec "$@"
fi
if [ -z "$base" ]; then
  echo "::error::LEGION_BASE_SHA is not set, so this check has no base to compare the change with: the targets job writes the base to base.txt and the leg passes it to the tests that declare env_inherit = [\"LEGION_BASE_SHA\"]; outside CI, run bazel test with --test_env=LEGION_BASE_SHA=<commit>" >&2
  exit 2
fi

if ! GIT_NO_LAZY_FETCH=1 git cat-file -e "$base^{commit}" 2>/dev/null; then
  echo "::error::LEGION_BASE_SHA ($base) names no commit this checkout holds: the job's step that runs .github/scripts/fetch-main-history.sh fetches HEAD's and main's whole history, and the base is a commit of it" >&2
  exit 2
fi

resolved=$(git rev-parse --verify --end-of-options "$base^{commit}")
export "$name=$resolved"
exec "$@"
