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
        AND (isNotNull(source_run_at) OR (evidence = 'declarations_incomplete' AND empty(files)))
) ENGINE = ReplicatedMergeTree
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
    facts Array(Tuple(fact_id UUID, content String)),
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
    CONSTRAINT phases CHECK (phase = 'claim' AND empty(facts) AND empty(segments)) OR (phase = 'commit' AND notEmpty(segments)),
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
        []), segments.state, segments.reason)
) ENGINE = ReplicatedMergeTree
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

CREATE OR REPLACE VIEW events.git_merge_refusals
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    streams AS (
        SELECT project, repo, min((_block_number, seq, version)).3 AS first_version, max(_block_number) AS last,
               groupUniqArrayArray(arrayPushBack(segments.repository_id, repository_id)) AS ids
        FROM events.git_merge_publications
        GROUP BY project, repo),
    shared AS (
        SELECT id FROM (
            SELECT project, arrayJoin(ids) AS id FROM streams
            UNION ALL
            SELECT project, toNullable(repository_id) AS id FROM events.git_merge_fact_versions)
        WHERE isNotNull(id)
        GROUP BY id HAVING uniqExact(project) > 1)
SELECT groupUniqArrayIf(first_version, id IN shared) AS refused, max(last) AS seen
FROM streams
LEFT ARRAY JOIN ids AS id
SETTINGS select_sequential_consistency = 0;

CREATE OR REPLACE VIEW events.git_merge_newest AS
WITH
    commits AS (
        SELECT project, repo, seq, version, base_version, registration_version, stored, claimed,
               claimed AND count() OVER (number ORDER BY stored) = 1 AND count() OVER (attempt ORDER BY stored) = 1 AS usable,
               count() OVER number > 1 OR count() OVER attempt > 1 AS ambiguous,
               least(ifNull(minOrNull(stored) OVER (number ORDER BY stored RANGE BETWEEN 1 FOLLOWING AND UNBOUNDED FOLLOWING), never),
                   ifNull(minOrNull(stored) OVER (attempt ORDER BY stored RANGE BETWEEN 1 FOLLOWING AND UNBOUNDED FOLLOWING), never)) AS reused,
               ifNull(minOrNull(stored) OVER (
                   PARTITION BY project, repo ORDER BY seq RANGE BETWEEN 1 FOLLOWING AND UNBOUNDED FOLLOWING), never) AS superseded
        FROM (
            SELECT project, repo, seq, version, base_version, registration_version, _block_number AS stored,
                   (project, repo, seq, version) IN (
                       SELECT project, repo, seq, version FROM events.git_merge_publications WHERE phase = 'claim') AS claimed,
                   toUInt64(18446744073709551615) AS never
            FROM events.git_merge_publications
            WHERE phase = 'commit')
        WINDOW number AS (PARTITION BY project, repo, seq), attempt AS (PARTITION BY version)),
    links AS (
        SELECT c.project AS project, c.repo AS repo, c.seq AS seq, c.version AS version, c.claimed AS claimed, c.ambiguous AS ambiguous,
               c.usable AS usable,
               if(c.usable AND c.seq = 1 AND former.stored < c.stored AND (c.registration_version, c.project, c.repo, former.repo) IN (
                   SELECT version, project, repository, arrayJoin(former_names) FROM events.git_merge_registrations),
                   former.version, '') AS parent,
               multiIf(parent != '', least(former.reused, former.superseded), c.before.1 = c.base_version, c.before.2, 0) AS replaced,
               multiIf(NOT c.usable, 'unusable', c.base_version = '', 'start', c.stored < replaced, 'proven', 'broken') AS link
        FROM (
            SELECT *, maxIf((version, reused), usable) OVER (
                       PARTITION BY project, repo ORDER BY seq RANGE BETWEEN 1 PRECEDING AND 1 PRECEDING) AS before
            FROM commits) AS c
        LEFT JOIN (
            SELECT project, repo, version, stored, reused, superseded FROM commits
            WHERE usable AND version IN (SELECT base_version FROM events.git_merge_publications WHERE seq = 1)) AS former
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
                SELECT *, usable AND version IN (SELECT base_version FROM events.git_merge_publications WHERE seq = 1) AS renamed
                FROM steps)
            WINDOW names AS (PARTITION BY project))),
    newest AS (
        SELECT project, repo, seq, any(p.version) AS version, any(p.run_at) AS run_at,
               any(p.registration_version) AS registration_version, any(p.repository_id) AS repository_id, any(p.ref) AS ref,
               any(p.facts) AS facts, any(p.segments) AS segments, max(p._block_number) AS stored,
               getSetting('select_sequential_consistency') AS sequential
        FROM events.git_merge_publications AS p
        WHERE phase = 'commit' AND (project, repo, seq) IN (
            SELECT project, repo, max(seq) FROM events.git_merge_publications WHERE phase = 'commit' GROUP BY project, repo)
        GROUP BY project, repo, seq
        SETTINGS select_sequential_consistency = 1),
    stored AS (
        SELECT n.project AS project, n.repo AS repo, n.identities AS identities, f.fact_id AS fact_id, f.content AS content,
               f.version AS version, f.repository_id AS repository_id, f.ref AS ref, f.sha AS sha, f.pr AS pr, f.kind AS kind,
               f.source_run_at AS source_run_at, f.evidence AS evidence
        FROM (SELECT project, repo, arrayJoin(facts.fact_id) AS fact_id,
                     arrayZip(arrayMap(id -> ifNull(id, 0), segments.repository_id), segments.ref) AS identities FROM newest) AS n
        INNER JOIN events.git_merge_fact_versions AS f ON f.project = n.project AND f.fact_id = n.fact_id
        SETTINGS select_sequential_consistency = 1),
    named AS (
        SELECT project, repo, seq, version, assumeNotNull(repository_id) AS repository_id, ref, fact.1 AS fact_id, fact.2 AS content
        FROM events.git_merge_publications
        ARRAY JOIN facts AS fact
        WHERE phase = 'commit' AND isNotNull(repository_id) AND version IN (SELECT version FROM stored)
            AND (version, _block_number) IN (SELECT version, stored FROM commits WHERE usable)),
    published AS (
        SELECT project, repository_id, sha, max(source_run_at) AS latest,
               uniqExactIf(result, source_run_at = latest_of_commit) AS results
        FROM (
            SELECT project, repository_id, sha, source_run_at, toJSONString((first_parent, proof_rule, evidence, files)) AS result,
                   max(source_run_at) OVER (PARTITION BY project, repository_id, sha) AS latest_of_commit
            FROM events.git_merge_fact_versions
            WHERE (project, repository_id, sha) IN (SELECT project, repository_id, sha FROM stored)
                AND fact_id IN (SELECT arrayJoin(facts.fact_id) FROM events.git_merge_publications WHERE phase = 'commit'))
        GROUP BY project, repository_id, sha),
    held AS (
        SELECT f.project AS project, f.repo AS repo, groupArray((f.fact_id, f.content)) AS facts,
               uniqExact(f.repository_id, f.ref, f.sha) AS commits, uniqExact(f.repository_id, f.ref, f.pr) AS pulls,
               countIf(f.kind = 'merge') AS merges,
               countIf(NOT has(f.identities, (f.repository_id, f.ref))) AS elsewhere,
               countIf(f.version NOT IN (SELECT version FROM events.git_merge_publications WHERE phase = 'commit')) AS uncommitted,
               groupUniqArray((n.repo, n.seq)) AS origins,
               countIf(ifNull(f.source_run_at < p.latest, 0) OR (p.results > 1 AND f.evidence != 'declarations_incomplete')) AS outdated
        FROM stored AS f
        LEFT JOIN named AS n ON n.project = f.project AND n.version = f.version AND n.repository_id = f.repository_id
            AND n.ref = f.ref AND n.fact_id = f.fact_id AND n.content = f.content
        LEFT JOIN published AS p ON p.project = f.project AND p.repository_id = f.repository_id AND p.sha = f.sha
        GROUP BY project, repo),
    attempts AS (
        SELECT project, repo, max(seq) AS last_seq, min((_block_number, seq, version)).3 AS first_version
        FROM events.git_merge_publications GROUP BY project, repo)
SELECT newest.project AS project, newest.repo AS repo, newest.seq AS seq, newest.version AS version, newest.run_at AS run_at,
       newest.registration_version AS registration_version, newest.repository_id AS repository_id, newest.ref AS ref,
       length(newest.facts) AS facts,
       multiIf(
           getSetting('use_query_cache'), 'query_cache_enabled',
           getSetting('readonly') = 1, 'reader_readonly_1',
           getSetting('select_sequential_consistency'), 'sequential_read_forced',
           NOT newest.sequential, 'sequential_read_ignored',
           histories.ambiguous, 'publication_ambiguous',
           NOT histories.claimed, 'publication_unclaimed',
           histories.broken, 'base_not_predecessor',
           arraySort(newest.facts) != arraySort(held.facts), 'facts_differ',
           commits != length(newest.facts) OR pulls != merges, 'facts_conflict',
           elsewhere > 0, 'facts_elsewhere',
           uncommitted > 0, 'facts_uncommitted',
           arrayExists(origin -> NOT arrayExists(
                   (stream, hop) -> stream.1 = origin.1 AND origin.2 BETWEEN stream.2 AND stream.3
                       AND arrayAll(former -> has(registrations.former_names, former.1), arraySlice(lineage, 2, hop - 1)),
                   lineage, arrayEnumerate(lineage)), origins),
               'facts_outside_history',
           outdated > 0, 'proofs_out_of_order',
           refusals.seen < newest.stored, 'other_projects_unread',
           has(refusals.refused, attempts.first_version), 'published_elsewhere',
           attempts.last_seq > newest.seq, 'newer_receipt_unresolved',
           '') AS fault,
       fault = '' AS served
FROM newest
CROSS JOIN events.git_merge_refusals AS refusals
LEFT ANY JOIN histories ON histories.project = newest.project AND histories.repo = newest.repo
    AND histories.version = newest.version
LEFT JOIN events.git_merge_registrations AS registrations ON registrations.version = newest.registration_version
    AND registrations.project = newest.project AND registrations.repository = newest.repo
LEFT JOIN held ON held.project = newest.project AND held.repo = newest.repo
LEFT JOIN attempts ON attempts.project = newest.project AND attempts.repo = newest.repo
SETTINGS select_sequential_consistency = 0;
