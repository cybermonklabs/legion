CREATE FUNCTION public.dispatch_request_role() RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$ select 'dispatch_app' in (current_user, session_user, current_setting('role', true)) $$;