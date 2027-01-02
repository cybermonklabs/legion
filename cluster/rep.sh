#!/usr/bin/env bash
# rep.sh <name>: build and vet the daemon at the head of dsrc
cd /legion/scratch/tmp/pcw/build
c=$(git -C ../dsrc rev-parse HEAD)
BODY=body-plain.sh CPUS=30 CPU_REQUEST=16 MEM=64Gi ./submit.sh "$1" "$c" empty.patch CMD="$(cat "${2:-rep.cmd}")" 2>&1 | grep -m1 legion-rt && ./watch.sh "$1" | head -3
tail -${TAILN:-45} "runs/$1/art/out/cmd.log"
