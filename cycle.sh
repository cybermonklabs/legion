# cycle.sh, for one look: the small Job of the path without the table names each table that its server's past-time reads scan. Any other Job does nothing.
[ "${WAYS:-}" = rank ] && [ ! -e /work/tmp/state/diag6 ] || exit 0; touch /work/tmp/state/diag6
sed '/^ready || {/,$d' /work/tmp/live/full.sh > /work/tmp/full-functions.sh; . /work/tmp/full-functions.sh
F=6; T=$N-${H:0:8}-f6; RP=$O/replay-$N-f6.json; M=$O/$T-matrix.jsonl; T=$T-look
serve rank rank 18203 Z_REPLAY=$RP && python3 $L/relations.py 18203 "$(dsn)" $M $RP 2>&1 | sed 's/^/NAMED DIAG6 /' | cut -c1-600; down; echo "NAMED DIAG END6"; exit 0
