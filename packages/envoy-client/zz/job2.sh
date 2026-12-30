D=74,81,94,96,99,100,101,103,104,106,107,115,117,138,144,145,160,161,171,173,190,192,199,200,205,212,214,218,219,268,278,289,290,291,11,18,30,148,149,241
for k in 0 1 2 3 4; do SECONDS=800 bun zz/diff.ts $k 5 1500 80 20001 /tmp/diff$k.jsonl $D > /tmp/diff$k.log 2>&1 & done
bash zz/job1.sh
wait
echo "=== diff"; cat /tmp/diff?.log | tail -20; cat /tmp/diff?.jsonl | cut -c1-2500
