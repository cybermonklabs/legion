set -eu
S=$TMPDIR/impl10588.n5Bp; C=$TMPDIR/control10588
for n in 1 2; do
  python3 -I $S/proof/mutate.py "$C" $n
  (cd $C/packages/dispatch && bun run build:web > $S/build-control$n.log 2>&1; echo "control $n: $?")
  rm -rf "$S/dist-control$n"; cp -r "$C/packages/dispatch/web/dist" "$S/dist-control$n"
done
date -u +%H:%M
