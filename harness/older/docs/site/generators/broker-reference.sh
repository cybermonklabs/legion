#!/usr/bin/env bash
set -euo pipefail

content_dir="${1:?usage: broker-reference.sh <content dir>}"
cp -- "${DOCS_BROKER_REFERENCE:?no Bazel-generated broker reference}"/{api,config,errors}.md \
  "$content_dir/broker/reference/"
