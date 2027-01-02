# green.sh <n>...: writes remote/mover30-<n>.full.sh, the run that has to be green before piece n opens
. "$(dirname "$0")/names.sh"; cd $E
held() { echo "base64 -d <<'END_OF_FILE' | xz -d > \$TMPDIR/$1"; xz -9e -c $2 | base64 -w 4000; echo END_OF_FILE; }
get() { python3 -I -c "import json,sys; v=json.load(open('$E/piece-$1.json'))['$2']; print(' '.join(v) if isinstance(v,list) else v)"; }
for n in "$@"; do
  M=$(get $n main); before=$(get $n before); tree=$(get $n tree)
  git -C $W diff --binary -U0 $M $before > $E/earlier-$n.patch; git -C $W diff --binary -U0 $before $tree > $E/piece-$n.patch
  out=$TMPDIR/remote/mover30-$n.full.sh; folders=$(get $n folders); tested=$(for f in $folders; do case $f in tests/*) echo $f;; esac; done | paste -sd' ')
  { cat $E/../run/head.sh; held earlier.patch $E/earlier-$n.patch; held piece.patch $E/piece-$n.patch; held tool.patch $E/tool.patch
    sed "s#@FOLDERS@#$folders#; s#@TESTED@#$tested#; s#@PARENT_TREE@#$before#; s#@PIECE_TREE@#$tree#; s#@N@#$n#g; s#@FILES@#$(get $n files | wc -w)#g; s#@MOVED@#$(get $n moved)#g" green-body.sh; } > $out
  bash -n $out && echo "mover30-$n on $M: $(wc -c < $out) bytes, placeholders left $(grep -c '@[A-Z_]*@' $out)"
done
