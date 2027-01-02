#!/usr/bin/env bash
set -euo pipefail

server=$(realpath -- "$1")
hooks=$(realpath -- "$2")
output=${TEST_UNDECLARED_OUTPUTS_DIR:?}
mkdir -p "$output/packages/contracts/schemas"
(
  cd "$output"
  "$server" openapi
  "$hooks" openapi
)
for doc in dispatch-openapi dispatch-openapi-v2 dispatch-openapi-internal dispatch-openapi-test-hooks; do
  test -s "$output/packages/contracts/schemas/$doc/metadata.json"
done
printf 'Rendered OpenAPI entries for both Dispatch builds.\n'
