# follow.sh <name>: follows the Job's log into <name>.pod without a gap, and writes <name>.end with the Job's own end
cd /legion/scratch/tmp/impl9; n=$1; M="kubectl --context theorem-multikueue -n builds --request-timeout=20s"
until grep -q 'attempt 1: pod' $n.client 2>/dev/null; do sleep 5; done
p=$(grep -o 'attempt 1: pod [^ ]*' $n.client | tail -1 | cut -d' ' -f4); j=${p%-*}
c=$(grep -o 'placed the Job on the worker [^ ]*' $n.client | tail -1 | sed 's/.* //')
while :; do kubectl --context ${c:-theorem-us-central1} -n builds logs -f -c test $p > $n.new 2>$n.poderr; [ $(wc -c < $n.new) -ge $(wc -c < $n.pod 2>/dev/null || echo 0) ] && cp $n.new $n.pod
  s=$($M get job $j -o jsonpath='{range .status.conditions[?(@.status=="True")]}{.type} {end}' 2>/dev/null)
  case "$s" in *Complete*) echo "$(date -u +%T) Complete" > $n.end; break;; *Failed*) echo "$(date -u +%T) Failed" > $n.end; break;; esac; sleep 4; done
