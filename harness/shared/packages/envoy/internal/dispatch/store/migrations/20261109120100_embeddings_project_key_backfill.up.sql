-- replaces: 20261109120100_embeddings_project_key_backfill.up.sql sha256:a145ac80d7d373301fdcb7b36a05e55ff612c099a6630fef3dc7a89c68d6e9d0
-- replaces: 20261109120100_embeddings_project_key_backfill.up.sql sha256:c8e12a0103520cd6f4d2e5b77b6219e3faaf89471e5edf60ae55fe6636b813a1
-- replaces: 20261109120100_embeddings_project_key_backfill.up.sql sha256:a268845c29b04c35fecfa024f14fe8cf2921931c0101c4805aaf6315a19151ad
-- replaces: 20261109120100_embeddings_project_key_backfill.up.sql sha256:878b67e8301c0213a4e0e7524f7546d442b4a3556e7f7d31a37897b3ed1e239b
create table embeddings_project_key_backfill (
  singleton boolean primary key default true check (singleton),
  kind text not null default '',
  id text not null default '',
  done boolean not null default false
);
insert into embeddings_project_key_backfill default values;
