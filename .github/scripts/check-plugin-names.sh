#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

old_package='pi-legion-envoy'
label="names the pre-split plugin $old_package"

allowlist=(
  docs/plans/
  docs/solutions/
  docs/superpowers/
  packages/pi-envoy/CHANGELOG.md
  packages/pi-envoy/.changes/
  packages/pi-legion/CHANGELOG.md
  packages/pi-legion/.changes/
  packages/claude-envoy/CHANGELOG.md
  packages/claude-envoy/.changes/
  packages/envoy/CHANGELOG.md
  packages/envoy/.changes/
  packages/contracts/src/dispatch-api-search.ts
  packages/envoy/internal/dispatch/displaymodel/search.go
  packages/dispatch/web/src/features/agent-view/AgentConversationPage.tsx
  packages/daemon/internal/daemon/bootgate.go
  packages/daemon/internal/daemon/probe.mjs
  packages/pi-shared/src/interface.ts
  packages/pi-legion/extensions/legion.ts
  packages/pi-legion/extensions/legion.test.ts
  packages/daemon/internal/daemon/bootgate_test.go
  packages/daemon/internal/daemon/imageprobe_test.go
  packages/daemon/cmd/legion/controller_test.go
  .github/workflows/release.yaml
  .github/ci-notes/release.md
  .github/scripts/check-plugin-names.sh
  .github/scripts/check-plugin-names.test.sh
)

allowed() {
  local entry
  for entry in "${allowlist[@]}"; do
    case "$entry" in
    */) [[ $1 == "$entry"* ]] && return 0 ;;
    *) [[ $1 == "$entry" ]] && return 0 ;;
    esac
  done
  return 1
}

matches=$(mktemp)
hits=$(mktemp)
paths=$(mktemp)
trap 'rm -f "$matches" "$hits" "$paths"' EXIT

run() {
  local status=0
  "$@" >> "$matches" || status=$?
  if [ "$status" -gt 1 ]; then
    echo "check-plugin-names: the search with $1 failed (exit $status)" >&2
    exit 2
  fi
}

git -c core.quotePath=false ls-files --cached --others --exclude-standard | sort -u > "$paths"
scanned="$(wc -l < "$paths") files in the repository"

run git -c core.quotePath=false grep -n -I -i -F --untracked -e "$old_package" -- .
run git -c core.quotePath=false grep -n -I -i -F -e "$old_package" -- .
cut -d: -f1,2 "$matches" | sort -u | while IFS=: read -r path line; do
  allowed "$path" || printf '%s:%s: %s\n' "$path" "$line" "$label"
done > "$hits"

: > "$matches"
run grep -i -F -e "$old_package" "$paths"
while IFS= read -r path; do
  allowed "$path" || printf '%s:0: %s in its path\n' "$path" "$label"
done < "$matches" >> "$hits"

if [ -s "$hits" ]; then
  sort -t: -k1,1 -k2,2n -o "$hits" "$hits"
  while IFS= read -r hit; do
    path=${hit%%:*}
    rest=${hit#*:}
    line=${rest%%:*}
    if [ "$line" = 0 ]; then
      echo "::error file=$path::$path: ${rest#*: }"
    else
      echo "::error file=$path,line=$line::$hit"
    fi
  done < "$hits"
  echo "check-plugin-names: $(wc -l < "$hits") finding(s) ($scanned). @sjawhar/$old_package was split and gets no further release, so:"
  echo "  - for the Envoy and Dispatch tools every session loads write @sjawhar/pi-envoy (packages/pi-envoy);"
  echo "  - for the Legion entry a Legion pane loads beside it write @sjawhar/pi-legion (packages/pi-legion);"
  echo "  - a worker image carries both, at /opt/legion/pi-envoy and /opt/legion/pi-legion;"
  echo "  - a file that records history keeps the name only under an allowlist entry of this script, with its reason;"
  echo "  - for a file or directory whose path is reported, rename it."
  exit 1
fi

echo "check-plugin-names: no text file or path names the pre-split plugin $old_package outside its history ($scanned)"
