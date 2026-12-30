# cycle.sh, for one look: a sweep that is killed halfway and started again, on the copy whose vectors are whole, against the sweep that nothing stopped; and the sizes of the marks of this database.
[ ! -e /work/tmp/state/look5 ] || exit 0; touch /work/tmp/state/look5; rm -f /work/tmp/state/OVER-* /work/tmp/state/*-load*
sed '/^ready || {/,$d' /work/tmp/live/full.sh > /work/tmp/full-functions.sh; . /work/tmp/full-functions.sh
B=$REF; MD="select md5(string_agg(concat_ws(' ', v.id, v.event_seq, s.spec_vector, s.spec_vector_bytes, s.fill_token = (select token from public.search_text_versions_fill where id = 1), md5(v.search::text)), ',' order by v.id, v.event_seq)) || ' over ' || count(*) || ' versions, ' || count(s.id) || ' marks' from public.search_text_versions v left join public.search_text_versions_spec s on s.id = v.id and s.event_seq = v.event_seq"
kept=z_kept_$N; q() { local db=$1; shift; [ "$db" != $kept ] || db=${INSTEAD:-$kept}; psql "$(at_db $db)" -v ON_ERROR_STOP=1 -At "$@"; }; dsn() { at_db ${INSTEAD:-$kept}; }
killed() { builds rank || return 1; echo "NAMED SMALL S: $(q $kept -f $L/marksizes.sql)"; echo "NAMED KILL the sweep that nothing stopped: $(q $kept -c "$MD")"; INSTEAD=z_look
  echo "NAMED KILL the copy before: $(q $kept -c "$MD")"; DSN_MADE="$(dsn)" /work/tmp/bins/marks-rank > $O/killed.log 2>&1 & local p=$!; sleep 7; kill -9 $p; wait $p 2>/dev/null; echo "NAMED KILL after 7 s the sweep is killed: $(q $kept -c "$MD")"
  narrowed || return 1; echo "NAMED KILL started again, to its end: $(q $kept -c "$MD")"; }
killed; echo "NAMED LOOK ENDS $? $(date -u +%T)"; exit 0
