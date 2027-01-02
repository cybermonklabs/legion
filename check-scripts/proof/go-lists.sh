set -u
S=$TMPDIR/impl10588.n5Bp; cd $S/proof
PROOF_DOC=/projects/LEAN/documents/lists node lists.ts http://127.0.0.1:19851 http://127.0.0.1:34349 $S/lists-head.json 5 > $S/lists-head.log 2>&1; echo "exit $?"
python3 -I show.py $S/lists-head.json 2>&1 | cut -c1-260; date -u +%H:%M
