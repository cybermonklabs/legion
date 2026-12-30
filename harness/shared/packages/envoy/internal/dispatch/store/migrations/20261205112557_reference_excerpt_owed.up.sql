-- replaces: 20261205112557_reference_excerpt_owed.up.sql sha256:781a20e23f3965ae69ba3d2358fc11e452e4735a990ab131f0c70767ec0c2446
-- replaces: 20261205112557_reference_excerpt_owed.up.sql sha256:441328fb192353d64044d18eaf2f44de7d5dd05be22b290448e4a59c846667c3
-- replaces: 20261205112557_reference_excerpt_owed.up.sql sha256:b2d5b02587fc426e2043e83a6ee912841ce000070621749ba8b8470712f12af0
create table reference_excerpt_owed (
  artifact_id uuid primary key,
  version integer not null
);

create table server_process_excerpts_owed_by_document (
  instance uuid primary key
);
