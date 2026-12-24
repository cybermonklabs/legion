#!/usr/bin/env bash
set -euo pipefail

: "${PGBIN:?e2e/multiprocess-witness-run.sh starts the stack from the PostgreSQL tree PGBIN names, which the postgresql_server tool sets}"
export DISPATCH_E2E_PG_BIN=$PGBIN
output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
output=${output:-e2e/test-results/e2e_spec_concurrent_witness_two_process}

export DISPATCH_E2E_TWO_PROCESS_WITNESS=1
exec bun run e2e:multiprocess:run -- --output "$output" concurrent-witness.multiprocess
