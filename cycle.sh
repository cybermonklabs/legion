# cycle.sh, for one look: the comparison of whole and narrowed vectors on the database whose load has passed, after look.py asked a server that had no queries of real words.
[ ! -e /work/tmp/state/look3 ] || exit 0; touch /work/tmp/state/look3; rm -f /work/tmp/state/OVER-* /work/tmp/state/*-load*
sed '/^ready || {/,$d' /work/tmp/live/full.sh > /work/tmp/full-functions.sh; . /work/tmp/full-functions.sh
B=$REF; looked && itsown rank; echo "NAMED LOOK ENDS $? $(date -u +%T)"; exit 0
