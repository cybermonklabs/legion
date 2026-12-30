# cycle.sh, for one look: the small Job of the path with the table counts the rows of each table and the state of each trigger. It changes nothing. Any other Job does nothing.
S=/work/tmp/state; [ "${WAYS:-}" = par ] && [ ! -e $S/diag3 ] || exit 0; touch $S/diag3
D="$(python3 -c 'import os,urllib.parse as u; p=u.urlsplit(os.environ["DISPATCH_TEST_DATABASE_URL"]); print(u.urlunsplit(p._replace(path="/z_kept_Rs")))')"
psql "$D" -XAtq -c "select 'NAMED DIAG STATE trigger ' || tgenabled::text || ' ' || count(*) from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and not tgisinternal group by tgenabled" 2>&1
psql "$D" -XAtq -c "select 'NAMED DIAG ROWS ' || string_agg(relname || '=' || (xpath('/row/n/text()', query_to_xml(format('select count(*) as n from public.%I', relname), false, true, '')))[1]::text, ' ' order by relname) from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and relkind in ('r', 'p') and not relispartition group by left(relname, 2) order by left(relname, 2)" 2>&1
echo "NAMED DIAG END3"; exit 0
