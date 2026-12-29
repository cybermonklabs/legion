-- replaces: 0161_delivery_run_warnings.up.sql sha256:f45009cd118cd086276e96536c6b62de7e6e01441235dbb906b4f2344536d0b7
-- replaces: 0161_delivery_run_warnings.up.sql sha256:188ddf542fc624387d82d22b2d545ad28229f7ef1e36b710332cc0813de2b167
-- replaces: 0161_delivery_run_warnings.up.sql sha256:b7537619f40f40038512268aa6244905798d6972ed0169d587a4f0bd0dffc6f2
create table delivery_run_warnings (
    repo text not null,
    run_id bigint not null,
    job_names text[] not null,
    apply_step text not null,
    primary key (repo, run_id, job_names, apply_step)
);
