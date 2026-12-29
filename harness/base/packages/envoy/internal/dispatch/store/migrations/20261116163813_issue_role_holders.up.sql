-- replaces: 20261116163813_issue_role_holders.up.sql sha256:49852b66838764e7d3005ae179f5ff5b485c36056ae36f70b178c6de6d53ddfb
-- replaces: 20261116163813_issue_role_holders.up.sql sha256:0e9ada0dfb72410160dcac91053f32321d921ca856c00dd6dbde63801f82fac9
-- replaces: 20261116163813_issue_role_holders.up.sql sha256:74accffd74db82d1cf050d8577b673d74e41da357373d9553368a444bf3cf36e
-- replaces: 20261116163813_issue_role_holders.up.sql sha256:772e21332cb2c41c13470da4f05d7656b8afcbb4ea0a48293a5685608154c832
create table issue_role_holders (
  issue_key text not null references issues(key) on delete cascade,
  role text not null check (role in ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger')),
  session text not null check (btrim(session) <> ''),
  recorded_at timestamptz not null default now(),
  primary key (issue_key, role)
);

-- The results route of a later release reads the role of one session on one issue. The primary
-- key answers nothing about session, and the index also keeps a session to one role of an issue.
-- The table is new and empty, so the index is built with it.
create unique index issue_role_holders_issue_session on issue_role_holders (issue_key, session);
