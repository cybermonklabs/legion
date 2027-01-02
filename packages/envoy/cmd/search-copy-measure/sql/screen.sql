select k.at from unnest($1::text[], $2::text[]) with ordinality as k(kind, id, at)
 where case k.kind
         when 'issue' then exists (select from public.issues seen where seen.key = k.id)
         when 'document' then exists (select from (select (case when pg_input_is_valid(k.id, 'uuid') then (k.id)::uuid end) as id offset 0) seen_key join public.artifacts seen on seen.id = seen_key.id)
         when 'comment' then exists (select from (select (case when pg_input_is_valid(k.id, 'uuid') then (k.id)::uuid end) as id offset 0) seen_key join public.comments seen on seen.id = seen_key.id)
         when 'ask' then exists (select from (select (case when pg_input_is_valid(k.id, 'uuid') then (k.id)::uuid end) as id offset 0) seen_key join public.asks seen on seen.id = seen_key.id)
         when 'message' then exists (select from (select (case when pg_input_is_valid(k.id, 'uuid') then (k.id)::uuid end) as id offset 0) seen_key join public.messages seen on seen.id = seen_key.id)
         else false end