#!/bin/bash
# times.sh: one line per finished run of the ledger: its name, its last attempt's Job, the Ready
# time and the end of the launcher's watch of that Job, the minutes between them, and the
# launcher's exit; then how many runs of the queue are left.
set -u
D=/legion/scratch/tmp/impl8633s.xL862g/deciding
queue=${1:-$D/queue-step1.txt}
printf 'run\tjob\tready\tended\tminutes\tstatus\n'
grep -P '\tended ' "$D/ledger.tsv" | while IFS=$'\t' read -r at what; do
	name=$(echo "$what" | awk '{print $2}')
	log=$D/logs/$name.launch.log
	[ -f "$log" ] || continue
	job=$(grep -oE '(^| )envoy-harness-[a-z0-9-]+ created ' "$log" | tail -1 | awk '{print $1}')
	ready=$(grep -oE 'Ready [0-9T:-]+Z' "$log" | tail -1 | cut -d' ' -f2)
	ended=$(grep -oE 'the watch of [a-z0-9-]+ ended [a-z]+ at [0-9T:-]+Z' "$log" | tail -1 | awk '{print $NF}')
	status=$(grep -oE '^exit [0-9]+' "$log" | tail -1 | cut -d' ' -f2)
	minutes=
	if [ -n "$ready" ] && [ -n "$ended" ]; then
		minutes=$(( ($(date -d "$ended" +%s) - $(date -d "$ready" +%s)) / 60 ))
	fi
	printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$name" "${job:-none}" "${ready:-}" "${ended:-}" "$minutes" "${status:-}"
done
total=$(grep -c . "$queue")
launched=$(ls "$D"/state/*.launched 2>/dev/null | wc -l)
running=$(ls "$D"/state/*.launching 2>/dev/null | wc -l)
echo "queue $total runs: $((launched - running)) finished, $running running, $((total - launched)) not launched"
