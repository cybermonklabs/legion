#!/usr/bin/env bash
set -euo pipefail

go=$(readlink -f "$1")
proxy=$(readlink -f "$2")
status=$3
bundle=$(readlink -f "$4")
head_file=$5
main_file=$6
base_file=$7
files=$8
output=$PWD/$9
git=$(readlink -f "${10}")
export PATH="${git%/*}:$PATH"

if [[ $(<"$status") != ready ]]; then
  cat "$status" >&2
  exit 1
fi
command -v git >/dev/null || { printf '%s\n' 'content-cutover-build: configured git is unavailable on PATH' >&2; exit 1; }
head=$(<"$head_file")
main=$(<"$main_file")
base=$(<"$base_file")
for commit in "$head" "$main" "$base"; do
  [[ $commit =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || { printf 'content-cutover-build: invalid recorded commit %q\n' "$commit" >&2; exit 1; }
done
[[ $head != "$base" ]] || { printf '%s\n' 'content-cutover-build: the candidate and main baseline must be distinct commits' >&2; exit 1; }

work=$(mktemp -d "$PWD/content-cutover-build.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp" "$output"
export HOME=$work/home TMPDIR=$work/tmp
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
export GIT_ATTR_NOSYSTEM=1

git clone --quiet --no-checkout "$bundle" "$work/head"
git -C "$work/head" cat-file -e "$head^{commit}"
git -C "$work/head" cat-file -e "$main^{commit}"
git -C "$work/head" cat-file -e "$base^{commit}"
actual=$(git -C "$work/head" merge-base "$main" "$head")
[[ $actual == "$base" ]] || { printf 'content-cutover-build: recorded baseline %s is not merge-base %s\n' "$base" "$actual" >&2; exit 1; }
git -C "$work/head" checkout --quiet --detach "$head"
while IFS= read -r path; do
  [[ -f "$work/head/$path" ]] || { printf 'content-cutover-build: declared source is absent from HEAD_SHA: %s\n' "$path" >&2; exit 1; }
  cmp -- "$path" "$work/head/$path" || { printf 'content-cutover-build: declared source differs from HEAD_SHA: %s\n' "$path" >&2; exit 1; }
done < "$files"

export GOROOT=${go%/bin/go} CGO_ENABLED=0 GOMAXPROCS=2 GOMEMLIMIT=1536MiB
export GOCACHE=$work/go-build GOMODCACHE=$work/go-mod GOPATH=$work/go
export GOENV=off GOFLAGS=-modcacherw GOTOOLCHAIN=local GOWORK=off
export GOPROXY=file://$proxy GOSUMDB=off
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''

"$go" -C "$work/head/packages/envoy" build -p 2 -tags testhooks -buildvcs=false -trimpath \
  -ldflags "-X main.buildCommit=$head" -o "$output/head-dispatch" ./cmd/dispatch
git clone --quiet --no-checkout "$bundle" "$work/base"
git -C "$work/base" checkout --quiet --detach "$base"
"$go" -C "$work/base/packages/envoy" build -p 2 -tags testhooks -buildvcs=false -trimpath \
  -ldflags "-X main.buildCommit=$base" -o "$output/base-dispatch" ./cmd/dispatch

cp -- "$bundle" "$output/history.bundle"
printf '%s\n' "$head" > "$output/HEAD_SHA"
printf '%s\n' "$main" > "$output/MAIN_SHA"
printf '%s\n' "$base" > "$output/BASELINE_SHA"
sha256sum "$output/head-dispatch" "$output/base-dispatch" "$output/history.bundle" > "$output/SHA256SUMS"
