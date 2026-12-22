#!/usr/bin/env bash
# Launches one build-route run: launch-one.sh <commit> <runs-dir> <name> <script> [runner args...]
set -u
S=$1 R=$2 n=$3 scr=$4
shift 4
"$TMPDIR/legion-remote-test.sh" --ref "$S" "$@" --sh "$(cat "$scr")" --out "$R/$n.log" >"$R/$n.runner.txt" 2>&1
echo "exit=$?" >>"$R/$n.runner.txt"
