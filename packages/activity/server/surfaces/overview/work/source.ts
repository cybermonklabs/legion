import { z } from "zod";
import { issueKeySchema, projectKeySchema } from "../../../../shared/contract";

const bounds = `issued_at <= fromUnixTimestamp64Milli({to:Int64}, 'UTC')
  AND written_at <= fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')
  AND match(issue_key, '^[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)*-[1-9][0-9]*$')`;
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
const snapshotSchema = nativeEvent.extend({
  project: projectKeySchema,
  type: z.enum(["issue.created", "issue.updated", "issue.closed"]),
  title: text.nullable(),
  status: text.nullable(),
  owner: text.nullable(),
  ancestors: z.array(issueKeySchema),
  blockers: z.array(issueKeySchema),
  labels: z.array(z.string()),
});
const commentSchema = nativeEvent.extend({
  id: z.uuid(),
  author: text.nullable(),
  body: text.nullable(),
});
export type Snapshot = z.output<typeof snapshotSchema>;
export type EstimateComment = z.output<typeof commentSchema>;

export const workSnapshotsSql = `SELECT ${eventFields}, toString(project) AS project, toString(type) AS type,
  nullIf(JSONExtractString(payload, 'title'), '') AS title,
  nullIf(JSONExtractString(payload, 'status'), '') AS status,
  nullIf(JSONExtractString(payload, 'assignee'), '') AS owner,
  arrayDistinct(arrayFilter(x -> x != '', arrayPushBack(JSONExtract(payload, 'ancestors', 'Array(String)'),
    JSONExtractString(payload, 'parent')))) AS ancestors,
  arrayDistinct(JSONExtract(payload, 'blocked_by', 'Array(String)')) AS blockers,
  JSONExtract(payload, 'labels', 'Array(String)') AS labels
FROM events.dispatch_events_public
WHERE type IN ('issue.created', 'issue.updated', 'issue.closed') AND ${bounds}
ORDER BY key, at, event_id, observedAt`;

export const workCommentsSql = `WITH comments AS (
  SELECT ${eventFields}, type, JSONExtractString(payload, 'id') AS id,
    if(JSONExtractString(payload, 'author', 'kind') IN ('user','session')
      AND JSONExtractBool(payload, 'author', 'proven')
      AND actor_id = JSONExtractString(payload, 'author', 'id'), nullIf(actor_id, ''), NULL) AS author,
    if(type = 'comment.deleted' OR JSONExtractBool(payload, 'body_truncated')
      OR artifact_id != '' OR JSONExtractString(payload, 'reply_to') != ''
      OR JSONExtractString(payload, 'ask_id') != '', NULL, nullIf(trimBoth(JSONExtractString(payload, 'body')), '')) AS body
  FROM events.dispatch_events_public
  WHERE type IN ('comment.created', 'comment.edited', 'comment.deleted') AND ${bounds}
)
SELECT key, event, at, observedAt, id, author, body FROM comments
WHERE (key, id) IN (SELECT key, id FROM comments WHERE author IS NOT NULL AND match(body, '^(ETA|Owner estimate): '))
ORDER BY key, id, at, toUInt64(event), observedAt`;

export const decodeSnapshot = (raw: unknown) => snapshotSchema.parse(raw);
export const decodeEstimateComment = (raw: unknown) => commentSchema.parse(raw);
