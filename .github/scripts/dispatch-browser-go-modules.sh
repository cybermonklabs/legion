#!/usr/bin/env bash
# Downloads the Go modules packages/envoy's builds compile, before a job's first go build: a build
# fetches a module it lacks itself, with no retry of its own. Pass the time limit in seconds for
# each attempt. The download runs through retry_fetch (.github/scripts/ci-retry.sh): five
# attempts, the last starting 150 s after the first, each with a 5 s kill grace after its limit,
# so the worst case is 5 x (<seconds> + 5) + 150 s. An attempt the limit kills leaves what it
# fetched in the module cache, and the next attempt resumes from there.
#
# Who runs it: the step "Download the Go modules this job builds" of the binaries, multiprocess,
# embedder and visual jobs of .github/workflows/dispatch-browser.yaml;
# .github/ci-notes/dispatch-browser.md#why-each-job-that-builds-go-downloads-its-modules-in-a-step-of-its-own
# says why each of those jobs downloads its modules in a step of its own, and why at 180 s.
#
# Run from the repository root: .github/scripts/dispatch-browser-go-modules.sh 180
set -euo pipefail

if [[ $# -ne 1 || ! $1 =~ ^[1-9][0-9]*$ ]]; then
  printf '::error::Usage: %s <positive integer seconds>\n' "${0##*/}" >&2
  exit 2
fi

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-retry.sh
. "$script_dir/ci-retry.sh"
retry_fetch "packages/envoy's Go modules" "$1" -- go -C packages/envoy mod download
