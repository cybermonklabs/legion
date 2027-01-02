#!/usr/bin/env bash
# run.sh <head> <base> <name> <scratch branch>: shows that a search with DISPATCH_MEANING_VECTOR_ARMS off sends at <head> the
# statements and arguments that it sends at <base>. Both are full hashes of pushed commits. It puts files/ on <head> as one commit
# on scratch/<scratch branch>, whose name has to be new, and runs the test at both in one job on the build cluster, in two
# processes for each side. Result: ../runs/<name>.sum, whose line "<name> exit 0" means that nothing differs. Start it with
#   B=/legion/scratch/tmp/i7284-b-QjxmkX; setsid nohup bash $B/off-check/run.sh <head> <base> <name> <scratch branch> > $B/runs/<name>.sum 2>&1 < /dev/null &
set -u
O=$(cd "$(dirname "$0")" && pwd); B=$(dirname "$O"); A=$1 Q=$2 name=$3 branch=$4
for c in $A $Q; do git -C $B/tk cat-file -e "$c^{commit}" 2>/dev/null || timeout 600 git -C $B/tk fetch -q --filter=blob:none origin "$c" || { echo "NO COMMIT $c"; exit 2; }; done
bash $O/put.sh $A $branch $O/files "test: what a search sends with the arms off" > $B/runs/$name.put 2>&1; H=$(sed -n 's/^put //p' $B/runs/$name.put); [ -n "$H" ] || { echo "NOT PUSHED"; cat $B/runs/$name.put; exit 2; }; echo "$H is the test on $A"
read -r -d '' CMD <<'SH'
set -u
out=/work/out/logs; mkdir -p $out; echo "CPUS $(nproc)"; echo "$CMP" | base64 -d > /tmp/compare.py
run() { : > $out/$1.log; for process in 1 2; do (cd packages/envoy && go test -v -tags testhooks -count=1 -timeout 25m -run '^TestZzOffStatements$' ./internal/dispatch/api/tests/search > $out/$1.$process.log 2>&1); code=$?; echo "===== $1, process $process: test exit $code"; [ $code = 0 ] || red=1; grep -v '^ZT|' $out/$1.$process.log | sed "s/^ZZ|1|/ZZ|$process|/" >> $out/$1.log; grep -a '^ZT|' $out/$1.$process.log >> $out/$1.log; grep -aE '^ *--- |^ok|^FAIL|_test.go:[0-9]+:|^panic|^NULLS' $out/$1.$process.log | grep -v 'cloned from' | cut -c1-400 | head -20; done; }
red=0; run head
git cat-file -e "$Q^{commit}" 2>/dev/null || git fetch -q origin "$Q" || { echo "NO BASE"; exit 9; }
git diff --name-only --diff-filter=A "$Q" HEAD -- packages/envoy | grep -v zz_off > $out/added; echo "files of the head that the base lacks: $(tr '\n' ' ' < $out/added)"; xargs -r rm -f < $out/added
git checkout -q "$Q" -- packages/envoy || exit 9; echo "now differs from the base in: $(git diff --name-only "$Q" -- packages/envoy | tr '\n' ' ')"
run base
echo "===== comparison"; python3 -I /tmp/compare.py $out/head.log $out/base.log > $out/compare.txt 2>&1; code=$?; cut -c1-6000 $out/compare.txt; echo "===== comparison exit $code"; [ $red = 0 ] && exit $code; exit 1
SH
F=/tmp/i7284fast; [ -d $F/legion.git ] && export LEGION_REMOTE_TEST_MIRROR=$F/legion.git TMPDIR=$F/tmp
cd /; "$LEGION_REMOTE_TEST" --ref "$H" --class build-nosandbox-spot --cpus 16 --cpu-request 8 --mem 32Gi --work-disk 60Gi --deadline 4200 --artifacts /work/out --out "$B/runs/$name.log" --sh "Q=$Q CMP=$(base64 -w0 < $O/compare.py)
$CMD" > "$B/runs/$name.out" 2>&1
echo "$name exit $? at $H, base $Q"; grep -ohE '20[0-9]{6}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]+' "$B/runs/$name.out" | sort -u | head -1; sed -n '/^CPUS/,$p' "$B/runs/$name.log" | grep -vE '^go: downloading|^legion-remote-test' | cut -c1-900 | head -400
