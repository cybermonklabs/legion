-- The native-day flag of each candidate UTC day of the window: one row for each day, with its day
-- (YYYY-MM-DD) and native, true where the day is flagged and so not measured.
--
-- Parameters: window_start and window_end bound candidate UTC days; native_reads holds one
-- row for each request of native_context_head_request.json: its raw response, or the failure that
-- left none, with the account that asked and the declaration's account mapping, not a live census.
-- A success names KV_envoy_context_records, has a leader and a state, and holds no error. A not-found
-- is the API error 10059 with no cluster.
--   - One connection: a success counts. A not-found counts only where the connection reaches the step's
--     only store account, or the store account where the declaration places the bucket, so with two
--     store accounts and no declared placement it never does.
--   - A pair counts only with one row from each reader, and with one success and one not-found, or
--     with two not-found.
--   - Every other observation is unread. An unread ordinary one flags no day by itself.
-- An ordinary read belongs to day D where it starts in [D - 72 hours, D + 24 hours). D's terminal read
-- starts at or after D + 24 hours and completes within 60 seconds of that.
-- A day is flagged by a head in any counted read, where it has not exactly one counted terminal read,
-- or by a gap of 72 hours or more. A gap runs from D - 72 hours, or from the start of the earlier
-- counted read, to the completion of the next one, the terminal read included.
-- A response is read only where each field it holds has its type in the API: config, state and
-- state.subjects are objects, config.name and cluster.leader are strings, error.err_code is an
-- integer, and the count of each subject is one that is not negative. So a malformed success or
-- stream-not-found answer is unread, never an answer with a head or with none.
-- A row leaves its whole observation unread where it lacks its read_id, its start or its completion
-- time, where its account is a declared reader's and its store account is not that reader's, or where
-- its mode is not that of the declaration: paired with a reader account for each of the store
-- accounts JETSTREAM and STORE, static or single without. So a store account whose name this file
-- does not know never turns a pair into a single connection.
-- A gap can hide a context that registered and retired between reads: a head remains at least
-- 72 hours after retirement, so a gap of that length cannot prove a candidate day non-native.
-- The terminal read closes the interval after midnight; a last ordinary read cannot replace it.
-- The read knows a native session only by its head in KV_envoy_context_records. Where a native
-- delivery without such heads runs, or ran in the 72 hours before a day, no row shows it, and the
-- day must not be measured.

SET TimeZone = 'UTC';

WITH
window_bounds AS (
    SELECT
        coalesce(getvariable('window_start')::TIMESTAMPTZ, error('window_start is not set')) AS window_start,
        coalesce(getvariable('window_end')::TIMESTAMPTZ, error('window_end is not set')) AS window_end
),
days AS (
    SELECT d.day_start
    FROM window_bounds,
        generate_series(date_trunc('day', window_start), window_end - INTERVAL '1 microsecond', INTERVAL '1 day') AS d(day_start)
),
raw_reads AS (
    SELECT *
    FROM read_json(
        getvariable('native_reads'),
        format = 'newline_delimited',
        columns = {
            read_id: 'VARCHAR', kind: 'VARCHAR', day: 'VARCHAR',
            started_at: 'TIMESTAMPTZ', completed_at: 'TIMESTAMPTZ',
            mode: 'VARCHAR', account: 'VARCHAR', store_account: 'VARCHAR',
            store_accounts: 'VARCHAR[]', reader_accounts: 'JSON', bucket_store: 'VARCHAR',
            result: 'VARCHAR', response: 'JSON'
        }
    )
),
checked_reads AS (
    SELECT *,
        coalesce(result = 'response'
            AND coalesce(json_type(response, '$.config'), 'OBJECT') = 'OBJECT'
            AND coalesce(json_type(response, '$.config.name'), 'VARCHAR') = 'VARCHAR'
            AND coalesce(json_type(response, '$.cluster.leader'), 'VARCHAR') = 'VARCHAR'
            AND coalesce(json_type(response, '$.state'), 'OBJECT') = 'OBJECT'
            AND coalesce(json_type(response, '$.state.subjects'), 'OBJECT') = 'OBJECT'
            AND coalesce(list_bool_and(list_transform(json_type(response, '$.state.subjects.*'), lambda t: t = 'UBIGINT')), true)
            AND coalesce(json_type(response, '$.error.err_code'), 'UBIGINT') IN ('UBIGINT', 'BIGINT'), false) AS well_formed
    FROM raw_reads
),
answers AS (
    SELECT *,
        coalesce(well_formed AND response->>'$.config.name' = 'KV_envoy_context_records'
            AND response->>'$.cluster.leader' <> ''
            AND (response->'$.error') IS NULL
            AND json_type(response, '$.state') IS NOT NULL, false) AS success,
        coalesce(well_formed AND try_cast(response->>'$.error.err_code' AS BIGINT) = 10059
            AND (response->'$.cluster') IS NULL, false) AS missing,
        coalesce(array_length(json_keys(response, '$.state.subjects')), 0) AS heads,
        coalesce(nullif(reader_accounts->>'$.JETSTREAM', '') IS NOT NULL AND nullif(reader_accounts->>'$.STORE', '') IS NOT NULL, false)
            AND list_contains(store_accounts, 'JETSTREAM') AND list_contains(store_accounts, 'STORE') AS paired,
        array_length(store_accounts) = 1 AND list_contains(store_accounts, store_account) AS single_store_reached,
        coalesce(read_id <> '' AND completed_at >= started_at AND list_contains(store_accounts, store_account)
            AND (account IS DISTINCT FROM reader_accounts->>'$.JETSTREAM' OR store_account = 'JETSTREAM')
            AND (account IS DISTINCT FROM reader_accounts->>'$.STORE' OR store_account = 'STORE')
            AND CASE WHEN paired THEN mode = 'paired' ELSE mode IN ('static', 'single') END, false) AS valid_row
    FROM checked_reads
),
observations AS (
    SELECT read_id, kind, day,
        min(started_at) AS started_at, max(completed_at) AS completed_at,
        min(store_account) AS store_account, min(bucket_store) AS bucket_store,
        bool_and(paired) AS paired, bool_and(single_store_reached) AS single_store_reached,
        count(*) AS candidates, count(DISTINCT account) AS accounts,
        count(*) FILTER (WHERE success) AS successes,
        count(*) FILTER (WHERE missing) AS not_found,
        sum(CASE WHEN success THEN heads ELSE 0 END) AS heads,
        bool_and(valid_row) AS valid_rows,
        count(*) FILTER (WHERE account = reader_accounts->>'$.JETSTREAM') = 1
            AND count(*) FILTER (WHERE account = reader_accounts->>'$.STORE') = 1 AS pair_accounts
    FROM answers
    GROUP BY read_id, kind, day
),
classified AS (
    SELECT *, coalesce(valid_rows AND (
        (paired AND candidates = 2 AND accounts = 2 AND pair_accounts
            AND ((successes = 1 AND not_found = 1) OR not_found = 2))
        OR (NOT paired AND candidates = 1 AND (
            successes = 1 OR (not_found = 1 AND (single_store_reached OR bucket_store = store_account))
        ))
    ), false) AS accepted
    FROM observations
),
selected AS (
    SELECT d.day_start, r.*
    FROM days d JOIN classified r ON (
        (kind = 'ordinary' AND started_at >= day_start - INTERVAL '72 hours'
            AND started_at < day_start + INTERVAL '24 hours')
        OR (kind = 'terminal' AND day = strftime(day_start, '%Y-%m-%d')
            AND started_at >= day_start + INTERVAL '24 hours'
            AND completed_at <= day_start + INTERVAL '24 hours 60 seconds')
    )
),
summary AS (
    SELECT day_start,
        count(*) FILTER (WHERE kind = 'terminal' AND accepted) AS terminal_reads,
        bool_or(accepted AND heads > 0) AS has_head
    FROM selected
    GROUP BY day_start
),
accepted_reads AS (
    SELECT *, coalesce(lag(started_at) OVER (PARTITION BY day_start ORDER BY started_at, completed_at, read_id),
        day_start - INTERVAL '72 hours') AS earlier_start
    FROM selected WHERE accepted
),
gaps AS (
    SELECT day_start, bool_or(completed_at - earlier_start >= INTERVAL '72 hours') AS has_gap
    FROM accepted_reads
    GROUP BY day_start
)
SELECT strftime(d.day_start, '%Y-%m-%d') AS day,
    coalesce(s.has_head, false)
        OR coalesce(s.terminal_reads, 0) <> 1
        OR coalesce(g.has_gap, false) AS native
FROM days d
LEFT JOIN summary s USING (day_start)
LEFT JOIN gaps g USING (day_start)
ORDER BY d.day_start;
