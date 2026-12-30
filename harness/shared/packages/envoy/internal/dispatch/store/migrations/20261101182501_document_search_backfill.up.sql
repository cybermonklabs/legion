-- replaces: 20261101182501_document_search_backfill.up.sql sha256:05606645cb093c1367571cad30a50acd7ab30dec9f54cc8f11fba882725ea66c
-- replaces: 20261101182501_document_search_backfill.up.sql sha256:08d2581e95e046ecb174b991a84045ca7a52ce62a560038d08007ccba52df50d
-- replaces: 20261101182501_document_search_backfill.up.sql sha256:d25090c2d9b4857ddb01a0e02ba6dafb31e484075759b65b652e4db80f9bc242
-- replaces: 20261101182501_document_search_backfill.up.sql sha256:bc5ec13047391e181d50673a03636880d8c399c8dd88cb0f963e9f366e498c0d
-- replaces: 20261101182501_document_search_backfill.up.sql sha256:f95afb3c86527eef8a1ea1e058bed18fd8fbc5234e3ebf7b56922ad3ced9b6cf
create table document_search_backfill (
  singleton boolean primary key default true check (singleton),
  artifact_id uuid not null default '00000000-0000-0000-0000-000000000000',
  done boolean not null default false
);
insert into document_search_backfill default values;
