-- The fields a reader of GitHub's pull request and review deliveries parses from each payload,
-- parsed once at each insert (INFRA-979 rows 24-25): a pull request's state, merge, head, refs and
-- merge commit, a review's id, state, commit and submission time, and the author of either. A
-- reader of them parsed the payload of every pr and review delivery it read, each time it read it;
-- it now reads these columns, which hold a few bytes a row where the payload holds hundreds.
--
-- Each is a MATERIALIZED column of events.github_deliveries whose expression parses the stored
-- payload: ClickHouse computes it at each insert from the row's payload and kind, so no view
-- inserting into the table names it, and a read names it. Each expression is the reader's own, and
-- none throws: a payload that is not JSON, or that lacks the field, gives '', false, 0 or NULL. Only
-- review_id and review_state look at kind: they are a review's alone, 0 and '' in every other row.
-- state is the payload's own: a pull request's open or closed, a review's state, and in another
-- row whatever top-level state its payload names.
--
-- MATERIALIZED, not DEFAULT: SELECT * leaves a MATERIALIZED column out, so SELECT * of the table
-- and events.github_deliveries_public, a view of SELECT * whose columns are those SELECT * gave
-- when it was made, keep the columns they had, and legion_reader reads none of these. The
-- projection by_kind_time (20261222150031_github_deliveries_by_kind_time), a SELECT *, does not
-- carry them either: its parts keep the columns they held, and a query that reads one of these
-- columns reads the table in its own order, (repository, fact_key), and not the projection.
--
-- A part written before this migration holds none of the columns, and a read computes each from
-- the part's payload until a merge writes it, or until ALTER TABLE events.github_deliveries
-- MATERIALIZE COLUMN does: a mutation, which this migration does not run. REFERENCE.md gives it,
-- under "GitHub's parsed pull request and review fields", with when to run it: only after
-- by_kind_time's own one-time MATERIALIZE PROJECTION has finished, never beside it.
--
-- One ALTER adds the eleven columns, one change of the table's metadata. It can run again over
-- what it made: ADD COLUMN IF NOT EXISTS.
ALTER TABLE events.github_deliveries
    ADD COLUMN IF NOT EXISTS state LowCardinality(String) MATERIALIZED lower(JSONExtractString(payload, 'state')),
    ADD COLUMN IF NOT EXISTS merged Bool MATERIALIZED toBool(JSONExtractString(payload, 'merged') = 'true'),
    ADD COLUMN IF NOT EXISTS head_sha String MATERIALIZED JSONExtractString(payload, 'head_sha'),
    ADD COLUMN IF NOT EXISTS head_ref String MATERIALIZED JSONExtractString(payload, 'head_ref'),
    ADD COLUMN IF NOT EXISTS base_ref LowCardinality(String) MATERIALIZED JSONExtractString(payload, 'base_ref'),
    ADD COLUMN IF NOT EXISTS merge_commit_sha String MATERIALIZED JSONExtractString(payload, 'merge_commit_sha'),
    ADD COLUMN IF NOT EXISTS review_id UInt64 MATERIALIZED if(kind = 'review', toUInt64OrZero(JSONExtractString(payload, 'review_id')), toUInt64(0)),
    ADD COLUMN IF NOT EXISTS review_state LowCardinality(String) MATERIALIZED if(kind = 'review', lower(JSONExtractString(payload, 'state')), ''),
    ADD COLUMN IF NOT EXISTS commit_id String MATERIALIZED JSONExtractString(payload, 'commit_id'),
    ADD COLUMN IF NOT EXISTS author LowCardinality(String) MATERIALIZED JSONExtractString(payload, 'author'),
    ADD COLUMN IF NOT EXISTS submitted_at Nullable(DateTime64(3, 'UTC')) MATERIALIZED parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'submitted_at'), 3, 'UTC');
