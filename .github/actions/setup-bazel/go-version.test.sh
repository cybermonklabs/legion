#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/go-version.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

mkdir -p "$work/workspace" "$work/root-module" "$work/empty"
printf 'go 1.27.3\n\ntoolchain go1.27.4\n' > "$work/workspace/go.work"
printf 'module example.invalid/old\n\ngo 1.26.5\n' > "$work/workspace/go.mod"
printf 'module example.invalid/new\n\ngo 1.28.1\n\ntoolchain go1.28.2\n' > "$work/root-module/go.mod"

export GITHUB_WORKSPACE="$work/workspace"
cd "$work/root-module"
check "default reads the target workspace rather than the current root module" "$(is "$(bash "$script")" 1.27.4)"
check "explicit head metadata overrides the target workspace" "$(is "$(bash "$script" "$PWD/go.mod")" 1.28.2)"

export GITHUB_WORKSPACE="$work/root-module"
check "root module uses toolchain before go" "$(is "$(bash "$script")" 1.28.2)"
check "explicit workspace metadata needs no GITHUB_WORKSPACE" "$(is "$(env -u GITHUB_WORKSPACE bash "$script" "$work/workspace/go.work")" 1.27.4)"

printf 'module example.invalid/new\n\ngo 1.28.3\n' > "$work/root-module/go.mod"
check "root module without toolchain uses go" "$(is "$(bash "$script")" 1.28.3)"

export GITHUB_OUTPUT="$work/output"
printf 'earlier=value\n' > "$GITHUB_OUTPUT"
check "--output writes no stdout" "$(is "$(bash "$script" --output)" "")"
check "--output appends the setup-go output" "$(is "$(cat "$GITHUB_OUTPUT")" $'earlier=value\ngo-version=1.28.3')"
check "--output accepts explicit metadata" "$(is "$(bash "$script" --output "$work/workspace/go.work")" "")"
check "explicit --output appends its version" "$(is "$(cat "$GITHUB_OUTPUT")" $'earlier=value\ngo-version=1.28.3\ngo-version=1.27.4')"

printf 'go 1.27.3 // workspace minimum\n\ntoolchain go1.27.4 // selected SDK\n' > "$work/workspace/go.work"
check "workspace toolchain accepts a trailing comment" "$(is "$(bash "$script" "$work/workspace/go.work")" 1.27.4)"
printf 'module example.invalid/new\n\ngo 1.28.3 // module minimum\n\ntoolchain go1.28.4 // selected SDK\n' > "$work/root-module/go.mod"
check "root module toolchain accepts a trailing comment" "$(is "$(bash "$script")" 1.28.4)"
printf 'go 1.27.3 // workspace SDK\n\ntoolchain default // use the go directive\n' > "$work/workspace/go.work"
check "workspace toolchain default uses go" "$(is "$(bash "$script" "$work/workspace/go.work")" 1.27.3)"
printf 'module example.invalid/new\n\ngo 1.28.3 // module SDK\n\ntoolchain default // use the go directive\n' > "$work/root-module/go.mod"
check "root module toolchain default uses go" "$(is "$(bash "$script")" 1.28.3)"
printf 'module example.invalid/new\n\ngo 1.28.5 // module SDK\n' > "$work/root-module/go.mod"
check "go directive without toolchain accepts a trailing comment" "$(is "$(bash "$script")" 1.28.5)"

refuses() {
  local description=$1 status=0 output
  shift
  output=$(bash "$script" "$@" 2> "$work/stderr") || status=$?
  check "$description fails" "$(is "$status" 1)"
  check "$description prints no version" "$(is "$output" "")"
  check "$description reports a metadata error" "$(contains "$(cat "$work/stderr")" '::error::go-version:')"
}

refuses "missing explicit metadata despite a valid default" "$work/missing.mod"
refuses "an empty explicit path" ""
printf 'module example.invalid/invalid\n' > "$work/invalid.mod"
refuses "explicit metadata with no version despite a valid default" "$work/invalid.mod"
printf 'go 1.28\n' > "$work/invalid.mod"
refuses "a go version without a patch" "$work/invalid.mod"
printf 'go 1.28.3\ntoolchain go1.28\n' > "$work/invalid.mod"
refuses "a toolchain version without a patch despite a valid go version" "$work/invalid.mod"
printf 'go 1.28.3\ntoolchain go1.28 // selected SDK\n' > "$work/invalid.mod"
refuses "a commented toolchain version without a patch" "$work/invalid.mod"
printf 'go 1.28 // module SDK\ntoolchain default\n' > "$work/invalid.mod"
refuses "toolchain default with a patchless go version" "$work/invalid.mod"
printf 'toolchain default\n' > "$work/invalid.mod"
refuses "toolchain default without a go version" "$work/invalid.mod"
printf 'go 1.28.3\ntoolchain invalid\n' > "$work/invalid.mod"
refuses "a malformed toolchain despite a valid go version" "$work/invalid.mod"
printf 'go 1.28.3 extra\n' > "$work/invalid.mod"
refuses "a malformed go directive" "$work/invalid.mod"
printf 'go 1.28.3\ntoolchain go1.28.4 extra\n' > "$work/invalid.mod"
refuses "a malformed toolchain directive despite a valid go version" "$work/invalid.mod"
printf 'go 1.28\033[31m\n' > "$work/invalid.mod"
refuses "a version with control bytes" "$work/invalid.mod"
check "a rejected version with control bytes is quoted in diagnostics" "$(contains "$(cat "$work/stderr")" "\$'")"
check "a rejected version prints no raw escape byte" "$(is "$(grep -c $'\033' "$work/stderr" || true)" 0)"

printf 'go 1.28\n' > "$work/root-module/go.work"
refuses "invalid workspace metadata despite a valid root module"
export GITHUB_WORKSPACE="$work/empty"
refuses "a checkout with neither metadata file"

summary "go-version.sh metadata compatibility"
