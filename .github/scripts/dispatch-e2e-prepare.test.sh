#!/usr/bin/env bash
# Exercises browser-leg preparation without building artifacts or starting external services. The
# script reads the leg's manifest facts (playwright, dispatch_host), never its
# labels: each case gives the facts beside labels that would say the opposite under the old name
# switch, so a preparation that followed a name would fail it.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source "$script_dir/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
root=$work/root
mkdir -p "$root/.github/scripts" "$root/packages/contracts" "$root/packages/dispatch" "$root/docs/site" "$work/bin" "$root/node_modules"
cp "$script_dir/dispatch-e2e-prepare.sh" "$root/.github/scripts/"
v1_doc=packages/contracts/generated/dispatch-api-v1/openapi.json
v2_doc=packages/contracts/generated/dispatch-api-v2/openapi.json
api_generated="$work/bazel bin/packages/contracts/api_generated"
mkdir -p "$api_generated/${v1_doc%/*}" "$api_generated/${v2_doc%/*}"
printf '%s\n' '{"version":1}' > "$api_generated/$v1_doc"
printf '%s\n' '{"version":2}' > "$api_generated/$v2_doc"

# Each stand-in logs its name, its arguments and the directory it runs in.
for name in bazel bun bunx docker go install weed; do
  cat > "$work/bin/$name" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
name=${0##*/}
printf '%s %s (in %s)\n' "$name" "$*" "${PWD##*/}" >> "$CALLS"
case "$name" in
  bazel)
    [[ $# == 3 ]]
    case "$*" in
      'build --config=ci //packages/contracts:api_generated') ;;
      'info --config=ci bazel-bin') printf '%s\n' "$RUNNER_TEMP/bazel bin" ;;
      *) exit 1 ;;
    esac
    ;;
  install) command -p install "$@" ;;
  bun)
    if [[ $* == 'run build:dispatch' ]]; then
      [[ ${DISPATCH_OPENAPI_PREBUILT:-} == 1 ]]
    fi
    ;;
esac
STUB
  chmod +x "$work/bin/$name"
done
export PATH="$work/bin:$PATH" CALLS="$work/calls" RUNNER_TEMP="$work" GITHUB_ENV="$work/env"
manifest=$work/selection.json
pg_pull='docker pull ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442'
contracts_calls="bazel build --config=ci //packages/contracts:api_generated (in root)
bazel info --config=ci bazel-bin (in root)
install -D -m 0644 $api_generated/$v1_doc $v1_doc (in root)
install -D -m 0644 $api_generated/$v2_doc $v2_doc (in root)
bun run build:dispatch (in contracts)"

contracts_steps() { grep -E '^(bazel|bun|install) ' <<<"$calls" || true; }

# prepare <labels JSON> <playwright> <dispatch_host>: runs the script over a
# manifest whose test-x86_64 leg 3 holds those labels and facts; the calls in $calls, the exit
# status in $status, the output in $output.
prepare() {
  jq -n --argjson labels "$1" --argjson playwright "$2" --argjson host "$3" \
    '{legs: {"test-x86_64": {"3": {labels: $labels, playwright: $playwright, dispatch_host: $host}}}}' > "$manifest"
  : > "$CALLS"
  : > "$GITHUB_ENV"
  status=0
  output=$(bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$manifest" test-x86_64 3 2>&1) || status=$?
  calls=$(cat "$CALLS")
}

echo "case: a host Dispatch target, under a name no list holds"
DISPATCH_OPENAPI_PREBUILT=1 prepare '["//new:renamed_host_test"]' true true
check "exits 0" "$(is "$status" 0)"
check "does not run a second OpenAPI generation step" "$(is "$(grep -c 'gen-api\.ts' <<<"$calls" || true)" 0)"
check "builds and copies both Bazel documents before bundling" "$(is "$(contracts_steps)" "$contracts_calls")"
check "the checkout receives both documents unchanged" \
  "$(cmp -s "$api_generated/$v1_doc" "$root/$v1_doc" && cmp -s "$api_generated/$v2_doc" "$root/$v2_doc" && echo true || echo false)"
check "installs packages/dispatch's Chromium once" "$(is "$(grep -c '^bunx playwright install chromium (in dispatch)$' <<<"$calls")" 1)"
check "pulls the Postgres image by its literal reference" "$(contains "$calls" "^$pg_pull")"
check "exports the Postgres image to later steps" "$(contains "$(cat "$GITHUB_ENV")" '^DISPATCH_E2E_PG_IMAGE=ghcr.io/')"
check "installs no docs Chromium" "$(is "$(grep -c '(in site)$' <<<"$calls" || true)" 0)"
check "does not build the graph-provided dashboard" "$(is "$(grep -c 'build:web' <<<"$calls" || true)" 0)"
check "does not build a host server or start a shared file store" "$(is "$(grep -Ec '^(go|weed) ' <<<"$calls" || true)" 0)"
check "does not export a shared store or connections value" "$(is "$(grep -Ec '^DISPATCH_E2E_(FILE_STORE_ENDPOINT|PG_CONNECTIONS)=' "$GITHUB_ENV" || true)" 0)"

echo "case: a host fact with no e2e data reach still gets the contracts bundle"
prepare '["//new:host_only_test"]' false true
check "exits 0" "$(is "$status" 0)"
check "builds and copies both Bazel documents before bundling" "$(is "$(contracts_steps)" "$contracts_calls")"
check "installs packages/dispatch's Chromium" "$(contains "$calls" '^bunx playwright install chromium (in dispatch)$')"

echo "case: a Dispatch target in the browser container, even under a host target's old name"
prepare '["//packages/dispatch:e2e_multiprocess"]' true false
check "exits 0" "$(is "$status" 0)"
check "builds and copies both Bazel documents before bundling" "$(is "$(contracts_steps)" "$contracts_calls")"
check "installs no host Chromium and pulls no Postgres" "$(is "$(grep -Ec '^(bunx|docker|go|weed) ' <<<"$calls" || true)" 0)"
check "exports no Postgres image" "$(is "$(grep -c '^DISPATCH_E2E_PG_IMAGE=' "$GITHUB_ENV" || true)" 0)"

echo "case: a part whose facts name no preparation, its labels the old switch's"
prepare '["//packages/dispatch:e2e_cross_build_previous", "//docs/site:build", "//packages/dispatch:e2e_full_shard_1"]' false false
check "exits 0" "$(is "$status" 0)"
check "runs nothing" "$(is "$calls" '')"
check "says the leg needs none of it" "$(contains "$output" 'holds no Playwright target')"

echo "case: a missing or malformed fact, or no entry, fails by name and prepares nothing"
for broken in 'del(.legs["test-x86_64"]["3"].dispatch_host)' '.legs["test-x86_64"]["3"].playwright = "true"'; do
  prepare '["//a:one_test"]' true true
  jq "$broken" "$manifest" > "$work/changed"
  cp "$work/changed" "$manifest"
  : > "$CALLS"
  status=0
  output=$(bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$manifest" test-x86_64 3 2>&1) || status=$?
  check "$broken exits 1" "$(is "$status" 1)"
  check "  naming the facts" "$(contains "$output" 'holds no boolean playwright and dispatch_host')"
  check "  and runs nothing" "$(is "$(cat "$CALLS")" '')"
done
prepare '["//a:one_test"]' true true
status=0
output=$(bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$manifest" test-x86_64 4 2>&1) || status=$?
check "another leg's entry is missing: exits 1" "$(is "$status" 1)"
check "  naming the leg" "$(contains "$output" 'holds no entry for test-x86_64 leg 4')"
status=0
bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$manifest" > /dev/null 2>&1 || status=$?
check "a missing argument is a usage error" "$(is "$status" 2)"

echo "case: without node_modules and with prebuilt mode disabled in the caller"
rmdir "$root/node_modules"
DISPATCH_OPENAPI_PREBUILT=0 prepare '["//new:renamed_host_test"]' true true false
check "exits 0" "$(is "$status" 0)"
check "installs dependencies before building and bundling the Bazel documents" \
  "$(is "$(contracts_steps)" "bun install --frozen-lockfile --ignore-scripts (in root)"$'\n'"$contracts_calls")"

echo "case: a missing Bazel document stops preparation even when a checkout copy exists"
mkdir -p "$root/node_modules" "$root/${v2_doc%/*}"
printf '%s\n' '{"version":"stale"}' > "$root/$v2_doc"
mv "$api_generated/$v2_doc" "$work/missing-v2.json"
prepare '["//new:renamed_host_test"]' true true false
check "exits 1" "$(is "$status" 1)"
check "does not bundle or prepare host inputs" "$(is "$calls" "${contracts_calls%$'\n'*}")"
summary "dispatch-e2e-prepare prepares what the leg's manifest facts name, and only checkout and host inputs"
