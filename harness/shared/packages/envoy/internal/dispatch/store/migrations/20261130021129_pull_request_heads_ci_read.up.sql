-- replaces: 20261130021129_pull_request_heads_ci_read.up.sql sha256:1dd0a3e47bcbdb3a58a7caddd4dd8fbaaf473dfeb4204d1b03cceb3f442e46d2
-- replaces: 20261130021129_pull_request_heads_ci_read.up.sql sha256:4cab4367ff3c271612039d1af7c897d7fc871275e73910412a0fe01da70f607e
-- replaces: 20261130021129_pull_request_heads_ci_read.up.sql sha256:99528f361d01aaafb4481e41898e48247e0b98f335d928698f300d027d1f31cf
alter table pull_request_heads add column ci_read_sha text;

create index pull_request_heads_ci_unread on pull_request_heads (event_at, repo, number)
    where state = 'open' and ci_read_sha is distinct from head_sha;
