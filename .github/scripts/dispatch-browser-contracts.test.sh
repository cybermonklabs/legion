#!/usr/bin/env bash
# dispatch-browser-contracts.sh puts a Playwright target's declared contracts bundle and generated
# API documents where the checkout resolves them, and only then runs the target's command.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source "$here/test-lib.sh"
work=$(mktemp -d)
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT

# A checkout with a stale bundle and stale, read-only generated documents, and runfiles laid out
# as Bazel lays them: links into the output tree, which holds read-only files. The bundle's
# runfile is a link to its tree artifact's directory, and each generated document's a link to
# its file.
root=$work/root
mkdir -p "$root/.github/scripts" "$root/packages/contracts/dist" "$root/packages/contracts/schemas" "$root/packages/dispatch"
cp "$here/dispatch-browser-contracts.sh" "$root/.github/scripts/"
printf 'stale\n' >"$root/packages/contracts/dist/index.js"
printf 'stale\n' >"$root/packages/contracts/dist/removed-entry.js"
printf 'stale\n' >"$root/packages/contracts/schemas/dispatch-openapi.json"
chmod 444 "$root/packages/contracts/schemas/dispatch-openapi.json"
outputs=$work/bazel-out
mkdir -p "$outputs/dispatch_dist/sub" "$outputs/api_generated/packages/contracts/schemas" "$outputs/api_generated/packages/contracts/src"
printf 'built\n' >"$outputs/dispatch_dist/index.js"
printf 'built sub\n' >"$outputs/dispatch_dist/sub/entry.js"
printf '{"openapi":"3.1.0"}\n' >"$outputs/api_generated/packages/contracts/schemas/dispatch-openapi.json"
printf 'export {};\n' >"$outputs/api_generated/packages/contracts/src/dispatch-api.generated.ts"
chmod -R a-w "$outputs"
runfiles=$work/runfiles
dist=_main/packages/contracts/dispatch_dist
generated=_main/packages/contracts/api_generated
mkdir -p "$runfiles/_main/packages/contracts" "$runfiles/$generated/packages/contracts/schemas" "$runfiles/$generated/packages/contracts/src"
ln -s "$outputs/dispatch_dist" "$runfiles/$dist"
for file in packages/contracts/schemas/dispatch-openapi.json packages/contracts/src/dispatch-api.generated.ts; do
  ln -s "$outputs/api_generated/$file" "$runfiles/$generated/$file"
done

# run <arguments>...: the script from the checkout's packages/dispatch, as the targets run it; its
# exit status in $status, its stdout and stderr in $output.
run() {
  status=0
  output=$(cd "$root/packages/dispatch" && TEST_SRCDIR=$runfiles bash ../../.github/scripts/dispatch-browser-contracts.sh "$@" 2>&1) || status=$?
}

echo "case: both runfiles, then the command"
run --dist "$dist" --generated "$generated" -- sh -c 'printf "%s|%s|%s" "$PWD" "$(cat ../contracts/dist/index.js)" "$1"' sh argument
check "exits with the command's status" "$(is "$status" 0)"
check "runs the command in the caller's directory, with its arguments, after the bundle is in place" \
  "$(is "$output" "$root/packages/dispatch|built|argument")"
check "the bundle holds the declared files" "$(is "$(cat "$root/packages/contracts/dist/sub/entry.js")" 'built sub')"
check "  and no file the stale bundle held" "$(is "$(test -e "$root/packages/contracts/dist/removed-entry.js" && echo present || echo absent)" absent)"
check "the generated documents replace a read-only stale one" \
  "$(is "$(cat "$root/packages/contracts/schemas/dispatch-openapi.json")" '{"openapi":"3.1.0"}')"
check "  each at its path from the root" "$(is "$(cat "$root/packages/contracts/src/dispatch-api.generated.ts")" 'export {};')"
check "the copies are writable, so a build of the checkout can replace them" \
  "$(is "$(find "$root/packages/contracts/dist" "$root/packages/contracts/schemas" "$root/packages/contracts/src" ! -perm -u+w | wc -l)" 0)"
check "the bundle is a directory of the checkout, not a link into Bazel's output tree" \
  "$(is "$(test -d "$root/packages/contracts/dist" && ! test -L "$root/packages/contracts/dist" && echo directory)" directory)"
check "  and the generated documents are files, not links" \
  "$(is "$(find "$root/packages/contracts/dist" "$root/packages/contracts/schemas" "$root/packages/contracts/src" -type l | wc -l)" 0)"

echo "case: the command's failure is the script's"
run --dist "$dist" --generated "$generated" -- sh -c 'exit 7'
check "exits 7" "$(is "$status" 7)"

echo "case: a runfile that is missing, or a bundle with no entry, refuses before the command runs"
run --dist _main/packages/contracts/absent --generated "$generated" -- sh -c 'echo ran'
check "a missing runfile: exits 2" "$(is "$status" 2)"
check "  naming it" "$(contains "$output" 'no runfile directory _main/packages/contracts/absent under')"
check "  without running the command" "$(is "$(grep -c '^ran$' <<<"$output" || true)" 0)"
chmod u+w "$outputs/dispatch_dist"
mv "$outputs/dispatch_dist/index.js" "$outputs/dispatch_dist/elsewhere.js"
run --dist "$dist" --generated "$generated" -- sh -c 'echo ran'
check "a bundle with no index.js: exits 1" "$(is "$status" 1)"
check "  naming the entry" "$(contains "$output" 'holds no index.js')"
check "  without running the command" "$(is "$(grep -c '^ran$' <<<"$output" || true)" 0)"

echo "case: usage"
run --dist "$dist" -- true
check "no --generated is a usage error" "$(is "$status" 2)"
run --dist "$dist" --generated "$generated" --
check "no command is a usage error" "$(is "$status" 2)"
status=0
output=$(cd "$root/packages/dispatch" && env -u TEST_SRCDIR -u RUNFILES_DIR bash ../../.github/scripts/dispatch-browser-contracts.sh --dist "$dist" --generated "$generated" -- true 2>&1) || status=$?
check "no runfiles directory: exits 2" "$(is "$status" 2)"
summary "a Playwright target reads the contracts bundle and generated documents its key holds"
