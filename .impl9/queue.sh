# queue.sh <commit> <entry>... ; starts Jobs one after another once the file go exists: bazel:<name of .lab>, sh:<name>:<command file>, two:<a|b>; a client that dies before its pod runs starts once more
cd /legion/scratch/tmp/impl9; c=$1; shift; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
while [ ! -f go ]; do sleep 5; done
start() { n=$1; shift
  for try in 1 2; do rm -f $n.log $n.client $n.end $n.pod
    "$LEGION_REMOTE_TEST" --ref $c "$@" --keep-job --out $PWD/$n.log > $n.client 2>&1 & p=$!
    while kill -0 $p 2>/dev/null; do grep -q 'attempt 1: pod' $n.client && break; sleep 4; done
    grep -q 'attempt 1: pod' $n.client && break; echo "$n try $try: $(tail -2 $n.client | cut -c1-250)"; done
  kill -0 $p 2>/dev/null && { kill $p; wait $p 2>/dev/null; }
  echo "$n $(date -u +%T) $(grep -o 'attempt 1: pod [^ ]*' $n.client)"; echo "$n" >> started; }
BOX="--class build-nosandbox-spot --cpus 12 --mem 24Gi --work-disk 64Gi --deadline 5400"
for e in "$@"; do case $e in
  bazel:k7) start k7 $(sed 's/^/--bazel /' k7.lab) --deadline 7200 --two-builds-previous 750766b914174612a2bb9614979a54d2dca9f76d;;
  bazel:*) n=${e#*:}; start $n $(sed 's/^/--bazel /' $n.lab) --deadline 7200;;
  sh:*) r=${e#*:}; start ${r%%:*} --sh "$(cat ${r#*:})" $BOX;;
  two:a) start twoa --sh "F=328134a6d8647e883f0ed6560cbe0c73fed35528 FL=v102.0.0 N=750766b914174612a2bb9614979a54d2dca9f76d NL=v102.6.0; $(cat two_cmd.sh)" $BOX;;
  two:b) start twob --sh "F=4387d391b34da667e8043167521bb1b10d9b7fab FL=v104.0.1 N=856ecea9a76bc10b38b7d02483672c22f0bb335d NL=v107.0.0; $(cat two_cmd.sh)" $BOX;;
esac; [ -f stopqueue ] && break; done; echo "queue over"
