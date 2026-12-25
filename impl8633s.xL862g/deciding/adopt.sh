#!/bin/bash
# adopt.sh: finishes the launches whose wrapper subshell of deciding.sh is gone. A launcher whose
# parent is pid 1 has no wrapper to record its end, save its Job and clear its state/*.launching
# mark. This script watches each such launcher until it exits and then does those steps. The exit
# status is not readable for a process that is not its child, so it is taken from the log: the
# launcher prints an error line "loadgen envoy-job: ..." exactly when it fails.
set -u
D=/legion/scratch/tmp/impl8633s.xL862g/deciding
ledger() { printf '%s\t%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" >>"$D/ledger.tsv"; }

finish() { # same rules as deciding.sh's finish
	local name=$1 status=$2 job log=$D/logs/$1.launch.log
	job=$(grep -oE '(^| )envoy-harness-[a-z0-9-]+ created ' "$log" | tail -1 | awk '{print $1}')
	if [ -n "$job" ]; then
		kubectl -n builds get "job/$job" -o json >"$D/jobs/$job.json" 2>"$D/logs/$name.save.err" &&
			kubectl -n builds delete "job/$job" --wait=false >/dev/null 2>>"$D/logs/$name.save.err"
	fi
	if [ "$status" != 0 ] && { grep -q 'the run ends refused' "$log" || ! grep -q ' Ready ' "$log"; }; then
		mv "$log" "$D/logs/$name.launch.$(date -u +%H%M%S).requeued.log"
		rm -f "$D/state/$name.launched"
		ledger "requeue $name job=${job:-none} status=$status (adopted)"
		return
	fi
	ledger "ended $name job=${job:-none} status=$status (adopted) $(grep -E 'the launch ended|the watch of' "$log" | tail -1 | cut -c1-160)"
}

declare -A watched
while :; do
	while read -r pid ppid manifest; do
		[ "$ppid" = 1 ] || continue
		watched[$pid]=$(basename "$manifest" .yaml)
	done < <(ps -eo pid=,ppid=,args= | awk '/loadgen envoy-job launch -manifest/ {print $1, $2, $NF}')
	for pid in "${!watched[@]}"; do
		kill -0 "$pid" 2>/dev/null && continue
		name=${watched[$pid]}
		unset "watched[$pid]"
		status=0
		grep -q '^loadgen envoy-job: ' "$D/logs/$name.launch.log" && status=1
		echo "exit $status (read from the log; the wrapper was gone)" >>"$D/logs/$name.launch.log"
		finish "$name" "$status"
		rm -f "$D/state/$name.launching"
	done
	[ ${#watched[@]} -eq 0 ] && ! ps -eo ppid=,args= | awk '$1==1 && /loadgen envoy-job launch/' | grep -q . && break
	sleep 60
done
ledger "adopt.sh: every orphaned launch is finished"
