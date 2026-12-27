#!/usr/bin/env bash
set -euo pipefail

refuse() {
  echo "cross-build-run: $1" >&2
  echo 'usage: cross-build-run.sh (--grep <title-regex> | --grep-invert <title-regex> | both) [--list|--list-all [--reporter=json]]' >&2
  exit 2
}

grep_pattern='' invert_pattern='' list='' reporter=''
while (($#)); do
  case $1 in
    --grep|--grep-invert)
      (($# >= 2)) && [[ -n $2 && $2 != -* ]] || refuse "$1 needs a nonempty title regex"
      if [[ $1 == --grep ]]; then
        [[ -z $grep_pattern ]] || refuse '--grep is given twice'
        grep_pattern=$2
      else
        [[ -z $invert_pattern ]] || refuse '--grep-invert is given twice'
        invert_pattern=$2
      fi
      shift 2
      ;;
    --list|--list-all)
      [[ -z $list ]] || refuse 'give one of --list and --list-all, once'
      list=$1
      shift
      ;;
    --reporter=json)
      [[ -z $reporter ]] || refuse '--reporter=json is given twice'
      reporter=$1
      shift
      ;;
    *)
      refuse "unsupported argument: $1"
      ;;
  esac
done
[[ -n $grep_pattern || -n $invert_pattern ]] || refuse 'no selection: give --grep, --grep-invert or both'
[[ -z $reporter || -n $list ]] || refuse '--reporter=json needs --list or --list-all'
if [[ -n $reporter ]]; then
  export PLAYWRIGHT_JSON_OUTPUT_FILE="${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}/playwright-list.json"
fi

: "${TEST_SRCDIR:?}" "${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?the target must declare the earlier Dispatch release}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
dir="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE"
commit=$(<"$dir/COMMIT")
if [[ "$commit" != "${DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE:?the target must name its earlier commit}" ]]; then
  echo "cross-build-run: Dispatch B is $commit, expected $DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE" >&2
  exit 1
fi
export DISPATCH_PREVIOUS_BUILD="$dir"
export DISPATCH_E2E_PG_BIN="$PGBIN"
export DISPATCH_E2E_BINARY_B="$dir/envoy-dispatch"
export DISPATCH_E2E_WEB_DIST_B="$dir/web"
args=(--project=chromium --output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results")
if [[ $list == --list-all ]]; then
  args+=(--list)
else
  [[ -z $grep_pattern ]] || args+=(--grep "$grep_pattern")
  [[ -z $invert_pattern ]] || args+=(--grep-invert "$invert_pattern")
  [[ -z $list ]] || args+=(--list)
fi
[[ -z $reporter ]] || args+=("$reporter")
exec bun run e2e:multiprocess:run -- "${args[@]}" e2e/cross-build.multiprocess.e2e.ts
