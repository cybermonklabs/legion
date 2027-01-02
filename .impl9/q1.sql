set local statement_timeout = '20s';
\pset format unaligned
\pset tuples_only on
select 'now', now();
select 'undelivered waiting', count(*) filter (where posted_at is null), count(*), max(window_opened_at) from outbox_role_undelivered_notes;
select 'fallback', count(*) filter (where settled_at is null), count(*) from comment_fallback_copies;
select 'anchor fill', done from anchor_artifact_spelling_fill;
select 'stale sweep', done, done_at from meaning_vectors_stale_sweep;
select 'step fill', done from workflow_step_fill;
select 'session fill', count(*), min(filled_at) from session_projects_filled;
select 'write ids', count(*), count(distinct write_id), max(created_at) from event_write_ids;
select 'windows', count(*), max(written_at) from embedding_window_states;
select 'processes', (select count(*) from server_processes), (select count(*) from server_process_search_upkeep), (select count(*) from server_process_session_recording);
select 'fn', p.oid::regprocedure, (select string_agg(n, ',') from unnest(array['embedding_window_states','outbox_role_undelivered_notes','comment_fallback_copies','anchor_artifact_spelling_fill','meaning_vectors_stale_sweep','workflow_step_fill','session_projects_filled','server_process_search_upkeep','server_process_session_recording','event_write_ids','older_seen_at','search_upkeep_off']) n where position(n in d.def) > 0)
 from pg_proc p cross join lateral (select case when p.prokind in ('f','p') then pg_get_functiondef(p.oid) else '' end as def offset 0) d
 where p.pronamespace = 'public'::regnamespace and p.prokind in ('f','p')
   and d.def ~ 'embedding_window_states|outbox_role_undelivered_notes|comment_fallback_copies|anchor_artifact_spelling_fill|meaning_vectors_stale_sweep|workflow_step_fill|session_projects_filled|server_process_search_upkeep|server_process_session_recording|event_write_ids|older_seen_at|search_upkeep_off' order by 2;
select 'trg', c.relname, t.tgname, p.proname from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_proc p on p.oid = t.tgfoid where not t.tgisinternal and c.relname in ('embedding_window_states','outbox_role_undelivered_notes','comment_fallback_copies','anchor_artifact_spelling_fill','meaning_vectors_stale_sweep','workflow_step_fill','session_projects_filled','server_process_search_upkeep','server_process_session_recording','event_write_ids','server_processes','search_upkeep_state') order by 2,3;
select 'older_seen', older_seen_at, marking, activated_at, state.switched from search_upkeep_state cross join lateral (select exists(select from search_upkeep_switched) as switched) state;
