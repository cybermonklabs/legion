#!/usr/bin/env bash
set -euo pipefail

prefix=${1:?tag prefix}
infra=${2:?infrastructure package}
notes=${3:?absolute path to release notes}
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
add "$gowork"
[ ! -f "$gowork.sum" ] || add "$gowork.sum"
sorted=$(printf '%s\n' "${paths[@]}" | sort -u)
mapfile -t paths <<< "$sorted"
echo 'A version is cut from commits to:' >&2
printf '  %s\n' "${paths[@]}" >&2
exec .github/scripts/release-plan.sh "$prefix" "$infra" "$notes" \
  --patch-path scripts/go-third-party-notices.sh --patch-path tools/pinned/go-licenses/go.mod \
  --patch-path tools/pinned/go-licenses/go.sum --patch-path .github/envoy-infra-targets.json \
  --patch-path "$infra/aws-provider/pins.json" -- "${paths[@]}"
