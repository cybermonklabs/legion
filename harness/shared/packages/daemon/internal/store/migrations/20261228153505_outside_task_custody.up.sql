-- The old keys assume that the original issue owns every task run.
-- This migration carries no way back because a single original issue can now
-- have attempts under several executing teams.

alter table task_take_requests add column team_run uuid;
update task_take_requests r set team_run = c.team_run from task_issue_custody c where c.issue = r.issue;
alter table task_take_requests
    drop constraint task_take_requests_issue_fkey,
    drop constraint task_take_requests_pkey,
    alter column team_run set not null,
    add foreign key (team_run) references task_issue_custody(team_run) on delete cascade,
    add primary key (issue, task_key, team_run, readiness_revision);
drop index unconfirmed_task_take;
create unique index unconfirmed_task_take on task_take_requests (issue, task_key, team_run) where attempt is null and not refused;

alter table task_agent_launches add column team_run uuid;
update task_agent_launches l set team_run = c.team_run from task_issue_custody c where c.issue = l.issue;
alter table task_agent_launches
    drop constraint task_agent_launches_issue_fkey,
    alter column team_run set not null,
    add foreign key (team_run) references task_issue_custody(team_run) on delete cascade;

create index task_agent_launches_of_team on task_agent_launches (team_run, issue) where ended_at is null;
