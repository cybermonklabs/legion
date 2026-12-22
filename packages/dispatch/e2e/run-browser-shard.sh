#!/usr/bin/env bash
# The run identity has already been read. The shard runner must use the
# declared workspace, even when the nightly job passes its checkout and temp
# paths. Preserve the nightly report layout with the Bun runner's writable temp.
set -euo pipefail
unset GITHUB_WORKSPACE
# The witness rows (e2e/witness/run.ts) record the commit they ran from, and the declared copy
# holds no git history: they name GITHUB_SHA, which the run identity reader exports from a CI
# job's identity file, as e2e/multiprocess-witness-run.sh does.
export DISPATCH_E2E_WITNESS_SOURCE_COMMIT=${DISPATCH_E2E_WITNESS_SOURCE_COMMIT:-${GITHUB_SHA:-}}
if [[ -n "${RUNNER_TEMP:-}" ]]; then
  export RUNNER_TEMP=${TMPDIR:?the Bun runner must supply a private temporary directory}
fi
# The shard's sandbox gives it a network namespace with a loopback alone. WebKit reads
# navigator.onLine from GLib's network monitor, which finds no route there and reads the page as
# offline from its first frame, so Playwright's setOffline(true) raises no `offline` event and
# draws no Reconnecting pill. GLib's base monitor reads the network as available, as a host with
# a route does (Chromium's netlink preload does the same for Chromium, e2e/chromium-network.ts).
export GIO_USE_NETWORK_MONITOR=base
exec "$@"
