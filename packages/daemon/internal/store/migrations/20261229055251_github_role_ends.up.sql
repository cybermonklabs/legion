-- This table holds GitHub role steps that the daemon must retire in Cipher.
--
-- It carries no way back. Earlier daemons do not read or write this table.
-- Pending retirements stay available to a daemon that can send them.
create table github_role_ends (
    project text not null,
    enrollment uuid not null,
    step text not null,
    primary key (project, enrollment, step)
);
