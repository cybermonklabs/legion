#!/bin/sh
set -eu
exec /opt/legion/bin/harness-runtime claude -- "$@"
