-- Each issue's review rounds (INFRA-979 plan row 59): each review GitHub took on a pull request
-- Dispatch credits to the issue, from GitHub's pull_request_review deliveries on the GitHub lane.
-- REFERENCE.md says what each column holds.
--
-- GitHub's deliveries are the one source: they hold every review GitHub took on a repository the
-- App is installed on, whoever posted it (a Legion reviewer, a reviewing session on a dev box, a
-- person), with GitHub's review id, the commit it was taken at and its submission time, and a
-- review GitHub refused is never delivered, so it is no round. The daemon's record of the reviews
-- it submits (its table submitted_reviews) exists only from daemon schema 20261217084901 on, and
-- holds only what the daemon itself posted; a reviewing session's report says what it meant to
-- post, not what GitHub took. A Legion reviewer's footer, `<!-- legion: {"session": ...} -->`,
-- names its session, phase, head and entry, and the view reads it where the stored body holds it:
-- the GitHub lane caps a review's body at 49,152 runes (contracts.maxEnvelopeBodyRunes; 2,048
-- before it), which cuts a footer off only past that, and legion_footer, which the lane computes
-- from the whole body, says so.
--
-- As the timeline's views do (20261222030000_issue_timeline), the view reads a narrow table that
-- ClickHouse fills from each insert into events.github_deliveries, keyed by what a read names: the
-- pull request, then the review. A reader names the issues it wants by project and issue_key;
-- the view joins the issue's credited pull requests (events.pull_request_credits) to the table, so
-- one issue's read reads its own pull requests' reviews. This migration fills the table from no row
-- already stored: one-time data work is an agent's task (REFERENCE.md gives the statement).
--
-- Every statement can run again over what it made: CREATE ... IF NOT EXISTS, CREATE OR REPLACE
-- VIEW and a GRANT.

-- GitHub's review deliveries of each pull request: each submission and each dismissal of a review,
-- one row per review and action once merged (a copy of a delivery folds into it). A merge keeps the
-- row of the greatest version, and version falls as the delivery time rises, so the earliest
-- delivery is the row that stays, whichever was inserted last; a versionless table would keep the
-- last inserted row, and a later redelivery would replace the earliest time. The version is the
-- delivery time's milliseconds, a signed count, with its sign bit flipped, which orders every
-- Int64 as an unsigned number (a time before 1970 below every later one), then complemented. Two
-- deliveries of one millisecond tie, and either stays. Each fact is computed once from the
-- payload, which the table does not keep (EPHEMERAL).
CREATE TABLE IF NOT EXISTS events.pull_request_reviews (
    repository LowCardinality(String),
    number UInt64,
    review_id UInt64,
    action LowCardinality(String),
    fact_key String,
    received_at DateTime64(3, 'UTC'),
    version UInt64 DEFAULT bitNot(bitXor(reinterpretAsUInt64(toUnixTimestamp64Milli(received_at)), 9223372036854775808)),
    payload String EPHEMERAL,
    reviewer String DEFAULT JSONExtractString(payload, 'author'),
    state LowCardinality(String) DEFAULT lower(JSONExtractString(payload, 'state')),
    commit_id String DEFAULT JSONExtractString(payload, 'commit_id'),
    head_sha String DEFAULT JSONExtractString(payload, 'head_sha'),
    submitted_at Nullable(DateTime64(3, 'UTC')) DEFAULT parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'submitted_at'), 3, 'UTC'),
    body String DEFAULT JSONExtractString(payload, 'body'),
    body_truncated UInt8 DEFAULT JSONExtractString(payload, 'body_truncated') = 'true',
    legion_footer UInt8 DEFAULT JSONExtractString(payload, 'legion_footer') = 'true',
    footer String DEFAULT extract(JSONExtractString(payload, 'body'), '<!--\\s*legion:\\s*(\\{[^<>]*\\})\\s*-->'),
    url String DEFAULT JSONExtractString(payload, 'url')
) ENGINE = ReplicatedReplacingMergeTree(version)
ORDER BY (repository, number, review_id, action)
SETTINGS index_granularity = 256, fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.pull_request_reviews_mv TO events.pull_request_reviews
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, number, toUInt64OrZero(JSONExtractString(payload, 'review_id')) AS review_id, action, fact_key, received_at, payload
FROM events.github_deliveries
WHERE kind = 'review' AND action IN ('submitted', 'dismissed') AND number != 0 AND review_id != 0;

-- Each review GitHub took on a pull request credited to an issue (events.pull_request_credits),
-- one row per review: who posted it, its state, the commit GitHub took it at and the pull
-- request's head when it was delivered, its submission time, its dismissal if any, its place among
-- the issue's reviews in order of submission (round, from 1), and what its Legion footer names
-- where the stored body holds one. A review is its submitted delivery; a dismissal with no
-- submission in the store (one submitted before the GitHub lane began) gives no row. Each delivery
-- counts once, at its earliest copy. The view gathers each issue's reviews into one array and
-- numbers them there: a window function would keep a reader's filter on project and issue_key
-- from reaching the tables, which a GROUP BY on them lets through.
CREATE OR REPLACE VIEW events.review_rounds
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, v.1 AS repo, v.2 AS number, v.3 AS review_id, toUInt32(k) AS round,
    v.4 AS reviewer, v.5 AS state, v.6 AS head, v.7 AS pr_head, v.8 AS submitted_at, v.9 AS dismissed_at,
    multiIf(v.12 != '', 'read', v.11 = 1, 'cut', 'none') AS footer_state,
    JSONExtractString(v.12, 'session') AS session,
    JSONExtractString(v.12, 'phase') AS phase,
    JSONExtractString(v.12, 'head') AS footer_head,
    toUInt32OrZero(trim(BOTH '"' FROM JSONExtractRaw(v.12, 'entry'))) AS entry,
    v.13 AS body, v.10 AS body_truncated, v.14 AS url
FROM (
    SELECT project, issue_key,
        arraySort(x -> (x.8, x.3), groupArray(CAST((repo, number, review_id, reviewer, state, head, pr_head, submitted_at, dismissed_at,
                body_truncated, legion_footer, footer, body, url),
            'Tuple(String, UInt64, UInt64, String, String, String, String, DateTime64(3, \'UTC\'), Nullable(DateTime64(3, \'UTC\')), UInt8, UInt8, String, String, String)'))) AS reviews
    FROM (
        SELECT c.project AS project, c.issue_key AS issue_key, toString(r.repository) AS repo, r.number AS number, r.review_id AS review_id,
            argMinIf(r.reviewer, r.received_at, r.action = 'submitted') AS reviewer,
            toString(argMinIf(r.state, r.received_at, r.action = 'submitted')) AS state,
            argMinIf(r.commit_id, r.received_at, r.action = 'submitted') AS head,
            argMinIf(r.head_sha, r.received_at, r.action = 'submitted') AS pr_head,
            argMinIf(ifNull(r.submitted_at, r.received_at), r.received_at, r.action = 'submitted') AS submitted_at,
            if(countIf(r.action = 'dismissed') > 0, toNullable(minIf(r.received_at, r.action = 'dismissed')), NULL) AS dismissed_at,
            argMinIf(r.body_truncated, r.received_at, r.action = 'submitted') AS body_truncated,
            argMinIf(r.legion_footer, r.received_at, r.action = 'submitted') AS legion_footer,
            argMinIf(r.footer, r.received_at, r.action = 'submitted') AS footer,
            argMinIf(r.body, r.received_at, r.action = 'submitted') AS body,
            argMinIf(r.url, r.received_at, r.action = 'submitted') AS url
        FROM events.pull_request_reviews AS r
        INNER JOIN events.pull_request_credits AS c ON c.repo = r.repository AND c.number = r.number
        GROUP BY project, issue_key, repo, number, review_id
        HAVING countIf(r.action = 'submitted') > 0
    )
    GROUP BY project, issue_key
)
ARRAY JOIN reviews AS v, arrayEnumerate(reviews) AS k;

-- The view legion_reader reads: the issues' review rounds of projects marked public, less a review
-- of a repository a project not marked public names (events.private_repositories), and none at
-- all until Dispatch's first snapshot of the projects' visibility, whose repositories alone say
-- which are private, as events.issue_pull_requests_public keeps them.
CREATE OR REPLACE VIEW events.review_rounds_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.review_rounds
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repo NOT IN (SELECT repository FROM events.private_repositories);

-- legion_dispatch_reader reads the table and both views, legion_reader the public view alone
-- (20261217065554_events_store says why each statement runs ON CLUSTER events).
GRANT ON CLUSTER events SELECT ON events.pull_request_reviews, SELECT ON events.review_rounds TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.review_rounds_public TO legion_reader, legion_dispatch_reader;
