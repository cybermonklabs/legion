-- A of one past day, with the bounds beside it and the day's session starts and ends
-- (cmd/fanout-pastday).
--
-- Parameters: window_start and window_end, the day; proven_window, the seconds a subscribe or
-- refusal line proves a session live (the listener's live window, from its start lines, less
-- 4.75 s: the registration's budget and the record's write and read between the record's stamp
-- and the line); lines, pods and epochs, what `fanout-pastday prepare` wrote; lifetime, the log
-- read's start lines of the listener pods; relay_gone, its read of the relay's stops of sessions
-- with no record over the day; role_claims, its read of the role-claim lines that name a session
-- over the day; entries, each listener pod's lines a minute, by Cloud Logging's count; gauge, the
-- gauge read's files of envoy_active_sessions.
-- Candidates and S(t) are pastday_fanout.sql's, read at each minute from 72 hours before the day
-- to its end: a session is a candidate at the minute m when its newest subscribe or refusal line
-- at or before m is at or after S(m), or a kept line follows that line, and no reaper delete line
-- after it is at or before m.
-- A(m) is the sessions that were candidates at any minute of the 72 hours before m, less those of
-- them with a subscribe or refusal line in the proven window before m. It is read at the minutes no
-- mask covers, and A is its largest value. Beside it, as a diagnostic, the same count less the
-- smallest of the pods' envoy_active_sessions points in m.
-- A pod counts at a minute while it runs: its first minute with lines in the day is at or before
-- the minute and its last at or after it, or it has a gauge point in the minute. A minute masks
-- where a pod that counts then wrote no line (no count, or 0); the reaper writes a line each minute
-- it runs.
-- Parts: inputs, the rows each input holds; minute, each minute's counts; masked, each masked
-- minute and its pod; a, A and its minute; live, the largest and the 99th percentile of the
-- candidates over the largest envoy_active_sessions point, beside the gone horizon and reap
-- interval that bound how long a session whose reaper line was lost could have been live;
-- role_claims, the sessions a role-claim line in the proven window before a minute of the day
-- shows alive that are no candidate then, kept live by their claims after the pods they
-- registered through stopped: the most at a minute, and over the day;
-- start_spacing, each pod start that is S(m) at a minute of the day, and the seconds since the one
-- before; proven, the share of the largest envoy_active_sessions point that a subscribe or refusal
-- line in the proven window before m proves live; relay_gone, the relay's stops of sessions with
-- no record in the day, clean stops the candidates count; pod, each listener pod that served on
-- the day and its first start line in the log read; oldest_pod, the oldest of those and whether
-- every pod's start lies inside the read; a_excess, at A's minute (the first unmasked one with the
-- largest count), the largest of the pods' envoy_active_sessions points then and the largest at a
-- minute of the 72 hours before it, never summed across pods, since each counts the shared
-- registry; refusal_only, the candidates of the day with a refusal line and no subscribe line in
-- the log read, the most at a minute and over the day; session_starts, the subscribe or refusal
-- lines of the day whose session has no such line in the 61 minutes before (the gone horizon of
-- 1h0m0s and a reap interval of 1m0s; a reaper line is no line of the session here), and
-- session_ends, the reaper delete lines of the day: for each, the count over the day in
-- candidates_72h and the mean a minute over the day's minutes, a minute with none counting 0, in
-- ratio; the busiest minute, the earliest of a tie, in minute, its count in candidates and whether
-- it masks in masked; and the busiest clock hour, hh:00 to hh:59 by its count, the earliest of a
-- tie, by its start in pod, its count in recent, its count over 60 in live and the masked minutes
-- in it in note.
--
-- Cannot see:
-- a session whose newest subscribe or refusal line is older than the log read;
-- a session whose reaper line was lost, which stays a candidate;
-- a gauge point of a pod whose scrape was missed: the other pods' points stand for it;
-- the start of a pod that started before the log read, which has no start line in it;
-- a minute where every listener pod's lines were lost, which masks nothing;
-- a role claim or renewal answered 200, which writes no line: only a refused, taken-over or
-- unhanded claim does, so role_claims is a lower bound, and a claim in the proven window before
-- the day's start is not read;
-- a refusal-only session's subscribe line older than the log read, which would give it topics;
-- a session that ended with no reaper line, because its pod went away or it stopped cleanly,
-- which session_ends does not count;
-- a subscribe, refusal or reaper line that was lost: a lost start or reaper line is no minute's,
-- and a lost line in the 61 minutes before another of its session's makes that one read as a
-- start; a line older than the log read is more than 61 minutes before the day, so it moves no
-- start;
-- the lines a pod wrote in a masked minute, which were lost, so the busiest hour's count and its
-- rate are a lower bound when a masked minute falls in it, as note shows;
-- a heartbeat registration, logged at DEBUG and not kept, so a session whose full lines are more
-- than 61 minutes apart reads as starting again at the later one.

SET TimeZone = 'UTC';

CREATE TEMP VIEW window_bounds AS (
    SELECT
        coalesce(getvariable('window_start')::TIMESTAMPTZ, error('window_start is not set')) AS window_start,
        coalesce(getvariable('window_end')::TIMESTAMPTZ, error('window_end is not set')) AS window_end,
        to_microseconds(coalesce(getvariable('proven_window')::DOUBLE * 1000000, error('proven_window is not set'))::BIGINT) AS proven
);

CREATE TEMP VIEW grid AS (
    SELECT minute
    FROM window_bounds,
        generate_series(window_start - INTERVAL 72 HOUR, window_end - INTERVAL 1 MINUTE, INTERVAL 1 MINUTE) AS m(minute)
);

CREATE TEMP VIEW minutes AS (
    SELECT minute FROM grid, window_bounds WHERE minute >= window_start
);

CREATE TEMP VIEW lines AS (
    SELECT timestamp AS ts, session_id, kind
    FROM read_json(getvariable('lines'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', session_id: 'VARCHAR', kind: 'VARCHAR'})
);

CREATE TEMP VIEW marks AS (
    SELECT ts, session_id FROM lines WHERE kind IN ('subscribe', 'refusal')
);

CREATE TEMP VIEW reaps AS (
    SELECT ts, session_id FROM lines WHERE kind = 'reaped'
);

CREATE TEMP VIEW kepts AS (
    SELECT ts, session_id FROM lines WHERE kind = 'kept'
);

CREATE TEMP TABLE churn AS (
    SELECT m.minute, coalesce(s.lines, 0) AS starts, coalesce(e.lines, 0) AS ends
    FROM minutes m
    LEFT JOIN (
        SELECT date_trunc('minute', k.ts) AS minute, count(*) AS lines
        FROM (SELECT ts, lag(ts) OVER (PARTITION BY session_id ORDER BY ts) AS previous FROM marks) k, window_bounds
        WHERE k.ts >= window_start AND k.ts < window_end AND (k.previous IS NULL OR k.previous < k.ts - INTERVAL 61 MINUTE)
        GROUP BY 1
    ) s USING (minute)
    LEFT JOIN (
        SELECT date_trunc('minute', r.ts) AS minute, count(*) AS lines
        FROM reaps r, window_bounds
        WHERE r.ts >= window_start AND r.ts < window_end
        GROUP BY 1
    ) e USING (minute)
);

CREATE TEMP VIEW starts AS (
    SELECT pod, min(timestamp) AS started
    FROM read_json(getvariable('lifetime'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', pod: 'VARCHAR'})
    GROUP BY pod
);

CREATE TEMP VIEW pods AS (
    SELECT pod, first_mark
    FROM read_json(getvariable('pods'), format = 'newline_delimited', columns = {pod: 'VARCHAR', first_mark: 'TIMESTAMPTZ'})
);

CREATE TEMP VIEW gauge AS (
    SELECT gauge, time, value, pod
    FROM read_json(getvariable('gauge'), format = 'newline_delimited', columns = {gauge: 'VARCHAR', time: 'TIMESTAMPTZ', value: 'DOUBLE', pod: 'VARCHAR'})
);

CREATE TEMP VIEW entries AS (
    SELECT minute, pod, lines
    FROM read_json(getvariable('entries'), format = 'newline_delimited', columns = {minute: 'TIMESTAMPTZ', pod: 'VARCHAR', lines: 'DOUBLE'})
);

CREATE TEMP VIEW ran AS (
    SELECT DISTINCT date_trunc('minute', time) AS minute, pod FROM gauge
    UNION
    SELECT minute, pod FROM entries WHERE lines > 0
);

CREATE TEMP VIEW run_minutes AS (
    SELECT minute, row_number() OVER (ORDER BY minute) AS idx FROM (SELECT DISTINCT minute FROM ran)
);

-- S at each minute of the grid, over the pods that ran in the 61 minutes up to it in which some
-- pod ran, and wrote a subscribe or refusal line by then.
CREATE TEMP VIEW bound AS (
    SELECT i.minute, min(coalesce(s.started, TIMESTAMPTZ '-infinity')) AS since
    FROM (SELECT g.minute, r.idx AS k FROM grid g ASOF JOIN run_minutes r ON r.minute <= g.minute) i
    JOIN run_minutes rm ON rm.idx > i.k - 61 AND rm.idx <= i.k
    JOIN ran r ON r.minute = rm.minute
    JOIN pods p ON p.pod = r.pod AND p.first_mark < i.minute + INTERVAL 1 MINUTE
    LEFT JOIN starts s ON s.pod = r.pod
    GROUP BY i.minute
);

-- Each subscribe or refusal line is a session's newest from its time until its next such line or
-- the first reaper delete line after it; a kept line in that span keeps it whatever S is.
CREATE TEMP VIEW spans AS (
    SELECT d.*, kp.ts IS NOT NULL AND kp.ts < d.until AS kept
    FROM (
        SELECT k.session_id, k.ts AS mark_ts, least(k.next_ts, coalesce(r.ts, TIMESTAMPTZ 'infinity')) AS until
        FROM (
            SELECT session_id, ts, coalesce(lead(ts) OVER (PARTITION BY session_id ORDER BY ts), TIMESTAMPTZ 'infinity') AS next_ts
            FROM marks
        ) k
        ASOF LEFT JOIN reaps r ON r.session_id = k.session_id AND r.ts > k.ts
    ) d
    ASOF LEFT JOIN kepts kp ON kp.session_id = d.session_id AND kp.ts > d.mark_ts
);

-- S over the grid as runs of consecutive minutes with one value, a minute with no S bounding
-- nothing, so a span is held to S once a run and never joined to each minute it covers.
CREATE TEMP VIEW s_runs AS (
    SELECT since, min(minute) AS run_from, max(minute) AS run_to
    FROM (
        SELECT minute, since,
            row_number() OVER (ORDER BY minute) - row_number() OVER (PARTITION BY since ORDER BY minute) AS run
        FROM (
            SELECT g.minute, coalesce(b.since, TIMESTAMPTZ '-infinity') AS since
            FROM grid g
            LEFT JOIN bound b USING (minute)
        )
    )
    GROUP BY since, run
);

-- The grid minutes at which a span makes its session a candidate, in each run of S: from the first
-- minute at or after both its line and the run's start to the last before its end in the run.
CREATE TEMP TABLE candidate_spans AS (
    SELECT c.session_id, c.since, least(c.run_to, l.minute) AS until
    FROM (
        SELECT x.session_id, x.until AS span_until, x.run_to, f.minute AS since
        FROM (
            SELECT s.session_id, s.until, r.run_to, greatest(s.mark_ts, r.run_from) AS start
            FROM spans s
            JOIN s_runs r ON r.run_to >= s.mark_ts AND r.run_from < s.until AND (s.kept OR s.mark_ts >= r.since)
        ) x
        ASOF JOIN grid f ON x.start <= f.minute
    ) c
    ASOF JOIN grid l ON c.span_until > l.minute
    WHERE c.since <= least(c.run_to, l.minute)
);

CREATE TEMP TABLE candidate_minutes AS (
    SELECT DISTINCT m.minute, c.session_id
    FROM minutes m
    JOIN candidate_spans c ON c.since <= m.minute AND c.until >= m.minute
);

CREATE TEMP VIEW within_72 AS (
    SELECT DISTINCT m.minute, c.session_id
    FROM minutes m
    JOIN candidate_spans c ON c.since <= m.minute AND c.until >= m.minute - INTERVAL 72 HOUR
);

CREATE TEMP VIEW recent AS (
    SELECT DISTINCT m.minute, k.session_id
    FROM minutes m
    CROSS JOIN window_bounds
    JOIN marks k ON k.ts > m.minute - proven AND k.ts <= m.minute
);

CREATE TEMP VIEW gauge_minutes AS (
    SELECT
        date_trunc('minute', time) AS minute,
        min(value) FILTER (WHERE gauge = 'envoy_active_sessions') AS sessions_least,
        max(value) FILTER (WHERE gauge = 'envoy_active_sessions') AS sessions_most
    FROM gauge
    GROUP BY 1
);

CREATE TEMP VIEW written AS (
    SELECT DISTINCT pod, minute FROM entries WHERE lines > 0
);

CREATE TEMP VIEW running AS (
    SELECT m.minute, p.pod
    FROM minutes m
    JOIN (SELECT pod, min(minute) AS first_minute, max(minute) AS last_minute FROM written GROUP BY pod) p
        ON m.minute >= p.first_minute AND m.minute <= p.last_minute
    UNION
    SELECT DISTINCT date_trunc('minute', g.time), g.pod
    FROM gauge g, window_bounds
    WHERE g.time >= window_start AND g.time < window_end
);

CREATE TEMP VIEW masked AS (
    SELECT r.minute, r.pod
    FROM running r
    LEFT JOIN written w USING (pod, minute)
    WHERE w.pod IS NULL
);

CREATE TEMP TABLE per_minute AS (
    SELECT
        m.minute,
        (SELECT count(*) FROM within_72 w WHERE w.minute = m.minute) AS candidates_72h,
        (SELECT count(*) FROM within_72 w JOIN recent r USING (minute, session_id) WHERE w.minute = m.minute) AS recent,
        (SELECT count(*) FROM candidate_minutes c WHERE c.minute = m.minute) AS candidates,
        (SELECT count(*) FROM recent r WHERE r.minute = m.minute) AS proven,
        g.sessions_least,
        g.sessions_most,
        m.minute IN (SELECT minute FROM masked) AS masked
    FROM minutes m
    LEFT JOIN gauge_minutes g USING (minute)
);

CREATE TEMP VIEW role_claims AS (
    SELECT DISTINCT r.timestamp AS ts, r.session_id
    FROM read_json(getvariable('role_claims'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', session_id: 'VARCHAR'}) AS r
    WHERE r.session_id <> ''
);

CREATE TEMP VIEW claimed AS (
    SELECT DISTINCT m.minute, c.session_id
    FROM minutes m
    CROSS JOIN window_bounds
    JOIN role_claims c ON c.ts > m.minute - proven AND c.ts <= m.minute
    ANTI JOIN candidate_minutes cm ON cm.minute = m.minute AND cm.session_id = c.session_id
);

CREATE TEMP VIEW spacing AS (
    SELECT since, pod, epoch(since - lag(since) OVER (ORDER BY since)) AS seconds
    FROM (
        SELECT DISTINCT b.since, s.pod
        FROM bound b
        JOIN starts s ON s.started = b.since, window_bounds
        WHERE b.minute >= window_start
    )
);

CREATE TEMP VIEW served AS (
    SELECT s.pod, l.started
    FROM (SELECT DISTINCT pod FROM running) s
    LEFT JOIN starts l USING (pod)
);

CREATE TEMP VIEW windows AS (
    SELECT epoch(proven) AS proven_seconds FROM window_bounds
);

CREATE TEMP VIEW relay_gone AS (
    SELECT DISTINCT r.timestamp, r.session_id, r.pod
    FROM read_json(getvariable('relay_gone'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', session_id: 'VARCHAR', pod: 'VARCHAR'}) AS r,
        window_bounds
    WHERE r.timestamp >= window_start AND r.timestamp < window_end
);

CREATE TEMP VIEW epochs AS (
    SELECT session_id, refusal_only
    FROM read_json(getvariable('epochs'), format = 'newline_delimited', columns = {session_id: 'VARCHAR', refusal_only: 'BOOLEAN'})
);

CREATE TEMP VIEW refusal_minutes AS (
    SELECT DISTINCT m.minute, c.session_id
    FROM (
        SELECT c.*
        FROM candidate_spans c
        JOIN epochs e ON e.session_id = c.session_id AND e.refusal_only
    ) c
    JOIN minutes m ON c.since <= m.minute AND c.until >= m.minute
);

CREATE TEMP VIEW a_row AS (
    SELECT
        arg_max(minute, [candidates_72h - recent, -epoch(minute)]) AS minute,
        max(candidates_72h - recent) AS absent,
        max(candidates_72h - sessions_least) AS diagnostic,
        count(*) AS minutes
    FROM per_minute
    WHERE NOT masked
);

CREATE TEMP VIEW churn_lines AS (
    SELECT 'session_starts' AS part, minute, starts AS lines FROM churn
    UNION ALL
    SELECT 'session_ends', minute, ends FROM churn
);

CREATE TEMP VIEW churn_hours AS (
    SELECT part, arg_max(hour, [hour_lines, -epoch(hour)]) AS hour, max(hour_lines) AS lines
    FROM (SELECT part, date_trunc('hour', minute) AS hour, sum(lines) AS hour_lines FROM churn_lines GROUP BY ALL)
    GROUP BY part
);

CREATE TEMP VIEW churn_row AS (
    SELECT d.part, d.lines, d.minutes, d.mean, d.minute, d.peak, p.masked, h.hour, h.lines AS hour_lines,
        (SELECT coalesce(string_agg(strftime(pm.minute, '%H:%M'), ', ' ORDER BY pm.minute), 'none')
            FROM per_minute pm
            WHERE pm.masked AND pm.minute >= h.hour AND pm.minute < h.hour + INTERVAL 1 HOUR) AS hour_masked
    FROM (
        SELECT part, sum(lines) AS lines, count(*) AS minutes, sum(lines) / count(*) AS mean,
            arg_max(minute, [lines, -epoch(minute)]) AS minute, max(lines) AS peak
        FROM churn_lines
        GROUP BY part
    ) d
    JOIN churn_hours h USING (part)
    JOIN per_minute p USING (minute)
);

SELECT 'inputs' AS part, NULL::TIMESTAMPTZ AS minute, input AS pod, rows AS candidates_72h, NULL::BIGINT AS recent,
    NULL::BIGINT AS candidates, NULL::DOUBLE AS absent, NULL::DOUBLE AS live, NULL::DOUBLE AS diagnostic,
    NULL::BOOLEAN AS masked, NULL::DOUBLE AS ratio, NULL::VARCHAR AS note
FROM (
    SELECT 'lines' AS input, count(*) AS rows FROM lines
    UNION ALL SELECT 'starts', count(*) FROM starts
    UNION ALL SELECT 'entries', count(*) FROM entries
    UNION ALL SELECT 'gauge', count(*) FROM gauge
    UNION ALL SELECT 'role_claims', count(*) FROM role_claims
)
UNION ALL
SELECT 'minute', minute, NULL, candidates_72h, recent, candidates, candidates_72h - recent, sessions_least,
    candidates_72h - sessions_least, masked, NULL, NULL
FROM per_minute
UNION ALL
SELECT 'masked', minute, pod, NULL, NULL, NULL, NULL, NULL, NULL, true, NULL, NULL
FROM masked
UNION ALL
SELECT 'a', minute, NULL, NULL, NULL, NULL, absent, NULL, diagnostic, false, (SELECT proven_seconds FROM windows),
    minutes::VARCHAR || ' unmasked minutes; diagnostic is the largest count less the smallest envoy_active_sessions point; ratio is the proven window in seconds'
FROM a_row
UNION ALL
SELECT 'a_excess', a.minute, NULL, NULL, NULL, NULL, NULL,
    (SELECT sessions_most FROM gauge_minutes g WHERE g.minute = a.minute), NULL, NULL,
    (SELECT max(sessions_most) FROM gauge_minutes g WHERE g.minute >= a.minute - INTERVAL 72 HOUR AND g.minute < a.minute),
    'live is the largest of the pods'' envoy_active_sessions points at A''s minute, ratio the largest at a minute of the 72 hours before it; each pod counts the shared registry, so the points are not summed'
FROM a_row a
UNION ALL
SELECT 'refusal_only', NULL, NULL, (SELECT count(DISTINCT session_id) FROM refusal_minutes), NULL,
    (SELECT coalesce(max(sessions), 0) FROM (SELECT count(*) AS sessions FROM refusal_minutes GROUP BY minute)), NULL, NULL, NULL, NULL, NULL,
    'candidates through a refusal line alone, with no subscribe line in the log read: candidates the most at a minute of the day, candidates_72h over the day'
UNION ALL
SELECT 'live', NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, max(ratio),
    'candidates over the largest envoy_active_sessions point: p99 ' || coalesce(quantile_disc(ratio, 0.99)::VARCHAR, 'none')
        || ' over ' || count(*)::VARCHAR || ' minutes; gone horizon 1h0m0s plus a reap interval of 1m0s'
FROM (SELECT candidates / sessions_most AS ratio FROM per_minute WHERE sessions_most > 0)
UNION ALL
SELECT 'proven', NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, max(share),
    'the largest share of the largest envoy_active_sessions point with a subscribe or refusal line in the '
        || (SELECT proven_seconds FROM windows)::VARCHAR || ' seconds before; mean '
        || coalesce(round(avg(share), 4)::VARCHAR, 'none') || ', least ' || coalesce(round(min(share), 4)::VARCHAR, 'none')
        || ' over ' || count(*)::VARCHAR || ' minutes'
FROM (SELECT proven / sessions_most AS share FROM per_minute WHERE sessions_most > 0)
UNION ALL
SELECT 'relay_gone', NULL, NULL, count(*), NULL, NULL, NULL, NULL, NULL, NULL, NULL,
    'the relay stopped this many sessions with no record in the day: clean stops the candidates count'
FROM relay_gone
UNION ALL
SELECT 'role_claims', NULL, NULL, (SELECT count(DISTINCT session_id) FROM claimed), max(sessions)::BIGINT, NULL, NULL, NULL, NULL, NULL, NULL,
    CASE WHEN (SELECT count(*) FROM role_claims) = 0
        THEN 'cannot be read: no role-claim line naming a session was read'
        ELSE 'sessions a role-claim line shows alive that are no candidate: candidates_72h over the day, recent the most at a minute; a lower bound, since a claim answered 200 writes no line'
    END
FROM (SELECT m.minute, count(c.session_id) AS sessions FROM minutes m LEFT JOIN claimed c USING (minute) GROUP BY m.minute)
UNION ALL
SELECT part, minute, hour::VARCHAR, lines::BIGINT, hour_lines::BIGINT, peak, NULL, hour_lines / 60, NULL, masked, mean,
    'candidates_72h is the day''s count and ratio its mean a minute over ' || minutes::VARCHAR
        || ' minutes; minute is the busiest minute, candidates its count, masked its mask; pod is the busiest clock hour, recent its count, live its count over 60; masked minutes in that hour: '
        || hour_masked
FROM churn_row
UNION ALL
SELECT 'start_spacing', since, pod, NULL, NULL, NULL, NULL, NULL, NULL, NULL, seconds,
    'a pod start that is S at a minute of the day; ratio is the seconds since the one before'
FROM spacing
UNION ALL
SELECT 'pod', started, pod, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL,
    CASE WHEN started IS NULL THEN 'no start line in the log read: it started before the read' END
FROM served
UNION ALL
SELECT 'oldest_pod', min(s.started), arg_min(s.pod, s.started), NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL,
    CASE WHEN bool_and(s.started IS NOT NULL) AND min(s.started) >= any_value(window_end) - INTERVAL 30 DAY
        THEN 'every pod started inside the 30 days the log keeps'
        ELSE 'NOT every pod started inside the 30 days the log keeps'
    END
FROM served s, window_bounds
ORDER BY part, minute, pod;
