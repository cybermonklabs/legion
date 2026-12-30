-- pgmigrate:non-transactional
-- replaces: 20261117100023_delivery_run_jobs_named.up.sql sha256:c128495607cb5e4fd425db5117bf29267b24395aa752982b442605b2c511493e
-- replaces: 20261117100023_delivery_run_jobs_named.up.sql sha256:92ea0dda1f73565730482fe0f4607b56474eef0f2b999cbfdee5ec573810800c
-- replaces: 20261117100023_delivery_run_jobs_named.up.sql sha256:199c7f62d8439e44e73151a328603cbb6e93b0ed1cff9488f180b772fe694035
-- replaces: 20261117100023_delivery_run_jobs_named.up.sql sha256:387f8f67d6471554c12cc133880a046e4ef7f44410f73990e1f3f9d15f5dc825
-- Serves delivery.runJobsNamedForRunsQuery when the Delivery timeline reads production jobs by name.
create index concurrently if not exists delivery_run_jobs_named on delivery_run_jobs (repo, name, run_id)
    include (started_at, completed_at, conclusion, apply_step, apply_step_conclusion);
