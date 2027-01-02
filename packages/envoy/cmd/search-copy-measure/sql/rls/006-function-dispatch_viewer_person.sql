CREATE FUNCTION public.dispatch_viewer_person() RETURNS text
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$ select nullif(current_setting('dispatch.viewer_person', true), '') $$;