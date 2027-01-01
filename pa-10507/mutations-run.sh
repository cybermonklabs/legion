#!/bin/bash
set -euo pipefail
cd /legion/scratch/tmp/pa-10507
exec "$LEGION_REMOTE_TEST" --ref "$1" --out "/legion/scratch/tmp/pa-10507/$2.log" --tail 200 --cpus 16 --mem 32Gi --postgres-cpus 8 --class build-nosandbox-spot --deadline 5400 --sh "export MUTATE=$(base64 -w0 mutate.py)
$(cat mutations.sh)"
