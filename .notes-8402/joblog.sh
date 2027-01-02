run=$1 part=$2 out=$TMPDIR/engine-probe/$3
cd /tmp
for try in 1 2 3 4 5; do
  [ -s "$out.jobs" ] || legion gh api "repos/cybermonklabs/legion/actions/runs/$run/jobs" --jq '.jobs[]|[.id,.name,.conclusion]|@tsv' > "$out.jobs" 2>/dev/null
  j=$(grep -F "$part" "$out.jobs" | sed -n 1p | cut -f1)
  [ -n "$j" ] && legion gh api --allow-escape-sequences "repos/cybermonklabs/legion/actions/jobs/$j/logs" > "$out.raw" 2>/dev/null && [ -s "$out.raw" ] && break
  sleep 3
done
sed -E 's/^[0-9T:.Z-]+ //; s/\x1b\[[0-9;]*m//g' "$out.raw" > "$out.txt" && rm -f "$out.raw"; wc -l "$out.txt"
