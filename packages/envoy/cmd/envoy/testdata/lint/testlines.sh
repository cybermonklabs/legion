#!/usr/bin/env bash
# c-requests part (5): no test file of a package that the envoy program links has more than 1,500
# lines. The packages are each package of this module that go list -deps ./cmd/envoy names, with
# and without -tags testhooks, on linux and darwin. Run it from packages/envoy.
set -euo pipefail

limit=${TESTLINES_LIMIT:-1500}
module=github.com/sjawhar/envoy
export CGO_ENABLED=0

population=()
for tags in "" testhooks; do
  for goos in linux darwin; do
    listed=$(GOOS=$goos go list -deps -tags "$tags" -f "{{if .Module}}{{if eq .Module.Path \"$module\"}}{{.ImportPath}}{{end}}{{end}}" ./cmd/envoy)
    count=$(grep -c . <<<"$listed" || true)
    echo "go list -deps ./cmd/envoy, GOOS=$goos, tags \"$tags\": $count packages of $module"
    if [ "$count" -eq 0 ]; then
      echo "UNKNOWN: go list named no package of $module, so no test file was read" >&2
      exit 1
    fi
    population+=($listed)
  done
done
mapfile -t dirs < <(printf '%s\n' "${population[@]}" | sed "s#^$module/##" | sort -u)

files=0
over=0
for dir in "${dirs[@]}"; do
  while IFS= read -r -d '' file; do
    files=$((files + 1))
    lines=$(wc -l <"$file")
    if [ "$lines" -gt "$limit" ]; then
      echo "$file has $lines lines, more than $limit" >&2
      over=$((over + 1))
    fi
  done < <(find "$dir" -maxdepth 1 -name '*_test.go' -print0)
done
echo "read ${#dirs[@]} packages, $files test files; $over over $limit lines"
if [ "$files" -eq 0 ]; then
  echo "UNKNOWN: the packages hold no test file, so no line count was read" >&2
  exit 1
fi
[ "$over" -eq 0 ]
