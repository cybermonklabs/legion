# cycle.sh, for one look: each small Job names every table that its server's past-time reads scan, at its own head. It changes no table of Dispatch.
[ ! -e /work/tmp/state/diag8 ] || exit 0; touch /work/tmp/state/diag8
sed '/^ready || {/,$d' /work/tmp/live/full.sh > /work/tmp/full-functions.sh; . /work/tmp/full-functions.sh
B=$REF; F=6; T=$N-${H:0:8}-f6; RP=$O/replay-$N-f6.json; R=Z_REPLAY=$RP; M=$O/$T-matrix.jsonl
if [ "${WAYS:-}" = par ]; then echo par > $S/CHOSEN-$T; [ -s $M ] || do_matrix 2>&1 | grep -a 'PROVES\|FACTS\|unbound' | cut -c1-300; s=par p=18202; else s=rank p=18203; fi
T=$T-look; if [ ! -s $M ]; then echo "NAMED DIAG8 there is no matrix"; else serve $s $s $p $R && python3 $L/relations.py $p "$(dsn)" $M $RP 2>&1 | sed "s/^/NAMED DIAG8 $s /" | cut -c1-600; down; fi; echo "NAMED DIAG END8"; exit 0
