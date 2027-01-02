# Usage: observe.sh <directory that will hold record-0> <output>
# One line a second: time before and after the answer (ns), last number and count of the mailbox stream, 1 where somebody
# answers the read service's calls and 0 where NATS says that nobody does, sizes of messages.tsv, returns.tsv, sent.tsv.
dir=$1 out=$2
now() { local t=${EPOCHREALTIME/[.,]/}; echo "${t}000"; }
size() { stat -c %s "$dir/record-0/$1" 2>/dev/null || echo 0; }
servers() { local c; for c in /proc/[0-9]*/cmdline; do tr '\0' '\n' <"$c" 2>/dev/null | sed -n 's/^-servers=//p'; done | head -n1; }
echo "before_ns after_ns last_seq messages listens messages_size returns_size sent_size" >"$out"
while :; do
	url=$(servers); url=${url%%,*}; url=${url#nats://}
	if [ -z "$url" ] || ! exec 3<>"/dev/tcp/${url%:*}/${url##*:}"; then sleep 1; continue; fi 2>/dev/null
	printf 'CONNECT {"verbose":false,"pedantic":false,"headers":true,"no_responders":true,"lang":"sh","version":"0","protocol":1,"name":"observer"}\r\nSUB _INBOX.observer.* 1\r\n' >&3 || continue
	n=0
	while :; do
		n=$((n + 1)) from=$(now) last= count= listens=1
		printf 'PUB envoy.catchup.v1.refuse.session.observer.observer _INBOX.observer.r%s 0\r\n\r\nPUB $JS.API.STREAM.INFO.ENVOY_MAILBOXES _INBOX.observer.s%s 0\r\n\r\n' "$n" "$n" >&3 2>/dev/null || break
		while IFS= read -r -t 5 line <&3; do
			case $line in
			PING*) printf 'PONG\r\n' >&3 ;;
			*'NATS/1.0 503'*) listens=0 ;;
			*'"last_seq":'*)
				last=${line#*\"last_seq\":} last=${last%%[!0-9]*}
				count=${line#*\"state\":\{\"messages\":} count=${count%%[!0-9]*}
				break ;;
			-ERR*) echo "# $line" >>"$out" ;;
			esac
		done
		[ -n "$last" ] || break
		echo "$from $(now) $last $count $listens $(size messages.tsv) $(size returns.tsv) $(size sent.tsv)" >>"$out"
		sleep 1
	done
	exec 3>&-
done
