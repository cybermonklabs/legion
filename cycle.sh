# cycle.sh, for one look: how many of the issue versions that a search at each past time reads carry a mark.
[ ! -e /work/tmp/state/look7 ] || exit 0; touch /work/tmp/state/look7
sed '/^ready || {/,$d' /work/tmp/live/full.sh > /work/tmp/full-functions.sh; . /work/tmp/full-functions.sh
python3 $L/aggregates.py $RP $MIX $L/ages.txt $L/share.sql > $O/share.sql && q z_kept_Rs -F '|' -f $O/share.sql > $O/share.txt && python3 $L/share.py $L/ages.txt < $O/share.txt | sed 's/^/NAMED S /'
grep -o "([0-9]*, '[^']*'" $O/share.sql | tr -d "('" | sed 's/^/NAMED CUT /'
echo "NAMED LOOK ENDS $? $(date -u +%T)"; exit 0
