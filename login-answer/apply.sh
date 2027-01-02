#!/usr/bin/env bash
# apply.sh: prints the labels of the eight parts of the apply test
for i in 1 2 3 4 5 6 7 8; do echo "//packages/envoy/scripts:airlock_mutants_apply_part_${i}_test"; done
