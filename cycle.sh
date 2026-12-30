# cycle.sh, for one look: the small Job of the path with the table prints the whole difference of its two schemas, and what changed the objects. It changes nothing. Any other Job does nothing.
S=/work/tmp/state; [ "${WAYS:-}" = par ] && [ ! -e $S/diag2 ] || exit 0; touch $S/diag2
echo "NAMED DIAG the whole difference of the schemas"; for f in $O/Rs-*-schema.diff; do grep '^[<>]' $f | cut -c1-330 | sed 's/^/NAMED DIAG /'; done
D="$(python3 -c 'import os,urllib.parse as u; p=u.urlsplit(os.environ["DISPATCH_TEST_DATABASE_URL"]); print(u.urlunsplit(p._replace(path="/z_kept_Rs")))')"
psql "$D" -XAtq -c "select 'NAMED DIAG STATE trigger ' || tgenabled || ' ' || count(*) from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and not tgisinternal group by tgenabled" -c "select 'NAMED DIAG STATE ' || indexrelid::regclass || ' ' || pg_size_pretty(pg_relation_size(indexrelid)) from pg_index where indrelid = 'public.search_items'::regclass"
echo "NAMED DIAG END"; exit 0
