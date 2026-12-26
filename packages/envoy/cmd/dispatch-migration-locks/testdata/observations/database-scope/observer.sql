with locks as materialized (
	select l.pid, l.locktype, l.database, l.relation, l.classid, l.objid, l.objsubid, l.virtualxid,
		l.virtualtransaction, l.mode, l.granted, l.waitstart
	from pg_locks l
),
migration as (
	select a.pid, a.xact_start, a.query_start, left(a.query, 256) as query, a.state
	from pg_stat_activity a
	where a.datid = (select oid from pg_database where datname = current_database())
		and a.backend_type = 'client backend'
		and a.pid <> pg_backend_pid()
		and not (a.pid = any(array[38033,38032]::int[]))
		and not (a.pid = any('{}'::int[]))
)
select statement_timestamp(),
	coalesce((select json_agg(m order by m.pid) from migration m), '[]'),
	coalesce((select json_agg(json_build_object('pid', l.pid, 'transaction', l.virtualtransaction,
			'virtualxid', l.virtualxid,
			'locktype', l.locktype, 'relation', l.relation::bigint, 'mode', l.mode, 'granted', l.granted,
			'waitstart', l.waitstart) order by l.pid, l.virtualtransaction, l.locktype, l.relation, l.mode, l.virtualxid)
		from locks l join migration m on m.pid = l.pid
		where (l.locktype = 'virtualxid' and l.granted)
			or (l.locktype = 'relation' and l.relation >= 16384
				and l.database = (select oid from pg_database where datname = current_database()))
			or not l.granted), '[]'),
	coalesce((select json_agg(distinct l.pid) from locks l where l.pid = any('{}'::int[]) and not l.granted), '[]'),
	clock_timestamp()
