#!/usr/bin/env bash
# fresh.sh: rebuild tree/ of the steps after 1 from main/ with each step's script
cd /legion/scratch/tmp/impl/judge-prog; rm -rf tree2; export TREE=tree2; mkdir tree2
for s in "$@"; do python3 -I tools/$s.py || exit 1; done; gofmt -l tree2
