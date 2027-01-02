#!/bin/bash
# start46.sh <40-hex commit>: starts my three runs there
H=$1; cd /legion/scratch/tmp/infra9913-rev-clean2 || exit 1; [[ $H =~ ^[0-9a-f]{40}$ ]] || exit 2
for d in j46renew j46clean j46gap; do rm -f $d/all.*; sed -i -E "s/--ref [0-9a-f]{40}/--ref $H/" $d/run.sh; setsid nohup bash $d/run.sh >/dev/null 2>&1 & sleep 1; done; echo started at $H
