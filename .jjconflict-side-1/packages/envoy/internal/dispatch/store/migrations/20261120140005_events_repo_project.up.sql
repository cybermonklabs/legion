-- pgmigrate:non-transactional
-- replaces: 20261120140005_events_repo_project.up.sql sha256:eac21cf2ba8e8f1f2f91cb87ddfe0fa6273d4f23b1a8c0031bb7e40a004e4b34
-- replaces: 20261120140005_events_repo_project.up.sql sha256:f65947d90c1e5700351d089225339ba0d22726f53f40497e7b0d512f99882861
-- replaces: 20261120140005_events_repo_project.up.sql sha256:3ac0c6b107c5f36bf4deb0543b86d06ecf254d60050a8925d236a206f00158e4
-- 20261120140005_events_repo_project.up.sql: the concurrent index on events originally built
-- for repository mappings at a cut.
create index concurrently if not exists events_repo_project
    on events (created_at)
    where type = 'settings.repo_project.updated';
