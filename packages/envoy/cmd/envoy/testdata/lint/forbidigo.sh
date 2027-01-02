#!/usr/bin/env bash
# c-contract-reads part (1): golangci-lint with the forbidigo rule of the root .golangci.yml over
# each package of this module that the envoy program links (go list -deps ./cmd/envoy, with and
# without -tags testhooks, on linux and darwin). Run it from packages/envoy.
set -euo pipefail

config=${FORBIDIGO_CONFIG:-../../.golangci.yml}
module=github.com/sjawhar/envoy
export CGO_ENABLED=0
if [ -n "${TEST_TMPDIR:-}" ]; then
  export GOLANGCI_LINT_CACHE=$TEST_TMPDIR/golangci-lint
fi

population=()
for tags in "" testhooks; do
  for goos in linux darwin; do
    listed=$(GOOS=$goos go list -deps -tags "$tags" -f "{{if .Module}}{{if eq .Module.Path \"$module\"}}{{.ImportPath}}{{end}}{{end}}" ./cmd/envoy)
    count=$(grep -c . <<<"$listed" || true)
    echo "go list -deps ./cmd/envoy, GOOS=$goos, tags \"$tags\": $count packages of $module"
    if [ "$count" -eq 0 ]; then
      echo "UNKNOWN: go list named no package of $module, so the lint would read nothing" >&2
      exit 1
    fi
    population+=($listed)
  done
done
mapfile -t dirs < <(printf '%s\n' "${population[@]}" | sed "s#^$module/##" | sort -u)

declared=$(grep -E '^\s*path-except:' "$config" | sed -E "s#^[^(]*\(packages/envoy/\)\?\(([^)]*)\)/.*#\1#" | tr '|' '\n' | sort -u)
if ! diff <(printf '%s\n' "${dirs[@]}") <(printf '%s\n' "$declared") >/dev/null; then
  echo "the forbidigo path list of $config differs from the packages that go list names (< go list, > $config):" >&2
  diff <(printf '%s\n' "${dirs[@]}") <(printf '%s\n' "$declared") >&2 || true
  exit 1
fi

files=0
for dir in "${dirs[@]}"; do
  files=$((files + $(find "$dir" -maxdepth 1 -name '*.go' ! -name '*_test.go' | wc -l)))
done
echo "forbidigo reads ${#dirs[@]} packages, $files non-test Go files"
if [ "$files" -eq 0 ]; then
  echo "UNKNOWN: the packages hold no Go file, so the lint would read nothing" >&2
  exit 1
fi

status=0
for tags in "" testhooks; do
  for goos in linux darwin; do
    echo "golangci-lint run --enable-only forbidigo, GOOS=$goos, build tags \"$tags\""
    tagged=()
    [ -z "$tags" ] || tagged=(--build-tags "$tags")
    GOOS=$goos golangci-lint run --config "$config" --enable-only forbidigo "${tagged[@]}" \
      --allow-parallel-runners "${dirs[@]/#/./}" || status=1
  done
done
exit "$status"
