-- Run it only after the down file of each later migration that turns one of these functions over to its owner: PUBLIC
-- gets EXECUTE back here.
grant execute on function public.issue_role_holders_revise() to public;
grant execute on function public.legion_fence_activation() to public;

delete from public.schema_migrations where version = 20261231163500;
