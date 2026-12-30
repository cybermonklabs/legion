-- Blocker waits and blocked-by edges, stored (INFRA-979 rows 54, 56 and 74; the speed bar of
-- 2026-12-23 04:07Z: one issue in under 100 ms, one project or any panel over all projects in under
-- 1 s, as ts_team reads them). Measured on production as ts_team at 11:15Z (median of 3),
-- events.issue_blocker_waits_public took 182 ms for one issue and 260 ms for one project,
-- events.issue_blocker_waits_summary_public 225 ms and 337 ms, and events.issue_blocked_by_edges_public
-- 73 to 101 ms and 115 ms. The time was not the data: on an empty store the first two take about 170
-- and 205 ms, nearly all of it ClickHouse's analysis and planning of the rules (events.issue_lives
-- twice, a LEFT JOIN and the stretches' arrays; the edges' array walk and the pull request waits'
-- two joins), which a parameterized view does again at each read and no filter reduces.
--
-- What is stored. events.issue_blocker_waits_rules and events.issue_blocked_by_edges_rules hold the
-- rules, as 20261222063651_versions_prompts_blockers and 20261222075634_prerequisite_edges wrote them,
-- for every issue: each wait of every waiter, and each edge of every issue. Once a minute a
-- refreshable view appends each one's rows to a table as one snapshot (events.issue_blocker_wait_rows,
-- events.issue_blocked_by_edge_rows), sorted by the snapshot and then by what readers filter on: the
-- project, the issue, the blocker, the time. events.issue_blocker_waits and events.issue_blocked_by_edges
-- read the newest whole snapshot by that key, with their names, columns, types, parameters and grants
-- as before, so their _public views and the summaries, which read them, read the stored rows too and
-- do not change. The pattern of events.issue_blocker_waits is the waiters' as before (a pattern with
-- no '-' is refused before the read), and the public views keep their privacy rules, applied at the
-- read, so a project marked public or private changes what legion_reader reads at once.
--
-- Why whole snapshots, not issues marked changed. A wait depends on two issues: the waiter's set and
-- done, and its blocker's done, of any project, so a blocker's move to done changes the rows of every
-- issue that waits on it; an edge from a recorded pull request wait depends on the credits of two pull
-- requests. So the refresh computes every issue each time, as 20261223065720_tree_facts_stored does,
-- from events.issue_facts FINAL and the prerequisite records: each table holds a row per wait or edge,
-- a few thousand on production (1,118 public edges and about 1,100 public blocker pairs at 11:20Z).
--
-- How fresh. A refresh reads the facts its replica holds when it starts, so a stored row is the live
-- rules' answer as of the newest whole snapshot: a fact reaches the views within a minute and the time
-- a refresh runs. An open wait (open 1, to_at NULL) runs to the read: its hours are computed at the
-- read, from_at to now, as the live view computed them; a wait that a fact after the snapshot ends
-- stays open until the next refresh.
--
-- The snapshots, as 20261223065720_tree_facts_stored keeps its own (its header says why): each row
-- carries the start of the refresh (snapshot_at) and its query ID (snapshot_id), one header row more
-- holds the number of rows of the snapshot (snapshot_rows, 0 in every other row), a reader reads the
-- newest snapshot its replica holds whole (as many rows as its header gives, found in the projection
-- snapshot_counts), and the refresh appends rather than replaces. A part holds an hour of snapshots and
-- a merge drops it when all its rows are more than an hour old, so no read needs FINAL and when a
-- refresh fails the views read the last whole snapshot for an hour or more; when none is left a read
-- fails with an error that names the table. Every read of a stored table requires a snapshot of the
-- last day, which keeps it out of the query condition cache, and names the snapshot by scalar
-- subqueries of a String and a DateTime64. The migration stores each table's first snapshot itself
-- with the refresh's own query, so a read after the migration always has one.
--
-- Each statement can run again over what it made: CREATE ... IF NOT EXISTS, CREATE OR REPLACE VIEW,
-- the INSERT of each first snapshot (a second run stores one snapshot more) and a GRANT.

-- The rules of events.issue_blocker_waits for every waiter, as 20261222063651_versions_prompts_blockers
-- wrote them for the waiters of one pattern: the waiters are every issue's life, and the blockers' lives
-- are those whose project is their key's prefix, which the pattern's blockers were. A stretch that runs
-- now runs to now (open 1, to_at NULL).
CREATE OR REPLACE VIEW events.issue_blocker_waits_rules
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH now64(3, 'UTC') AS as_of
SELECT project, issue_key, splitByChar('-', blocker_key)[1] AS blocker_project, blocker_key, blocker_known,
    s.1 AS from_at, if(s.3, NULL, toNullable(s.2)) AS to_at,
    dateDiff('millisecond', s.1, s.2) / 3600000 AS hours, toUInt8(s.3) AS open
FROM (
    SELECT project, issue_key, blocker_key, blocker_known,
        arraySort(arrayDistinct(arrayFilter(t -> t >= in_set[1].1 AND t <= as_of, arrayConcat(
            arrayMap(x -> x.1, in_set), arrayMap(x -> x.2, in_set),
            arrayMap(x -> x.1, waiter_done), arrayMap(x -> x.2, waiter_done),
            arrayMap(x -> x.1, blocker_done), arrayMap(x -> x.2, blocker_done))))) AS cuts,
        arrayMap(j -> fromUnixTimestamp64Milli(intDiv(toUnixTimestamp64Milli(cuts[j]) + toUnixTimestamp64Milli(cuts[j + 1]), 2), 'UTC'),
            range(1, length(cuts))) AS mids,
        arrayMap(m -> arrayExists(x -> x.1 <= m AND m < x.2, in_set) AND NOT arrayExists(x -> x.1 <= m AND m < x.2, waiter_done)
            AND NOT arrayExists(x -> x.1 <= m AND m < x.2, blocker_done), mids) AS waiting,
        arrayFilter(i -> waiting[i] AND (i = 1 OR NOT waiting[i - 1]), arrayEnumerate(waiting)) AS firsts,
        arrayFilter(i -> waiting[i] AND (i = length(waiting) OR NOT waiting[i + 1]), arrayEnumerate(waiting)) AS lasts,
        arrayMap((a, z) -> (cuts[a], cuts[z + 1], cuts[z + 1] = as_of), firsts, lasts) AS stretches
    FROM (
        SELECT w.project AS project, w.issue_key AS issue_key, w.blocker_key AS blocker_key, w.in_set AS in_set,
            w.waiter_done AS waiter_done, b.done AS blocker_done, b.known AS blocker_known
        FROM (
            SELECT project, issue_key, blocker_key,
                arrayMap(j -> (blocked_at[j], if(j < length(blocked_at), blocked_at[j + 1], as_of)),
                    arrayFilter(j -> has(blocked_by[j], blocker_key), arrayEnumerate(blocked_at))) AS in_set,
                arrayMap(k -> (status_at[k], if(k < length(status_at), status_at[k + 1], as_of)),
                    arrayFilter(k -> status_to[k] = 'done', arrayEnumerate(status_at))) AS waiter_done
            FROM events.issue_lives
            ARRAY JOIN arrayDistinct(arrayFlatten(blocked_by)) AS blocker_key
        ) AS w
        LEFT JOIN (
            SELECT issue_key AS blocker_key, toUInt8(1) AS known,
                arrayMap(k -> (status_at[k], if(k < length(status_at), status_at[k + 1], as_of)),
                    arrayFilter(k -> status_to[k] = 'done', arrayEnumerate(status_at))) AS done
            FROM events.issue_lives
            WHERE project = splitByChar('-', issue_key)[1]
        ) AS b ON b.blocker_key = w.blocker_key
    )
)
ARRAY JOIN stretches AS s;

-- The rules of events.issue_blocked_by_edges, as 20261222075634_prerequisite_edges wrote them.
CREATE OR REPLACE VIEW events.issue_blocked_by_edges_rules
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, e.1 AS blocker_key, splitByChar('-', e.1)[1] AS blocker_project, e.2 AS from_at, e.5 AS to_at,
    toUInt8(e.5 IS NULL) AS open, e.3 AS added_event_id, e.4 AS added_by, e.6 AS removed_event_id, e.7 AS removed_by,
    'blocked_by' AS source, '' AS repo, toUInt64(0) AS pull_request, toUInt64(0) AS blocker_pull_request
FROM (
    SELECT project, issue_key,
        arraySort(x -> (x.1, x.2), groupArrayIf(CAST((issued_at, event_id, blocked_by, concat(toString(actor_kind), ':', actor_id))
            AS Tuple(DateTime64(3, 'UTC'), UInt64, Array(String), String)), whole)) AS sets,
        arrayFlatten(arrayMap(b -> arrayMap(i -> (b, sets[i].1, sets[i].2, sets[i].4,
                    if(arrayFirstIndex((y, j) -> j > i AND NOT has(y.3, b), sets, arrayEnumerate(sets)) = 0, NULL,
                        toNullable(sets[arrayFirstIndex((y, j) -> j > i AND NOT has(y.3, b), sets, arrayEnumerate(sets))].1)),
                    sets[arrayFirstIndex((y, j) -> j > i AND NOT has(y.3, b), sets, arrayEnumerate(sets))].2,
                    sets[arrayFirstIndex((y, j) -> j > i AND NOT has(y.3, b), sets, arrayEnumerate(sets))].4),
                arrayFilter(i -> has(sets[i].3, b) AND (i = 1 OR NOT has(sets[i - 1].3, b)), arrayEnumerate(sets))),
            arraySort(arrayDistinct(arrayFlatten(arrayMap(x -> x.3, sets)))))) AS edges
    FROM events.issue_facts FINAL
    WHERE issue_key != '' AND whole
    GROUP BY project, issue_key
)
ARRAY JOIN edges AS e
UNION ALL
SELECT c.project AS project, c.issue_key AS issue_key, b.issue_key AS blocker_key, splitByChar('-', b.issue_key)[1] AS blocker_project,
    toDateTime64(p.from_at, 3, 'UTC') AS from_at,
    if(p.to_at IS NULL, CAST(NULL AS Nullable(DateTime64(3, 'UTC'))), toDateTime64(assumeNotNull(p.to_at), 3, 'UTC')) AS to_at,
    p.open AS open, p.added_event_id AS added_event_id,
    if(p.source = 'waits_for_layer', 'system:merge-bot', 'system:merge-window') AS added_by,
    p.removed_event_id AS removed_event_id,
    if(p.open = 1, '', if(p.source = 'waits_for_layer', 'system:merge-bot', 'system:merge-window')) AS removed_by,
    p.source AS source, p.repo AS repo, p.pull_request AS pull_request, p.prerequisite AS blocker_pull_request
FROM events.pull_request_prerequisites AS p
INNER JOIN events.pull_request_credits AS c ON c.repo = p.repo AND c.number = p.pull_request
INNER JOIN (
    SELECT repo, number, issue_key FROM events.pull_request_credits
    WHERE (repo, number) IN (SELECT repo, prerequisite FROM events.pull_request_prerequisites)
) AS b ON b.repo = p.repo AND b.number = p.prerequisite
WHERE c.issue_key != b.issue_key;

-- The snapshots of every issue's blocker waits: a row for each wait, its hours left to the read, and
-- a header row with the empty project and issue key.
CREATE TABLE IF NOT EXISTS events.issue_blocker_wait_rows (
    snapshot_at DateTime64(3, 'UTC'),
    snapshot_id LowCardinality(String),
    snapshot_rows UInt64,
    project LowCardinality(String),
    issue_key String,
    blocker_key String,
    blocker_known UInt8,
    from_at DateTime64(3, 'UTC'),
    to_at Nullable(DateTime64(3, 'UTC')),
    open UInt8,
    PROJECTION snapshot_counts (SELECT snapshot_at, snapshot_id, count(), max(snapshot_rows) GROUP BY snapshot_at, snapshot_id)
) ENGINE = ReplicatedMergeTree
PARTITION BY toStartOfHour(snapshot_at)
ORDER BY (snapshot_at, snapshot_id, project, issue_key, blocker_key, from_at)
TTL toDateTime(snapshot_at) + INTERVAL 1 HOUR
SETTINGS index_granularity = 256, ttl_only_drop_parts = 1, merge_with_ttl_timeout = 3600, replicated_deduplication_window = 0;

-- The snapshots of every issue's blocked-by edges: a row for each edge, with the view's columns, and
-- a header row with the empty project and issue key.
CREATE TABLE IF NOT EXISTS events.issue_blocked_by_edge_rows (
    snapshot_at DateTime64(3, 'UTC'),
    snapshot_id LowCardinality(String),
    snapshot_rows UInt64,
    project LowCardinality(String),
    issue_key String,
    blocker_key String,
    blocker_project String,
    from_at DateTime64(3, 'UTC'),
    to_at Nullable(DateTime64(3, 'UTC')),
    open UInt8,
    added_event_id UInt64,
    added_by String,
    removed_event_id UInt64,
    removed_by String,
    source String,
    repo String,
    pull_request UInt64,
    blocker_pull_request UInt64,
    PROJECTION snapshot_counts (SELECT snapshot_at, snapshot_id, count(), max(snapshot_rows) GROUP BY snapshot_at, snapshot_id)
) ENGINE = ReplicatedMergeTree
PARTITION BY toStartOfHour(snapshot_at)
ORDER BY (snapshot_at, snapshot_id, project, issue_key, blocker_key, from_at)
TTL toDateTime(snapshot_at) + INTERVAL 1 HOUR
SETTINGS index_granularity = 256, ttl_only_drop_parts = 1, merge_with_ttl_timeout = 3600, replicated_deduplication_window = 0;

-- The refreshes, every minute, as their definer; each keeps each LEFT JOIN's missing side as the rules
-- read it (join_use_nulls = 0: an unknown blocker's known 0 and done empty).
CREATE MATERIALIZED VIEW IF NOT EXISTS events.issue_blocker_wait_rows_refresh
REFRESH EVERY 1 MINUTE APPEND TO events.issue_blocker_wait_rows
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT now64(3, 'UTC') AS snapshot_at, queryID() AS snapshot_id, if(header = 1, count() OVER (), 0) AS snapshot_rows,
    project, issue_key, blocker_key, blocker_known, from_at, to_at, open
FROM (
    SELECT 1 AS header, '' AS project, '' AS issue_key, '' AS blocker_key, toUInt8(0) AS blocker_known,
        toDateTime64(0, 3, 'UTC') AS from_at, CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS to_at, toUInt8(0) AS open
    UNION ALL
    SELECT 0, toString(project), issue_key, blocker_key, blocker_known, from_at, to_at, open
    FROM events.issue_blocker_waits_rules
)
SETTINGS max_threads = 2, join_use_nulls = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.issue_blocked_by_edge_rows_refresh
REFRESH EVERY 1 MINUTE APPEND TO events.issue_blocked_by_edge_rows
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT now64(3, 'UTC') AS snapshot_at, queryID() AS snapshot_id, if(header = 1, count() OVER (), 0) AS snapshot_rows,
    project, issue_key, blocker_key, blocker_project, from_at, to_at, open, added_event_id, added_by, removed_event_id, removed_by,
    source, repo, pull_request, blocker_pull_request
FROM (
    SELECT 1 AS header, '' AS project, '' AS issue_key, '' AS blocker_key, '' AS blocker_project, toDateTime64(0, 3, 'UTC') AS from_at,
        CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS to_at, toUInt8(0) AS open, toUInt64(0) AS added_event_id, '' AS added_by,
        toUInt64(0) AS removed_event_id, '' AS removed_by, '' AS source, '' AS repo, toUInt64(0) AS pull_request,
        toUInt64(0) AS blocker_pull_request
    UNION ALL
    SELECT 0, toString(project), issue_key, blocker_key, blocker_project, from_at, to_at, open, added_event_id, added_by, removed_event_id,
        removed_by, source, repo, pull_request, blocker_pull_request
    FROM events.issue_blocked_by_edges_rules
)
SETTINGS max_threads = 2, join_use_nulls = 0;

-- The first snapshots, which the migration stores with the refreshes' own queries, so that a read
-- right after the migration has one. TestTheBlockerWaitsMigrationStoresItsFirstSnapshotsWithTheRefreshQueries
-- checks that each INSERT's query is its refresh's text.
INSERT INTO events.issue_blocker_wait_rows (snapshot_at, snapshot_id, snapshot_rows, project, issue_key, blocker_key, blocker_known,
    from_at, to_at, open)
SELECT now64(3, 'UTC') AS snapshot_at, queryID() AS snapshot_id, if(header = 1, count() OVER (), 0) AS snapshot_rows,
    project, issue_key, blocker_key, blocker_known, from_at, to_at, open
FROM (
    SELECT 1 AS header, '' AS project, '' AS issue_key, '' AS blocker_key, toUInt8(0) AS blocker_known,
        toDateTime64(0, 3, 'UTC') AS from_at, CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS to_at, toUInt8(0) AS open
    UNION ALL
    SELECT 0, toString(project), issue_key, blocker_key, blocker_known, from_at, to_at, open
    FROM events.issue_blocker_waits_rules
)
SETTINGS max_threads = 2, join_use_nulls = 0;

INSERT INTO events.issue_blocked_by_edge_rows (snapshot_at, snapshot_id, snapshot_rows, project, issue_key, blocker_key, blocker_project,
    from_at, to_at, open, added_event_id, added_by, removed_event_id, removed_by, source, repo, pull_request, blocker_pull_request)
SELECT now64(3, 'UTC') AS snapshot_at, queryID() AS snapshot_id, if(header = 1, count() OVER (), 0) AS snapshot_rows,
    project, issue_key, blocker_key, blocker_project, from_at, to_at, open, added_event_id, added_by, removed_event_id, removed_by,
    source, repo, pull_request, blocker_pull_request
FROM (
    SELECT 1 AS header, '' AS project, '' AS issue_key, '' AS blocker_key, '' AS blocker_project, toDateTime64(0, 3, 'UTC') AS from_at,
        CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS to_at, toUInt8(0) AS open, toUInt64(0) AS added_event_id, '' AS added_by,
        toUInt64(0) AS removed_event_id, '' AS removed_by, '' AS source, '' AS repo, toUInt64(0) AS pull_request,
        toUInt64(0) AS blocker_pull_request
    UNION ALL
    SELECT 0, toString(project), issue_key, blocker_key, blocker_project, from_at, to_at, open, added_event_id, added_by, removed_event_id,
        removed_by, source, repo, pull_request, blocker_pull_request
    FROM events.issue_blocked_by_edges_rules
)
SETTINGS max_threads = 2, join_use_nulls = 0;

-- Each stretch an issue of one project waited on another issue (20261222063651_versions_prompts_blockers
-- says what one is), from the newest whole snapshot: the waiters the pattern issues matches, read by the
-- table's key, an open stretch's hours run to the read. newest_id and newest_at name the snapshot, as
-- 20261223065720_tree_facts_stored names its own; newest_id fails the read when no whole snapshot of
-- the last day is left, and refused when the pattern has no '-', each while ClickHouse analyses the
-- read, so no filter of a reader skips either check.
CREATE OR REPLACE VIEW events.issue_blocker_waits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    now64(3, 'UTC') AS as_of,
    (SELECT throwIf(position({issues:String}, '-') = 0, 'issues is a LIKE pattern of issue keys, such as ACME-%')) AS refused,
    (SELECT if(throwIf(count() = 0, 'events.issue_blocker_wait_rows holds no whole snapshot: see events.issue_blocker_wait_rows_refresh in system.view_refreshes') = 0,
            toString(argMax(snapshot_id, (snapshot_at, snapshot_id))), '')
     FROM (SELECT snapshot_at, snapshot_id FROM events.issue_blocker_wait_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
         GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows))) AS newest_id,
    (SELECT max(snapshot_at) FROM (SELECT snapshot_at, snapshot_id FROM events.issue_blocker_wait_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
         GROUP BY snapshot_at, snapshot_id)
     WHERE snapshot_id = newest_id) AS newest_at
SELECT project, issue_key, splitByChar('-', blocker_key)[1] AS blocker_project, blocker_key, blocker_known, from_at, to_at,
    dateDiff('millisecond', from_at, ifNull(to_at, as_of)) / 3600000 AS hours, open
FROM events.issue_blocker_wait_rows
WHERE snapshot_at = newest_at AND snapshot_id = newest_id AND snapshot_rows = 0 AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
    AND project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String} AND refused = 0;

-- Each edge of an issue's blocked_by set and each recorded pull request wait between two issues
-- (20261222075634_prerequisite_edges says what each is), from the newest whole snapshot, found as
-- events.issue_blocker_waits finds its own. A reader filters by project and issue_key, and the filter
-- reaches the table's key.
CREATE OR REPLACE VIEW events.issue_blocked_by_edges
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT if(throwIf(count() = 0, 'events.issue_blocked_by_edge_rows holds no whole snapshot: see events.issue_blocked_by_edge_rows_refresh in system.view_refreshes') = 0,
            toString(argMax(snapshot_id, (snapshot_at, snapshot_id))), '')
     FROM (SELECT snapshot_at, snapshot_id FROM events.issue_blocked_by_edge_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
         GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows))) AS newest_id,
    (SELECT max(snapshot_at) FROM (SELECT snapshot_at, snapshot_id FROM events.issue_blocked_by_edge_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
         GROUP BY snapshot_at, snapshot_id)
     WHERE snapshot_id = newest_id) AS newest_at
SELECT project, issue_key, blocker_key, blocker_project, from_at, to_at, open, added_event_id, added_by, removed_event_id, removed_by,
    source, repo, pull_request, blocker_pull_request
FROM events.issue_blocked_by_edge_rows
WHERE snapshot_at = newest_at AND snapshot_id = newest_id AND snapshot_rows = 0 AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY;

-- legion_dispatch_reader reads the rules and the stored rows, as it reads events.issue_facts;
-- legion_reader reads the waits and edges through their _public views alone, whose grants
-- 20261222063651_versions_prompts_blockers and 20261222070702_acceptance_edges gave
-- (20261217065554_events_store says why each statement runs ON CLUSTER events).
GRANT ON CLUSTER events SELECT ON events.issue_blocker_waits_rules, SELECT ON events.issue_blocked_by_edges_rules,
    SELECT ON events.issue_blocker_wait_rows, SELECT ON events.issue_blocked_by_edge_rows TO legion_dispatch_reader;
