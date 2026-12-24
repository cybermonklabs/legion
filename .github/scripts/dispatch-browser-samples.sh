#!/usr/bin/env bash
# The browser lane's memory and CPU sampler is packages/dispatch/e2e/tools/dispatch-browser-samples.sh,
# beside the group runner that starts it. This wrapper stays for the scripts of this directory that
# still call the sampler here.
exec "$(dirname "${BASH_SOURCE[0]}")/../../packages/dispatch/e2e/tools/dispatch-browser-samples.sh" "$@"
