# told.sh <name>...: ends when one of these Jobs is over, and prints its result lines
cd /legion/scratch/tmp/impl9
while :; do for n in "$@"; do [ -f $n.end ] && { echo "ENDED $n $(cat $n.end)"; grep -a '^Executed\|^//.*\(FAILED\|TIMEOUT\)\|^RESULT\|^ALL RUNS\|exit [0-9]\|^vet:\|--- FAIL' $n.pod | cut -c1-220 | tail -40; exit 0; }; done; sleep 10; done
