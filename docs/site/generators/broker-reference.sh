#!/usr/bin/env bash
# docs/site/generators/broker-reference.sh <content dir>
#
# Installs the API, configuration and error pages that Bazel generated with cipher-refgen.
set -euo pipefail

content_dir="${1:?usage: broker-reference.sh <content dir>}"
cp -- "${DOCS_BROKER_REFERENCE:?no Bazel-generated broker reference}"/{api,config,errors}.md \
  "$content_dir/broker/reference/"
