create or replace function public.dispatch_viewer_parties() returns text[]
language sql stable parallel safe
as $$ select array_remove(array['person:' || public.dispatch_viewer_person(), 'conversation:session:' || public.dispatch_viewer_session()], null)
    || array(select 'conversation:project:' || project from unnest((select public.dispatch_viewer_projects())) project) $$;