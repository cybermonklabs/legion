-- The merge coverage of the git-facts job, as the store defines it. testdata/schema.sql is loaded first, and
-- testdata/git_facts_schema.sql after this file: git_merge_proofs has the v5 files here.

CREATE TABLE IF NOT EXISTS events.git_merge_proofs (
    repo String,
    sha String,
    first_parent String,
    repository_id Nullable(UInt64),
    pr_state LowCardinality(String),
    pr Nullable(UInt64),
    merged_at Nullable(DateTime64(3, 'UTC')),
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
    run_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree(run_at)
ORDER BY (repo, sha);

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
    CONSTRAINT identity CHECK repository_id > 0 AND startsWith(ref, 'refs/heads/') AND sha != '' AND version != ''
        AND proof_rule != '',
    CONSTRAINT kinds CHECK
        (kind = 'merge' AND pr_state = 'matched' AND ifNull(pr, 0) > 0 AND isNotNull(merged_at) AND isNull(committed_at)
            AND boundary IN ('ref_update', 'single_commit', 'merge_commit', 'unproven'))
        OR (kind = 'commit' AND pr_state = 'direct' AND isNull(pr) AND isNull(merged_at) AND isNotNull(committed_at)
            AND boundary = 'push'),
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
            'proofs_unsupported'],
        []), segments.state, segments.reason)
) ENGINE = ReplicatedMergeTree
ORDER BY (project, repo, seq)
SETTINGS replicated_deduplication_window = 1000000, replicated_deduplication_window_seconds = 604800;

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
    commits AS (
        SELECT project, repo, seq, version, base_version, registration_version,
               seq = max(seq) OVER (PARTITION BY project, repo) AS newest,
               count() OVER (PARTITION BY project, repo, seq) > 1 OR count() OVER (PARTITION BY version) > 1 AS ambiguous,
               (project, repo, seq, version) IN (
                   SELECT project, repo, seq, version FROM events.git_merge_publications WHERE phase = 'claim') AS claimed,
               claimed AND NOT ambiguous AS usable
        FROM events.git_merge_publications
        WHERE phase = 'commit'),
    renames AS (
        SELECT c.project AS project, c.repo AS repo, c.version AS version, former.repo AS parent
        FROM commits AS c
        INNER JOIN commits AS former ON former.project = c.project AND former.version = c.base_version
        WHERE c.seq = 1 AND former.newest AND former.usable AND (c.registration_version, c.project, c.repo, former.repo) IN (
            SELECT version, project, repository, arrayJoin(former_names) FROM events.git_merge_registrations)),
    links AS (
        SELECT *, lagInFrame((seq, version, usable)) OVER (
                   PARTITION BY project, repo ORDER BY seq, version ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) AS before,
               multiIf(base_version = '', 'start', before = (seq - 1, base_version, 1), 'next',
                   version IN (SELECT version FROM renames), 'rename', 'broken') AS link
        FROM commits),
    histories AS (
        SELECT l.project AS project, l.repo AS repo, argMax(l.registration_version, l.seq) AS registration_version,
               argMax(l.ambiguous, l.seq) AS ambiguous, argMax(l.claimed, l.seq) AS claimed,
               maxIf(l.seq, l.link = 'start') AS began, maxIf(l.seq, l.link = 'broken') > began AS broken,
               if(began = 0 AND NOT broken, any(r.parent), '') AS parent
        FROM links AS l
        LEFT JOIN renames AS r ON r.project = l.project AND r.repo = l.repo
        GROUP BY project, repo),
    lineages AS (
        SELECT project, repo, name, streams[name].2 AS began
        FROM (
            SELECT h.project AS project, h.repo AS repo, p.streams AS streams,
                   arrayFilter(name -> name = h.repo OR has(r.former_names, name),
                       arrayFold((path, former) -> arrayPushBack(path, p.streams[path[-1]].1), r.former_names, [h.repo])) AS names
            FROM histories AS h
            LEFT JOIN events.git_merge_registrations AS r
                ON r.version = h.registration_version AND r.project = h.project AND r.repository = h.repo
            LEFT JOIN (SELECT project, mapFromArrays(groupArray(repo), groupArray((parent, began, broken))) AS streams
                       FROM histories GROUP BY project) AS p ON p.project = h.project)
        ARRAY JOIN names AS name
        WHERE NOT streams[name].3),
    newest AS (
        SELECT project, repo, seq, any(p.version) AS version, any(p.run_at) AS run_at,
               any(p.registration_version) AS registration_version, any(p.repository_id) AS repository_id, any(p.ref) AS ref,
               any(p.facts) AS facts, any(p.segments) AS segments
        FROM events.git_merge_publications AS p
        WHERE phase = 'commit' AND (project, repo, seq) IN (
            SELECT project, repo, max(seq) FROM events.git_merge_publications WHERE phase = 'commit' GROUP BY project, repo)
        GROUP BY project, repo, seq),
    stored AS (
        SELECT n.project AS project, n.repo AS repo, n.identities AS identities, f.fact_id AS fact_id, f.content AS content,
               f.version AS version, f.repository_id AS repository_id, f.ref AS ref, f.sha AS sha, f.pr AS pr, f.kind AS kind,
               f.source_run_at AS source_run_at
        FROM (SELECT project, repo, arrayJoin(facts.fact_id) AS fact_id,
                     arrayZip(arrayMap(id -> ifNull(id, 0), segments.repository_id), segments.ref) AS identities FROM newest) AS n
        INNER JOIN events.git_merge_fact_versions AS f ON f.project = n.project AND f.fact_id = n.fact_id),
    held AS (
        SELECT project, repo, groupArray((fact_id, content)) AS facts,
               uniqExact(repository_id, ref, sha) AS commits, uniqExact(repository_id, ref, pr) AS pulls,
               countIf(kind = 'merge') AS merges,
               countIf(NOT has(identities, (repository_id, ref))) AS elsewhere,
               countIf(version NOT IN (SELECT version FROM commits)) AS uncommitted,
               countIf((project, repo, version) NOT IN (
                       SELECT l.project, l.repo, c.version
                       FROM commits AS c
                       INNER JOIN lineages AS l ON l.project = c.project AND l.name = c.repo
                       WHERE c.usable AND c.seq >= l.began)
                   OR (project, version, repository_id, ref, fact_id, content) NOT IN (
                       SELECT project, version, assumeNotNull(repository_id), ref, fact.1, fact.2
                       FROM events.git_merge_publications
                       ARRAY JOIN facts AS fact
                       WHERE phase = 'commit' AND isNotNull(repository_id) AND version IN (SELECT version FROM stored))) AS strays,
               countIf(isNotNull(source_run_at) AND (project, repository_id, sha, assumeNotNull(source_run_at)) NOT IN (
                       SELECT project, repository_id, sha, max(read_at)
                       FROM (
                           SELECT project, repository_id, sha, assumeNotNull(source_run_at) AS read_at,
                                  uniqExact(toJSONString((first_parent, proof_rule, evidence, files))) AS results
                           FROM events.git_merge_fact_versions
                           WHERE isNotNull(source_run_at) AND version IN (SELECT version FROM commits)
                               AND (project, repository_id, sha) IN (SELECT project, repository_id, sha FROM stored)
                           GROUP BY project, repository_id, sha, read_at)
                       GROUP BY project, repository_id, sha
                       HAVING argMax(results, read_at) = 1)) AS outdated
        FROM stored
        GROUP BY project, repo),
    claims AS (
        SELECT project, repo, max(seq) AS last_seq FROM events.git_merge_publications WHERE phase = 'claim' GROUP BY project, repo)
SELECT newest.project AS project, newest.repo AS repo, newest.seq AS seq, newest.version AS version, newest.run_at AS run_at,
       newest.registration_version AS registration_version, newest.repository_id AS repository_id, newest.ref AS ref,
       length(newest.facts) AS facts,
       multiIf(
           histories.ambiguous, 'publication_ambiguous',
           NOT histories.claimed, 'publication_unclaimed',
           histories.broken, 'base_not_predecessor',
           arraySort(newest.facts) != arraySort(held.facts), 'facts_differ',
           commits != length(newest.facts) OR pulls != merges, 'facts_conflict',
           elsewhere > 0, 'facts_elsewhere',
           uncommitted > 0, 'facts_uncommitted',
           strays > 0, 'facts_outside_history',
           outdated > 0, 'proofs_out_of_order',
           claims.last_seq > newest.seq, 'newer_receipt_unresolved',
           '') AS fault,
       fault = '' AS served
FROM newest
LEFT JOIN histories ON histories.project = newest.project AND histories.repo = newest.repo
LEFT JOIN held ON held.project = newest.project AND held.repo = newest.repo
LEFT JOIN claims ON claims.project = newest.project AND claims.repo = newest.repo
SETTINGS select_sequential_consistency = 1;
