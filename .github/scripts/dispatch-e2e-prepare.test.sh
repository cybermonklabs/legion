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
STUB
  chmod +x "$work/bin/$name"
done
export PATH="$work/bin:$PATH" CALLS="$work/calls" RUNNER_TEMP="$work" GITHUB_ENV="$work/env"
unset DISPATCH_E2E_PG_BIN DISPATCH_E2E_PG_BIN_IMAGE DISPATCH_E2E_PG_IMAGE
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
  : > "$work/env"
  status=0
  output=$(bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$manifest" test-x86_64 3 2>&1) || status=$?
  calls=$(cat "$CALLS")
}

echo "case: a host Dispatch target, under a name no list holds"
prepare '["//new:renamed_host_test"]' true true false
check "exits 0" "$(is "$status" 0)"
check "generates the documents the checkout reads" "$(contains "$calls" '^bun packages/contracts/scripts/gen-api.ts (in root)$')"
check "builds the contracts bundle" "$(contains "$calls" '^bun run build:dispatch (in contracts)$')"
check "installs packages/dispatch's Chromium" "$(contains "$calls" '^bunx playwright install chromium (in dispatch)$')"
check "pulls the Postgres image by its literal reference" "$(contains "$calls" "^$pg_pull")"
check "exports the Postgres image to later steps" "$(contains "$(cat "$GITHUB_ENV")" '^DISPATCH_E2E_PG_IMAGE=ghcr.io/')"
check "installs no docs Chromium" "$(is "$(grep -c '(in site)$' <<<"$calls" || true)" 0)"
check "does not build the graph-provided dashboard" "$(is "$(grep -c 'build:web' <<<"$calls" || true)" 0)"
check "does not run host Go or start a shared file store" "$(is "$(grep -Ec '^(go|weed) ' <<<"$calls" || true)" 0)"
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
prepare '["//packages/dispatch:e2e_ask_card", "//docs/site:build", "//packages/dispatch:e2e_full_shard_1"]' false false false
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

pg_image=${pg_pull#docker pull }
pg_bin="$work/pg installation/bin"
mkdir -p "$pg_bin" "$work/empty"
printf '#!/bin/sh\n' > "$pg_bin/initdb"
printf '#!/bin/sh\n' > "$pg_bin/pg_ctl"
chmod +x "$pg_bin/initdb" "$pg_bin/pg_ctl"

echo "case: a host target given an installation whose path holds spaces takes it and pulls no image"
export DISPATCH_E2E_PG_BIN="$pg_bin" DISPATCH_E2E_PG_BIN_IMAGE=$pg_image
prepare '["//new:renamed_host_test"]' true true false
check "exits 0" "$(is "$status" 0)"
check "still installs packages/dispatch's Chromium" "$(contains "$calls" '^bunx playwright install chromium (in dispatch)$')"
check "pulls no image" "$(is "$(grep -c '^docker ' <<<"$calls" || true)" 0)"
check "exports the installation to later steps" "$(is "$(grep '^DISPATCH_E2E_PG_' "$GITHUB_ENV")" "DISPATCH_E2E_PG_BIN=$pg_bin")"
check "says which image it holds" "$(contains "$output" "DISPATCH_E2E_PG_BIN=$pg_bin, the installation of $pg_image")"
check "exports one complete path" "$(is "$(wc -l < "$GITHUB_ENV" | tr -d ' ')" 1)"

echo "case: an installation works without GITHUB_ENV"
unset GITHUB_ENV
prepare '["//new:renamed_host_test"]' true true false
check "exits 0" "$(is "$status" 0)"
check "pulls no image" "$(is "$(grep -c '^docker ' <<<"$calls" || true)" 0)"
check "writes no environment file" "$(is "$(cat "$work/env")" '')"
export GITHUB_ENV="$work/env"

echo "case: an empty GITHUB_ENV needs no environment file"
GITHUB_ENV='' prepare '["//new:renamed_host_test"]' true true false
check "exits 0" "$(is "$status" 0)"
check "pulls no image" "$(is "$(grep -c '^docker ' <<<"$calls" || true)" 0)"

echo "case: both provider variables select no installation when empty"
DISPATCH_E2E_PG_BIN='' DISPATCH_E2E_PG_BIN_IMAGE='' prepare '["//new:renamed_host_test"]' true true false
check "exits 0" "$(is "$status" 0)"
check "pulls the pinned image" "$(contains "$calls" "^$pg_pull")"
check "exports only the image" "$(is "$(cat "$GITHUB_ENV")" "DISPATCH_E2E_PG_IMAGE=$pg_image")"

echo "case: a relative programs directory is refused, since the targets read it from another directory"
mkdir -p "$root/relative-pg/bin"
cp "$pg_bin/initdb" "$pg_bin/pg_ctl" "$root/relative-pg/bin/"
DISPATCH_E2E_PG_BIN=relative-pg/bin DISPATCH_E2E_PG_BIN_IMAGE=$pg_image prepare '["//new:renamed_host_test"]' true true false
check "exits 1" "$(is "$status" 1)"
check "names the relative path" "$(contains "$output" 'DISPATCH_E2E_PG_BIN=relative-pg/bin is no absolute path')"
check "exports nothing" "$(is "$(cat "$GITHUB_ENV")" '')"

echo "case: a programs directory without an image is refused"
unset DISPATCH_E2E_PG_BIN_IMAGE
prepare '["//new:renamed_host_test"]' true true false
check "exits 1" "$(is "$status" 1)"
check "names the incomplete pair" "$(contains "$output" 'DISPATCH_E2E_PG_BIN and DISPATCH_E2E_PG_BIN_IMAGE must both be non-empty')"
check "pulls no image" "$(is "$(grep -c '^docker ' <<<"$calls" || true)" 0)"
check "exports nothing" "$(is "$(cat "$GITHUB_ENV")" '')"

echo "case: a programs directory with an empty image is refused"
export DISPATCH_E2E_PG_BIN_IMAGE=''
prepare '["//new:renamed_host_test"]' true true false
check "exits 1" "$(is "$status" 1)"
check "names the incomplete pair" "$(contains "$output" 'DISPATCH_E2E_PG_BIN and DISPATCH_E2E_PG_BIN_IMAGE must both be non-empty')"
check "pulls no image" "$(is "$(grep -c '^docker ' <<<"$calls" || true)" 0)"

echo "case: a pinned image with no programs directory is refused under nounset"
export DISPATCH_E2E_PG_BIN_IMAGE=$pg_image
unset DISPATCH_E2E_PG_BIN
prepare '["//new:renamed_host_test"]' true true false
check "exits 1" "$(is "$status" 1)"
check "names the incomplete pair" "$(contains "$output" 'DISPATCH_E2E_PG_BIN and DISPATCH_E2E_PG_BIN_IMAGE must both be non-empty')"
check "exports nothing" "$(is "$(cat "$GITHUB_ENV")" '')"

echo "case: a pinned image with an empty programs directory is refused"
export DISPATCH_E2E_PG_BIN=''
prepare '["//new:renamed_host_test"]' true true false
check "exits 1" "$(is "$status" 1)"
check "names the incomplete pair" "$(contains "$output" 'DISPATCH_E2E_PG_BIN and DISPATCH_E2E_PG_BIN_IMAGE must both be non-empty')"
check "pulls no image" "$(is "$(grep -c '^docker ' <<<"$calls" || true)" 0)"

echo "case: a local installation and a Docker image cannot both select the provider"
export DISPATCH_E2E_PG_BIN="$pg_bin" DISPATCH_E2E_PG_IMAGE=$pg_image
prepare '["//new:renamed_host_test"]' true true false
check "exits 1" "$(is "$status" 1)"
check "names both providers" "$(contains "$output" 'unset DISPATCH_E2E_PG_IMAGE')"
check "exports nothing" "$(is "$(cat "$GITHUB_ENV")" '')"
unset DISPATCH_E2E_PG_IMAGE

echo "case: an installation of another image is refused, and nothing is pulled or exported"
other_image=${pg_image%@*}@sha256:$(printf '%064d' 0)
export DISPATCH_E2E_PG_BIN_IMAGE=$other_image
export DISPATCH_E2E_PG_BIN="$pg_bin"
prepare '["//new:renamed_host_test"]' true true false
check "exits 1" "$(is "$status" 1)"
check "  naming both images" "$(contains "$output" "DISPATCH_E2E_PG_BIN_IMAGE is $DISPATCH_E2E_PG_BIN_IMAGE, not the pinned $pg_image")"
check "  pulling nothing" "$(is "$(grep -c '^docker ' <<<"$calls" || true)" 0)"
check "  exporting nothing" "$(is "$(cat "$GITHUB_ENV")" '')"

echo "case: the pinned image named without its installation's programs is refused"
export DISPATCH_E2E_PG_BIN=$work/empty DISPATCH_E2E_PG_BIN_IMAGE=$pg_image
prepare '["//new:renamed_host_test"]' true true false
check "exits 1" "$(is "$status" 1)"
check "  naming the directory" "$(contains "$output" "DISPATCH_E2E_PG_BIN=$work/empty holds no executable initdb and pg_ctl files")"
check "  exporting nothing" "$(is "$(cat "$GITHUB_ENV")" '')"

echo "case: a directory named initdb is not an executable program"
mkdir -p "$work/not-programs/initdb"
cp "$pg_bin/pg_ctl" "$work/not-programs/pg_ctl"
export DISPATCH_E2E_PG_BIN="$work/not-programs"
prepare '["//new:renamed_host_test"]' true true false
check "exits 1" "$(is "$status" 1)"
check "names the invalid programs" "$(contains "$output" 'holds no executable initdb and pg_ctl files')"
check "exports nothing" "$(is "$(cat "$GITHUB_ENV")" '')"

echo "case: initdb alone does not provide pg_ctl"
mkdir -p "$work/initdb-only"
cp "$pg_bin/initdb" "$work/initdb-only/initdb"
export DISPATCH_E2E_PG_BIN="$work/initdb-only"
prepare '["//new:renamed_host_test"]' true true false
check "exits 1" "$(is "$status" 1)"
check "names the missing programs" "$(contains "$output" 'holds no executable initdb and pg_ctl files')"
check "exports nothing" "$(is "$(cat "$GITHUB_ENV")" '')"

for program in initdb pg_ctl; do
  echo "case: a regular $program file without its execute bit is refused"
  mkdir -p "$work/no-exec-$program"
  cp "$pg_bin/initdb" "$pg_bin/pg_ctl" "$work/no-exec-$program/"
  chmod -x "$work/no-exec-$program/$program"
  export DISPATCH_E2E_PG_BIN="$work/no-exec-$program"
  prepare '["//new:renamed_host_test"]' true true false
  check "exits 1" "$(is "$status" 1)"
  check "names the invalid programs" "$(contains "$output" 'holds no executable initdb and pg_ctl files')"
  check "exports nothing" "$(is "$(cat "$GITHUB_ENV")" '')"
done

echo "case: a leg with no host target takes no installation, even where the runner names one"
export DISPATCH_E2E_PG_BIN="$pg_bin" DISPATCH_E2E_PG_BIN_IMAGE=$pg_image
prepare '["//packages/dispatch:e2e_multiprocess"]' true false false
check "exits 0" "$(is "$status" 0)"
check "exports no Postgres" "$(is "$(grep -c '^DISPATCH_E2E_PG_' "$GITHUB_ENV" || true)" 0)"
unset DISPATCH_E2E_PG_BIN DISPATCH_E2E_PG_BIN_IMAGE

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
summary "dispatch-e2e-prepare prepares what the leg's manifest facts name, and only checkout and host inputs"
