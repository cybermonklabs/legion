-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:67d1511b96aa4942629d3910b55b960e232e5cdaef12cb79e259b3f17355cd86
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:efef7bf92ad6af22dcf90b6889dc5541d2a21d76c4a7be68e30cc2eec79812f7
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:79c7e546f39337988ae3529905d511ffc90269d51319b611e60f87cd843bdaeb
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:1de731f8a697050d353b9136c4fb06b0b3480ab063a60a91b1d27da917f6ef51
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:0259595f20d4d59207ea37e698857ff7a237b6b264a6004b4acebd1ecec0c19b
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:6c2b90bee2a3c4ed1dfd0277b7d41b5d15abd875b811b4fb143c543e8722da0a
create table commit_pull_reads (
    repo text not null,
    sha text not null,
    not_before timestamptz not null,
    answered boolean not null default false,
    primary key (repo, sha)
);

create index commit_pull_reads_not_before on commit_pull_reads (not_before);
