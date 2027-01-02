cd /legion/scratch/tmp/impl/judge-prog
for i in $(seq 120); do grep -q 'attempt 1: pod\|cannot' runs/run-all.console 2>/dev/null && break; sleep 5; done
STAT=2 bash tools/shipto.sh judge-prog-p7t4 refs/keep/judge-prog-p7t3 p7/t4 p7t4.txt legion/INFRA-9351.wip-judge-prog-answers-2
bash tools/go18.sh
