# cycle.sh, for one look: the small Job of the path with the table runs the repaired switch and its comparison on the database on which it failed. Any other Job does nothing.
[ "${WAYS:-}" = par ] && [ ! -e /work/tmp/state/diag5 ] || exit 0; touch /work/tmp/state/diag5
sed '/^ready || {/,$d' /work/tmp/live/full.sh > /work/tmp/full-functions.sh; . /work/tmp/full-functions.sh
echo par > $S/CHOSEN-$T; if switched; then echo "NAMED DIAG5 the switch and its comparison pass"; else echo "NAMED DIAG5 the switch or its comparison fails"; fi; rm -f $S/CHOSEN-$T; echo "NAMED DIAG END5"; exit 0
