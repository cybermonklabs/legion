-- 20261130131123_pull_request_reads_owed.up.sql
-- replaces: 20261130131123_pull_request_reads_owed.up.sql sha256:080f34d75cf8a42541b5b57aa45bfa943107a02159d9ed961a055e2607246de9
--
-- The pull requests owed a read of GitHub: each one whose stored copy a read of GitHub has not yet
-- answered for.
--
--   repo, number  the pull request, as pull_request_heads names one.
--   reason        why the read is owed: 'failure' where GitHub did not answer (a 5xx, a timeout, a
--                 rate limit, a head write that failed), or where a write no read of GitHub has
--                 the last word on owes it (the triggers of 20261130131124); 'refusal' where GitHub
--                 answered that it cannot give the pull request (a 404 or 410, or a repository the
--                 App cannot read).
--   reads         how many reads of GitHub were made for the owed row.
--   owed_at       when the read was last owed; owing it again moves it and keeps reads.
--   revision      a value of the column's own sequence, new at each owe (an insert, or an update
--                 of the row by another owe). A reader that takes the value before it reads
--                 GitHub, and deletes the row only while it still has that value, keeps every owe
--                 made after its read began, whatever any clock says. A sequence and not a count
--                 of the row: a row deleted and owed again never gets back a revision taken before.
--
-- A row holds no head, no state and no issue. The index pull_request_reads_owed_order holds the
-- rows in the order (reason, reads, owed_at, repo, number): every failure before any refusal, and
-- inside each reason the row read the fewest times first, then the one owed longest.
--
-- A new table and the sequence of its revision, which name no other: the transaction locks only
-- them, which no other session can reach before the commit, and nothing existing is read, locked
-- or rewritten. The release before this migration neither reads nor writes them, so it rolls
-- beside this one (`internal/dispatch/store/README.md`).
-- Rolling back past it is an image rollback alone.
-- replaces: 20261130131123_pull_request_reads_owed.up.sql sha256:59955e31b2683fcc9d439bb472b5c4a1e96cf3ee46490b3a9206b414892f6ae3
create table pull_request_reads_owed (
    repo text not null,
    number integer not null,
    reason text not null check (reason in ('failure', 'refusal')),
    reads integer not null default 0,
    owed_at timestamptz not null default now(),
    revision bigserial,
    primary key (repo, number)
);

create index pull_request_reads_owed_order on pull_request_reads_owed (reason, reads, owed_at, repo, number);
