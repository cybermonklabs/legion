#!/usr/bin/env bash
set -euo pipefail

if [[ ${2:-} == restored && ! -f "${TEST_TMPDIR:?}/clickhouse-${1:?}/.restored" ]]; then
  exit 1
fi
exec 3<>"/dev/tcp/127.0.0.1/${1:?ClickHouse HTTP port}"
printf 'GET /ping HTTP/1.0\r\n\r\n' >&3
read -r -t 1 status <&3
[[ $status == HTTP/1.[01]\ 200* ]]
