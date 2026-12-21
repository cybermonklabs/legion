#!/usr/bin/env bash
set -euo pipefail
out=${RUNNER_TEMP:?}/goose-receipt
mkdir -p "$out"
[[ $(uname -m) == aarch64 && ${RUNNER_ARCH:?} == ARM64 ]]
sudo -n sysctl -w kernel.apparmor_restrict_unprivileged_userns=0 || true
unshare --user --map-root-user true
bash .github/actions/setup-bazel/sandbox-rc.sh >> "$HOME/.bazelrc"
git rev-parse HEAD | tee "$out/source.txt"
bazel test --config=ci --nocache_test_results --test_output=errors \
  --build_event_json_file="$out/scanner-bep.json" \
  //.github/scripts:check_private_names \
  //.github/scripts:check_private_names_test \
  //.github/scripts:check_private_names_terms_test \
  //.github/scripts:check_private_names_port_test
