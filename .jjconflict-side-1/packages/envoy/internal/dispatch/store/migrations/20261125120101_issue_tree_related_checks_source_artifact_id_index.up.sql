-- pgmigrate:non-transactional
-- replaces: 20261125120101_issue_tree_related_checks_source_artifact_id_index.up.sql sha256:cf841b04930f37532d99eb5f1b715dfaf6140a4c959738eeb1c26c09d3d8d81a
-- replaces: 20261125120101_issue_tree_related_checks_source_artifact_id_index.up.sql sha256:d2dd5946036f794e992d9c2a7e9c2752232aef2b3c3f269a61ee85f6df61bfec
-- 20261125120101_issue_tree_related_checks_source_artifact_id_index.up.sql - the related-item
-- checks of a project document's ask or decision block, by that document.
create index concurrently if not exists related_checks_source_artifact_id
    on related_checks (source_artifact_id);
