#!/bin/bash
# usage: run.sh <commit on main>; named.txt and count5.py stand beside this script
set -eu
here=$(cd "$(dirname "$0")" && pwd); commit=$1; L=//packages/envoy
re="^($(paste -sd'|' "$here/named.txt"))\$"
exec "$LEGION_REMOTE_TEST" --ref "$commit" --bazel $L/nativeclient:nativeclient_test --bazel $L/nativeclient:nativeclient_natslive_test --bazel $L/nativeclient:nativeclient_natslive_real_mail_test --bazel $L/internal/sessionmove/live:live_moves_test --bazel $L/cmd/envoy-probe:envoy-probe_test --bazel $L/cmd/envoy-probe/probe:probe_test --test-arg "-test.run=$re" --test-arg -test.v --title "INFRA-9024 tester: named tests of session mail" --out "$here/named-${commit:0:12}.log"
