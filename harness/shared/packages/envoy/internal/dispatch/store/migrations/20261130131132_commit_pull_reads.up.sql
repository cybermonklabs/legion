-- 20261130131132_commit_pull_reads.up.sql
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:67d1511b96aa4942629d3910b55b960e232e5cdaef12cb79e259b3f17355cd86
--
-- This table was intended to share GitHub read deadlines for repository-and-commit pairs across
-- processes, so replicas would not each repeat the read. Application SQL does not use it.
-- Results reads use the process-local delivery.CommitPullReads cache; its claims bound answer
-- application within one process, not speculative GitHub fetches.
--
-- In the intended table-backed protocol:
--   repo        the repository under the name its caller resolved.
--   sha         the commit.
--   not_before  the deadline before which another read of the pair would be refused. A row
--               whose deadline had passed would refuse nothing.
--   answered    whether the claim's read had stored GitHub's answer about the commit. A new
--               claim would set it false, as it would remain while the read was under way or
--               if the read failed at GitHub or stopped with its process.
--
--   commit_pull_reads_not_before  intended to find rows whose deadlines had passed.
--
-- Until a later release removed it, the boot's repository-rename pass rewrote `repo` to the new
-- name after deleting colliding rows under old names.
--
-- A new table the release before this migration neither reads nor writes, so the two roll side by
-- side (`internal/dispatch/store/README.md`).
-- Rolling back past this migration is an image
-- rollback alone.
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:efef7bf92ad6af22dcf90b6889dc5541d2a21d76c4a7be68e30cc2eec79812f7
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:79c7e546f39337988ae3529905d511ffc90269d51319b611e60f87cd843bdaeb
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:1de731f8a697050d353b9136c4fb06b0b3480ab063a60a91b1d27da917f6ef51
-- replaces: 20261130131132_commit_pull_reads.up.sql sha256:0259595f20d4d59207ea37e698857ff7a237b6b264a6004b4acebd1ecec0c19b
create table commit_pull_reads (
    repo text not null,
    sha text not null,
    not_before timestamptz not null,
    answered boolean not null default false,
    primary key (repo, sha)
);

create index commit_pull_reads_not_before on commit_pull_reads (not_before);
