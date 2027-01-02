-- A root that Dispatch creates keeps the creation attempt its session/new named. A repeated
-- session/new under the root's key answers the stored attempt, so the Dispatch pod that lost a
-- race to start a run learns which attempt won without reading this table. The attempt is
-- written only in the root's insert; no grant lets the gateway or the executor change it.
alter table sessions add column creation_attempt uuid;
-- Every existing row holds null, so the check skips the scan and holds for each later write.
alter table sessions add constraint sessions_creation_attempt_check
    check (creation_attempt is null or (parent_id is null and create_key is not null
        and creation_attempt <> '00000000-0000-0000-0000-000000000000')) not valid;
