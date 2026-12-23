#!/usr/bin/env bash
# Exercises browser-leg preparation without building artifacts or starting external services. The
# script reads the leg's manifest facts (playwright, dispatch_host, docs_chromium), never its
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
# Each stand-in logs its name, its arguments and the directory it runs in.
for name in bun bunx docker go weed; do
  cat > "$work/bin/$name" <<'STUB'
#!/usr/bin/env bash
printf '%s %s (in %s)\n' "$(basename "$0")" "$*" "${PWD##*/}" >> "$CALLS"
if [[ ${0##*/} == bun && $* == "run build:dispatch" ]]; then
  [[ ${DISPATCH_OPENAPI_PREBUILT:-} == 0 ]]
fi
STUB
  chmod +x "$work/bin/$name"
done
export PATH="$work/bin:$PATH" CALLS="$work/calls" RUNNER_TEMP="$work" GITHUB_ENV="$work/env"
manifest=$work/selection.json
pg_pull='docker pull ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6'

# prepare <labels JSON> <playwright> <dispatch_host> <docs_chromium>: runs the script over a
# manifest whose test-x86_64 leg 3 holds those labels and facts; the calls in $calls, the exit
# status in $status, the output in $output.
prepare() {
  jq -n --argjson labels "$1" --argjson playwright "$2" --argjson host "$3" --argjson docs "$4" \
    '{legs: {"test-x86_64": {"3": {labels: $labels, playwright: $playwright, dispatch_host: $host,
      docs_chromium: $docs}}}}' > "$manifest"
  : > "$CALLS"
  : > "$GITHUB_ENV"
  status=0
  output=$(bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$manifest" test-x86_64 3 2>&1) || status=$?
  calls=$(cat "$CALLS")
}

echo "case: a host Dispatch target, under a name no list holds"
prepare '["//new:renamed_host_test"]' true true false
check "exits 0" "$(is "$status" 0)"
check "does not run a second OpenAPI generation step" "$(is "$(grep -c 'gen-api\.ts' <<<"$calls" || true)" 0)"
check "builds the contracts bundle" "$(contains "$calls" '^bun run build:dispatch (in contracts)$')"
check "installs packages/dispatch's Chromium" "$(contains "$calls" '^bunx playwright install chromium (in dispatch)$')"
check "pulls the Postgres image by its literal reference" "$(contains "$calls" "^$pg_pull")"
check "exports the Postgres image to later steps" "$(contains "$(cat "$GITHUB_ENV")" '^DISPATCH_E2E_PG_IMAGE=ghcr.io/')"
check "installs no docs Chromium" "$(is "$(grep -c '(in site)$' <<<"$calls" || true)" 0)"
check "does not build the graph-provided dashboard" "$(is "$(grep -c 'build:web' <<<"$calls" || true)" 0)"
check "does not build a host server or start a shared file store" "$(is "$(grep -Ec '^(go|weed) ' <<<"$calls" || true)" 0)"
check "does not export a shared store or connections value" "$(is "$(grep -Ec '^DISPATCH_E2E_(FILE_STORE_ENDPOINT|PG_CONNECTIONS)=' "$GITHUB_ENV" || true)" 0)"

echo "case: a host fact with no e2e data reach still gets the contracts bundle"
prepare '["//new:host_only_test"]' false true false
check "exits 0" "$(is "$status" 0)"
check "builds the contracts bundle" "$(contains "$calls" '^bun run build:dispatch (in contracts)$')"
check "installs packages/dispatch's Chromium" "$(contains "$calls" '^bunx playwright install chromium (in dispatch)$')"

echo "case: a Dispatch target in the browser container, even under a host target's old name"
prepare '["//packages/dispatch:e2e_multiprocess"]' true false false
check "exits 0" "$(is "$status" 0)"
check "builds the contracts bundle" "$(contains "$calls" '^bun run build:dispatch (in contracts)$')"
check "installs no host Chromium and pulls no Postgres" "$(is "$(grep -Ec '^(bunx|docker|go|weed) ' <<<"$calls" || true)" 0)"
check "exports no Postgres image" "$(is "$(grep -c '^DISPATCH_E2E_PG_IMAGE=' "$GITHUB_ENV" || true)" 0)"

echo "case: a part whose facts name no preparation, its labels the old switch's"
prepare '["//packages/dispatch:e2e_cross_build_previous", "//docs/site:build", "//packages/dispatch:e2e_full_shard_1"]' false false false
check "exits 0" "$(is "$status" 0)"
check "runs nothing" "$(is "$calls" '')"
check "says the leg needs none of it" "$(contains "$output" 'holds no Playwright target')"

echo "case: the docs site's Chromium, under another name"
prepare '["//docs/other:screenshots_test"]' false false true
check "exits 0" "$(is "$status" 0)"
check "installs docs/site's Chromium" "$(is "$calls" 'bunx playwright install chromium (in site)')"
check "exports no Postgres image" "$(is "$(grep -c '^DISPATCH_E2E_PG_IMAGE=' "$GITHUB_ENV" || true)" 0)"

echo "case: all three facts at once"
prepare '["//a:one_test", "//b:two_test"]' true true true
check "installs both Chromium copies, each once" \
  "$(is "$(grep -c '^bunx playwright install chromium (in dispatch)$' <<<"$calls"):$(grep -c '^bunx playwright install chromium (in site)$' <<<"$calls")" "1:1")"
check "builds the contracts bundle once" "$(is "$(grep -c '^bun run build:dispatch' <<<"$calls")" 1)"

echo "case: a missing or malformed fact, or no entry, fails by name and prepares nothing"
for broken in 'del(.legs["test-x86_64"]["3"].dispatch_host)' '.legs["test-x86_64"]["3"].playwright = "true"' \
  'del(.legs["test-x86_64"]["3"].docs_chromium)'; do
  prepare '["//a:one_test"]' true true true
  jq "$broken" "$manifest" > "$work/changed"
  cp "$work/changed" "$manifest"
  : > "$CALLS"
  status=0
  output=$(bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$manifest" test-x86_64 3 2>&1) || status=$?
  check "$broken exits 1" "$(is "$status" 1)"
  check "  naming the facts" "$(contains "$output" 'holds no boolean playwright, dispatch_host and docs_chromium')"
  check "  and runs nothing" "$(is "$(cat "$CALLS")" '')"
done
prepare '["//a:one_test"]' true true true
status=0
output=$(bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$manifest" test-x86_64 4 2>&1) || status=$?
check "another leg's entry is missing: exits 1" "$(is "$status" 1)"
check "  naming the leg" "$(contains "$output" 'holds no entry for test-x86_64 leg 4')"
status=0
bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$manifest" > /dev/null 2>&1 || status=$?
check "a missing argument is a usage error" "$(is "$status" 2)"

echo "case: a clean checkout generates from its own Go source even with prebuilt mode inherited"
rmdir "$root/node_modules"
DISPATCH_OPENAPI_PREBUILT=1 prepare '["//new:renamed_host_test"]' true true false
check "exits 0" "$(is "$status" 0)"
check "installs dependencies before building contracts" "$(is "$(printf '%s\n' "$calls" | grep '^bun ')" \
  $'bun install --frozen-lockfile --ignore-scripts (in root)\nbun run build:dispatch (in contracts)')"
summary "dispatch-e2e-prepare prepares what the leg's manifest facts name, and only checkout and host inputs"
