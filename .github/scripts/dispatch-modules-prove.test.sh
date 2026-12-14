#!/usr/bin/env bash
set -euo pipefail

script=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/dispatch-modules-prove.sh
# shellcheck source=.github/scripts/test-lib.sh
source "$(dirname "$script")/test-lib.sh"
work=$(mktemp -d "${TEST_TMPDIR:-${RUNNER_TEMP:-${TMPDIR:?set TMPDIR}}}/dispatch-modules-prove.XXXXXX")
trap 'rm -rf "$work"' EXIT
git -C "$work" init -q
git -C "$work" config user.name fixture
git -C "$work" config user.email fixture@example.invalid
mkdir -p "$work/packages/envoy/cmd/dispatch-modules" "$work/.dispatch/architecture" "$work/packages/envoy"
printf 'original\n' > "$work/packages/envoy/cmd/dispatch-modules/main.go"
printf 'original\n' > "$work/.dispatch/architecture/dispatch-api.md"
printf 'original\n' > "$work/packages/envoy/.golangci-boundaries.yml"
printf 'original\n' > "$work/unrelated"
git -C "$work" add .
git -C "$work" commit -qm base
base=$(git -C "$work" rev-parse HEAD)
choose() { (cd "$work" && bash "$script" "$@"); }

check 'no changes skip proof' "$(is "$(choose "$base")" skip)"
printf 'changed\n' > "$work/unrelated"
git -C "$work" add . && git -C "$work" commit -qm unrelated
check 'unrelated commit skips proof' "$(is "$(choose "$base")" skip)"
for file in packages/envoy/internal/dispatch/architecture/notes/parser.go packages/envoy/programfile/write.go; do
  before=$(git -C "$work" rev-parse HEAD)
  mkdir -p "$work/$(dirname "$file")"
  printf 'new dependency\n' > "$work/$file"
  git -C "$work" add . && git -C "$work" commit -qm "add $file"
  check "$file change runs proof" "$(is "$(choose "$before")" prove)"
done
for file in packages/envoy/cmd/dispatch-modules/main.go .dispatch/architecture/dispatch-api.md packages/envoy/.golangci-boundaries.yml; do
  before=$(git -C "$work" rev-parse HEAD)
  printf 'changed\n' > "$work/$file"
  git -C "$work" add . && git -C "$work" commit -qm "change $file"
  check "$file change runs proof" "$(is "$(choose "$before")" prove)"
done
check 'missing base runs proof' "$(is "$(choose '')" prove)"
check 'unreadable base runs proof' "$(is "$(choose 0000000000000000000000000000000000000000)" prove)"
summary 'Dispatch proof selection'
