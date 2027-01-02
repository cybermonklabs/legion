# usage: starttwo.sh <commit> ; c-values-kept in two Jobs of its own, one pair of releases each
cd $TMPDIR/impl9; c=$1
go1() { n=$1; rm -f $n.log $n.client
  "$LEGION_REMOTE_TEST" --ref $c --sh "$2 $(cat two_cmd.sh)" --class build-nosandbox-spot --cpus 12 --mem 24Gi --work-disk 64Gi --keep-job --deadline 5400 --out $PWD/$n.log > $n.client 2>&1 &
  p=$!; while kill -0 $p 2>/dev/null; do grep -q 'attempt 1: pod' $n.client && break; sleep 3; done
  kill -0 $p 2>/dev/null && { kill $p; wait $p 2>/dev/null; }
  echo "$n $(date -u +%T) $(grep -o 'attempt 1: pod [^ ]*' $n.client || tail -3 $n.client | cut -c1-300)"; }
go1 twoa 'F=328134a6d8647e883f0ed6560cbe0c73fed35528 FL=v102.0.0 N=750766b914174612a2bb9614979a54d2dca9f76d NL=v102.6.0;'
go1 twob 'F=4387d391b34da667e8043167521bb1b10d9b7fab FL=v104.0.1 N=856ecea9a76bc10b38b7d02483672c22f0bb335d NL=v107.0.0;'
