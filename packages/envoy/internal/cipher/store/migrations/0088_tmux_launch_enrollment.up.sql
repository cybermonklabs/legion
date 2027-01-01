alter table enrollments
    -- squawk-ignore ban-drop-constraint
    drop constraint enrollments_kind_check,
    add constraint enrollments_kind_check check (kind in ('session', 'pod', 'tmux')) not valid;

alter table enrollments add column launch_generation bigint;
alter table enrollments add constraint enrollments_tmux_launch_check check (
    (kind = 'tmux' and launch_generation is not null and launch_generation > 0
        and claim is not null and runtime_id = claim and subject is not null)
    or (kind <> 'tmux' and launch_generation is null)
) not valid;

-- squawk-ignore require-concurrent-index-creation
create unique index enrollments_tmux_claim_generation
    on enrollments (claim, launch_generation desc) where kind = 'tmux';
-- squawk-ignore require-concurrent-index-creation
create unique index enrollments_tmux_launch_key
    on enrollments (thumbprint) where kind = 'tmux';
