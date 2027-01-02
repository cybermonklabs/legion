#!/usr/bin/env bash
# go.sh <log> <message> [more push args]: push cap2 and the scripts on the scratch branch, run run4.sh remotely
set -euo pipefail
cd "$TMPDIR/own-rules"; P=an/packages/envoy/internal/dispatch/pmdoc; G=/legion/repos/github.com/cybermonklabs/legion/.git
log=$1 msg=$2; shift 2
tip=$(git --git-dir=$G ls-remote origin refs/heads/infra-8402/own-rules-scratch | cut -f1)
c=$(ALSO=$tip ./push.sh infra-8402/own-rules-scratch 18b283ff099cdb06a54104cfc7af10721701e17c "$msg" cap2=packages/envoy/internal/dispatch/pmdoc $P/recordedblocks=packages/envoy/internal/dispatch/pmdoc/recordedblocks run4.sh=own-rules-scratch/run4.sh broken.sh=own-rules-scratch/broken.sh variants/texts.json=own-rules-scratch/texts.json "$@" | tail -1)
echo "$c" > scratch-now; echo "pushed $c"
"$LEGION_REMOTE_TEST" --ref $c --out $PWD/$log --mem 24Gi --work-disk 48Gi --tail 15 --artifacts /work/res --sh 'bash own-rules-scratch/run4.sh' 2>&1 | grep -v 'legion-remote-test: 0\|^$' | tail -40
