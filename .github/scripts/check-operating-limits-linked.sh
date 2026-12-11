#!/usr/bin/env bash

# Run from the repository root. Each declaration must be in the Dispatch binary.
# shellcheck source=.github/scripts/ci-log-guard.sh
. .github/scripts/ci-log-guard.sh

if ! files=$(git -c core.quotePath=false ls-files -- 'packages/envoy/**/operating_limits.go'); then
  echo 'operating limits: cannot read the tracked declarations' >&2
  exit 2
fi
if [[ -z $files ]]; then
  echo 'operating limits: no tracked operating_limits.go files' >&2
  exit 2
fi
if ! dependencies=$(ci_log_guard_stderr go -C packages/envoy list -deps ./cmd/dispatch); then
  echo 'operating limits: cannot read the Dispatch dependencies' >&2
  exit 2
fi

dependencies=$'\n'"$dependencies"$'\n'
status=0
while IFS= read -r file; do
  directory=${file%/operating_limits.go}
  package=github.com/sjawhar/envoy/${directory#packages/envoy/}
  if [[ $dependencies != *$'\n'"$package"$'\n'* ]]; then
    printf 'operating limits: envoy-dispatch does not link %s\n' "$package" >&2
    status=1
  fi
done <<< "$files"
exit "$status"
