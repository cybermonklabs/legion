cd /legion/scratch/tmp/impl/judge-prog
for i in $(seq 60); do git -C ../w-lossj rev-parse -q --verify refs/keep/judge-prog-p7t1 >/dev/null && break; sleep 5; done
STAT=12 bash tools/shipto.sh judge-prog-p7t2 refs/keep/judge-prog-p7t1 p7/t2 p7t2.txt legion/INFRA-9351.wip-judge-prog-answers-2
