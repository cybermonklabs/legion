#!/usr/bin/env bash
# Exercises browser-leg preparation without building artifacts or starting external services.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source "$script_dir/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
root=$work/root
mkdir -p "$root/.github/scripts" "$root/packages/contracts" "$root/packages/dispatch" "$root/docs/site" "$work/bin" "$root/node_modules"
cp "$script_dir/dispatch-e2e-prepare.sh" "$root/.github/scripts/"
for name in bun bunx docker go weed; do
  cat > "$work/bin/$name" <<'STUB'
#!/usr/bin/env bash
printf '%s %s\n' "$(basename "$0")" "$*" >> "$CALLS"
STUB
  chmod +x "$work/bin/$name"
done
export PATH="$work/bin:$PATH" CALLS="$work/calls" RUNNER_TEMP="$work" GITHUB_ENV="$work/env"
: > "$CALLS"
: > "$GITHUB_ENV"
printf '%s\n' '//packages/dispatch:e2e_full_shard_1' '//packages/dispatch:e2e_multiprocess' > "$work/part"
bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$work/part"
calls=$(cat "$CALLS")
check "generates the documents and the contracts bundle the checkout reads" "$(contains "$calls" 'bun packages/contracts/scripts/gen-api.ts')"
check "builds the contracts bundle" "$(contains "$calls" 'bun run build:dispatch')"
check "installs host Chromium" "$(contains "$calls" 'bunx playwright install chromium')"
check "pulls the Postgres image" "$(contains "$calls" 'docker pull ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6')"
check "exports the Postgres image to later steps" "$(contains "$(cat "$GITHUB_ENV")" '^DISPATCH_E2E_PG_IMAGE=ghcr.io/')"
check "does not build the graph-provided dashboard" "$(is "$(grep -c 'build:web' "$CALLS" || true)" 0)"
check "does not run host Go or start a shared file store" "$(is "$(grep -Ec '^(go|weed) ' "$CALLS" || true)" 0)"
check "does not export a shared store or connections value" "$(is "$(grep -Ec '^DISPATCH_E2E_(FILE_STORE_ENDPOINT|PG_CONNECTIONS)=' "$GITHUB_ENV" || true)" 0)"
: > "$CALLS"
: > "$GITHUB_ENV"
printf '%s\n' '//packages/dispatch:e2e_pull_request_shard_1' > "$work/part"
bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$work/part"
check "a shard does not install host Chromium or pull Postgres" "$(is "$(grep -Ec '^(bunx|docker|go|weed) ' "$CALLS" || true)" 0)"
: > "$CALLS"
printf '%s\n' '//packages/dispatch:bun_test' > "$work/part"
bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$work/part"
check "a part without browser targets runs nothing" "$(is "$(cat "$CALLS")" '')"
: > "$CALLS"
: > "$GITHUB_ENV"
printf '%s\n' '//docs/site:build' > "$work/part"
bash "$root/.github/scripts/dispatch-e2e-prepare.sh" "$work/part"
calls=$(cat "$CALLS")
check "the docs site build installs host Chromium" "$(contains "$calls" 'bunx playwright install chromium')"
check "the docs site build generates no contracts bundle" "$(is "$(grep -c '^bun ' "$CALLS" || true)" 0)"
check "the docs site build pulls no Postgres image" "$(is "$(grep -Ec '^docker ' "$CALLS" || true)" 0)"
check "the docs site build exports no Postgres image" "$(is "$(grep -Ec '^DISPATCH_E2E_PG_IMAGE=' "$GITHUB_ENV" || true)" 0)"
summary "dispatch-e2e-prepare prepares only checkout and host inputs"
