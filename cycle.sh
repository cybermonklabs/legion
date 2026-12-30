# cycle.sh, for one look: each small Job names the empty tables that its servers have scanned, and how often. It changes nothing.
S=/work/tmp/state; [ ! -e $S/diag4 ] || exit 0; touch $S/diag4
D="$(python3 -c 'import os,urllib.parse as u; p=u.urlsplit(os.environ["DISPATCH_TEST_DATABASE_URL"]); print(u.urlunsplit(p._replace(path="/z_kept_Rs")))')"
psql "$D" -XAtq -c "select 'NAMED DIAG SCANS ${WAYS:-} ' || relname || ' ' || coalesce(seq_scan, 0) || ' whole, ' || coalesce(idx_scan, 0) || ' by index' from pg_stat_user_tables where schemaname = 'public' and coalesce(seq_scan, 0) + coalesce(idx_scan, 0) > 20 and (xpath('/row/n/text()', query_to_xml(format('select count(*) as n from public.%I', relname), false, true, '')))[1]::text = '0' order by coalesce(seq_scan, 0) + coalesce(idx_scan, 0) desc" 2>&1
echo "NAMED DIAG END4 ${WAYS:-}"; exit 0
