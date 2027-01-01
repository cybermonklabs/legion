# tryends <name>: #17925 on fresh copies of the loaded database. The file <name>.ends names the commit.
# Copy 1: the lane of 5 before the first write of the ends, during it with no pause for busy clients, after it and after a vacuum; then the inserts and the edits.
# Copy 2: the write with its own pause while the lane of 5 runs, then to its end. Limits: longest batch 5 s, trigger 50 ms, wrong ends 0.
endslane() { NO_COPY=1 lane 5 $1 2 ${f}=$(ports 18205); CUT=time python3 $L/replay.py oracle $O/$1.jsonl $O/$N-f$F-exact-filled.jsonl 2>&1 | say "TRY $f | ANSWERS $1:"; python3 $L/rt.py told $RP $O/$1.jsonl 2>&1 | say "TRY $f | $1:"; }
endsmark() { psql "$(dsn)" -Xq -v ON_ERROR_STOP=1 -f $L/ends/first-write.sql > $O/try-$f-$1.txt 2>&1 || echo "NAMED TRY $f | PROVES NOTHING: the state $1 could not be read"; echo "NAMED TRY $f | STATE $1: $(tr -s ' \n' ' ' < $O/try-$f-$1.txt | cut -c1-1100)"; }
endswrite() { DSN_MADE="$(dsn)" Z_PAUSE_AT=$1 timeout 14000 /work/tmp/bins/ends-try > $O/try-$f-write$1.log 2>&1 & pid=$!; }
endsdone() { local c; wait $pid; c=$?; echo "NAMED TRY $f | WRITE with pause at $1 ends $c $(date -u +%T): $(grep -a '^ENDS batches' $O/try-$f-write$1.log | cut -c1-300)"; [ $c = 0 ] || tail -5 $O/try-$f-write$1.log | cut -c1-300 | say "TRY $f |"; grep -aqE '^ENDS batches .* longest batch [0-4]\.[0-9]+ s, 0 over 5 s, error <nil>' $O/try-$f-write$1.log && echo "NAMED TRY $f | HOLDS longest batch 5 s, pause at $1" || echo "NAMED TRY $f | MISSES longest batch 5 s, or the write failed, pause at $1"; return $c; }
tryends() { local f=$1 c p pid; c=$(sed -n 1p /work/tmp/trials/now/$1.ends | tr -d ' \n'); [[ $c =~ ^[0-9a-f]{40}$ ]] || { echo "NAMED TRY $f | REFUSED: it names no full commit"; return 0; }
  local e=/work/tmp/trials/now/$1.ends passes lanes walk DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND; passes=$(sed -n 's/^passes //p' $e); passes=${passes:-1000 2}; lanes=$(sed -n 's/^lanes //p' $e); lanes=${lanes:-yes}; walk=$(sed -n 's/^walk //p' $e); DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND=$(sed -n 's/^wal //p' $e); export DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND  # passes, lanes no, walk yes and wal <bytes a second> are lines of the .ends file
  tree landtry $c > $O/try-$f-tree.log 2>&1 && fillsbuild $f landtry || { echo "NAMED TRY $f | REFUSED: $c does not build"; return 0; }
  for p in $passes; do fresh 2>&1 | say "TRY $f |"; [ ${PIPESTATUS[0]} = 0 ] || { touch $S/dirty; echo "NAMED TRY $f | REFUSED: no fresh copy"; return 0; }
    touch $S/dirty; stand landtry && psql "$(dsn)" -XAtq -v ON_ERROR_STOP=1 -c 'vacuum analyze public.search_text_versions' -c checkpoint || { echo "NAMED TRY $f | REFUSED: the database does not go forward to $c"; break; }
    asked landtry try-$f-warm$p; endsmark before$p; [ ! -x /work/tmp/bins/batch-try ] || DSN_MADE="$(dsn)" timeout 1800 /work/tmp/bins/batch-try 2>&1 | say "TRY $f |"; grep -qx 'write no' $e && continue; twice landtry 18205 Z_OWN_BOUND=1 || { echo "NAMED TRY $f | REFUSED: $c does not serve"; break; }
    [ $lanes = yes ] || down
    [ $p = 2 ] || [ $lanes != yes ] || endslane $T-try-$f-before
    endswrite $p; if [ $lanes = yes ]; then endslane $T-try-$f-during$p; if kill -0 $pid 2> /dev/null; then echo "NAMED TRY $f | the lane during$p ran wholly inside the write"; else echo "NAMED TRY $f | the write ended before the lane during$p did, so that lane is only partly inside it"; fi
    echo "NAMED TRY $f | at the end of the lane during$p: $(psql "$(dsn)" -XAtqc "select count(*) || ' versions have an end' from public.search_text_versions where ended_at <> 'infinity'")"; fi
    endsdone $p; endsmark after$p
    grep -A2 'wrong_ends' $O/try-$f-after$p.txt | grep -qE '^ +0$' && echo "NAMED TRY $f | HOLDS 0 wrong ends, pause at $p" || echo "NAMED TRY $f | MISSES 0 wrong ends, pause at $p"
    [ $p = 1000 ] || { down; continue; }
    [ "$walk" != yes ] || { psql "$(dsn)" -XAtq -c 'update public.search_text_versions_fill set ends_written = false' && Z_WALK=1 endswrite 1000 && endsdone 1000; echo "NAMED TRY $f | WALK of ends that are written already: $(grep -a '^ENDS batches' $O/try-$f-write1000.log | cut -c1-300)"; }
    [ $lanes != yes ] || endslane $T-try-$f-after; psql "$(dsn)" -XAtqc 'vacuum public.search_text_versions'; endsmark vacuumed; [ $lanes != yes ] || endslane $T-try-$f-vacuumed; down
    psql "$(dsn)" -Xq -v out=$O/try-$f-insert-run.sql -f $L/ends/insert-cost.sql > $O/try-$f-insert.txt 2>&1; python3 $L/ends/triggers.py $O/try-$f-insert.txt 2>&1 | say "TRY $f |"
    psql "$(dsn)" -Xq -f $L/ends/edit-cost.sql > $O/try-$f-edit.txt 2>&1; echo "NAMED TRY $f | EDITS end $?"; tail -14 $O/try-$f-edit.txt | cut -c1-260 | say "TRY $f |"; done
  down; rc=0; emit $O/try-$f-insert.txt $O/try-$f-edit.txt; fresh 2>&1 | say "TRY $f |"; echo "NAMED TRY $f | is over $(date -u +%T)"; }
