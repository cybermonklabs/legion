-- 20261230112930_search_upkeep_functions_closed.up.sql: PUBLIC can call no function that keeps what search has to
-- do after a write.
--
-- The trigger functions among them are left out, here and in the down file: 20261230094000 has closed them, and only its
-- down file may open them again.
--
-- dispatch_app gets the three functions that a request calls itself when it writes the windows of a text
-- (queueWindowsBounded in refs), and the two that the report of search coverage calls (Coverage in embedqueue). Those two
-- keep their caller's rights, so search_upkeep_issue_classes answers a request the keys of the issues that its viewer
-- sees, and no others. No other function needs a right for it: a trigger fires for a writer that may not execute its
-- function, what a function that runs as its owner calls, it calls with the owner's rights, and search_upkeep_try_slots is
-- called by the worker alone, which connects as the owner.
--
-- Only the rights of functions change. That locks no table. A server of the release before calls these functions as their
-- owner, so it serves beside this file, and an image rollback needs nothing.

revoke execute on function public.embedding_windows_enqueue(text, text, jsonb) from public;
revoke execute on function public.search_upkeep_emit_count(text, bigint) from public;
revoke execute on function public.search_upkeep_emit_issue_text(text[]) from public;
revoke execute on function public.search_upkeep_issue_classes(text[]) from public;
revoke execute on function public.search_upkeep_kept_triggers_stand() from public;
revoke execute on function public.search_upkeep_slot(text, text) from public;
revoke execute on function public.search_upkeep_touch_issues(text[]) from public;
revoke execute on function public.search_upkeep_touch_slots(int[]) from public;
revoke execute on function public.search_upkeep_try_slots(int[]) from public;

grant execute on function public.embedding_windows_enqueue(text, text, jsonb) to dispatch_app;
grant execute on function public.search_upkeep_issue_classes(text[]) to dispatch_app;
grant execute on function public.search_upkeep_kept_triggers_stand() to dispatch_app;
grant execute on function public.search_upkeep_slot(text, text) to dispatch_app;
grant execute on function public.search_upkeep_touch_slots(int[]) to dispatch_app;
