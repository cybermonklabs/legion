#!/usr/bin/env bash
set -euo pipefail

promtool=${TEST_SRCDIR:?"Bazel must provide the runfiles root"}/${PROMTOOL_RUNFILE:?"Bazel must provide the promtool runfile"}
cd -- "$TEST_SRCDIR/_main/packages/envoy/cmd/dispatch/testdata"
"$promtool" check rules xid-per-hour.rules.yaml
"$promtool" test rules xid-per-hour.test.yaml
