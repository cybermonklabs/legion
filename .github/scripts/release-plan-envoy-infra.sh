#!/usr/bin/env bash
set -euo pipefail

infra=packages/envoy/infra
paths=(scripts/go-third-party-notices.sh tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum .github/envoy-infra-targets.json "$infra/aws-provider/pins.json")
add() {
  paths+=("${1#"$PWD"/}")
}

# A target can add dependencies that are not listed for any other platform.
targets=$(jq -r '.["envoy-infra"][]' .github/envoy-infra-targets.json)
[ -n "$targets" ] || { echo '::error::.github/envoy-infra-targets.json lists no envoy-infra target'; exit 1; }
for target in $targets; do
  dirs=$(CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}" go -C "$infra" list -deps \
    -f '{{with .Module}}{{if .Main}}{{$.Dir}}{{end}}{{end}}' ./cmd/...)
  while IFS= read -r dir; do
    [ -z "$dir" ] || add "$dir/"
  done <<< "$dirs"
done
# Workspace modules set versions even when the binary links none of their packages.
gomods=$(go -C "$infra" list -m -f '{{.GoMod}}')
while IFS= read -r gomod; do
  add "$gomod"
  [ ! -f "${gomod%.mod}.sum" ] || add "${gomod%.mod}.sum"
done <<< "$gomods"
gowork=$(go -C "$infra" env GOWORK)
if [ -n "$gowork" ] && [ "$gowork" != off ]; then
  add "$gowork"
  [ ! -f "$gowork.sum" ] || add "$gowork.sum"
fi
sorted=$(printf '%s\n' "${paths[@]}" | sort -u)
mapfile -t paths <<< "$sorted"
echo 'A version is cut from commits to:' >&2
printf '  %s\n' "${paths[@]}" >&2
exec .github/scripts/release-plan.sh envoy-infra-v "$infra" "$RUNNER_TEMP/release-notes.md" \
  --patch-path scripts/go-third-party-notices.sh --patch-path tools/pinned/go-licenses/go.mod \
  --patch-path tools/pinned/go-licenses/go.sum --patch-path .github/envoy-infra-targets.json \
  --patch-path "$infra/aws-provider/pins.json" -- "${paths[@]}"
