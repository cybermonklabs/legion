# one snapshot of what a new pod needs; no logs, no checkouts, no copies of production's data
set -e; B=/legion/scratch/tmp/plan7179.2aKQ; W=$B/snap/w2; rm -rf "$B/snap/w2"; mkdir -p $W/out/kernel $W/out/v187/count/src $W/out/v187/rehearsal $W/planreview
cd $B/out
find kernel -maxdepth 1 -type f \( -name '*.py' -o -name '*.sh' -o -name '*.marshal' -o -name '*.dis.txt' -o -name '*.md' \) -size -900k -exec cp -t $W/out/kernel {} +
find v187 -maxdepth 1 -type f \( -name '*.py' -o -name '*.sh' -o -name '*.md' -o -name 'plan-cur.txt' -o -name 'plan-v196.txt' -o -name 'verif-cur.txt' -o -name 'spec-cur.txt' -o -name 'pace-*.txt' \) -size -3M -exec cp -t $W/out/v187 {} +
find v187/count -maxdepth 1 -type f \( -name '*.py' -o -name '*.sh' -o -name 'result-*.txt' \) -exec cp -t $W/out/v187/count {} +
cp -r v187/count/src/. $W/out/v187/count/src/ ; find v187/rehearsal -maxdepth 1 -type f -size -900k -exec cp -t $W/out/v187/rehearsal {} +
find . -maxdepth 1 -type f \( -name '*.md' -o -name '*.py' -o -name '*.sh' \) -size -900k -exec cp -t $W/out {} +
cd /legion/scratch/tmp/planreview31.98j1i1he; find . -maxdepth 1 -type f \( -name '*.py' -o -name '*.sh' -o -name '*v19[6-9]*' \) -size -3M -exec cp -t $W/planreview {} +
cd $W; find . -name __pycache__ -prune -exec rm -rf {} +; find . -type f | wc -l; du -sm .; find . -type f -size +800k | head
