-- Run by hand, in one transaction, only after every server of this release is gone: this release reads the
-- two views, and it gives no author, project, login, time or conversation, which the fill puts in. The
-- server of the release before gives each of them and reads the tables, so it needs nothing of this file.
-- Run the down file of 20261230193001 first. The locks are taken together and never waited for.
lock table public.going_requests, public.going_runs, public.graph_nodes, public.graph_tuples
  in access exclusive mode nowait;
drop trigger if exists item_fill on public.going_requests;
drop trigger if exists item_guard_insert on public.going_requests;
drop trigger if exists item_guard_update on public.going_requests;
drop trigger if exists item_fill on public.going_runs;
drop trigger if exists item_guard_insert on public.going_runs;
drop trigger if exists item_guard_update on public.going_runs;
drop trigger if exists interaction_guard_update on public.graph_nodes;
drop trigger if exists interaction_guard_delete on public.graph_nodes;
drop trigger if exists interaction_guard_insert on public.graph_tuples;
drop trigger if exists interaction_guard_update on public.graph_tuples;
drop trigger if exists interaction_guard_delete on public.graph_tuples;
drop function if exists public.graph_tuples_interaction_guard();
drop function if exists public.graph_nodes_interaction_guard();
drop function if exists public.interaction_guard(text);
drop function if exists public.going_runs_guard();
drop function if exists public.going_requests_guard();
drop function if exists public.going_run_guard(uuid);
drop function if exists public.going_request_guard(uuid);
drop function if exists public.going_copies_lock(text, uuid);
drop function if exists public.going_runs_fill();
drop function if exists public.going_requests_fill();
drop function if exists public.going_run_copies(uuid);
drop function if exists public.going_request_copies(uuid);
drop view if exists public.going_request_parts;
drop view if exists public.going_request_facts;
drop view if exists public.going_request_nodes;
delete from public.schema_migrations where version = 20261230193000;
