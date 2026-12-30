CREATE TABLE IF NOT EXISTS events.git_merge_repository_projects (
    repository_id UInt64,
    project LowCardinality(String),
    CONSTRAINT identity CHECK repository_id > 0 AND project != '',
    CONSTRAINT on_every_replica CHECK (repository_id > 0) NOT IN (
        SELECT 1 FROM system.replicas
        WHERE database = 'events' AND table = 'git_merge_repository_projects' AND total_replicas != 1
            AND (getSetting('insert_quorum_parallel') OR toUInt64OrZero(toString(getSetting('insert_quorum'))) < greatest(total_replicas, 2)))
) ENGINE = ReplicatedReplacingMergeTree
PARTITION BY repository_id
ORDER BY (repository_id, project);

CREATE TABLE IF NOT EXISTS events.git_merge_fact_versions (
    project LowCardinality(String),
    repository_id UInt64,
    ref String,
    sha String,
    fact_id UUID,
    version String,
    kind LowCardinality(String),
    boundary LowCardinality(String),
    first_parent String,
    pr_state LowCardinality(String),
    pr Nullable(UInt64),
    merged_at Nullable(DateTime64(3, 'UTC')),
    committed_at Nullable(DateTime64(3, 'UTC')),
    proof_rule LowCardinality(String),
    source_run_at Nullable(DateTime64(3, 'UTC')),
    evidence LowCardinality(String),
    files Array(Tuple(
        old_path String,
        new_path String,
        status LowCardinality(String),
        before_count Nullable(UInt32),
        after_count Nullable(UInt32),
        complete UInt8,
        declarations Array(Tuple(
            side LowCardinality(String),
            kind LowCardinality(String),
            name Nullable(String),
            count UInt32)),
        reason LowCardinality(String))),
    content String MATERIALIZED lower(hex(SHA256(toJSONString((project, repository_id, ref, sha, fact_id, version, kind,
        boundary, first_parent, pr_state, pr, merged_at, committed_at, proof_rule, evidence, files))))),
    CONSTRAINT identity CHECK repository_id > 0 AND (startsWith(ref, 'refs/heads/') OR kind = 'conflict') AND sha != ''
        AND version != '' AND proof_rule != '',
    CONSTRAINT kinds CHECK
        (kind = 'merge' AND pr_state = 'matched' AND ifNull(pr, 0) > 0 AND isNotNull(merged_at) AND isNull(committed_at)
            AND boundary IN ('ref_update', 'single_commit', 'merge_commit', 'unproven'))
        OR (kind = 'commit' AND pr_state = 'direct' AND isNull(pr) AND isNull(merged_at) AND isNotNull(committed_at)
            AND boundary = 'push')
        OR kind = 'conflict',
    CONSTRAINT conflicts CHECK kind != 'conflict' OR (ref = '' AND boundary = 'source' AND pr_state = '' AND isNull(pr)
        AND isNull(merged_at) AND isNull(committed_at) AND isNotNull(source_run_at) AND evidence = 'declarations_incomplete'
        AND empty(files)),
    CONSTRAINT compared CHECK (first_parent = '') = (boundary = 'unproven') AND (boundary != 'unproven' OR isNull(source_run_at))
        AND (isNotNull(source_run_at) OR (evidence = 'declarations_incomplete' AND empty(files))),
    CONSTRAINT named CHECK (repository_id, project) IN (
        SELECT repository_id, project FROM events.git_merge_repository_projects SETTINGS select_sequential_consistency = 1)
) ENGINE = ReplicatedMergeTree
PARTITION BY project
ORDER BY (project, repository_id, sha, fact_id);

CREATE TABLE IF NOT EXISTS events.git_merge_publications (
    project LowCardinality(String),
    repo String,
    seq UInt64,
    phase LowCardinality(String),
    version String,
    base_version String,
    run_at DateTime64(3, 'UTC'),
    registration_version UInt32,
    repository_id Nullable(UInt64),
    ref String,
    facts Array(Tuple(fact_id UUID, content String, version String)),
    segments Array(Tuple(
        registration_version UInt32,
        repository_id Nullable(UInt64),
        ref String,
        walk_from_exclusive String,
        tip_inclusive String,
        covered_from DateTime64(3, 'UTC'),
        covered_until DateTime64(3, 'UTC'),
        extended_at Nullable(DateTime64(3, 'UTC')),
        state LowCardinality(String),
        reason LowCardinality(String))),
    CONSTRAINT identity CHECK project != '' AND repo != '' AND repo = lower(repo) AND seq > 0 AND version != ''
        AND version != base_version AND registration_version > 0
        AND (ref = '') = isNull(repository_id) AND (ref = '' OR startsWith(ref, 'refs/heads/')) AND ifNull(repository_id, 1) > 0,
    CONSTRAINT phases CHECK (phase IN ('claim', 'confirm') AND empty(facts) AND empty(segments)) OR (phase = 'commit' AND notEmpty(segments)),
    CONSTRAINT facts_named_once CHECK length(arrayDistinct(facts.fact_id)) = length(facts),
    CONSTRAINT intervals CHECK arrayAll((since, until) -> since < until, segments.covered_from, segments.covered_until)
        AND arrayAll((id, next_id, name, next_name, until, next_since) ->
                (ifNull(id, 0), name) < (ifNull(next_id, 0), next_name)
                OR (ifNull(id, 0) = ifNull(next_id, 0) AND name = next_name AND until = next_since),
            arrayPopBack(segments.repository_id), arrayPopFront(segments.repository_id),
            arrayPopBack(segments.ref), arrayPopFront(segments.ref),
            arrayPopBack(segments.covered_until), arrayPopFront(segments.covered_from)),
    CONSTRAINT proven CHECK arrayAll((status, registered, id, name, anchor, tip, extended) ->
            status != 'complete' OR (ifNull(id, 0) > 0 AND ifNull(id, 0) = ifNull(repository_id, 0) AND name = ref
                AND registered BETWEEN 1 AND registration_version AND anchor != '' AND tip != '' AND isNotNull(extended)),
        segments.state, segments.registration_version, segments.repository_id, segments.ref,
        segments.walk_from_exclusive, segments.tip_inclusive, segments.extended_at),
    CONSTRAINT reasoned CHECK arrayAll((status, code) -> code IN multiIf(
        status = 'complete', [''],
        status = 'partial', ['pull_not_listed', 'merge_off_chain', 'pull_conflict', 'pull_base_unknown', 'commit_unattributed',
            'change_boundary_unknown', 'ref_log_gap', 'ref_log_unsupported'],
        status = 'invalidated', ['history_rewritten', 'repository_id_changed', 'ref_changed', 'ref_recreated',
            'registration_changed', 'late_merge', 'merge_changed', 'merge_missing', 'proof_changed', 'publication_unusable'],
        status = 'unknown', ['repository_unreadable', 'name_not_current', 'registration_ambiguous', 'chain_unreadable',
            'pulls_unreadable', 'pulls_unstable', 'pulls_past_limit', 'ref_log_unreadable', 'proofs_conflict', 'proofs_replicas_differ',
            'proofs_unsupported', 'published_elsewhere'],
        []), segments.state, segments.reason),
    CONSTRAINT named CHECK
        (isNull(repository_id) OR (assumeNotNull(repository_id), project) IN (
            SELECT repository_id, project FROM events.git_merge_repository_projects SETTINGS select_sequential_consistency = 1))
        AND arrayAll(id -> isNull(id) OR (assumeNotNull(id), project) IN (
            SELECT repository_id, project FROM events.git_merge_repository_projects SETTINGS select_sequential_consistency = 1),
            segments.repository_id)
) ENGINE = ReplicatedMergeTree
PARTITION BY project
ORDER BY (project, repo, seq)
SETTINGS replicated_deduplication_window = 1000000, replicated_deduplication_window_seconds = 604800, enable_block_number_column = 1;

CREATE OR REPLACE VIEW events.git_merge_coverage AS
SELECT project, segment.registration_version AS registration_version, segment.repository_id AS repository_id, repo, version,
       segment.walk_from_exclusive AS walk_from_exclusive, segment.tip_inclusive AS tip_inclusive,
       segment.covered_from AS covered_from, segment.covered_until AS covered_until, segment.extended_at AS extended_at,
       run_at, segment.state AS state, segment.reason AS reason, seq, segment.ref AS ref
FROM events.git_merge_publications
ARRAY JOIN segments AS segment
SETTINGS select_sequential_consistency = 1;

CREATE OR REPLACE VIEW events.git_merge_registrations
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT version, project, lower(repository) AS repository, arrayMap(n -> lower(n), former_names) AS former_names, start_at
FROM events.code_repositories FINAL;

CREATE OR REPLACE VIEW events.git_merge_newest AS
WITH
    getSettingOrDefault('SQL_git_merge_project', '') AS scope,
    (SELECT groupArray((stream_project, stream_repo, all_ids, all_named, last_seq, all_receipts, latest_commit))
     FROM (
         SELECT p.row_project AS stream_project, p.row_repo AS stream_repo, groupUniqArrayArray(p.row_ids) AS all_ids,
                groupUniqArrayArray(p.row_named) AS all_named, max(p.row_seq) AS last_seq, groupArray(p.receipt) AS all_receipts,
                argMaxIf(p.publication, (p.row_seq, -toInt64(p.row_stored)), p.row_phase = 'commit') AS latest_commit
         FROM (
             SELECT toString(project) AS row_project, repo AS row_repo, seq AS row_seq, toString(phase) AS row_phase, _block_number AS row_stored,
                    arrayMap(id -> assumeNotNull(id), arrayFilter(id -> isNotNull(id), arrayPushBack(segments.repository_id, repository_id))) AS row_ids,
                    facts.fact_id AS row_named,
                    (seq, toString(phase), version, base_version, registration_version, _block_number, repository_id, ref,
                        arrayMap(fact -> (fact.1, fact.2), arrayFilter(fact -> fact.3 = version, facts)), run_at) AS receipt,
                    (seq, version, run_at, registration_version, repository_id, ref, facts, segments, base_version) AS publication
             FROM events.git_merge_publications
             WHERE project = scope OR scope = '') AS p
         GROUP BY stream_project, stream_repo)) AS streams,
    (SELECT groupArray(f.fact_row)
     FROM (SELECT length(streams) AS read_before) AS s
     CROSS JOIN (
         SELECT (toString(project), repository_id, sha, fact_id, content, version, ref, toString(kind), toString(boundary), first_parent, pr,
                    merged_at, committed_at, source_run_at, toString(evidence), SHA256(toJSONString((first_parent, proof_rule, evidence, files))),
                    arrayResize(files, if((toString(project), fact_id) IN (
                        SELECT stream.1, arrayJoin(arrayMap(fact -> fact.1, tupleElement(stream.7, 7)))
                        FROM (SELECT arrayJoin(streams) AS stream)), length(files), 0))) AS fact_row
         FROM events.git_merge_fact_versions
         WHERE project = scope OR scope = '') AS f) AS stored_facts,
    ['registered', 'registration_outdated', 'registration_unknown', 'registration_unmatched', 'registration_broken', 'repository_unnamed']
        AS registrations,
    arrayMap(stream -> (stream.1, stream.2), streams) AS known_names,
    arrayMap(stream -> (stream.1, stream.2, stream.7.1), streams) AS latest_commits,
    judged AS (
        SELECT entry.1 AS project, entry.2 AS repo, entry.3 AS number, entry.4 AS verdict
        FROM (
            SELECT arrayJoin(arrayConcat(
                       [(owner, name, latest.1, if(hasAny(ids, named_by_others), 'shared', 'unshared')),
                        (owner, name, latest.1, multiIf(
                            latest.4 < active_version, 'registration_outdated',
                            latest.4 > active_version, 'registration_unknown',
                            length(listed) != 1 OR listed[1].5 != 1, 'registration_unmatched',
                            NOT arrayAll(segment -> segment.9 != 'complete' OR (has(continued, segment.1)
                                    AND arrayAll(number -> number < segment.1 OR has(continued, number), registry_versions)), latest.8),
                                'registration_broken',
                            NOT hasAll(named_by_owner, ids), 'repository_unnamed',
                            'registered'))],
                       arrayFlatten(arrayMap(e -> arrayMap(former -> (owner, name, toUInt64(e.1), concat('former name ', former)), e.3),
                           arrayFilter(e -> e.2 = name, entries))))) AS entry
            FROM (
                SELECT s.owner AS owner, s.name AS name, s.ids AS ids, s.latest AS latest, r.entries AS entries,
                       r.registry_versions AS registry_versions, n.named_by_owner AS named_by_owner, n.named_by_others AS named_by_others,
                       arrayMax(arrayPushBack(registry_versions, 0)) AS active_version,
                       arrayFilter(e -> e.1 = active_version AND e.2 = name, entries) AS listed,
                       arrayFilter(e -> e.2 = name OR has(listed[1].3, e.2), entries) AS related,
                       arrayFilter(number -> arrayMap(e -> e.4, arrayFilter(e -> e.1 = number AND (e.2 = name
                               OR NOT arrayExists(own -> own.1 = number AND own.2 = name AND has(own.3, e.2), related)), related)) = [listed[1].4],
                           registry_versions) AS continued
                FROM (
                    SELECT stream.1 AS owner, stream.2 AS name, stream.3 AS ids, stream.7 AS latest
                    FROM (SELECT arrayJoin(streams) AS stream)) AS s
                LEFT JOIN (
                    SELECT row_project, groupArray((row_version, repository, former_names, start_at, listings)) AS entries,
                           arrayFilter(number -> number > 0, any(numbers)) AS registry_versions
                    FROM (
                        SELECT row_project, row_version, repository, former_names, start_at,
                               count() OVER (PARTITION BY row_version, repository) AS listings, groupUniqArray(row_version) OVER () AS numbers
                        FROM (
                            SELECT toString(project) AS row_project, version AS row_version, repository, former_names, start_at
                            FROM events.git_merge_registrations
                            WHERE version > if(empty(streams), 4294967295, 0) AND length(stored_facts) >= 0
                            UNION ALL
                            SELECT stream.1 AS row_project, 0 AS row_version, '' AS repository, [] AS former_names,
                                   toDateTime64(0, 3, 'UTC') AS start_at
                            FROM (SELECT arrayJoin(streams) AS stream)))
                    GROUP BY row_project) AS r ON r.row_project = s.owner
                LEFT JOIN (
                    SELECT row_project, groupArrayIf(id, named = 1) AS named_by_owner, groupArrayIf(id, namings > named) AS named_by_others
                    FROM (
                        SELECT row_project, id, named, sum(named) OVER (PARTITION BY id) AS namings
                        FROM (
                            SELECT row_project, id, max(given) AS named
                            FROM (
                                SELECT toString(project) AS row_project, repository_id AS id, 1 AS given
                                FROM events.git_merge_repository_projects
                                WHERE repository_id IN (SELECT arrayJoin(arrayFlatten(tupleElement(streams, 3)))) AND length(stored_facts) >= 0
                                UNION ALL
                                SELECT stream.1 AS row_project, arrayJoin(stream.3) AS id, 0 AS given
                                FROM (SELECT arrayJoin(streams) AS stream))
                            GROUP BY row_project, id))
                    GROUP BY row_project) AS n ON n.row_project = s.owner))),
    (SELECT groupUniqArrayArray(held)
     FROM (
         SELECT arrayFilter(entry -> entry IN (SELECT project, repo, number, verdict FROM judged), arrayConcat(
                    if(has(latest_commits, (toString(project), repo, seq)),
                        arrayMap(verdict -> (toString(project), repo, seq, verdict), arrayPushBack(registrations, 'unshared')), []),
                    if(seq = 1 OR has(latest_commits, (toString(project), repo, seq)),
                        arrayMap(known -> (toString(project), repo, toUInt64(registration_version), concat('former name ', known.2)),
                            arrayFilter(known -> known.1 = toString(project), known_names)), []))) AS held
         FROM events.git_merge_publications
         WHERE (project = scope OR scope = '') AND phase = 'commit'
             AND ((toString(project), repo, seq, '') IN (SELECT project, repo, number, verdict FROM judged) OR repo != ''))) AS standings,
    held_standings AS (
        SELECT entry.1 AS project, entry.2 AS repo, entry.3 AS number, entry.4 AS verdict FROM (SELECT arrayJoin(standings) AS entry)),
    stream_rows AS (
        SELECT stream.1 AS project, stream.2 AS repo, stream.3 AS ids, stream.4 AS named_ids, stream.5 AS last_seq, stream.6 AS all_receipts,
               stream.7 AS latest
        FROM (SELECT arrayJoin(streams) AS stream)),
    fact_rows AS (
        SELECT entry.1 AS project, entry.2 AS repository_id, entry.3 AS sha, entry.4 AS fact_id, entry.5 AS content, entry.6 AS version,
               entry.7 AS ref, entry.8 AS kind, entry.9 AS boundary, entry.10 AS first_parent, entry.11 AS pr, entry.12 AS merged_at,
               entry.13 AS committed_at, entry.14 AS source_run_at, entry.15 AS evidence, entry.16 AS result, entry.17 AS files
        FROM (SELECT arrayJoin(stored_facts) AS entry)),
    receipts AS (
        SELECT project, repo, receipt.1 AS seq, receipt.2 AS phase, receipt.3 AS version, receipt.4 AS base_version,
               receipt.5 AS registration_version, receipt.6 AS stored, receipt.7 AS repository_id, receipt.8 AS ref, receipt.9 AS own,
               receipt.10 AS run_at
        FROM (SELECT project, repo, arrayJoin(all_receipts) AS receipt FROM stream_rows)),
    newest AS (
        SELECT project, repo, last_seq, latest.1 AS seq, latest.2 AS version, latest.3 AS run_at, latest.4 AS registration_version,
               latest.5 AS repository_id, latest.6 AS ref, latest.7 AS facts, latest.8 AS segments, latest.9 AS base_version
        FROM stream_rows
        WHERE latest.1 > 0),
    registered AS (
        SELECT project, repo, number AS seq, if(verdict = 'registered', '', verdict) AS registration
        FROM held_standings
        WHERE has(registrations, verdict)),
    commits AS (
        SELECT project, repo, seq, version, base_version, registration_version, stored, claimed,
               claimed AND count() OVER (number ORDER BY stored) = 1 AND count() OVER (attempt ORDER BY stored) = 1 AS usable,
               count() OVER number > 1 OR count() OVER attempt > 1 AS ambiguous,
               least(ifNull(minOrNull(stored) OVER (number ORDER BY stored RANGE BETWEEN 1 FOLLOWING AND UNBOUNDED FOLLOWING), never),
                   ifNull(minOrNull(stored) OVER (attempt ORDER BY stored RANGE BETWEEN 1 FOLLOWING AND UNBOUNDED FOLLOWING), never)) AS reused,
               ifNull(minOrNull(stored) OVER (
                   PARTITION BY project, repo ORDER BY seq RANGE BETWEEN 1 FOLLOWING AND UNBOUNDED FOLLOWING), never) AS superseded
        FROM (
            SELECT project, repo, seq, version, base_version, registration_version, stored,
                   (project, repo, seq, version) IN (SELECT project, repo, seq, version FROM receipts WHERE phase = 'claim') AS claimed,
                   toUInt64(18446744073709551615) AS never
            FROM receipts
            WHERE phase = 'commit')
        WINDOW number AS (PARTITION BY project, repo, seq), attempt AS (PARTITION BY project, version)),
    links AS (
        SELECT c.project AS project, c.repo AS repo, c.seq AS seq, c.version AS version, c.claimed AS claimed, c.ambiguous AS ambiguous,
               c.usable AS usable,
               if(c.usable AND c.seq = 1 AND former.stored < c.stored
                   AND (c.project, c.repo, toUInt64(c.registration_version), concat('former name ', former.repo)) IN (
                       SELECT project, repo, number, verdict FROM held_standings),
                   former.version, '') AS parent,
               multiIf(parent != '', least(former.reused, former.superseded), c.before.1 = c.base_version, c.before.2, 0) AS replaced,
               multiIf(NOT c.usable, 'unusable', c.base_version = '', 'start', c.stored < replaced, 'proven', 'broken') AS link
        FROM (
            SELECT *, maxIf((version, reused), usable) OVER (
                       PARTITION BY project, repo ORDER BY seq RANGE BETWEEN 1 PRECEDING AND 1 PRECEDING) AS before
            FROM commits) AS c
        LEFT JOIN (
            SELECT project, repo, version, stored, reused, superseded FROM commits
            WHERE usable AND (project, version) IN (SELECT project, base_version FROM receipts WHERE seq = 1)) AS former
            ON former.project = c.project AND former.version = c.base_version),
    steps AS (
        SELECT *, maxIf(seq, link = 'start') OVER earlier AS began, maxIf(seq, link = 'broken') OVER earlier > began AS lost,
               if(began = 0, max(parent) OVER earlier, '') AS origin
        FROM links
        WINDOW earlier AS (PARTITION BY project, repo ORDER BY seq)),
    histories AS (
        SELECT project, repo, version, claimed, ambiguous,
               arrayFilter(stream -> stream.1 != '', arrayFold((path, hop) -> arrayPushBack(path, bases[path[-1].5]),
                   range(if(origin = '', 0, length(bases))), [(repo, began, seq, lost, origin)])) AS lineage,
               arrayExists(stream -> stream.4, lineage) AS broken
        FROM (
            SELECT *, mapFromArrays(groupArrayIf(version, renamed) OVER names,
                       groupArrayIf((repo, began, seq, lost, origin), renamed) OVER names) AS bases
            FROM (
                SELECT *, usable AND (project, version) IN (SELECT project, base_version FROM receipts WHERE seq = 1) AS renamed
                FROM steps)
            WINDOW names AS (PARTITION BY project))),
    kept AS (
        SELECT n.project AS project, n.repo AS repo, n.identities AS identities, f.fact_id AS fact_id, f.content AS content,
               f.version AS version, f.repository_id AS repository_id, f.ref AS ref, f.sha AS sha, f.kind AS kind, f.boundary AS boundary,
               f.first_parent AS first_parent, f.pr AS pr, f.merged_at AS merged_at, f.committed_at AS committed_at,
               f.source_run_at AS source_run_at, f.evidence AS evidence, f.files AS files
        FROM (SELECT project, repo, arrayJoin(arrayMap(fact -> fact.1, facts)) AS fact_id,
                     arrayMap(segment -> (ifNull(segment.2, 0), segment.3), segments) AS identities FROM newest) AS n
        INNER JOIN fact_rows AS f ON f.project = n.project AND f.fact_id = n.fact_id),
    named AS (
        SELECT project, repo, seq, version, assumeNotNull(named_id) AS repository_id, ref, fact.1 AS fact_id, fact.2 AS content
        FROM (
            SELECT project, repo, seq, version, repository_id AS named_id, ref, arrayJoin(own) AS fact
            FROM receipts
            WHERE phase = 'commit' AND isNotNull(repository_id)
                AND (project, version, stored) IN (SELECT project, version, stored FROM commits WHERE usable))),
    published AS (
        SELECT project, repository_id, sha, max(source_run_at) AS latest_run_at,
               uniqExactIf(result, source_run_at = latest_of_commit) AS results
        FROM (
            SELECT project, repository_id, sha, source_run_at, result,
                   max(source_run_at) OVER (PARTITION BY project, repository_id, sha) AS latest_of_commit
            FROM fact_rows
            WHERE (project, repository_id, sha) IN (SELECT project, repository_id, sha FROM kept)
                AND (project, fact_id) IN (SELECT project, arrayJoin(named_ids) FROM stream_rows))
        GROUP BY project, repository_id, sha),
    held AS (
        SELECT f.project AS project, f.repo AS repo, groupArray((f.fact_id, f.content, f.version)) AS facts,
               uniqExact(f.repository_id, f.ref, f.sha) AS commits, uniqExact(f.repository_id, f.ref, f.pr) AS pulls,
               countIf(f.kind = 'merge') AS merges,
               countIf(NOT has(f.identities, (f.repository_id, f.ref))) AS elsewhere,
               countIf((f.project, f.version) NOT IN (SELECT project, version FROM receipts WHERE phase = 'commit')) AS uncommitted,
               groupUniqArray((n.repo, n.seq)) AS origins,
               countIf(ifNull(f.source_run_at < p.latest_run_at, 0) OR (p.results > 1 AND f.evidence != 'declarations_incomplete')) AS outdated,
               arraySort(change -> (change.1, change.2, change.3), groupArray((f.repository_id, f.ref, f.sha, f.kind, f.boundary, f.first_parent,
                   f.pr, f.merged_at, f.committed_at, f.evidence, f.files))) AS changes
        FROM kept AS f
        LEFT JOIN named AS n ON n.project = f.project AND n.version = f.version AND n.repository_id = f.repository_id
            AND n.ref = f.ref AND n.fact_id = f.fact_id AND n.content = f.content
        LEFT JOIN published AS p ON p.project = f.project AND p.repository_id = f.repository_id AND p.sha = f.sha
        GROUP BY project, repo),
    shared AS (
        SELECT id FROM (
            SELECT project, arrayJoin(ids) AS id FROM stream_rows
            UNION ALL
            SELECT project, repository_id AS id FROM fact_rows)
        GROUP BY id HAVING uniqExact(project) > 1)
SELECT newest.project AS project, newest.repo AS repo, newest.seq AS seq, newest.version AS version, newest.run_at AS run_at,
       newest.registration_version AS registration_version, newest.repository_id AS repository_id, newest.ref AS ref,
       length(newest.facts) AS facts,
       (newest.project, newest.repo, newest.seq, 'unshared') NOT IN (SELECT project, repo, number, verdict FROM held_standings)
           OR (newest.project, newest.repo) IN (
               SELECT project, repo FROM (SELECT project, repo, arrayJoin(ids) AS id FROM stream_rows) WHERE id IN (SELECT id FROM shared))
           AS named_elsewhere,
       multiIf(
           getSetting('use_query_cache'), 'query_cache_enabled',
           getSetting('readonly') = 1, 'reader_readonly_1',
           getSetting('select_sequential_consistency'), 'sequential_read_forced',
           histories.ambiguous, 'publication_ambiguous',
           NOT histories.claimed, 'publication_unclaimed',
           histories.broken, 'base_not_predecessor',
           arraySort(newest.facts) != arraySort(held.facts), 'facts_differ',
           held.commits != length(newest.facts) OR held.pulls != held.merges, 'facts_conflict',
           held.elsewhere > 0, 'facts_elsewhere',
           held.uncommitted > 0, 'facts_uncommitted',
           arrayExists(origin -> NOT arrayExists(
                   (stream, hop) -> stream.1 = origin.1 AND origin.2 BETWEEN stream.2 AND stream.3
                       AND arrayAll(former -> has(standings, (newest.project, newest.repo, toUInt64(newest.registration_version),
                               concat('former name ', former.1))), arraySlice(lineage, 2, hop - 1)),
                   lineage, arrayEnumerate(lineage)), origins),
               'facts_outside_history',
           held.outdated > 0, 'proofs_out_of_order',
           named_elsewhere, 'published_elsewhere',
           (newest.project, newest.repo, newest.seq, newest.version, newest.base_version, newest.run_at, newest.registration_version,
                   ifNull(newest.repository_id, 0), newest.ref) NOT IN (
               SELECT project, repo, seq, version, base_version, run_at, registration_version, ifNull(repository_id, 0), ref
               FROM receipts WHERE phase = 'confirm'),
               'publication_unconfirmed',
           newest.last_seq > newest.seq, 'newer_receipt_unresolved',
           '') AS fault,
       fault = '' AS served, newest.segments AS segments, held.changes AS changes,
       if(registered.repo = newest.repo, registered.registration, 'registration_unknown') AS registration
FROM newest
LEFT ANY JOIN histories ON histories.project = newest.project AND histories.repo = newest.repo
    AND histories.version = newest.version
LEFT JOIN held ON held.project = newest.project AND held.repo = newest.repo
LEFT ANY JOIN registered ON registered.project = newest.project AND registered.repo = newest.repo AND registered.seq = newest.seq
SETTINGS select_sequential_consistency = 0;

CREATE OR REPLACE VIEW events.git_merge_served
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT answer.1 AS project, answer.2 AS repo, answer.3 AS fault, answer.4 AS served, answer.5 AS run_at, answer.6 AS intervals,
       CAST(answer.7, 'Array(Tuple(repository_id UInt64, ref String, sha String, kind String, boundary String, first_parent String,
           pr Nullable(UInt64), merged_at Nullable(DateTime64(3, \'UTC\')), committed_at Nullable(DateTime64(3, \'UTC\')), evidence String,
           files Array(Tuple(old_path String, new_path String, status String, before_count Nullable(UInt32), after_count Nullable(UInt32),
               complete UInt8, declarations Array(Tuple(side String, kind String, name Nullable(String), count UInt32)), reason String))))') AS changes
FROM (
    SELECT arrayJoin((
        SELECT groupArrayIf(
                   (project, repo, refusal, refusal = '', if(refusal = '', run_at, NULL), arrayResize(intervals, if(refusal = '', length(intervals), 0)),
                       arrayResize(changes, if(refusal = '', length(changes), 0))),
                   project = getSettingOrDefault('SQL_git_merge_project', ''))
        FROM (
            SELECT *,
                   multiIf(fault IN ('query_cache_enabled', 'reader_readonly_1', 'sequential_read_forced'), fault,
                       named_elsewhere OR registration != '', 'withheld',
                       fault) AS refusal,
                   CAST(arrayMap(segment -> (segment.1, segment.2, segment.3, segment.4, segment.5, segment.6, segment.7, segment.8,
                           if(segment.10 IN ('published_elsewhere', 'registration_ambiguous', 'registration_changed'), 'unknown', segment.9),
                           if(segment.10 IN ('published_elsewhere', 'registration_ambiguous', 'registration_changed'), 'withheld', segment.10)),
                       segments), 'Array(Tuple(registration_version UInt32, repository_id Nullable(UInt64), ref String, walk_from_exclusive String,
                           tip_inclusive String, covered_from DateTime64(3, \'UTC\'), covered_until DateTime64(3, \'UTC\'),
                           extended_at Nullable(DateTime64(3, \'UTC\')), state LowCardinality(String), reason LowCardinality(String)))') AS intervals
            FROM events.git_merge_newest))) AS answer)
SETTINGS select_sequential_consistency = 0, use_index_for_in_with_subqueries = 1, use_index_for_in_with_subqueries_max_values = 0,
    max_rows_to_read = 0, max_bytes_to_read = 0, max_rows_to_read_leaf = 0, max_bytes_to_read_leaf = 0, max_rows_in_set = 0, max_bytes_in_set = 0,
    max_rows_in_join = 0, max_bytes_in_join = 0, max_rows_to_group_by = 0, max_rows_to_sort = 0, max_bytes_to_sort = 0;
