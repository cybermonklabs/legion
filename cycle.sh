# cycle.sh, for one look: the query for production, held to what share.sql counts at one past time after another.
[ ! -e /work/tmp/state/look8 ] || exit 0; touch /work/tmp/state/look8
sed '/^ready || {/,$d' /work/tmp/live/full.sh > /work/tmp/full-functions.sh; . /work/tmp/full-functions.sh
NEW=$(q z_kept_Rs -c "select '''' || max(started_at)::text || '''::timestamptz' from public.search_text_versions where kind = 'issue'"); sed "s/now()/$NEW/g" $L/production-share.sql > $O/production-share.sql; echo "NAMED PRODUCTION'S QUERY on S, now is its newest issue version, $NEW"
q z_kept_Rs -F ' | ' -f $O/production-share.sql | sed 's/^/NAMED P /'; echo "NAMED LOOK ENDS ${PIPESTATUS[0]} $(date -u +%T)"; exit 0
