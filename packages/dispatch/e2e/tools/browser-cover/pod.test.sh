#!/usr/bin/env bash
# shellcheck disable=SC2329 # go, curl and fail_setup are invoked by select_go_version or its child shell
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
repo_root=$(cd -- "$here/../../../../.." && pwd -P)

# shellcheck source=bazel/sh/test-lib.sh
source "$repo_root/bazel/sh/test-lib.sh"
# shellcheck source=bazel/sh/load-function.sh
source "$repo_root/bazel/sh/load-function.sh"

work=$(mktemp -d "${TMPDIR:-/tmp}/browser-cover-pod-test.XXXXXX")
work=$(cd -- "$work" && pwd -P)
trap 'rm -rf -- "$work"' EXIT

load_function "$here/pod.sh" select_go_version

go() {
  printf 'unexpected Go execution\n' >&2
  exit 97
}
curl() {
  printf 'unexpected download\n' >&2
  exit 98
}
fail_setup() {
  printf 'BS-SETUP-FAILED %s\n' "$*" >&2
  exit 2
}
export -f go curl

caller="$work/caller"
mkdir -p "$caller"
printf 'go 1.99.1\n' >"$caller/go.work"

run_bootstrap() {
  local selected=$1
  status=0
  out=$(
    exec 2>"$work/stderr"
    cd "$caller"
    export GITHUB_WORKSPACE="$caller"
    export tree="$selected"
    gover=''
    select_go_version
    printf '%s\n' "${gover:-accepted-invalid-version}"
  ) || status=$?
  err=$(cat "$work/stderr")
}

echo "case: old-layout and root-layout trees read selected default and commented metadata without Go"
for layout in old root; do
  selected="$work/selected-$layout"
  mkdir -p "$selected/.github/actions/setup-bazel"
  cp "$repo_root/.github/actions/setup-bazel/go-version.sh" "$selected/.github/actions/setup-bazel/go-version.sh"
  if [ "$layout" = old ]; then
    printf 'go 1.24.7 // selected SDK\n\ntoolchain default // use the go line\n' >"$selected/go.work"
  else
    printf 'module example.test/selected\n\ngo 1.24.7 // selected SDK\n\ntoolchain default // use the go line\n' >"$selected/go.mod"
  fi
  run_bootstrap "$selected"
  check "$layout layout: select_go_version exits 0" "$(is "$status" 0)"
  check "$layout layout: select_go_version sets gover=1.24.7" "$(is "$out" "1.24.7")"
  check "$layout layout: select_go_version prints no unexpected error" "$(is "$(contains "$err" "unexpected")" false)"
done

echo "case: selected tree without go-version.sh falls back to awk"
selected="$work/selected-absent"
mkdir -p "$selected"
printf 'go 1.24.6\n\ntoolchain default\n' >"$selected/go.work"
run_bootstrap "$selected"
check "absent go-version.sh: select_go_version exits 0" "$(is "$status" 0)"
check "absent go-version.sh: fallback awk sets gover=1.24.6" "$(is "$out" "1.24.6")"
check "absent go-version.sh: prints no unexpected error" "$(is "$(contains "$err" "unexpected")" false)"

echo "case: a version the awk fallback rejects is shell-quoted in the refusal"
selected="$work/selected-absent-control"
mkdir -p "$selected"
printf 'go 1.24.6\033[2J\n' >"$selected/go.work"
run_bootstrap "$selected"
check "rejected fallback version: select_go_version exits 2" "$(is "$status" 2)"
check "rejected fallback version: stderr contains BS-SETUP-FAILED" "$(contains "$err" "BS-SETUP-FAILED")"
check "rejected fallback version: refusal quotes the version with ANSI-C syntax" "$(contains "$err" "\\\$'1\\.24\\.6")"
check "rejected fallback version: refusal emits no raw ESC byte" "$(is "$(contains "$err" $'\033')" false)"
check "rejected fallback version: stdout is empty" "$(is "$out" "")"

echo "case: historical go-version.sh reading only GITHUB_WORKSPACE/go.work uses selected tree"
selected="$work/selected-workspace-only"
mkdir -p "$selected/.github/actions/setup-bazel"
printf 'go 1.24.6\n\ntoolchain default\n' >"$selected/go.work"
cat >"$selected/.github/actions/setup-bazel/go-version.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
awk '$1 == "go" { print $2; exit }' "${GITHUB_WORKSPACE:?}/go.work"
EOF
run_bootstrap "$selected"
check "historical workspace-only go-version.sh: select_go_version exits 0" "$(is "$status" 0)"
check "historical workspace-only go-version.sh: sets gover=1.24.6 instead of caller 1.99.1" "$(is "$out" "1.24.6")"
check "historical workspace-only go-version.sh: prints no unexpected error" "$(is "$(contains "$err" "unexpected")" false)"

echo "case: invalid Go metadata fails before Go or download"
selected="$work/selected-invalid"
mkdir -p "$selected/.github/actions/setup-bazel"
printf 'module example.test/invalid\n\ngo invalid\n' >"$selected/go.mod"
cp "$repo_root/.github/actions/setup-bazel/go-version.sh" "$selected/.github/actions/setup-bazel/go-version.sh"
run_bootstrap "$selected"
check "invalid metadata: select_go_version exits 2" "$(is "$status" 2)"
check "invalid metadata: stderr contains BS-SETUP-FAILED" "$(contains "$err" "BS-SETUP-FAILED")"
check "invalid metadata: stdout is empty" "$(is "$out" "")"
check "invalid metadata: stderr contains no unexpected tool execution" "$(is "$(contains "$err" "unexpected")" false)"

summary "browser-cover pod.sh Go version selection"
