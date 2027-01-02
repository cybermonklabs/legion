insert into public.key_fills as fill (table_name, started_at, done_at)
  values ('component_facts', now(), now()), ('spec_sources', now(), now()), ('event_write_ids', now(), now()), ('comment_fallback_copies', now(), now()), ('embedding_window_states', now(), now()), ('project_privacy_acks', now(), now())
  on conflict (table_name) do update
    set started_at = coalesce(fill.started_at, excluded.started_at), done_at = coalesce(fill.done_at, excluded.done_at);
