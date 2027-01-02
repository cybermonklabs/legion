l=$1; o=$2; s=$3
echo "lines: $(grep -c "^SIX " $l), all six answered in $(grep -c "^SIX .*map\[ok:6\]" $l)"; grep "^SIX " $l | grep -v "map\[ok:6\]" | cut -c1-220
grep "^SIXPEAKS" $l | awk '{if ($5>r[$3]) {r[$3]=$5; k[$3]=$2} if ($7>w[$3]) {w[$3]=$7; l[$3]=$2} n[$3]++} END{for (s in r) print s" KB: "n[s]" kinds, highest heap read "r[s]" ("k[s]") write "w[s]" ("l[s]")"}'
grep "^SIX " $l | sed -E 's/ +/ /g' | awk '{for(i=1;i<=NF;i++) if ($i=="took") print $(i+1), $2, $3, $5}' | grep -v "[0-9]ms" | sort -rn | sed -n 1,10p
grep "^SEVEN" $l | cut -c1-330; python3 -I greedy.py $l $s; tail -1 $o | cut -c1-170
