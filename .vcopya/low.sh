#!/usr/bin/env bash
# low.sh <control>...: for each control, applies packages/envoy/internal/fanout/controls/<control>.patch
# at the repository root, runs the first lowest-test command its header names (-p 1 -v, and a 300 s
# timeout where it names none), and reverses the patch, each step on its own lines.
set -u
for control in "$@"; do
  patch=packages/envoy/internal/fanout/controls/$control.patch
  cmd=$(grep -m1 -E "^\s*go -C packages/envoy test" "$patch" | sed 's/^ *//')
  if [[ -z $cmd ]]; then
    echo "LOW $control: no go test command in its header"
    continue
  fi
  [[ $cmd == *" -timeout "* ]] || cmd=${cmd/ test / test -timeout 300s }
  cmd=${cmd/go -C packages\/envoy test /go -C packages/envoy test -p 1 -v }
  echo "LOW $control: git apply -v $patch"
  if ! git apply -v "$patch"; then
    echo "LOW $control: does not apply"
    continue
  fi
  echo "LOW $control: $cmd"
  began=$(date +%s)
  eval "$cmd"
  echo "LOW $control: $(($(date +%s) - began)) s"
  git apply -R -v "$patch" || { echo "LOW $control: does not reverse"; exit 1; }
done
