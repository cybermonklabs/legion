const lower = "fromUnixTimestamp64Milli({from:Int64}, 'UTC')";
const upper = "fromUnixTimestamp64Milli({to:Int64}, 'UTC')";
const observed = "fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')";
const previous = "fromUnixTimestamp64Milli({previous:Int64}, 'UTC')";
const issueFilter = "(empty({issueKeys:Array(String)}) OR issue_key IN {issueKeys:Array(String)})";
const pairs = "(SELECT arrayJoin(arrayZip({hosts:Array(String)}, {sessions:Array(String)})))";
// The store does not move the end it keeps with a link when the session works on, so a link also
// enters the generation when its session's transcript, as loaded by the observation, overlaps the
// window. The stored span still admits a link whose session has no transcript row. `named` limits
// the transcripts read to given sessions, which the store finds by its sort key.
function activeSessionsOf(named = "") {
  return `(SELECT host, session_id FROM transcripts.sessions
    WHERE ${named}started_at < ${upper} AND ended_at > ${lower}
      AND (host, batch) IN (SELECT host, batch FROM transcripts.loads FINAL WHERE loaded_at < ${observed}))`;
}
const activeSessions = activeSessionsOf();
const memberBounds = `((started_at < ${upper} AND (ended_at IS NULL OR ended_at > ${lower}))
    OR (host, session_id) IN ${activeSessions})`;
const canonicalIssue = "match(issue_key, '^[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)*-[1-9][0-9]*$')";
const liveMembers = `FROM events.issue_sessions FINAL WHERE is_deleted = 0 AND ${memberBounds} AND ${issueFilter}`;
const memberRows = `${liveMembers} AND ${canonicalIssue} AND host != ''`;
const memberPairs = `(SELECT host, session_id ${memberRows})`;
const namedMemberRows = `FROM events.issue_sessions FINAL WHERE is_deleted = 0 AND (host, session_id) IN ${pairs}
    AND ((started_at < ${upper} AND (ended_at IS NULL OR ended_at > ${lower}))
      OR (host, session_id) IN ${activeSessionsOf(`(host, session_id) IN ${pairs} AND `)})
    AND ${issueFilter} AND ${canonicalIssue} AND host != ''`;
// A run of consecutive member keys, named by its first and last key. A part of any size is then a
// short request, and the store skips by its sort key in every table that has this filter. A part
// takes no list of its sessions: the list of 32,768 would pass the store's 128 KiB limit on a form
// field (a list fits about 2,048), so the reads of given sessions, which name them, go in parts
// of 2,048 (`selectedIntervalRevisions`).
const memberRange = `(host, session_id) >= ({lowHost:String}, {lowSession:String})
      AND (host, session_id) <= ({highHost:String}, {highSession:String})`;
const snapshotType = "type IN ('issue.created', 'issue.updated', 'issue.closed')";
/**
 * The most ancestors Dispatch names on an issue's snapshot: it follows the parents to this depth
 * and stops, so a chain this long may stop before a top-level issue.
 */
export const dispatchAncestorCap = 32;
// The place of a Dispatch event in the store's order: issue time, event ID, write time, as text
// that sorts in that order.
const eventOrder = `concat(
          leftPad(toString(toUnixTimestamp64Milli(issued_at)), 15, '0'),
          leftPad(toString(event_id), 20, '0'),
          leftPad(toString(toUnixTimestamp64Milli(written_at)), 15, '0'))`;
// The Dispatch events an issue read takes: every event of the cut, or after a previous refresh
// those the store wrote since its observation and those issued since its window's end.
const issueEventsRead = `written_at < ${observed} AND issued_at < ${upper} AND ${issueFilter}
        AND (written_at >= ${previous} OR issued_at >= fromUnixTimestamp64Milli({previousTo:Int64}, 'UTC'))`;
const countedInterval = `tupleElement(x, 'clock') = 'whole' AND tupleElement(x, 'counted') = 1
  AND tupleElement(x, 'ended_at') > tupleElement(x, 'started_at')`;
const latestTime = "toDateTime64('2299-12-31 23:59:59.999', 3, 'UTC')";
const earliestTime = "toDateTime64('1900-01-01 00:00:00', 3, 'UTC')";
const loadedBatches = `SELECT host, batch FROM transcripts.loads FINAL WHERE loaded_at >= ${previous}`;
const loadingSessions = `SELECT host, session_id FROM events.session_batches
    WHERE (host, batch) IN (
      SELECT host, batch FROM transcripts.load_starts
      WHERE (host, batch) NOT IN (SELECT host, batch FROM transcripts.loads)
    )`;
const invalidatedSessions = `SELECT host, session_id FROM events.session_invalidations WHERE at >= ${previous}`;
// The recovery, change and replacement reads take every reset row, without FINAL. FINAL merges
// every reset row of the ranges it reads, and its memory grows with the table, past the store's
// limit on a large one. The table has no version column, so FINAL only keeps the last row written
// for a key: every row finds each reset that FINAL finds, and also a full reset that a usage reset
// of the same file and batch replaced.

/**
 * The transcript row at the cut of each session `keys` names (a subquery of `(host, session_id)`),
 * one row per session, with its `row_state`:
 * - `exact`: the newest present committed row, when there is no row from outside the cut or its
 *   batch matches the newest committed touch in `events.session_batches`.
 * - `approximate`: a committed row and a row from outside the cut are present, but the newest
 *   committed row does not match a committed touch at the latest batch. A touch may come from a
 *   message, call or reset, so it cannot prove that a merge replaced a row. A span uses the newest
 *   present row's bounds clipped to the cut. Membership reads use the committed values.
 * - `replaced`: no row of a committed batch is present, every present row is of a batch the cut did
 *   not commit, and `events.session_batches` names the session in a committed batch. The index
 *   proves a write of the session, not a session row, so the session's existence at the cut is
 *   unknown; it has no values.
 * - `rowless`: no row of the session is present at all, though `events.session_batches` names it in
 *   a committed batch (a reset, or a batch that wrote only its messages or calls). Its existence at
 *   the cut is unknown; it has no values.
 * A key with no committed row or committed name has no proof of existence at the cut.
 * Existence and every field that decides a membership or visibility come only from committed rows;
 * a later row only gives approximate values to a session a committed row proves.
 */
export function sessionRowsAtCut(fields: readonly string[], keys: string, committedValues = false) {
  const committedBatches = `(SELECT host, batch FROM transcripts.loads FINAL WHERE loaded_at < ${observed})`;
  const clipped = fields.map((field) =>
    field === "started_at" || field === "ended_at"
      ? `if(isNull(${field}), NULL, least(${field}, ${observed}))`
      : field
  );
  const values = fields
    .map(
      (field, i) =>
        `multiIf(row_state = 'exact', at_cut.${i + 1}, row_state = 'approximate', ${committedValues ? "at_cut" : "newest"}.${i + 1}, NULL) AS ${field}`
    )
    .join(",\n    ");
  return `SELECT host, session_id, row_state,
    ${values}
  FROM (
    SELECT if(r.session_id = '', n.host, r.host) AS host,
      if(r.session_id = '', n.session_id, r.session_id) AS session_id,
      multiIf(isNotNull(r.kept) AND (r.newer = 0 OR r.kept = n.named), 'exact',
        isNotNull(r.kept), 'approximate', r.newer > 0, 'replaced', 'rowless') AS row_state,
      r.at_cut AS at_cut, r.newest AS newest
    FROM (
      SELECT host, session_id, maxOrNullIf(batch, committed) AS kept, countIf(NOT committed) AS newer,
        argMaxIf(tuple(${fields.join(", ")}), batch, committed) AS at_cut,
        argMax(tuple(${clipped.join(", ")}), batch) AS newest
      FROM (
        SELECT host, session_id, batch, ${fields.join(", ")},
          (host, batch) IN ${committedBatches} AS committed
        FROM transcripts.sessions WHERE (host, session_id) IN ${keys}
      )
      GROUP BY host, session_id
    ) AS r
    FULL OUTER JOIN (
      SELECT host, session_id, maxOrNull(batch) AS named FROM events.session_batches
      WHERE (host, session_id) IN ${keys} AND (host, batch) IN ${committedBatches}
      GROUP BY host, session_id
    ) AS n ON (r.host, r.session_id) = (n.host, n.session_id)
    WHERE isNotNull(r.kept) OR isNotNull(n.named)
  )`;
}

function transcriptSpans(selected: string) {
  const overlaps = `started_at < ${upper} AND ended_at > ${lower} AND ended_at > started_at`;
  return `SELECT toString(host) AS host, session_id AS sessionId,
    if(${overlaps}, toUnixTimestamp64Milli(started_at), NULL) AS \`from\`,
    if(${overlaps}, toUnixTimestamp64Milli(ended_at), NULL) AS \`to\`,
    row_state AS state
  FROM (${sessionRowsAtCut(["started_at", "ended_at"], selected)})
  WHERE row_state != 'exact' OR (${overlaps})
  ORDER BY host, sessionId`;
}

function compactions(members: string, sessions: string) {
  return `WITH members AS (
    SELECT issue_key, host, session_id ${members}
  ), native AS (
    SELECT host, session_id, seq, ts FROM transcripts.messages
    WHERE kind = 'system' AND role = 'compaction' AND ts >= ${lower} AND ts < ${upper}
      AND (host, session_id) IN ${sessions}
      AND (host, batch) IN (SELECT host, batch FROM transcripts.loads FINAL WHERE loaded_at < ${observed})
  )
  SELECT DISTINCT m.issue_key AS issueKey,
    concat('compaction-', toJSONString((n.host, n.session_id, n.seq, n.ts))) AS id,
    toUnixTimestamp64Milli(assumeNotNull(n.ts)) AS at, 'compaction' AS kind, 'Context compacted' AS label,
    CAST(NULL, 'Nullable(String)') AS href, toString(n.host) AS host, n.session_id AS sessionId
  FROM native AS n INNER JOIN members AS m ON (n.host, n.session_id) = (m.host, m.session_id)
  ORDER BY at, issueKey, id`;
}

// The classifier's cuts select candidates, not the live input rows it reads. A
// later or unproven write means the retained result cannot certify this observation.
// The join takes only the member batches' rows from both tables, by their (host, batch) key, so
// its right side does not grow with the loads history when the store keeps the join order as
// written. Both conditions sit on the join, where the store builds one set for them; a condition
// inside either side would read the hosts' batches again for a set of its own. The left side
// also holds other sessions of those batches, which no selected state row joins.
function intervalRevisions(selected: string, scanned = "") {
  return `WITH
    (SELECT maxOrNull(epoch) FROM events.session_intervals_epochs) AS active_epoch,
    member_batches AS (
      SELECT host, batch FROM events.session_batches
      WHERE ${scanned}(host, session_id) IN ${selected}
    ), committed AS (
      SELECT host, batch, toInt64(_block_number) AS block, toNullable(loaded_at) AS loaded_at
      FROM transcripts.loads
    ), latest_load AS (
      SELECT b.host AS host, b.session_id AS session_id, max(l.block) AS latest_block,
        count() AS batch_count,
        countIf(isNull(l.loaded_at) OR l.loaded_at >= ${observed}) AS unproven_batches
      FROM events.session_batches AS b LEFT JOIN committed AS l ON (b.host, b.batch) = (l.host, l.batch)
        AND (l.host, l.batch) IN (SELECT host, batch FROM member_batches)
      WHERE (b.host, b.batch) IN (SELECT host, batch FROM member_batches)
      GROUP BY b.host, b.session_id
    ), latest_invalidation AS (
      SELECT host, session_id, maxOrNull(toInt64(_block_number)) AS latest_block,
        countIf(at >= ${observed}) AS future_invalidations
      FROM events.session_invalidations WHERE ${scanned}(host, session_id) IN ${selected}
      GROUP BY host, session_id
    ), latest_state AS (
      SELECT host, session_id, max(version) AS latest_version,
        argMax(tuple(toString(outcome), cut_loads, cut_inval, epoch), version) AS proof
      FROM events.session_state_sets FINAL WHERE ${scanned}(host, session_id) IN ${selected}
      GROUP BY host, session_id
    )
    SELECT toString(s.host) AS host, s.session_id AS sessionId, toString(s.latest_version) AS revision,
      toUInt8(ifNull(s.proof.1 = 'ok' AND s.proof.4 = active_epoch
        AND l.batch_count > 0 AND l.unproven_batches = 0 AND s.proof.2 >= l.latest_block
        AND ifNull(v.future_invalidations, 0) = 0
        AND (isNull(v.latest_block) OR s.proof.3 >= v.latest_block), 0)) AS certified,
      toUInt8(s.proof.1 = 'refused') AS refused
    FROM latest_state AS s
    LEFT JOIN latest_load AS l ON (s.host, s.session_id) = (l.host, l.session_id)
    LEFT JOIN latest_invalidation AS v ON (s.host, s.session_id) = (v.host, v.session_id)
    ORDER BY host, sessionId`;
}

/**
 * The most sessions the writer reads issue links of by name. Each part of that read, as many
 * sessions as fit the store's form field, reads the key columns of every link and the transcript
 * rows of every block that holds a named session, whatever the part's size; past this number the
 * writer reads every link instead.
 */
export const memberKeyedSessions = 6_000;

/**
 * The most classifier runs before the newest run among a refresh's kept answers that the next
 * refresh's classifier change read looks through for a run whose cut is older than the cut the
 * classifier had taken by its bound. That run started before the bound and the classifier runs one
 * at a time, so every earlier run ended before it, and the read names that run and every later
 * one; when none of these runs is that old, the writer reads every member's classifier revision.
 */
export const revisionFloorRuns = 64n;

// A root claim row keeps its session's transcript span in `started_at` and
// `ended_at`, and each claim of the issue in `claim_periods`. The column arrives with that
// migration, so the reader asks for it only when `claimPeriodsColumn` finds it.
// A link gets one word per kind it holds: `title` and `folder` from the session's own title and
// working directory, `parent` and `claim` from the store's kind or its claim periods, and `other`
// for a kind this version does not name, so a new kind never leaves a link without a word.
// A kind this version does not name is a tie of its own, so such a link keeps its whole span; a
// row whose claims name it is a claim row, even with no kind, and belongs during its claim
// periods. A claim event of the issue by the session in the link's span also gives `claim`: the
// writer adds that word from the claims it keeps (`claims`), testing them against `claimFrom` and
// `claimTo`, the span in whole milliseconds rounded up, which a claim's millisecond time is in
// exactly when it is in the span. The read returns every live link of the window, also one with an
// invalid issue key or no host, which the reader reports to the writer and drops; the writer keeps
// those for the issue-link coverage, so the coverage read reads no link of its own.
// With `named`, the read takes the links of the sessions `pairs` names only, by the same rules,
// and each session's transcript end (`transcriptTo`), so the writer can tell whether a link it
// keeps is still in a later window without reading it again. The store keeps links by issue, so a
// filter on the session reads every link's key columns; the read finds the named links' keys that
// way, then reads their rows by key and version. The named read also returns the latest end of
// present committed transcript rows that started before the window's end.
function members(claimPeriods: boolean, named = false) {
  const periods = claimPeriods ? ", claim_periods" : "";
  const sources = named
    ? `WITH links AS (
    SELECT issue_key, host, session_id,
      argMax(tuple(started_at, ended_at, found_by, worker_role, role, is_deleted${periods}), version) AS row
    FROM events.issue_sessions
    WHERE (issue_key, host, session_id) IN (
      SELECT issue_key, host, session_id FROM events.issue_sessions WHERE (host, session_id) IN ${pairs}
    ) AND ${issueFilter}
    GROUP BY issue_key, host, session_id
  ), spans AS (
    SELECT host, session_id,
      maxIf(ended_at, started_at < ${upper} AND (host, batch) IN (
        SELECT host, batch FROM transcripts.loads FINAL WHERE loaded_at < ${observed}
      )) AS transcript_to
    FROM transcripts.sessions WHERE (host, session_id) IN ${pairs}
    GROUP BY host, session_id
  ), members AS (
    SELECT l.issue_key AS issue_key, l.host AS host, l.session_id AS session_id,
      l.row.1 AS started_at, l.row.2 AS ended_at, l.row.3 AS found_by, l.row.4 AS worker_role,
      l.row.5 AS role${claimPeriods ? ", l.row.7 AS claim_periods" : ""},
      t.transcript_to AS transcript_to
    FROM links AS l LEFT JOIN spans AS t ON (l.host, l.session_id) = (t.host, t.session_id)
    WHERE l.row.6 = 0 AND ((l.row.1 < ${upper} AND (l.row.2 IS NULL OR l.row.2 > ${lower}))
      OR t.transcript_to > ${lower})
  )`
    : `WITH members AS (
    SELECT issue_key, host, session_id, started_at, ended_at, found_by, worker_role, role${periods}
    ${liveMembers}
  )`;
  const keys = named ? pairs : "(SELECT host, session_id FROM members)";
  return `${sources}, metadata AS (
    ${sessionRowsAtCut(["title", "cwd"], keys, true)}
  )
  SELECT m.issue_key AS issueKey, toString(m.host) AS host, m.session_id AS sessionId,
    nullIf(s.title, '') AS title,
    nullIf(coalesce(nullIf(s.row_state, ''), 'loading'), 'exact') AS sessionRowState,
    coalesce(nullIf(toString(m.worker_role), ''), nullIf(m.role, '')) AS role,
    toUnixTimestamp64Milli(m.started_at) AS startedAt, toUnixTimestamp64Milli(m.ended_at) AS endedAt,
    intDiv(toUnixTimestamp64Nano(m.started_at) + 999999, 1000000) AS claimFrom,
    if(isNull(m.ended_at), NULL,
      intDiv(toUnixTimestamp64Nano(assumeNotNull(m.ended_at)) + 999999, 1000000)) AS claimTo,
    arrayFilter(x -> x != '', [
      if(m.found_by = 'title' OR extract(ifNull(s.title, ''), '^Legion [a-z][a-z0-9-]* · ([A-Z][A-Z0-9]*-[0-9]+)$') = m.issue_key, 'title', ''),
      if(m.found_by = 'cwd' OR upper(extract(ifNull(s.cwd, ''),
        '^/legion/workspaces/[^/]+/[^/]+/([a-z][a-z0-9]*-[0-9]+)(?:/|$)')) = m.issue_key
        OR upper(extract(ifNull(s.cwd, ''), '/agents/farm/([a-z][a-z0-9]*-[0-9]+)(?:[-/]|$)')) = m.issue_key, 'folder', ''),
      if(m.found_by = 'parent', 'parent', ''),
      if(m.found_by = 'claim'${claimPeriods ? " OR length(m.claim_periods) > 0" : ""}, 'claim', ''),
      if(m.found_by NOT IN ('title', 'cwd', 'parent', 'claim')${claimPeriods ? " AND length(m.claim_periods) = 0" : ""}, 'other', '')
    ]) AS evidence${
      claimPeriods
        ? `,
    arrayMap(p -> (toUnixTimestamp64Milli(tupleElement(p, 'claimed_at')),
      if(isNull(tupleElement(p, 'released_at')), NULL,
        toUnixTimestamp64Milli(assumeNotNull(tupleElement(p, 'released_at'))))), m.claim_periods) AS claimPeriods`
        : ""
    }${named ? ",\n    toUnixTimestamp64Milli(m.transcript_to) AS transcriptTo" : ""}
  FROM members AS m LEFT JOIN metadata AS s ON (m.host, m.session_id) = (s.host, s.session_id)
  ORDER BY issueKey, host, sessionId`;
}

function recoverableWork(withIntervals: boolean) {
  const candidates = `WITH
    (SELECT maxOrNull(epoch) FROM events.session_intervals_epochs) AS active_epoch,
    (SELECT argMaxOrNull(cut_loads, taken_at) FROM events.session_intervals_cuts
      WHERE taken_at < ${observed}) AS observed_loads,
    (SELECT argMaxOrNull(cut_inval, taken_at) FROM events.session_intervals_cuts
      WHERE taken_at < ${observed}) AS observed_invalidations,
    requested AS (
      SELECT key.1 AS host, key.2 AS session_id, toUInt64OrNull(key.3) AS revision_ceiling
      FROM (SELECT arrayJoin(arrayZip(
        {hosts:Array(String)}, {sessions:Array(String)}, {revisions:Array(String)}
      )) AS key)
    ), host_commits AS (
      SELECT host, groupArray((toInt64(_block_number), loaded_at)) AS commits
      FROM transcripts.loads WHERE host IN {hosts:Array(String)} AND loaded_at < ${observed}
      GROUP BY host
    ), member_batches AS (
      SELECT host, session_id, batch FROM events.session_batches
      WHERE (host, session_id) IN ${pairs}
      GROUP BY host, session_id, batch
    ), session_commits AS (
      SELECT b.host AS host, b.session_id AS session_id,
        groupArray((toInt64(l._block_number), l.loaded_at)) AS commits
      FROM member_batches AS b INNER JOIN (
        SELECT host, batch, _block_number, loaded_at FROM transcripts.loads
        WHERE host IN {hosts:Array(String)}
      ) AS l ON (b.host, b.batch) = (l.host, l.batch)
      GROUP BY b.host, b.session_id
    ), reset_batches AS (
      SELECT DISTINCT host, session_id, batch FROM transcripts.resets
      WHERE host IN {hosts:Array(String)} AND (host, session_id) IN ${pairs}
        AND ifNull(scope, '') != 'usage'
    ), latest_reset AS (
      SELECT b.host AS host, b.session_id AS session_id, maxOrNull(l.block) AS latest_block,
        countIf(isNull(l.loaded_at) OR l.loaded_at >= ${observed}) AS unproven_resets
      FROM reset_batches AS b LEFT JOIN (
        SELECT host, batch, toInt64(_block_number) AS block, toNullable(loaded_at) AS loaded_at
        FROM transcripts.loads WHERE host IN {hosts:Array(String)}
      ) AS l ON (b.host, b.batch) = (l.host, l.batch)
      GROUP BY b.host, b.session_id
    ), invalidations AS (
      SELECT host, session_id, maxOrNull(toInt64(_block_number)) AS latest_block,
        countIf(at >= ${observed}) AS future_invalidations
      FROM events.session_invalidations WHERE (host, session_id) IN ${pairs}
      GROUP BY host, session_id
    ), candidates AS (
      SELECT s.host AS host, s.session_id AS session_id, s.version AS version,
        arrayMax(x -> if(x.1 <= s.cut_loads, x.2, ${earliestTime}), h.commits) AS frontier
      FROM (
        SELECT host, session_id, version, cut_loads, cut_inval
        FROM events.session_state_sets
        PREWHERE (host, session_id) IN ${pairs} AND outcome = 'ok'
        WHERE epoch = active_epoch AND cut_loads <= observed_loads
          AND cut_inval <= observed_invalidations
      ) AS s
      INNER JOIN requested AS r ON (s.host, s.session_id) = (r.host, r.session_id)
      INNER JOIN host_commits AS h ON s.host = h.host
      INNER JOIN session_commits AS l ON (s.host, s.session_id) = (l.host, l.session_id)
      LEFT JOIN latest_reset AS z ON (s.host, s.session_id) = (z.host, z.session_id)
      LEFT JOIN invalidations AS v ON (s.host, s.session_id) = (v.host, v.session_id)
      WHERE (isNull(r.revision_ceiling) OR s.version <= r.revision_ceiling)
        AND arrayExists(x -> x.1 <= s.cut_loads AND x.2 < ${observed}, l.commits)
        AND NOT arrayExists(x -> x.1 <= s.cut_loads AND x.2 >= ${observed}, l.commits)
        AND ifNull(z.unproven_resets, 0) = 0
        AND (isNull(z.latest_block) OR s.cut_loads >= z.latest_block)
        AND ifNull(v.future_invalidations, 0) = 0
        AND (isNull(v.latest_block) OR s.cut_inval >= v.latest_block)
      QUALIFY row_number() OVER (PARTITION BY s.host, s.session_id ORDER BY s.version DESC) = 1
    )`;
  if (!withIntervals)
    return `${candidates}
    SELECT toString(host) AS host, session_id AS sessionId, toString(version) AS revision,
      toUnixTimestamp64Milli(frontier) AS completeThrough
    FROM candidates`;

  return `${candidates}
    SELECT toString(host) AS host, session_id AS sessionId,
      toUnixTimestamp64Milli(i.started_at) AS \`from\`, toUnixTimestamp64Milli(least(i.ended_at, frontier)) AS \`to\`,
      toString(i.state) AS state, toString(classifier) AS classifier, toString(version) AS revision,
      toUnixTimestamp64Milli(classified_from) AS classifiedFrom,
      toUnixTimestamp64Milli(least(classified_to, frontier)) AS classifiedTo,
      toUnixTimestamp64Milli(frontier) AS completeThrough
    FROM (
      SELECT s.host AS host, s.session_id AS session_id, s.classifier AS classifier,
        s.version AS version, s.intervals AS intervals,
        arrayMax(x -> if(x.1 <= s.cut_loads, x.2, ${earliestTime}), h.commits) AS frontier,
        arrayMin(x -> if(${countedInterval}, tupleElement(x, 'started_at'), ${latestTime}), s.intervals) AS classified_from,
        arrayMax(x -> if(${countedInterval}, tupleElement(x, 'ended_at'), ${earliestTime}), s.intervals) AS classified_to
      FROM (
        SELECT host, session_id, classifier, version, cut_loads, intervals
        FROM events.session_state_sets
        PREWHERE (host, session_id, version) IN (SELECT host, session_id, version FROM candidates)
          AND outcome = 'ok'
        LIMIT 1 BY host, session_id
      ) AS s
      INNER JOIN host_commits AS h ON s.host = h.host
    ) ARRAY JOIN intervals AS i
    WHERE i.clock = 'whole' AND i.counted = 1 AND i.ended_at > i.started_at
      AND i.started_at < least(${upper}, frontier) AND least(i.ended_at, frontier) > ${lower}`;
}

/** The start of the ID of a Dispatch event's mark. */
export const dispatchMarkerId = "dispatch-";

function markers(changedOnly: boolean, includePulls = true) {
  return `WITH markers AS (
    SELECT issue_key AS issueKey, concat('${dispatchMarkerId}', toString(event_id)) AS id, issued_at AS ts,
      toString(type) AS kind, substringUTF8(coalesce(nullIf(JSONExtractString(payload, 'body'), ''),
        nullIf(JSONExtractString(payload, 'question'), ''), nullIf(JSONExtractString(payload, 'status'), ''), toString(type)), 1, 601) AS label,
      concat('dispatch://', issue_key, multiIf(
        type = 'comment.created' AND JSONExtractString(payload, 'id') != '', concat('/comment/', JSONExtractString(payload, 'id')),
        startsWith(type, 'ask.') AND JSONExtractString(payload, 'ask_id') != '', concat('/ask/', JSONExtractString(payload, 'ask_id')),
        type = 'ask.opened' AND JSONExtractString(payload, 'id') != '', concat('/ask/', JSONExtractString(payload, 'id')),
        type = 'artifact.created' AND JSONExtractString(payload, 'slug') != '', concat('/artifact/', JSONExtractString(payload, 'slug')),
        '')) AS href, written_at AS revisionAt, toString(actor_kind) AS actorKind, actor_id AS actorId
    FROM events.dispatch_events_public
    WHERE issued_at >= ${lower} AND issued_at < ${upper} AND written_at < ${observed}
      AND ${issueFilter} AND issue_key != ''${
        changedOnly
          ? `
      AND event_id IN (
        SELECT event_id FROM events.dispatch_events_public
        WHERE (written_at >= ${previous} OR issued_at >= fromUnixTimestamp64Milli({previousTo:Int64}, 'UTC'))
          AND written_at < ${observed} AND issued_at < ${upper} AND issue_key != ''
      )`
          : ""
      }
      AND type IN ('issue.created', 'issue.closed', 'issue.claimed', 'issue.released', 'issue.unclaimed', 'comment.created',
                   'artifact.created', 'ask.opened', 'ask.answered', 'ask.resolved', 'issue.updated')
      AND (type != 'issue.updated' OR has(JSONExtract(payload, 'changed', 'Array(String)'), 'status'))
    ${
      includePulls
        ? `UNION ALL
    SELECT issue_key, concat('pull-', repo, '-', toString(number), '-', step.1), assumeNotNull(step.2),
      concat('pull.', step.1), concat('#', toString(number), ' ', step.1),
      concat('https://github.com/', repo, '/pull/', toString(number)), assumeNotNull(step.2), '', ''
    FROM events.issue_pull_requests_public
    ARRAY JOIN [('opened', opened_at), ('merged', merged_at), ('closed', closed_at)] AS step
    WHERE step.2 >= ${lower} AND step.2 < ${upper} AND ${issueFilter}`
        : ""
    }
  )
  SELECT issueKey, id, toUnixTimestamp64Milli(row.1) AS at, row.2 AS kind, row.3 AS label, row.4 AS href,
    row.5 AS actorKind, row.6 AS actorId
  FROM (
    SELECT issueKey, id, argMax((ts, kind, label, href, actorKind, actorId),
      (revisionAt, ts, kind, label, ifNull(href, ''), actorKind, actorId)) AS row
    FROM markers GROUP BY issueKey, id
  ) ORDER BY at, issueKey, id`;
}

export const queries = {
  /**
   * The projects whose Dispatch rows the store shows (`Sources.visibleProjects`), each with one of
   * its issues: of `{keptProjects}`, each whose issue at the same place of `{keptIssues}` has a
   * life the store shows, and every other project with a life the store shows. Every Dispatch view
   * keeps a row by its project alone, so a shown life of a project shows that every view shows its
   * rows. The lives' sort key starts with project and issue key, so the read takes one issue of
   * each kept project and the lives of the projects not kept.
   */
  visibleProjects: `SELECT project, min(issue_key) AS issueKey FROM events.issue_lives_public
  WHERE project NOT IN {keptProjects:Array(String)}
    OR (project, issue_key) IN (SELECT arrayJoin(arrayZip({keptProjects:Array(String)}, {keptIssues:Array(String)})))
  GROUP BY project ORDER BY project`,
  /** A moved or removed issue can leave its project with a different public witness. */
  visibleProjectWitnesses: `SELECT project, min(issue_key) AS issueKey FROM events.issue_lives_public
  WHERE project IN {projects:Array(String)}
  GROUP BY project ORDER BY project`,
  /**
   * Each issue with public events, with the project of its newest event and its newest snapshot,
   * each with its event's place in the order of the issue's events as text that sorts in that
   * order. A read after a previous refresh takes only the events that refresh did not: those the
   * store wrote since its observation, and those issued since its window's end. Its answer for an
   * issue is then that of the new events, which the writer sets against the one it keeps. A read
   * with `previous` and `previousTo` 0 takes every event. An issue known only through a link or a
   * mark is the writer's to add.
   */
  issues: `WITH public_issues AS (
    SELECT issue_key, argMax(toString(project), event_order) AS event_project, max(event_order) AS newest_event,
      argMaxIf(payload, event_order, ${snapshotType}) AS snapshot,
      maxIf(event_order, ${snapshotType}) AS snapshot_event,
      countIf(${snapshotType}) > 0 AS observed_snapshot
    FROM (
      SELECT issue_key, project, type, payload, ${eventOrder} AS event_order
      FROM events.dispatch_events_public
      WHERE issue_key != '' AND ${issueEventsRead}
    )
    GROUP BY issue_key
  )
  SELECT issue_key AS key, event_project AS project,
    nullIf(JSONExtractString(snapshot, 'title'), '') AS title,
    nullIf(JSONExtractString(snapshot, 'status'), '') AS status,
    arrayDistinct(arrayFilter(x -> x != '', arrayPushBack(
      JSONExtract(snapshot, 'ancestors', 'Array(String)'),
      JSONExtractString(snapshot, 'parent')))) AS ancestors,
    CAST(observed_snapshot, 'Bool') AS hasSnapshot, newest_event AS newestEvent,
    snapshot_event AS snapshotEvent
  FROM public_issues
  ORDER BY key`,
  /**
   * For each issue that a snapshot names, as its own issue or on its ancestor chain, the newest
   * such snapshot and the issue's parent by it: the next issue on the chain, or null when the
   * issue is the last (`IssueParentRecord`). `event` is the snapshot's place in the order of
   * `issues` and `owner` the issue whose snapshot it is; of two snapshots at the same place, the
   * greater owner key is the newer. A chain names the ancestors nearest first, and Dispatch
   * repeats the issues of a loop of parents on it, so an issue's parent is the issue after its
   * first place on the chain. A chain of `dispatchAncestorCap` ancestors can stop before a
   * top-level issue, and a snapshot with no ancestor list names its parent alone, so the last
   * issue on either has an unknown parent (`parentKnown` false). Beside it, the newest snapshot
   * that states the issue's parent (`knownParent`, `knownEvent`, `knownOwner`), which is null
   * when no snapshot does. A read after a previous refresh takes the snapshots among the events
   * that `issues` takes, and the writer keeps the newer of its kept and new answer of each kind
   * for each issue.
   */
  issueParents: `WITH snapshots AS (
    SELECT ${eventOrder} AS event_order, issue_key AS owner,
      arrayPushFront(if(empty(listed), arrayFilter(x -> x != '', [parent]), listed), issue_key) AS chain,
      (empty(listed) AND parent != '') OR length(listed) >= ${dispatchAncestorCap} AS stops
    FROM (
      SELECT issue_key, event_id, issued_at, written_at, payload,
        arrayFilter(x -> x != '', JSONExtract(payload, 'ancestors', 'Array(String)')) AS listed,
        JSONExtractString(payload, 'parent') AS parent
      FROM events.dispatch_events_public
      WHERE issue_key != '' AND ${snapshotType} AND ${issueEventsRead}
    )
  ),
  named AS (
    SELECT chain[place] AS name, chain[place + 1] AS next,
      place < length(chain) OR NOT stops AS known, event_order, owner
    FROM snapshots ARRAY JOIN arrayEnumerate(chain) AS place
    WHERE indexOf(chain, chain[place]) = place
  )
  SELECT name AS key, nullIf(tupleElement(newest, 1), '') AS parent,
    CAST(tupleElement(newest, 2), 'Bool') AS parentKnown,
    tupleElement(newest, 3) AS event, tupleElement(newest, 4) AS owner,
    if(stated, nullIf(tupleElement(newestKnown, 1), ''), NULL) AS knownParent,
    if(stated, tupleElement(newestKnown, 2), NULL) AS knownEvent,
    if(stated, tupleElement(newestKnown, 3), NULL) AS knownOwner
  FROM (
    SELECT name, argMax(tuple(next, known, event_order, owner), tuple(event_order, owner)) AS newest,
      argMaxIf(tuple(next, event_order, owner), tuple(event_order, owner), known) AS newestKnown,
      countIf(known) > 0 AS stated
    FROM named GROUP BY name
  )
  ORDER BY key`,

  members: members(false),
  membersWithClaimPeriods: members(true),
  namedMembers: members(false, true),
  namedMembersWithClaimPeriods: members(true, true),
  /**
   * Every claim of an issue by a session, or with `previous` and `previousTo` those the store wrote
   * since the previous observation or that were issued since its window's end. Reading a claim's
   * session reads the event's payload, which the view reads for every event, so only a write-time
   * bound keeps the read small.
   */
  claims: `SELECT DISTINCT issue_key AS issueKey,
    coalesce(nullIf(JSONExtractString(payload, 'claim', 'actor', 'act', 'session'), ''),
      nullIf(JSONExtractString(payload, 'claim', 'actor', 'id'), ''), actor_id) AS sessionId,
    toUnixTimestamp64Milli(issued_at) AS at
  FROM events.dispatch_events_public
  WHERE type = 'issue.claimed' AND actor_kind = 'session' AND issued_at < ${upper}
    AND written_at < ${observed} AND ${issueFilter} AND issue_key != ''
    AND (written_at >= ${previous} OR issued_at >= fromUnixTimestamp64Milli({previousTo:Int64}, 'UTC'))
  ORDER BY issueKey, sessionId, at`,
  claimPeriodsColumn: `SELECT count() AS n FROM system.columns
  WHERE database = 'events' AND table = 'issue_sessions' AND name = 'claim_periods'`,

  sessionKeys: `SELECT DISTINCT toString(host) AS host, session_id AS sessionId ${memberRows} ORDER BY host, sessionId`,

  /**
   * The sessions a store write since `previous` may have moved: a batch loaded, a non-usage reset
   * in such a batch, an invalidation, a link written in any state (deleted, out of the window, with
   * an invalid key or no host), and a session whose newest batch is loading or loaded after the
   * cut, because the store keeps only the newest batch's row of a session and a read of the cut
   * takes no row of a batch loaded after it. A read of the cut still sees what the store wrote
   * after the cut (a later batch or invalidation uncertifies a classifier answer; the link read
   * takes each link's newest row), so no bound stops at the cut. Each changed link's newest row is
   * one written since, so its versions are read without FINAL.
   */
  changes: `WITH loaded AS (
    ${loadedBatches}
  ), changed AS (
    SELECT b.host AS host, b.session_id AS session_id
    FROM events.session_batches AS b WHERE (b.host, b.batch) IN (SELECT host, batch FROM loaded)
    UNION ALL
    SELECT host, session_id FROM transcripts.resets
    WHERE (host, batch) IN (SELECT host, batch FROM loaded) AND ifNull(scope, '') != 'usage'
    UNION ALL
    ${invalidatedSessions}
    UNION ALL
    SELECT host, session_id FROM events.issue_sessions WHERE version >= toUInt64({previous:Int64}) * 1000
    UNION ALL
    ${loadingSessions}
  )
  SELECT DISTINCT toString(host) AS host, session_id AS sessionId FROM changed
  ORDER BY host, sessionId`,

  workReplacements: `WITH candidates AS (
    SELECT candidate.1 AS host, candidate.2 AS session_id,
      fromUnixTimestamp64Milli(candidate.3, 'UTC') AS complete_through,
      fromUnixTimestamp64Milli(candidate.4, 'UTC') AS since
    FROM (SELECT arrayJoin(arrayZip({hosts:Array(String)}, {sessions:Array(String)},
      {completeThrough:Array(Int64)}, {since:Array(Int64)})) AS candidate)
  ), loaded AS (
    SELECT host, batch, loaded_at FROM transcripts.loads FINAL
    WHERE host IN {hosts:Array(String)} AND loaded_at >= ${previous} AND loaded_at < ${observed}
  ), changed AS (
    SELECT r.host AS host, r.session_id AS session_id FROM (
      SELECT host, session_id, batch FROM transcripts.resets
      WHERE (host, batch) IN (SELECT host, batch FROM loaded)
        AND (host, session_id) IN ${pairs} AND ifNull(scope, '') != 'usage'
    ) r INNER JOIN candidates p ON (r.host, r.session_id) = (p.host, p.session_id)
    INNER JOIN loaded l ON (r.host, r.batch) = (l.host, l.batch)
    WHERE l.loaded_at >= p.since
    UNION ALL
    SELECT v.host AS host, v.session_id AS session_id FROM events.session_invalidations v
    INNER JOIN candidates p ON (v.host, v.session_id) = (p.host, p.session_id)
    WHERE (v.host, v.session_id) IN ${pairs} AND v.at >= ${previous} AND v.at < ${observed}
      AND v.at >= p.since
    UNION ALL
    SELECT c.host AS host, c.session_id AS session_id FROM (
      SELECT host, session_id, batch, started_at FROM transcripts.tool_calls
      PREWHERE (host, session_id) IN ${pairs}
      WHERE (host, batch) IN (SELECT host, batch FROM loaded)
    ) c INNER JOIN candidates p ON (c.host, c.session_id) = (p.host, p.session_id)
    INNER JOIN loaded l ON (c.host, c.batch) = (l.host, l.batch)
    WHERE c.started_at < p.complete_through AND l.loaded_at >= p.since
  )
  SELECT DISTINCT toString(host) AS host, session_id AS sessionId
  FROM changed ORDER BY host, sessionId`,

  activity: `WITH committed AS (
    SELECT host, batch FROM transcripts.loads FINAL
    WHERE host IN {hosts:Array(String)} AND loaded_at < ${observed}
  ), event_rows AS (
    SELECT host, session_id, assumeNotNull(started_at) AS ts
    FROM transcripts.calls WHERE (host, session_id) IN ${pairs}
      AND started_at >= ${lower} AND started_at < ${upper}
      AND (host, batch) IN (SELECT host, batch FROM committed)
    UNION ALL
    SELECT host, session_id, assumeNotNull(ts) AS ts
    FROM transcripts.messages WHERE kind IN ('assistant', 'system') AND (host, session_id) IN ${pairs}
      AND ts >= ${lower} AND ts < ${upper} AND (kind = 'assistant' OR role = 'compaction')
      AND (host, batch) IN (SELECT host, batch FROM committed)
  ), buckets AS (
    SELECT toString(host) AS host, session_id AS sessionId,
      toUnixTimestamp64Milli(min(ts)) AS firstAt, toUnixTimestamp64Milli(max(ts)) AS lastAt, count() AS n
    FROM event_rows GROUP BY host, sessionId, toStartOfMinute(ts)
  )
  SELECT host, sessionId, point.1 AS at, point.2 AS count
  FROM buckets
  ARRAY JOIN if(firstAt = lastAt, [(firstAt, n)], [(firstAt, toUInt64(n - 1)), (lastAt, toUInt64(1))]) AS point
  ORDER BY host, sessionId, at`,

  selectedIntervalRevisions: intervalRevisions(pairs),
  memberRangeIntervalRevisions: intervalRevisions(
    `(SELECT host, session_id ${memberRows} AND ${memberRange})`,
    `${memberRange} AND `
  ),
  /**
   * A state set's version is the classifier run that wrote it, and a run's cut (the load and
   * invalidation blocks it covers) never moves back as the version grows. `revisionRunFloor` is the
   * newest run from `lowest` to `since` whose cut is older than the cut the classifier had taken by
   * `previous`: that run started before then, and the classifier runs one at a time, so each
   * earlier run ended before it. `revisionChanges` names each session whose classifier answer a
   * store write since `previous` may have moved: a batch loaded or still loading, an invalidation,
   * or a result of a run from `run` on; when only runs name it, with the newest of them as
   * `revision`.
   */
  revisionRunFloor: `WITH
    (SELECT argMaxOrNull(cut_loads, taken_at) FROM events.session_intervals_cuts
      WHERE taken_at <= ${previous}) AS bound_loads,
    (SELECT argMaxOrNull(cut_inval, taken_at) FROM events.session_intervals_cuts
      WHERE taken_at <= ${previous}) AS bound_inval
  SELECT toString(maxOrNull(version)) AS run FROM events.session_state_sets
  WHERE (host, session_id, version) IN (
    SELECT host, session_id, version FROM events.session_state_sets
    WHERE version >= {lowest:UInt64} AND version <= {since:UInt64} LIMIT 1 BY version
  ) AND (cut_loads < bound_loads OR cut_inval < bound_inval)`,
  revisionChanges: `SELECT toString(host) AS host, session_id AS sessionId,
    if(countIf(isNull(run)) > 0, NULL, toString(max(run))) AS revision
  FROM (
    SELECT host, session_id, toNullable(version) AS run FROM events.session_state_sets
    WHERE version >= {run:UInt64}
    UNION ALL
    SELECT host, session_id, NULL FROM events.session_batches
    WHERE (host, batch) IN (${loadedBatches})
    UNION ALL
    SELECT host, session_id, NULL FROM (${loadingSessions})
    UNION ALL
    SELECT host, session_id, NULL FROM (${invalidatedSessions})
  )
  GROUP BY host, session_id
  ORDER BY host, sessionId`,
  epochChanges: `SELECT count() AS n FROM events.session_intervals_epochs WHERE at >= ${previous}`,
  /**
   * A read takes one stored version of each session, so the read of the largest stored version
   * bounds its size. The array size is a subcolumn: this reads no interval.
   */
  intervalSizes: `SELECT toString(host) AS host, session_id AS sessionId, max(intervals.size0) AS intervals
  FROM events.session_state_sets
  PREWHERE (host, session_id) IN ${pairs}
  GROUP BY host, session_id`,

  // The store keeps every version that a classifier run wrote for a session until it merges them,
  // each with the session's whole interval array. The newest version is found from the sort key
  // and the version alone, and read by its key, so no older version's array is read. SQLite does
  // not need rows in input order. The session's first and last classified times come from the
  // whole array, so a gap at a window edge is residual when the classifier covered time beyond
  // that edge.
  intervals: `SELECT toString(host) AS host, session_id AS sessionId,
    toUnixTimestamp64Milli(i.started_at) AS \`from\`, toUnixTimestamp64Milli(i.ended_at) AS \`to\`,
    toString(i.state) AS state, toString(classifier) AS classifier, toString(version) AS revision,
    toUnixTimestamp64Milli(classified_from) AS classifiedFrom, toUnixTimestamp64Milli(classified_to) AS classifiedTo
  FROM (
    SELECT host, session_id, classifier, intervals, outcome, version,
      arrayMin(x -> if(${countedInterval}, tupleElement(x, 'started_at'), ${latestTime}), intervals) AS classified_from,
      arrayMax(x -> if(${countedInterval}, tupleElement(x, 'ended_at'), ${earliestTime}), intervals) AS classified_to
    FROM events.session_state_sets
    PREWHERE (host, session_id, version) IN (
      SELECT host, session_id, max(version) FROM events.session_state_sets
      WHERE (host, session_id) IN ${pairs} GROUP BY host, session_id
    )
    LIMIT 1 BY host, session_id, outcome
  ) ARRAY JOIN intervals AS i
  WHERE outcome = 'ok' AND i.clock = 'whole' AND i.counted = 1 AND i.ended_at > i.started_at
    AND i.started_at < ${upper} AND i.ended_at > ${lower}`,

  // A cut fences classifier inputs. The revision ceiling also excludes results absent from an
  // earlier observation, even when their input cut was already recorded.
  recoverableWork: recoverableWork(true),
  recoverableWorkProofs: recoverableWork(false),

  previousIntervals: `SELECT toString(host) AS host, session_id AS sessionId,
    toUnixTimestamp64Milli(i.started_at) AS \`from\`, toUnixTimestamp64Milli(i.ended_at) AS \`to\`,
    toString(i.state) AS state, toString(classifier) AS classifier, toString(version) AS revision,
    toUnixTimestamp64Milli(classified_from) AS classifiedFrom, toUnixTimestamp64Milli(classified_to) AS classifiedTo
  FROM (
    SELECT host, session_id, classifier, intervals, version,
      arrayMin(x -> if(${countedInterval}, tupleElement(x, 'started_at'), ${latestTime}), intervals) AS classified_from,
      arrayMax(x -> if(${countedInterval}, tupleElement(x, 'ended_at'), ${earliestTime}), intervals) AS classified_to
    FROM events.session_state_sets
    PREWHERE (host, session_id, version) IN (
      SELECT arrayJoin(arrayZip({hosts:Array(String)}, {sessions:Array(String)},
        arrayMap(r -> toUInt64OrNull(r), {revisions:Array(String)})))
    ) AND outcome = 'ok'
    LIMIT 1 BY host, session_id
  ) ARRAY JOIN intervals AS i
  WHERE i.clock = 'whole' AND i.counted = 1 AND i.ended_at > i.started_at
    AND i.started_at < ${upper} AND i.ended_at > ${lower}`,

  transcriptSpans: transcriptSpans(pairs),
  /**
   * Of the given sessions, each the store proves at the cut (`exact` or `approximate`: a row of a
   * batch the cut committed is present) and each whose existence at the cut is `unknown` (the
   * session batch index names it in a committed batch, and no committed row is left), by
   * `sessionRowsAtCut`. A session with neither did not exist at the cut and has no row.
   */
  visibleSessions: `SELECT toString(host) AS host, session_id AS sessionId, row_state AS state
  FROM (${sessionRowsAtCut(["started_at"], pairs)})
  ORDER BY host, sessionId`,
  allTranscriptSpans: transcriptSpans(memberPairs),
  compactions: compactions(namedMemberRows, pairs),
  allCompactions: compactions(memberRows, "(SELECT host, session_id FROM members)"),

  markers: markers(false),
  /**
   * A mark is the newest stored version of one event. These Dispatch marks are those of the events
   * that the store wrote since the previous observation or that were issued since the previous
   * window's end, each from every version of that event in the window, so a version already read
   * can still win; the writer keeps the window's other Dispatch marks. Pull request marks have no
   * write time, so every read takes the window's.
   */
  changedMarkers: markers(true),
  dispatchMarkers: markers(false, false),
  changedDispatchMarkers: markers(true, false),
  // Stage visits, read one project at a time, in parts of the project's issue keys. The view
  // keeps its rows under FINAL in a table keyed by project and issue, so both predicates inside
  // reach that key; a read of a whole project passes the store's per-query memory limit, because
  // the view builds every visit of the project with its checks before the window filter. The
  // window filter stays outside. Without issue keys the read covers the whole project.
  stageMarkers: `SELECT issueKey, id, toUnixTimestamp64Milli(row.1) AS at, row.2 AS kind, row.3 AS label,
    row.4 AS href
  FROM (
    SELECT issue_key AS issueKey, concat('stage-', vid) AS id,
      argMax((assumeNotNull(started_at), concat('stage.', stage), coalesce(nullIf(result, ''), stage),
        CAST(NULL, 'Nullable(String)')), assumeNotNull(started_at)) AS row
    FROM (SELECT issue_key, vid, stage, started_at, result FROM events.stage_visits_public
      WHERE project = {project:String} AND ${issueFilter})
    WHERE started_at >= ${lower} AND started_at < ${upper}
    GROUP BY issueKey, id
  ) ORDER BY at, issueKey, id`,

  // The lag view aggregates every stored classifier result for all hosts and exceeds the
  // per-query memory cap, so read its cheap per-host parts here. The writer counts the
  // uncertified member sessions per host from its own per-session certification. The hosts of the
  // window's links (`linkHosts`) come from the membership read, which reads them anyway.
  coverage: `WITH
    (SELECT maxOrNull(taken_at) FROM events.session_intervals_cuts) AS cut_at,
    (SELECT argMaxOrNull(cut_loads, taken_at) FROM events.session_intervals_cuts) AS cut_loads,
    (SELECT argMaxOrNull(cut_inval, taken_at) FROM events.session_intervals_cuts) AS cut_inval,
    loads AS (
      SELECT host, maxOrNull(loaded_at) AS loaded
      FROM transcripts.loads FINAL WHERE loaded_at < ${observed} GROUP BY host
    ), above_cut AS (
      SELECT host, count() AS imports FROM transcripts.loads
      WHERE isNull(cut_loads) OR toInt64(_block_number) > cut_loads GROUP BY host
    ), invalidated AS (
      SELECT host, count() AS invalidations FROM events.session_invalidations
      WHERE isNull(cut_inval) OR toInt64(_block_number) > cut_inval GROUP BY host
    ), held AS (
      SELECT host, minOrNull(started_at) AS since FROM transcripts.load_starts
      WHERE (host, batch) NOT IN (SELECT host, batch FROM transcripts.loads) GROUP BY host
    ), hosts AS (
      SELECT DISTINCT host FROM (
        SELECT arrayJoin({linkHosts:Array(String)}) AS host
        UNION ALL SELECT toString(host) FROM loads
        UNION ALL SELECT toString(host) FROM above_cut
        UNION ALL SELECT toString(host) FROM invalidated
        UNION ALL SELECT toString(host) FROM held
      )
    )
  SELECT h.host AS host, toUnixTimestamp64Milli(l.loaded) AS loaded,
    toUnixTimestamp64Milli(cut_at) AS classified, toUnixTimestamp64Milli(d.since) AS heldSince,
    ifNull(a.imports, 0) AS aboveCut, ifNull(v.invalidations, 0) AS invalidations
  FROM hosts AS h LEFT JOIN loads AS l ON h.host = l.host
    LEFT JOIN above_cut AS a ON h.host = a.host LEFT JOIN invalidated AS v ON h.host = v.host
    LEFT JOIN held AS d ON h.host = d.host
  ORDER BY host`,

  // The page and the change check both use the session's calls. A scalar subquery runs once,
  // so the calls are scanned once and both uses see the same rows.
  transcript: `WITH (
    SELECT groupArray((call_id, started_at, tool, intent, command, rev, batch)) FROM transcripts.calls
    WHERE host = {host:String} AND session_id = {session:String} AND started_at >= ${lower} AND started_at < ${upper}
  ) AS calls_in_window, loads AS (
    SELECT batch, loaded_at FROM transcripts.loads FINAL WHERE host = {host:String}
  ), committed AS (
    SELECT batch FROM loads WHERE loaded_at < ${observed}
  ), current_calls AS (
    SELECT tupleElement(c, 1) AS call_id, tupleElement(c, 2) AS started_at, tupleElement(c, 3) AS tool,
      tupleElement(c, 4) AS intent, tupleElement(c, 5) AS command, tupleElement(c, 6) AS rev,
      tupleElement(c, 7) AS batch
    FROM (SELECT arrayJoin(calls_in_window) AS c)
  ), entries AS (
    SELECT concat('message-', hex(SHA256(toJSONString((
        m.seq, at, toString(m.role), toString(m.kind), m.text,
        m.raw_file, m.raw_line, m.source_entry_id, m.source_entry_row
      ))))) AS id,
      toUnixTimestamp64Milli(assumeNotNull(m.ts)) AS at,
      if(m.role = 'compaction', 'compaction', toString(m.kind)) AS kind,
      substringUTF8(m.text, 1, 3500) AS text
    FROM transcripts.messages AS m
    WHERE m.host = {host:String} AND m.session_id = {session:String} AND m.ts >= ${lower} AND m.ts < ${upper}
      AND m.batch IN (SELECT batch FROM committed)
      AND (m.kind IN ('assistant', 'user', 'system', 'error') OR m.role = 'compaction') AND m.text != ''
    UNION ALL
    SELECT concat('tool-', hex(SHA256(toJSONString((
        c.call_id, toolAt, c.rev, toString(c.tool), c.intent, c.command
      ))))),
      toUnixTimestamp64Milli(assumeNotNull(c.started_at)) AS toolAt,
      coalesce(c.tool, 'Tool call'), substringUTF8(coalesce(nullIf(c.intent, ''), c.command, ''), 1, 3500)
    FROM current_calls AS c WHERE c.batch IN (SELECT batch FROM committed)
  ), page AS (
    SELECT DISTINCT at, id, kind, text FROM entries
    WHERE {hasAfter:UInt8} = 0 OR (at, id) > ({afterAt:Int64}, {afterId:String})
    ORDER BY at, id LIMIT {limit:UInt32}
  )
  SELECT * FROM (
    SELECT at, id, kind, text FROM page
    UNION ALL
    SELECT toInt64(0), '', 'source.snapshot_changed', ''
    WHERE (SELECT count() FROM transcripts.load_starts
      WHERE host = {host:String} AND batch NOT IN (SELECT batch FROM loads)) > 0
      OR (SELECT count() FROM current_calls WHERE batch NOT IN (SELECT batch FROM committed)) > 0
      OR (SELECT count() FROM transcripts.resets FINAL WHERE host = {host:String} AND session_id = {session:String}
        AND ifNull(scope, '') != 'usage' AND batch NOT IN (SELECT batch FROM committed)) > 0
      OR (SELECT count() FROM events.session_invalidations
        WHERE host = {host:String} AND session_id = {session:String} AND at >= ${observed}) > 0
  ) ORDER BY at, id`,
};
