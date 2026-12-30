#!/usr/bin/env bash
# pods-read.sh <run>: decrypts a pod run's evidence once and prints its cases.
umask 077; cd /legion/scratch/tmp; P=/legion/scratch/tmp/infra8612-private-raw.CDPjHu0Y; R=$1; D=$P/pods-$R
if [ ! -d $D/raw ]; then rm -rf "$D"; mkdir -m 700 $D; id=$(gh api repos/cybermonklabs/legion/actions/runs/$R/artifacts --jq '[.artifacts[]|select(.name|endswith("-pods"))][0].id'); gh api repos/cybermonklabs/legion/actions/artifacts/$id/zip > $D/a.zip; unzip -qo $D/a.zip -d $D/public; uvx --quiet --from pyrage python -I tester/later/container-decrypt.py "$P/identity.txt" $D/public/raw-evidence.tar.gz.age $D/raw.tar.gz; mkdir $D/raw; tar -xzf $D/raw.tar.gz -C $D/raw --no-same-owner --wildcards '*.log' '*.txt' '*.json' '*.jsonl'; rm $D/raw.tar.gz; fi
cut -c1-160 $D/raw/final-pods/cases.txt
