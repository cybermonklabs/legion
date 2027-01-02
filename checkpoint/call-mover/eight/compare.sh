# compare.sh [<run>...]: writes remote/mover30-c<run>.full.sh, the whole comparison of a piece's folders; it runs beside ci
. "$(dirname "$0")/names.sh"; cd $E; R=$E/../run
held() { echo "base64 -d <<'END_OF_FILE' | xz -d > \$TMPDIR/$1"; xz -9e -c $2 | base64 -w 4000; echo END_OF_FILE; }
get() { python3 -I -c "import json,sys; v=json.load(open('$E/piece-$1.json'))['$2']; print(' '.join(v) if isinstance(v,list) else v)"; }
[ $# -gt 0 ] || set -- $(cut -d' ' -f1 runs.txt); : > empty
for run in "$@"; do
  read -r _ n control folders < <(grep "^$run " runs.txt); [ "$control" = - ] && control=; extra=empty; M=$(get $n main); before=$(get $n before); tree=$(get $n tree)
  case "$folders" in *+) extra=only-$n.txt; folders=${folders% +};; esac
  tested=$(for f in $folders; do case " $(get $n folders) " in *" $f "*) echo $f;; esac; done | paste -sd' ')
  [ -n "$tested$(cat $extra 2>/dev/null)" ] || { echo "c$run: nothing to compare"; continue; }
  [ touched-$n.txt -nt piece-$n.json ] || { python3 -I touched.py $W $before $tree touched-$n.txt | tail -1 | cut -c1-300; python3 -I only.py $W $before $tree only-$n.txt $(get $n folders) > only-$n.log; }
  out=$TMPDIR/remote/mover30-c$run.full.sh
  { cat $R/head.sh; held earlier.patch earlier-$n.patch; held piece.patch piece-$n.patch; held recorder.go $W/tools/routecalls/recorder.go.txt; held compare.py $W/tools/routecalls/compare.py; held requests.py requests.py; held only.txt $extra; held reached.txt touched-$n.txt
    sed "s#@FOLDERS@##g; s#@TESTED@#$tested#g; s#@CONTROL@#$control#g; s#@BARE@##g; s#@PARENT_TREE@#$before#g; s#@PIECE_TREE@#$tree#g; s#@N@#$n#g; s#@MOVED@#0#g" compare-body.sh; } > $out
  bash -n $out && echo "mover30-c$run, piece $n, [$tested] extra $(grep -c . $extra): $(wc -c < $out) bytes, placeholders left $(grep -c '@[A-Z_]*@' $out)"
done
