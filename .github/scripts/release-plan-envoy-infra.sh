#!/usr/bin/env bash
set -euo pipefail

infra=packages/envoy/infra
# The module files set versions even when the binary links none of the packages whose lines change.
paths=(go.mod go.sum scripts/go-third-party-notices.sh .github/envoy-infra-targets.json "$infra/aws-provider/pins.json")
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
sorted=$(printf '%s\n' "${paths[@]}" | sort -u)
mapfile -t paths <<< "$sorted"
echo 'A version is cut from commits to:' >&2
printf '  %s\n' "${paths[@]}" >&2
exec .github/scripts/release-plan.sh envoy-infra-v "$infra" "$RUNNER_TEMP/release-notes.md" \
  --patch-path scripts/go-third-party-notices.sh --patch-path .github/envoy-infra-targets.json \
  --patch-path "$infra/aws-provider/pins.json" -- "${paths[@]}"
