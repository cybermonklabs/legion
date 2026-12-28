import { z } from "zod";
import { issueKeySchema, projectKeySchema } from "../../../../shared/contract";

const keyPattern = "match(issue_key, '^[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)*-[1-9][0-9]*$')";
const bounds = `issued_at <= fromUnixTimestamp64Milli({to:Int64}, 'UTC')
  AND written_at <= fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')
  AND ${keyPattern}`;
const snapshotTypes = "type IN ('issue.created', 'issue.updated', 'issue.closed')";
const eventFields = `issue_key AS key, toString(event_id) AS event,
  toUnixTimestamp64Milli(issued_at) AS at, toUnixTimestamp64Milli(written_at) AS observedAt`;
const eventId = z.string().regex(/^\d+$/).transform(Number).pipe(z.int().positive());
const integer = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.int());
const nativeEvent = z.strictObject({
  key: issueKeySchema,
  event: eventId,
  at: integer,
  observedAt: integer,
});
const text = z.string().min(1);
/** A coarse Dispatch priority: 0 (P0, critical) to 3 (P3, lowest). Null is no priority. */
const priority = integer.nullable();
const snapshotSchema = nativeEvent.extend({
  project: projectKeySchema,
  type: z.enum(["issue.created", "issue.updated", "issue.closed"]),
  title: text.nullable(),
  status: text.nullable(),
  owner: text.nullable(),
  /** The issue's own priority. */
  priority,
  /** The priority Dispatch resolved: the issue's own, else that of the nearest issue above it. */
  resolvedPriority: priority,
  /** Whether anyone held a claim on the issue at this record. */
  claimed: z.boolean(),
  ancestors: z.array(issueKeySchema),
  blockers: z.array(issueKeySchema),
  labels: z.array(z.string()),
});
const commentSchema = nativeEvent.extend({
  id: z.uuid(),
  author: text.nullable(),
  body: text.nullable(),
});
const history = (times: readonly number[], values: readonly unknown[]) =>
  times.length === values.length && times.every((at, i) => (times[i - 1] ?? at) <= at);
const lifeSchema = z
  .strictObject({
    key: issueKeySchema,
    project: projectKeySchema,
    title: text.nullable(),
    labels: z.array(z.string()),
    filedAt: integer,
    statusAt: z.array(integer),
    statusTo: z.array(text.nullable()),
    assigneeAt: z.array(integer),
    assigneeTo: z.array(text.nullable()),
    blockedAt: z.array(integer),
    blockedBy: z.array(z.array(issueKeySchema)),
  })
  .refine(
    (life) =>
      history(life.statusAt, life.statusTo) &&
      history(life.assigneeAt, life.assigneeTo) &&
      history(life.blockedAt, life.blockedBy),
    "Each history of a life holds one value for each time, in time order."
  );
export type Snapshot = z.output<typeof snapshotSchema>;
export type EstimateComment = z.output<typeof commentSchema>;
export type Life = z.output<typeof lifeSchema>;

const snapshotColumns = `${eventFields}, toString(project) AS project, toString(type) AS type,
  nullIf(JSONExtractString(payload, 'title'), '') AS title,
  nullIf(JSONExtractString(payload, 'status'), '') AS status,
  nullIf(JSONExtractString(payload, 'assignee'), '') AS owner,
  JSONExtract(payload, 'priority', 'Nullable(Int16)') AS priority,
  JSONExtract(payload, 'resolved_priority', 'Nullable(Int16)') AS resolvedPriority,
  toBool(JSONType(payload, 'claim') = 'Object') AS claimed,
  arrayDistinct(arrayFilter(x -> x != '', arrayPushBack(JSONExtract(payload, 'ancestors', 'Array(String)'),
    JSONExtractString(payload, 'parent')))) AS ancestors,
  arrayDistinct(JSONExtract(payload, 'blocked_by', 'Array(String)')) AS blockers,
  JSONExtract(payload, 'labels', 'Array(String)') AS labels`;
const commentTypes = "type IN ('comment.created', 'comment.edited', 'comment.deleted')";
const commentColumns = `JSONExtractString(payload, 'id') AS id,
    if(JSONExtractString(payload, 'author', 'kind') IN ('user','session')
      AND JSONExtractBool(payload, 'author', 'proven')
      AND actor_id = JSONExtractString(payload, 'author', 'id'), nullIf(actor_id, ''), NULL) AS author,
    if(type = 'comment.deleted' OR JSONExtractBool(payload, 'body_truncated')
      OR artifact_id != '' OR JSONExtractString(payload, 'reply_to') != ''
      OR JSONExtractString(payload, 'ask_id') != '', NULL, nullIf(trimBoth(JSONExtractString(payload, 'body')), '')) AS body`;
const estimate = "author IS NOT NULL AND match(body, '^(ETA|Owner estimate): ')";
/**
 * A record the store wrote from `lower`, or one issued after `previousTo`, the window end of the
 * read the step kept: what a read at this cut holds and that read did not.
 */
const changed = `(written_at >= fromUnixTimestamp64Milli({lower:Int64}, 'UTC')
    OR issued_at > fromUnixTimestamp64Milli({previousTo:Int64}, 'UTC'))`;

/** Every Dispatch issue snapshot by the cut. */
export const workSnapshotsSql = `SELECT ${snapshotColumns}
FROM events.dispatch_events_public
WHERE ${snapshotTypes} AND ${bounds}
ORDER BY key, at, event_id, observedAt`;

/**
 * The snapshots of `workSnapshotsSql` that a read kept at an earlier cut does not hold. A row is one
 * record, so these rows and the kept ones are the rows of `workSnapshotsSql`.
 */
export const workSnapshotChangesSql = `SELECT ${snapshotColumns}
FROM events.dispatch_events_public
WHERE ${snapshotTypes} AND ${bounds} AND ${changed}
ORDER BY key, at, event_id, observedAt`;

/** Every version by the cut of each comment that has an owner estimate in one of its versions. */
export const workCommentsSql = `WITH comments AS (
  SELECT ${eventFields}, type, ${commentColumns}
  FROM events.dispatch_events_public
  WHERE ${commentTypes} AND ${bounds}
)
SELECT key, event, at, observedAt, id, author, body FROM comments
WHERE (key, id) IN (SELECT key, id FROM comments WHERE ${estimate})
ORDER BY key, id, at, toUInt64(event), observedAt`;

/**
 * The versions of `workCommentsSql` that a read kept at an earlier cut does not hold, given the
 * comments that read kept (`keptKeys` and `keptIds`, pairwise): each changed version of a kept
 * comment, and every version of a comment whose first owner estimate is a changed version. A kept
 * comment keeps its estimate, since its versions stay, so these rows and the kept ones are the rows
 * of `workCommentsSql`.
 */
export const workCommentChangesSql = `SELECT * FROM (
  WITH fresh AS (
    SELECT project, ${eventFields}, ${commentColumns}
    FROM events.dispatch_events_public
    WHERE ${commentTypes} AND ${bounds} AND ${changed}
  ), kept AS (
    SELECT arrayJoin(arrayZip({keptKeys:Array(String)}, {keptIds:Array(String)})) AS pair
  ), promoted AS (
    SELECT DISTINCT project, key, id FROM fresh
    WHERE ${estimate} AND (key, id) NOT IN (SELECT pair FROM kept)
  )
  SELECT key, event, at, observedAt, id, author, body FROM fresh
  WHERE (key, id) IN (SELECT pair FROM kept)
  UNION DISTINCT
  SELECT ${eventFields}, ${commentColumns}
  FROM events.dispatch_events_public
  WHERE ${commentTypes} AND ${bounds}
    AND (project, issue_key) IN (SELECT project, key FROM promoted)
    AND (issue_key, JSONExtractString(payload, 'id')) IN (SELECT key, id FROM promoted)
)
ORDER BY key, id, at, toUInt64(event), observedAt`;

/** The issue lives, as of the cut, of the issues filed by the cut whose key is not in `exclusion`. */
const livesExcept = (
  exclusion: string
) => `WITH fromUnixTimestamp64Milli({to:Int64}, 'UTC') AS cut
SELECT issue_key AS key, toString(project) AS project, nullIf(title, '') AS title, labels,
  toUnixTimestamp64Milli(filed_at) AS filedAt,
  arrayMap(t -> toUnixTimestamp64Milli(t), arrayFilter(t -> t <= cut, status_at)) AS statusAt,
  arrayMap(s -> nullIf(s, ''), arrayFilter((s, t) -> t <= cut, status_to, status_at)) AS statusTo,
  arrayMap(t -> toUnixTimestamp64Milli(t), arrayFilter(t -> t <= cut, assignee_at)) AS assigneeAt,
  arrayMap(a -> nullIf(a, ''), arrayFilter((a, t) -> t <= cut, assignee_to, assignee_at)) AS assigneeTo,
  arrayMap(t -> toUnixTimestamp64Milli(t), arrayFilter(t -> t <= cut, blocked_at)) AS blockedAt,
  arrayFilter((b, t) -> t <= cut, blocked_by, blocked_at) AS blockedBy
FROM events.issue_lives_public
WHERE filed_at <= cut AND ${keyPattern}
  AND issue_key NOT IN ${exclusion}
ORDER BY key`;

/**
 * The issue lives, as of the cut, of the issues filed by the cut that have no snapshot in
 * `workSnapshotsSql`: each history (status, assignee, prerequisite set) holds only its changes at or
 * before the cut. A life has no receipt time, and its current status and assignee are not read.
 * This form finds those snapshots by a scan of every Dispatch snapshot by the cut.
 */
export const workLivesSql = livesExcept(`(SELECT issue_key FROM events.dispatch_events_public
    WHERE ${snapshotTypes} AND ${bounds})`);

/**
 * The rows of `workLivesSql`, given the keys of the issues with a snapshot in `workSnapshotsSql`
 * (`snapshotKeys`), which the writer holds after its snapshot read: the store reads no Dispatch
 * snapshot for it.
 */
export const workLivesKeyedSql = livesExcept("{snapshotKeys:Array(String)}");

export const decodeSnapshot = (raw: unknown) => snapshotSchema.parse(raw);
export const decodeEstimateComment = (raw: unknown) => commentSchema.parse(raw);
export const decodeLife = (raw: unknown) => lifeSchema.parse(raw);
