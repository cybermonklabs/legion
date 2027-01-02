CREATE FUNCTION public.dispatch_viewer_open() RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$ select coalesce(current_setting('dispatch.viewer_open', true) = 'true', false) $$;