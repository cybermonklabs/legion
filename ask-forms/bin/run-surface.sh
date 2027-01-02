#!/usr/bin/env bash
# run-surface.sh <head> <base> <log>: registry-surface.sh on the build cluster, with its text in the command
set -uo pipefail
cd "$LEGION_WORKSPACE"
body=$(base64 -w0 "$TMPDIR/af60/bin/registry-surface.sh")
"$LEGION_REMOTE_TEST" --ref "$1" --sh "git fetch -q --no-tags --depth=1 origin $2; s=\$(mktemp) && echo $body | base64 -d > \$s && bash \$s $2" --out "$3.full" > "$3" 2>&1
echo "exit $?"; grep -a '^RESULT' "$3.full" | cut -c1-400
