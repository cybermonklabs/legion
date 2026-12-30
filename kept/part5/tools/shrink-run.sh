#!/bin/bash
# shrink-run.sh <log> <file of jobs, one per line: fault|start|property|seed|samples>
set -uo pipefail
d=/legion/scratch/tmp/p5work; b() { gzip -9 -c "$1" | base64 -w0; }
cmd="mkdir -p /tmp/p /tmp/x /tmp/qh/rust-evaluator-v0.8.0; export QUINT_HOME=/tmp/qh; curl -fsSL -o /tmp/quint https://github.com/quint-co/quint/releases/download/v0.35.0/quint-linux-amd64 && chmod +x /tmp/quint; curl -fsSL 'https://github.com/quint-co/quint/releases/download/evaluator%2Fv0.8.0/quint_evaluator-x86_64-unknown-linux-gnu.tar.gz' | tar xz -C /tmp/qh/rust-evaluator-v0.8.0; echo $(b $d/shrink.py) | base64 -d | gunzip > /tmp/p/shrink.py; echo $(b "$2") | base64 -d | gunzip > /tmp/p/jobs; cd tests/models/way-a; while IFS='|' read -r f s p seed n; do (python3 -I /tmp/p/shrink.py \"\$f\" \"\$s\" \"\$p\" \"\$seed\" \"\$n\" 4 2>&1 | sed \"s/^/[\$f] /\") & done < /tmp/p/jobs; wait"
/legion/scratch/tmp/waya/scripts/rt.sh "$1" --ref "$(cat $d/seeds.commit)" --cpus 14 --mem 40Gi --sh "$cmd"; echo "exit $?"
f=$(grep -o '/legion/scratch/tmp/legion-remote-test-[^ ]*\.log' "$1" | tail -1); cp "$f" "$1.full"; grep -E '^\[' "$1.full" | cut -c1-1500
