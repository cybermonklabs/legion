-- An attempt owns the plan role it started with so changing the plan cannot
-- change how a replacement session is launched.
--
-- alter table step_starts drop column if exists launch_plan_role;

alter table step_starts add column launch_plan_role jsonb;

-- The selected role is still the one that each open step started with.
update step_starts r
set launch_plan_role = coalesce((
    select jsonb_build_object('Type', p.type, 'Model', p.model, 'Prompt', p.prompt)
    from plan_roles p
    where p.issue = r.issue and p.generation = r.generation and p.role = r.role
), '{}'::jsonb)
from issues i
where i.key = r.issue and i.generation = r.generation
    and r.kind = 'step' and r.run = 'open';
