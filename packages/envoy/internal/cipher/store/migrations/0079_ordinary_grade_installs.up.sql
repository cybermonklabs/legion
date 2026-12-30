create table ordinary_grade_install_bindings (
    run_uuid text primary key check (run_uuid ~ '^[0-9a-f]{32}$'),
    experiment_id text not null,
    mlflow_experiment_id bigint not null check (mlflow_experiment_id > 0),
    repository text not null,
    repository_id bigint not null check (repository_id > 0),
    ref text not null,
    unique (repository_id, ref)
);

create table ordinary_grade_installs (
    admission_id text primary key default gen_random_uuid()::text,
    run_uuid text not null references ordinary_grade_install_bindings (run_uuid),
    operation_id text not null,
    mode text not null,
    repository_id bigint not null check (repository_id > 0),
    event_id bigint not null check (event_id > 0),
    pushed_at timestamptz not null,
    actor jsonb not null,
    install jsonb not null,
    installation_id bigint not null check (installation_id > 0),
    protected_workflow text not null,
    protected_workflow_ref text not null,
    event_type text not null,
    clearance_generation bigint not null,
    unique (run_uuid, operation_id),
    unique (repository_id, event_id),
    check ((mode = 'dedicated_launch' and clearance_generation = 0 and event_type = 'branch_creation')
        or (mode in ('pod_migration', 'owner_migration') and clearance_generation > 0 and event_type = 'push'))
);

create unique index ordinary_grade_installs_maker_request
    on ordinary_grade_installs (operation_id) where mode = 'dedicated_launch';

create index ordinary_grade_installs_latest_push
    on ordinary_grade_installs (run_uuid, pushed_at desc, event_id desc);
