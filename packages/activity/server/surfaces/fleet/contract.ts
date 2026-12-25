import { z } from "zod";
import {
  issueKeySchema,
  pageSchema,
  receiptSchema,
  timestampSchema,
  windowSchema,
} from "../../../shared/contract";

export const argumentKinds = ["none", "empty", "object", "text"] as const;

const key = z.string().min(1);
const referenceSchema = z.strictObject({ host: key, id: key, title: key });
// Only an explicit attribution of the first input names a starter: an agent's or a schedule's.
// `at` is null when the first record has no time.
const starterSchema = z
  .strictObject({ at: timestampSchema.nullable(), kind: z.enum(["agent", "scheduled"]) })
  .nullable();
const firstEventSchema = z.strictObject({ at: timestampSchema.nullable(), kind: key }).nullable();
const activitySchema = z.strictObject({ at: timestampSchema, kind: key }).nullable();
const callSchema = z
  .strictObject({
    at: timestampSchema,
    tool: key,
    firstAt: timestampSchema.nullable(),
    repeats: z.int().nonnegative().nullable(),
    arguments: z.strictObject({ kind: z.enum(argumentKinds), fields: z.int().nonnegative() }),
  })
  .nullable();

// silence: the longest gap between a session's last record and its host's newest imported record
// first. latest: the newest record first. Sessions with no record come last in both.
export const rosterOrders = ["silence", "latest"] as const;

export const fleetRowSchema = z.strictObject({
  host: key,
  id: key,
  title: key,
  kind: z.enum(["box", "pod"]),
  // none: a running session pod with no registered session.
  registration: z.enum(["live", "unresponsive", "none"]),
  node: z.string().nullable(),
  cpu: z.string().nullable(),
  memory: z.string().nullable(),
  issueKeys: z.array(issueKeySchema),
  // partial: part of the matched transcript's records or calls could not be read or had no time, so
  // a record or call missing from the row is unknown. unlinked: the store holds the session, in a copy
  // that cannot be linked to this placement.
  transcript: z.enum(["matched", "partial", "none", "unlinked"]),
  activity: activitySchema,
  call: callSchema,
  // False until the session's first record is read; first event and starter are then unknown.
  launchRead: z.boolean(),
  firstEvent: firstEventSchema,
  starter: starterSchema,
  parent: referenceSchema.nullable(),
  importHost: key.nullable(),
  tree: z.boolean(),
});

// The surface checkpoint the page was read at: pass it to the tree, which refuses a read after a
// history part changed the data (`stale_generation`).
const checkpointSchema = z.string().nullable();
export const fleetSchema = z.strictObject({
  receipt: receiptSchema,
  observedAt: timestampSchema,
  checkpoint: checkpointSchema,
  // partial: a roster source other than the session registry could not be read.
  rosterState: z.enum(["complete", "partial"]),
  order: z.enum(rosterOrders),
  counts: z.strictObject({
    sessions: z.int().nonnegative(),
    noSession: z.int().nonnegative(),
    noTranscript: z.int().nonnegative(),
    unlinked: z.int().nonnegative(),
    // Sessions whose transcript was read only in part.
    partial: z.int().nonnegative(),
  }),
  repeatWindow: windowSchema,
  hosts: z.array(
    z.strictObject({
      host: key,
      importStarted: timestampSchema.nullable(),
      newestRecord: timestampSchema.nullable(),
      stale: z.boolean(),
      sessions: z.int().nonnegative(),
    })
  ),
  sessions: pageSchema(fleetRowSchema),
});

export const treeRowSchema = z.strictObject({
  host: key,
  id: key,
  title: key,
  parent: referenceSchema.nullable(),
  launchRead: z.boolean(),
  firstEvent: firstEventSchema,
  starter: starterSchema,
  hasChildren: z.boolean(),
});
export const treeSchema = z.strictObject({
  receipt: receiptSchema,
  checkpoint: checkpointSchema,
  root: treeRowSchema,
  spend: z.strictObject({
    usd: z.number().nonnegative().nullable(),
    pricedMembers: z.int().nonnegative(),
    members: z.int().nonnegative(),
    responses: z.int().nonnegative(),
    window: windowSchema,
  }),
  children: pageSchema(treeRowSchema),
});

export type Fleet = z.infer<typeof fleetSchema>;
export type FleetRow = z.infer<typeof fleetRowSchema>;
export type FleetTree = z.infer<typeof treeSchema>;
export type FleetTreeRow = z.infer<typeof treeRowSchema>;
