create table github_role_ends (
    project text not null,
    enrollment uuid not null,
    step text not null,
    primary key (project, enrollment, step)
);
