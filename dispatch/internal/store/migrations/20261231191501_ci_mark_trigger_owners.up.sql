-- 20261231191501_ci_mark_trigger_owners.up.sql - a CI fact marks the issues of its pull request as the owner.
--
-- 20261231191500_check_states_owed_ci replaces two functions of 20261229080516_server_work_trigger_owners without the
-- owner's rights. PUBLIC keeps no right on them, since a replaced function keeps its grants.
-- check_states_owe_ci and check_states_owe_ci_pull_request keep the caller's rights, as check_states_owe does, so a request
-- cannot owe work by calling them.
alter function public.check_states_owe_pull_request(text, integer) security definer;
alter function public.check_states_owe_pull_request(text, integer) set search_path = pg_catalog, public, pg_temp;
alter function public.ci_check_map_heads_owe() security definer;
alter function public.ci_check_map_heads_owe() set search_path = pg_catalog, public, pg_temp;
