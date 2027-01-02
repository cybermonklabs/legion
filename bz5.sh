# bz5.sh: set a runs alone; z17 carries every other set in one launcher call (z17), and the others start nothing
case $1 in a17) exec bash bz5one.sh "$@";; z17) ;; *) echo "exit 0, part of z17" > $1.log; echo "$1 part of z17"; exit 0;; esac
export LEGION_REMOTE_TEST_SRC_BUNDLE=off; cd /legion/scratch/tmp/sc; A=(); while read -r l; do A+=(--bazel "$l"); done < labels-all.txt
go() { "$LEGION_REMOTE_TEST" --ref "$C" "${A[@]}" "$@" --deadline 14400 --out z17.txt --tail 60 --title "INFRA-10507 all sets" > z17.log 2>&1; }
C=$2; go --cpus 30 --cpu-request 28 --mem 96Gi --work-disk 192Gi; rc=$?
[ $rc = 64 ] && { cp z17.log z17.log.try1; go --cpus 16 --cpu-request 14 --mem 48Gi --work-disk 96Gi; rc=$?; }
echo "z17 (all sets) exit $rc"; grep -E '^(//|FAIL|--- FAIL|Executed|ERROR)|FAILED|not tested' z17.txt | sort -u | cut -c1-240 | tail -300
