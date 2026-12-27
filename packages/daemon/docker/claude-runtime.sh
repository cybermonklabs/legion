#!/bin/sh
set -eu
exec /opt/legion/bin/legion harness-runtime claude -- "$@"
