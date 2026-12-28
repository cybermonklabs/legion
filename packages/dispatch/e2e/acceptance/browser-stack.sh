#!/usr/bin/env bash
set -uo pipefail

env_file=${1:?name the file that receives the browser and PostgreSQL variables}
case $env_file in
  /*) ;;
  *) env_file=$PWD/$env_file ;;
esac
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../../.." && pwd)

fail() {
  echo "e2e/acceptance/browser-stack.sh: $*" >&2
  exit 1
}

# The directory of the file the Bazel tool points its variable at (bazel/tools/defs.bzl: PGBIN is
# the directory of bin/postgres, PLAYWRIGHT_BROWSERS_PATH the directory of fonts.conf), as an
# absolute path: cquery writes a path under the execution root, and --symlink_prefix=/ leaves no
# convenience symlink in the checkout.
resolve() {
  local label=$1 path prefix
  path=$("$bazel" cquery --output=files "$label") || return 1
  path=${path%%$'\n'*}
  [[ -n $path ]] || return 1
  case $path in
    /*)
      printf '%s\n' "${path%/*}"
      return 0
      ;;
  esac
  for prefix in "$execroot" "$output_base" "$root"; do
    if [[ -e $prefix/$path ]]; then
      printf '%s\n' "${prefix}/${path%/*}"
      return 0
    fi
  done
  return 1
}

browsers=${PLAYWRIGHT_BROWSERS_PATH:-}
if [[ -z $browsers ]]; then
  for candidate in "${HOME:-}/.cache/ms-playwright" /ms-playwright; do
    if compgen -G "$candidate/chromium-*" >/dev/null; then
      browsers=$candidate
      break
    fi
  done
fi
pg=${DISPATCH_E2E_PG_BIN:-}
if [[ -z $pg && -x /usr/lib/postgresql/18/bin/initdb ]]; then
  pg=/usr/lib/postgresql/18/bin
fi

targets=()
if [[ -z $pg ]]; then
  targets+=(//bazel/postgres:postgres)
fi
if [[ -z $browsers ]]; then
  targets+=(@playwright_chromium_linux_amd64//:browsers)
fi

if ((${#targets[@]})); then
  bazel=$(command -v bazel) || bazel=''
  if [[ -z $bazel ]]; then
    bazel=${TMPDIR:-/tmp}/legion-bazel/bazel
    if [[ ! -x $bazel ]]; then
      # shellcheck source-path=SCRIPTDIR source=../../../../.github/scripts/ci-tools.sh
      if ! { mkdir -p "${bazel%/*}" &&
        . "$root/.github/scripts/ci-tools.sh" &&
        ci_tools_fetch bazel "$bazel" &&
        chmod +x "$bazel"; }; then
        fail "this run has no bazel, and the one .github/ci-tools.yaml pins did not reach $bazel"
      fi
    fi
  fi
  cd "$root" || fail "this run cannot read $root"
  "$bazel" build "${targets[@]}" || fail "bazel built none of ${targets[*]}"
  execroot=$("$bazel" info execution_root) || fail "bazel named no execution root"
  output_base=$("$bazel" info output_base) || fail "bazel named no output base"
  if [[ -z $pg ]]; then
    pg=$(resolve //bazel/postgres:bin_postgres) ||
      fail "bazel named no file for //bazel/postgres:bin_postgres under $execroot, $output_base or $root"
  fi
  if [[ -z $browsers ]]; then
    browsers=$(resolve @playwright_chromium_linux_amd64//:fonts.conf) ||
      fail "bazel named no file for @playwright_chromium_linux_amd64//:fonts.conf under $execroot, $output_base or $root"
  fi
  # The press runs a browser, two Dispatch processes and a PostgreSQL server inside the Job's
  # memory limit, and an idle Bazel server holds a JVM of its own until it is stopped.
  "$bazel" shutdown >/dev/null 2>&1
fi

for program in initdb pg_ctl postgres; do
  [[ -x $pg/$program ]] || fail "$pg holds no $program"
done
compgen -G "$browsers/chromium-*" >/dev/null || fail "$browsers holds no chromium-<revision> directory"

{
  printf 'export DISPATCH_E2E_PG_BIN=%q\n' "$pg"
  printf 'export PLAYWRIGHT_BROWSERS_PATH=%q\n' "$browsers"
  printf 'export PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS=1\n'
} >"$env_file" || fail "this run cannot write $env_file"
echo "browser-stack: DISPATCH_E2E_PG_BIN=$pg PLAYWRIGHT_BROWSERS_PATH=$browsers"
