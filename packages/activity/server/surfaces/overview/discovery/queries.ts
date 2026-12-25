const cut = `fromUnixTimestamp64Milli({from:Int64}, 'UTC') AS lower,
  fromUnixTimestamp64Milli({to:Int64}, 'UTC') AS upper,
  fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC') AS observed`;
const limit = `LIMIT {limit:UInt32}
  SETTINGS max_rows_to_read = 50000000, read_overflow_mode = 'throw'`;
const visibleLoads = `(SELECT host, batch FROM transcripts.loads FINAL WHERE loaded_at < observed)`;
const pullLinks = `SELECT issue_key, toString(repo) AS repo, number
  FROM events.issue_pull_requests_public WHERE opened_at < observed AND issue_key != ''`;

/** The sessions whose raw positive spend in one whole hour of the scan reaches the cost threshold.
 * Raw positive spend is an upper bound on the deduplicated priced subtotal, so this input keeps
 * every session that the estimated-cost check could flag. */
export const costInputQuery = `-- discovery: estimated-cost-input
  WITH ${cut}, expensive_hours AS (
    SELECT host, session_id, toStartOfHour(ts) AS hour, sum(cost_usd) AS ceiling
    FROM transcripts.usage
    WHERE role = 'assistant' AND host != '' AND session_id != '' AND cost_usd > 0 AND ts >= lower AND ts < upper
      AND (host, batch) IN ${visibleLoads}
    GROUP BY host, session_id, hour
    HAVING ceiling >= 10 AND hour >= lower + INTERVAL 1 HOUR AND hour + INTERVAL 1 HOUR <= upper
  )
  SELECT toString(host) AS host, session_id AS sessionId
  FROM expensive_hours GROUP BY host, session_id ORDER BY max(ceiling) DESC, host, sessionId ${limit}`;

/**
 * One store query for each Discovery check, each returning at most `limit` rows.
 * The message-flood query reads Envoy deliveries from transcripts: Envoy writes each delivered
 * message into the agent's transcript as a user turn that starts with its header, and the sorting
 * key starts with `kind`, so the kind filter keeps the read small.
 * Its `at` is the start of a 15-minute bucket, so the first bucket can start before the scan does;
 * the scan then dates that lead at its own start and keys it by the bucket.
 */
export const discoveryQueries = {
  "unlinked-session": `-- discovery: unlinked-session
    WITH ${cut},
    long_spans AS (
      SELECT host, session_id, parent_session, title, cwd, ended_at,
        toUnixTimestamp64Milli(ended_at) - toUnixTimestamp64Milli(started_at) AS elapsed_ms
      FROM transcripts.sessions_latest
      WHERE host != '' AND session_id != '' AND n_lines >= 500
        AND started_at >= lower AND ended_at < upper AND elapsed_ms >= 10800000
        AND (host, batch) IN ${visibleLoads}
    ), tied AS (
      SELECT host, session_id FROM events.issue_sessions FINAL
      WHERE NOT is_deleted AND issue_key != ''
        AND (host, session_id) IN (
          SELECT host, session_id FROM long_spans
          UNION DISTINCT SELECT host, assumeNotNull(parent_session) FROM long_spans WHERE notEmpty(parent_session)
        )
    )
    SELECT toString(host) AS host, session_id AS sessionId, toUnixTimestamp64Milli(ended_at) AS at,
      elapsed_ms AS elapsedMs
    FROM long_spans
    WHERE (host, session_id) NOT IN (SELECT host, session_id FROM tied)
      AND (host, ifNull(parent_session, '')) NOT IN (SELECT host, session_id FROM tied)
      AND NOT match(ifNull(title, ''), '^Legion [a-z][a-z0-9-]* · [A-Z][A-Z0-9]*-[0-9]+$')
      AND NOT match(ifNull(cwd, ''), '(?:^/legion/workspaces/[^/]+/[^/]+/[a-z][a-z0-9]*-[0-9]+(?:/|$)|/agents/farm/[a-z][a-z0-9]*-[0-9]+(?:[-/]|$))')
    ORDER BY elapsedMs DESC, host, sessionId ${limit}`,

  "answered-wait": `-- discovery: answered-wait
    WITH ${cut}, answers AS (
      SELECT issue_key, coalesce(nullIf(JSONExtractString(payload, 'ask_id'), ''), JSONExtractString(payload, 'id')) AS ask,
        max(issued_at) AS answered_at
      FROM events.dispatch_events_public
      WHERE type = 'ask.answered' AND issue_key != '' AND ask != ''
        AND issued_at >= lower AND issued_at < upper AND written_at < observed
      GROUP BY issue_key, ask
    )
    SELECT w.issue_key AS issue, w.ask_id AS ask, toUnixTimestamp64Milli(a.answered_at) AS at,
      toUnixTimestamp64Milli(upper) - toUnixTimestamp64Milli(a.answered_at) AS elapsedMs
    FROM events.person_waits_public AS w INNER JOIN answers AS a ON (w.issue_key, w.ask_id) = (a.issue_key, a.ask)
    WHERE w.open = 1 AND w.from_at <= a.answered_at AND elapsedMs >= 1800000
    GROUP BY issue, ask, at, elapsedMs ORDER BY at DESC, issue, ask ${limit}`,

  "review-receipts": `-- discovery: review-receipts
    WITH ${cut}, reviews AS (
      SELECT repository AS repo, number, JSONExtractUInt(payload, 'review_id') AS id,
        parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'submitted_at'), 3, 'UTC') AS event_at
      FROM events.github_deliveries_public
      WHERE kind = 'review' AND action = 'submitted' AND number > 0 AND id > 0
        AND received_at >= lower AND received_at < observed AND event_at >= lower AND event_at < upper
    ), ranked AS (
      SELECT repo, number, uniqExact(id) AS reviews, min(toUnixTimestamp64Milli(event_at)) AS firstAt,
        max(toUnixTimestamp64Milli(event_at)) AS at,
        toString(argMin(id, tuple(event_at, id))) AS first, toString(argMax(id, tuple(event_at, id))) AS last
      FROM reviews GROUP BY repo, number HAVING reviews >= 8
      ORDER BY reviews DESC, repo, number LIMIT {limit:UInt32}
    ), links AS (${pullLinks} AND (repo, number) IN (SELECT repo, number FROM ranked))
    SELECT r.repo AS repo, r.number AS number, r.reviews AS reviews, r.first AS first, r.last AS last, r.at AS at,
      arraySort(groupUniqArrayIf(l.issue_key, l.issue_key != '')) AS issueKeys
    FROM ranked AS r LEFT JOIN links AS l ON (r.repo, r.number) = (l.repo, l.number)
    GROUP BY repo, number, reviews, first, last, at ORDER BY reviews DESC, repo, number ${limit}`,

  "estimated-cost": `-- discovery: estimated-cost
    WITH ${cut}, responses AS (
      SELECT host, session_id,
        argMax(tuple(ts, cost_usd), tuple(batch, raw_line)) AS response
      FROM transcripts.usage
      WHERE role = 'assistant' AND host != '' AND session_id != '' AND ts >= lower AND ts < upper
        AND (host, batch) IN ${visibleLoads}
        AND (host, session_id) IN (SELECT arrayJoin(arrayZip({hosts:Array(String)}, {sessions:Array(String)})))
      GROUP BY host, session_id,
        if(notEmpty(response_id) AND response_id_kind != 'synthetic', ifNull(response_id, ''), ''),
        if(notEmpty(response_id) AND response_id_kind != 'synthetic', 0, toUnixTimestamp64Milli(ts)),
        if(notEmpty(response_id) AND response_id_kind != 'synthetic', 0, seq)
    ), hours AS (
      SELECT host, session_id, toStartOfHour(response.1) AS hour, max(response.1) AS last_usage,
        sumIf(response.2, response.2 >= 0) AS estimate, countIf(isNull(response.2) OR response.2 < 0) AS unpriced
      FROM responses GROUP BY host, session_id, hour
    ), compared AS (
      SELECT *, lagInFrame(hour, 1) OVER w AS prior_hour, lagInFrame(estimate, 1) OVER w AS previous,
        lagInFrame(unpriced, 1) OVER w AS previous_unpriced
      FROM hours WINDOW w AS (PARTITION BY host, session_id ORDER BY hour)
    ), ranked AS (
      SELECT * FROM compared
      WHERE prior_hour >= lower AND prior_hour + INTERVAL 1 HOUR = hour AND hour + INTERVAL 1 HOUR <= upper
        AND estimate >= 10 AND previous > 0 AND estimate >= 4 * previous
      ORDER BY estimate - previous DESC, host, session_id, hour LIMIT {limit:UInt32}
    ), ties AS (
      SELECT host, session_id, issue_key, started_at, ended_at FROM events.issue_sessions FINAL
      WHERE NOT is_deleted AND issue_key != '' AND started_at < upper AND (ended_at IS NULL OR ended_at > lower)
        AND (host, session_id) IN (SELECT host, session_id FROM ranked)
    )
    SELECT toString(r.host) AS host, r.session_id AS sessionId, toUnixTimestamp64Milli(toDateTime64(r.hour, 3)) AS hour,
      toUnixTimestamp64Milli(r.last_usage) AS at, r.estimate AS estimate, r.previous AS previous,
      r.unpriced + r.previous_unpriced AS unpriced,
      arraySort(groupUniqArrayIf(t.issue_key, t.issue_key != '' AND t.started_at <= r.last_usage
        AND (t.ended_at IS NULL OR t.ended_at > r.last_usage))) AS issueKeys
    FROM ranked AS r LEFT JOIN ties AS t ON (r.host, r.session_id) = (t.host, t.session_id)
    GROUP BY host, sessionId, hour, at, estimate, previous, unpriced
    ORDER BY estimate - previous DESC, host, sessionId, hour ${limit}`,

  "check-gap": `-- discovery: check-gap
    WITH ${cut}, attempts AS (
      SELECT repository AS repo, run_id, run_attempt AS attempt, head_sha,
        min(run_started_at) AS started,
        maxIf(toUnixTimestamp64Milli(updated_at), status = 'completed') AS ended,
        groupUniqArrayArray(pull_requests) AS pulls
      FROM events.ci_runs_public
      WHERE received_at >= lower - INTERVAL 1 DAY AND received_at < observed AND written_at < observed
        AND run_attempt > 0 AND head_sha != '' AND run_id > 0
      GROUP BY repo, run_id, attempt, head_sha
    ), pairs AS (
      SELECT *, lagInFrame(ended, 1) OVER w AS previousEnd, lagInFrame(attempt, 1) OVER w AS previousAttempt,
        lagInFrame(pulls, 1) OVER w AS previousPulls
      FROM attempts WINDOW w AS (PARTITION BY repo, run_id, head_sha ORDER BY attempt)
    ), ranked AS (
      SELECT repo, run_id, attempt, toUnixTimestamp64Milli(started) AS at, previousEnd,
        arrayDistinct(arrayConcat(pulls, previousPulls)) AS numbers
      FROM pairs WHERE started >= lower AND started < upper AND previousAttempt = attempt - 1
        AND previousEnd > 0 AND at - previousEnd >= 3600000
      ORDER BY at - previousEnd DESC, repo, run_id, attempt LIMIT {limit:UInt32}
    ), links AS (${pullLinks} AND (repo, number) IN (SELECT repo, arrayJoin(numbers) FROM ranked)),
    expanded AS (SELECT *, arrayJoin(emptyArrayToSingle(numbers)) AS number FROM ranked)
    SELECT r.repo AS repo, toString(r.run_id) AS runId, r.attempt AS attempt, r.at AS at, r.previousEnd AS previousEnd,
      arraySort(groupUniqArrayIf(l.issue_key, l.issue_key != '')) AS issueKeys
    FROM expanded AS r LEFT JOIN links AS l ON (r.repo, r.number) = (l.repo, l.number)
    GROUP BY repo, runId, attempt, at, previousEnd ORDER BY at - previousEnd DESC, repo, runId, attempt ${limit}`,

  "message-flood": `-- discovery: message-flood
    WITH ${cut}, deliveries AS (
      SELECT host, session_id, ts,
        regexpExtract(text, '^envoy:[[:space:]]+(?:to:[^[:cntrl:]]*[[:space:]]+)?from: (?:[^[:space:]]*~)?([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})[[:space:]]', 1) AS sender,
        regexpExtract(text, '[[:space:]]owner: ([A-Z][A-Z0-9]*-[0-9]+)', 1) AS owner
      FROM transcripts.messages
      WHERE kind = 'user' AND role = 'user' AND startsWith(text, 'envoy:')
        AND ts >= lower AND ts < upper AND host != '' AND session_id != ''
        AND (host, batch) IN ${visibleLoads}
    )
    SELECT sender, at, messages, recipients, hosts, first, last, toString(first_host) AS host,
      first_session AS sessionId, issueKeys
    FROM (
      SELECT sender, toUnixTimestamp(toStartOfFifteenMinutes(ts)) * 1000 AS at,
        count() AS messages, uniqExact(host, session_id) AS recipients, uniqExact(host) AS hosts,
        toUnixTimestamp64Milli(min(ts)) AS first, toUnixTimestamp64Milli(max(ts)) AS last,
        argMin(host, ts) AS first_host, argMin(session_id, ts) AS first_session,
        arraySlice(arraySort(groupUniqArrayIf(owner, owner != '')), 1, 20) AS issueKeys
      FROM deliveries WHERE sender != ''
      GROUP BY sender, at HAVING messages >= 200 AND recipients >= 20
    )
    ORDER BY messages DESC, sender, at ${limit}`,
} as const;
