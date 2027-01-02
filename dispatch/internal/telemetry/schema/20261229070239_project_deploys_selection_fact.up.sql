-- events.project_deploys reads each deploy's selection fact, so current names the row the write
-- left current, not the greatest (deployed_at, deploy_id) of the program.
--
-- A deploy.written payload carries a boolean current: true when, after that write, the pair's
-- current pointer names this row, and false otherwise. A payload written before the member existed
-- carries none, and counts as selected. So of the deploys of a repository and program a project
-- holds, current_id is the greatest (deployed_at, deploy_id) of the rows whose newest payload does
-- not say current false; a stored row can hold the newest deployed_at or the greatest deploy_id and
-- be history all the same. Where no row of a program is selected, none of its rows is current.
--
-- The columns, the rows and the twin events.project_deploys_public are the ones
-- 20261222073103_project_deploys makes: the twin reads this view as its definer, and legion_reader
-- reads the twin alone. REFERENCE.md says what each view answers and what each column holds.
--
-- The one statement is a CREATE OR REPLACE VIEW, which can run again and keeps the grants.
CREATE OR REPLACE VIEW events.project_deploys
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, d.1 AS deploy_id, repo, program, d.2 AS commit_sha, d.3 AS deployed_at, d.4 AS source, d.5 AS run_id,
    d.6 AS run_attempt, d.7 AS url, d.8 AS recorded_at, d.9 AS recorded_by, d.10 AS generation, d.11 AS image_digest,
    d.12 AS config_fingerprint, d.13 AS written_at, d.14 AS event_id, toUInt8(d.1 = current_id) AS current
FROM (
    SELECT project, repo, program,
        groupArray(CAST((deploy_id, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by,
                generation, image_digest, config_fingerprint, written_at, last_event_id)
            AS Tuple(UInt64, String, DateTime64(6, 'UTC'), String, Nullable(UInt64), Nullable(UInt32), String,
                DateTime64(6, 'UTC'), String, Nullable(UInt64), Nullable(String), Nullable(String), DateTime64(3, 'UTC'), UInt64))) AS deploys,
        argMaxIf(deploy_id, (deployed_at, deploy_id), selected) AS current_id
    FROM (
        SELECT project, JSONExtractUInt(payload, 'id') AS deploy_id,
            argMax(payload, event_id) AS last_payload,
            max(event_id) AS last_event_id,
            argMax(issued_at, event_id) AS written_at,
            JSONExtractString(last_payload, 'repo') AS repo,
            JSONExtractString(last_payload, 'program') AS program,
            JSONExtractString(last_payload, 'commit') AS commit_sha,
            parseDateTime64BestEffort(JSONExtractString(last_payload, 'deployed_at'), 6, 'UTC') AS deployed_at,
            JSONExtractString(last_payload, 'source') AS source,
            JSONExtract(last_payload, 'run_id', 'Nullable(UInt64)') AS run_id,
            JSONExtract(last_payload, 'run_attempt', 'Nullable(UInt32)') AS run_attempt,
            JSONExtractString(last_payload, 'url') AS url,
            parseDateTime64BestEffort(JSONExtractString(last_payload, 'recorded_at'), 6, 'UTC') AS recorded_at,
            concat(JSONExtractString(last_payload, 'recorded_by', 'kind'), ':', JSONExtractString(last_payload, 'recorded_by', 'id'))
                AS recorded_by,
            JSONExtract(last_payload, 'generation', 'Nullable(UInt64)') AS generation,
            JSONExtract(last_payload, 'image_digest', 'Nullable(String)') AS image_digest,
            JSONExtract(last_payload, 'config_fingerprint', 'Nullable(String)') AS config_fingerprint,
            (NOT JSONHas(last_payload, 'current') OR JSONExtractBool(last_payload, 'current')) AS selected
        FROM events.dispatch_events FINAL
        WHERE issue_key = '' AND type = 'deploy.written'
        GROUP BY project, deploy_id
    )
    GROUP BY project, repo, program
)
ARRAY JOIN deploys AS d;
