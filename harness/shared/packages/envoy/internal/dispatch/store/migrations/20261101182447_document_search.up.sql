-- replaces: 20261101182447_document_search.up.sql sha256:534f28766e534b767ca872828567973a4616a0496e30f407cc95a08e57378e17
-- replaces: 20261101182447_document_search.up.sql sha256:2e1fdfe5dbb7e9f13287d0bf8094bcf85bf91145a4c8fc45f7bf3bb079e5d948
-- replaces: 20261101182447_document_search.up.sql sha256:8fa604915a1c378399c69e9d34d79be5f9f8df050b781fce248374d04d5a8f59
-- replaces: 20261101182447_document_search.up.sql sha256:e7ea01d05918bc2caea2bee6db466d28fb6083a4c2e96dd1313b20c9b9075ea8
-- replaces: 20261101182447_document_search.up.sql sha256:6095fa01d7bbfcda784a65c29573c2b18b1b0614c14d149606a8f9f419cbaeda
create table document_search (
  artifact_id uuid primary key,
  number integer not null,
  created_at timestamptz not null,
  search tsvector not null
);
create index document_search_vector on document_search using gin (search);
