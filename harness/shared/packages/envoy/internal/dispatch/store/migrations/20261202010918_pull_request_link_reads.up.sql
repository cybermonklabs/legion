-- replaces: 20261202010918_pull_request_link_reads.up.sql sha256:6653173e572e53d00eec463b7673fb7d67faf6ecfce399c5475dea90eae247a1
-- replaces: 20261202010918_pull_request_link_reads.up.sql sha256:e27bff2f1050546a243340f40be6e3dd6948ddb4c90ca60281f6fe724270508c
-- replaces: 20261202010918_pull_request_link_reads.up.sql sha256:abb7cad41ff8b0915500c1fa76886d6745f76d031349b97e29d0632e1741aec9
-- replaces: 20261202010918_pull_request_link_reads.up.sql sha256:4ff31d982b9b9fc71e75766486bca9b8093fa2515791ecbbf13a68be2ad0e941
-- replaces: 20261202010918_pull_request_link_reads.up.sql sha256:f7eca0bf353f83e1a653f6cc2d78228548f55b3ad726b26d6d1363cae68b54af
create sequence pull_request_link_read_generations;

create table pull_request_link_reads (
    repo text not null,
    number integer not null,
    generation bigint not null,
    due_at timestamptz not null,
    primary key (repo, number)
);

create index pull_request_link_reads_due on pull_request_link_reads (repo, due_at);
