#!/usr/bin/env bash
# The mode script reads GITHUB_EVENT_NAME, which the target inherits, and on a pull request
# fetches the commit the run checked out with its first parent. It runs under the lock
# .github/scripts/with-legion-base.sh holds for its fetch of the change base, since Bazel runs
# both beside each other in one checkout and two fetches with a depth into one .git at once fail.
set -euo pipefail

cd "$(dirname "$0")/../../packages/envoy"

version=$(sed -n 's/^const GolangciVersion = "\(v[0-9][0-9.]*\)"$/\1/p' ../../tools/quality/internal/tools/golangci.go) || true
[ -n "$version" ] || { echo "::error file=tools/quality/internal/tools/golangci.go::this check reads golangci-lint's version from the line const GolangciVersion = \"v<version>\" of this file, and found none"; exit 1; }
quality_cache=$(mktemp -d)
trap 'rm -rf "$quality_cache"' EXIT
golangci_staging=$(mktemp -d "$quality_cache/golangci-lint-install-XXXXXX")
go_version=$(cd "$golangci_staging" && GOBIN="$golangci_staging" GOWORK=off GOFLAGS='' go env GOVERSION) || true
[ -n "$go_version" ] || { echo "::error::go env GOVERSION printed nothing"; exit 1; }
golangci_dir="$quality_cache/golangci-lint-$version-$go_version"
(cd "$golangci_staging" && GOBIN="$golangci_staging" GOWORK=off GOFLAGS='' go install "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$version")
mv "$golangci_staging" "$golangci_dir"
golangci="$golangci_dir/golangci-lint"
lock="$(git rev-parse --absolute-git-dir)/legion-base-fetch.lock"
mode=$(flock "$lock" ../../.github/scripts/dispatch-modules-mode.sh)
status=0
# shellcheck disable=SC2086 # the mode is `check` or `check --exact`, split on purpose
go run ./cmd/dispatch-modules $mode || status=1
go run ./cmd/dispatch-modules prove --golangci-lint "$golangci" || status=1
patterns=$(go run ./cmd/dispatch-modules patterns) || status=1
# shellcheck disable=SC2086 # the patterns are words, split on purpose
if [ -n "$patterns" ]; then "$golangci" run -c .golangci-boundaries.yml $patterns || status=1; else echo "::error::go run ./cmd/dispatch-modules patterns printed no pattern, so the lint would load nothing"; status=1; fi
exit "$status"
