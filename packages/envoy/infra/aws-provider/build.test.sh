#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../../bazel/sh/test-lib.sh"

provider=packages/envoy/infra/aws-provider
infra_mod=packages/envoy/infra/go.mod
sdk_module=github.com/pulumi/pulumi-aws/sdk/v7
version=$(jq -er .version "$script_dir/pins.json")

checkout() {
  mkdir -p "$work/$1/$provider"
  cp "$script_dir"/{build.sh,cloudmap-computed.patch,controls.json,pins.json,schema-tools.json,schema.jq} "$work/$1/$provider/"
}

require() {
  printf 'module example.invalid/fixture\n\ngo 1.26.8\n\nrequire (\n\t%s %s\n)\n' "$2" "$3" > "$work/$1"
}

run_identity() {
  status=0
  output=$(bash "$work/$1/$provider/build.sh" identity 2> "$work/stderr") || status=$?
}

refuses() {
  run_identity "$1"
  check "$2 fails" "$(is "$status" 1)"
  check "$2 prints no identity" "$(is "$output" "")"
  check "$2 names the cause" "$(contains "$(cat "$work/stderr")" "$3")"
}

checkout nested
require "nested/$infra_mod" "$sdk_module" v7.50.0
run_identity nested
nested=$output
check "a go.mod in packages/envoy/infra gives an identity" "$(is "$status" 0)"
check "identity prints the pinned version and a sha256" \
  "$([[ $nested =~ ^"version=$version"$'\n'"identity="[0-9a-f]{64}$ ]] && echo true || echo false)"

checkout folded
require folded/go.mod "$sdk_module" v7.50.0
run_identity folded
check "a go.mod at the root alone gives an identity" "$(is "$status" 0)"
check "moving the same SDK version to the root go.mod keeps the identity" "$(is "$output" "$nested")"

checkout both
require "both/$infra_mod" "$sdk_module" v7.50.0
require both/go.mod "$sdk_module" v7.51.0
run_identity both
check "the go.mod nearest the provider names the SDK version" "$(is "$output" "$nested")"

checkout raised
require raised/go.mod "$sdk_module" v7.51.0
run_identity raised
check "another SDK version gives an identity" "$(is "$status" 0)"
check "another SDK version changes the identity" "$([ "$output" != "$nested" ] && echo true || echo false)"

checkout absent
refuses absent "a checkout with no go.mod" "no go.mod"

checkout unrequired
require unrequired/go.mod github.com/pulumi/pulumi/sdk/v3 v3.268.0
refuses unrequired "a go.mod without the Pulumi AWS SDK" "go.mod requires $sdk_module at ''"

summary "build.sh identity"
