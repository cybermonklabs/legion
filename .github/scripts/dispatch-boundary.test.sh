#!/usr/bin/env bash
# Tests for `dispatch-boundary.sh`'s crossing lint loop: one golangci-lint run for each tag set that
# go_build_tags.py prints, for each Go module and platform, and a failure that names the module and
# the platform where go_build_tags.py exits 0 but prints no set, in place of a run with no tag.
#
# Each case runs a copy of the script in a fixture tree, with stand-ins on PATH: go (the version
# reads, the build of golangci-lint, which writes a golangci-lint that logs each run, and go run of
# dispatch-modules, which prints one pattern) and python3 (go_build_tags.py, which prints two sets,
# or none for the module and platform the case names); the mode script is a stand-in that prints
# check.
#
# Run from anywhere: .github/scripts/dispatch-boundary.test.sh
# CI runs it as //.github/scripts:dispatch_boundary_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

stubs="$work/stubs"
mkdir -p "$stubs"
cat > "$stubs/go" <<'EOF'
#!/usr/bin/env bash
if [ "$1" = -C ]; then shift 2; fi
case "$1" in
  env) echo go1.27.3 ;;
  list) echo v2.5.0 ;;
  build)
    while [ "$1" != -o ]; do shift; done
    printf '%s\n' '#!/usr/bin/env bash' 'echo "$(basename "$PWD") ${GOOS:-host} $*" >> "$LINT_LOG"' > "$2"
    chmod +x "$2"
    ;;
  run) if [ "$3" = patterns ]; then echo ./internal/dispatch/...; fi ;;
  *) echo "go stand-in: no answer for $*" >&2; exit 2 ;;
esac
EOF
cat > "$stubs/python3" <<'EOF'
#!/usr/bin/env bash
# python3 go_build_tags.py . <goos> <goarch>, from the module's directory.
if [ "$(basename "$PWD")" = "${EMPTY_MODULE:-}" ] && [ "$3" = "${EMPTY_GOOS:-}" ]; then exit 0; fi
printf '%s\n' -tags= -tags=odatrace
EOF
chmod +x "$stubs/go" "$stubs/python3"

# fixture <dir>: a tree with the script, the stand-in mode script, golangci-lint's pin and pinned
# module, and the two Go modules' directories.
fixture() {
  local dir=$1
  mkdir -p "$dir/.github/scripts" "$dir/packages/envoy/infra" "$dir/tools/quality/internal/tools" "$dir/tools/pinned/golangci-lint"
  cp "$script_dir/dispatch-boundary.sh" "$dir/.github/scripts/"
  printf '%s\n' '#!/usr/bin/env bash' 'echo check' > "$dir/.github/scripts/dispatch-modules-mode.sh"
  chmod +x "$dir/.github/scripts/dispatch-modules-mode.sh"
  printf '%s\n' 'package tools' '' 'const GolangciVersion = "v2.5.0"' > "$dir/tools/quality/internal/tools/golangci.go"
}

# boundary <case dir> [<module> <goos>]: runs the script in a fixture under <case dir>, with
# go_build_tags.py printing no set for <module> on <goos>; sets out (stdout and stderr), status and
# runs (the crossing lint's runs, one line each: the module's directory, GOOS and the arguments).
boundary() {
  local dir=$1
  fixture "$dir/tree"
  set +e
  out=$(PATH="$stubs:$PATH" LINT_LOG="$dir/lint.log" EMPTY_MODULE=${2:-} EMPTY_GOOS=${3:-} bash "$dir/tree/.github/scripts/dispatch-boundary.sh" 2>&1)
  status=$?
  set -e
  runs=$(grep -F golangci-crossing "$dir/lint.log" || true)
}

echo "case: every module and platform has its sets: one crossing lint run for each"
boundary "$work/all"
check "it exits 0" "$(is "$status" 0)"
check "it runs the crossing lint eight times: two modules, two platforms, two sets" "$(is "$(grep -c . <<< "$runs")" 8)"
check "it runs infra's on darwin with no tag and with odatrace" \
  "$(is "$(grep -c '^infra darwin run -c ../.golangci-crossing.yml' <<< "$runs")" 2)"

echo "case: go_build_tags.py prints no set for infra on darwin, and exits 0"
boundary "$work/empty" infra darwin
check "it exits 1" "$(is "$status" 1)"
check "it names the module and the platform" \
  "$(contains "$out" '^::error::go_build_tags.py printed no tag set for packages/envoy/infra on darwin/arm64$')"
check "it runs no crossing lint of infra on darwin, with no tag or any other" "$(is "$(grep -c '^infra darwin' <<< "$runs")" 0)"
check "it still runs the other six" "$(is "$(grep -c . <<< "$runs")" 6)"

summary "the crossing lint's runs for each tag set, and the failure where go_build_tags.py prints none"
