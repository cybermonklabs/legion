# cycle.sh, for one look: whole and narrowed vectors side by side, on two copies of the database whose load has passed.
[ ! -e /work/tmp/state/look4 ] || exit 0; touch /work/tmp/state/look4; rm -f /work/tmp/state/OVER-* /work/tmp/state/*-load*
sed '/^ready || {/,$d' /work/tmp/live/full.sh > /work/tmp/full-functions.sh; . /work/tmp/full-functions.sh
B=$REF; pair() { q postgres -c 'drop database if exists z_look with (force)' > /dev/null 2>&1; q postgres -c "create database z_look template \"z_kept_$N\"" > /dev/null && DSN_MADE="$(at_db z_look)" /work/tmp/bins/marks-rank restore 2>&1 | say $T-pair || return 1
  local d; for d in z_look z_kept_$N; do q $d -c 'vacuum full analyze public.search_text_versions' -c 'vacuum full analyze public.search_text_versions_spec' > /dev/null || return 1; echo "NAMED PAIR $d: $(q $d -c "select count(*) from public.search_text_versions_spec where spec_vector = 'version'") versions narrowed, $(q $d -c "select pg_size_pretty(pg_total_relation_size('public.search_text_versions'))")"; done
  serve whole rank 18203 Z_DB=z_look && serve narrowed rank 18213 || return 1; python3 $L/look.py pair 18203 $RP $O/places-$N.json $O/$T-pair.jsonl 18213 2>&1 | say $T-pair; local c=${PIPESTATUS[0]}; down; emit $O/$T-pair.jsonl; return $c; }
pair; echo "NAMED LOOK ENDS $? $(date -u +%T)"; exit 0
