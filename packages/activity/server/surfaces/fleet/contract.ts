import { z } from "zod";
import {
  issueKeySchema,
  pageSchema,
  receiptSchema,
  timestampSchema,
  windowSchema,
} from "../../../shared/contract";

const key = z.string().min(1);
const referenceSchema = z.strictObject({ host: key, id: key, title: key });
const starterSchema = z.strictObject({ at: timestampSchema, by: key }).nullable();
const activitySchema = z.strictObject({ at: timestampSchema, kind: key }).nullable();
const callSchema = z
  .strictObject({
    at: timestampSchema,
    tool: key,
    firstAt: timestampSchema.nullable(),
    repeats: z.int().nonnegative().nullable(),
    arguments: z.string().nullable(),
  })
  .nullable();

export const fleetRowSchema = z.strictObject({
  host: key,
  id: key,
  title: key,
  kind: z.enum(["box", "pod"]),
  node: z.string().nullable(),
  cpu: z.string().nullable(),
  memory: z.string().nullable(),
  issueKeys: z.array(issueKeySchema),
  state: z.enum(["quiet", "recent", "unknown"]),
  activity: activitySchema,
  call: callSchema,
  fileThrough: timestampSchema.nullable(),
  firstEvent: activitySchema,
  starter: starterSchema,
  parent: referenceSchema.nullable(),
  importHost: key.nullable(),
  tree: z.boolean(),
});

export const fleetSchema = z.strictObject({
  receipt: receiptSchema,
  observedAt: timestampSchema,
  quietMinutes: z.int().positive(),
  counts: z.strictObject({
    total: z.int().nonnegative(),
    quiet: z.int().nonnegative(),
    unknown: z.int().nonnegative(),
    noTranscript: z.int().nonnegative(),
  }),
  repeatWindow: windowSchema,
  hosts: z.array(
    z.strictObject({
      host: key,
      through: timestampSchema.nullable(),
      state: z.enum(["complete", "partial", "unknown"]),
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
  starter: starterSchema,
  hasChildren: z.boolean(),
});
export const treeSchema = z.strictObject({
  receipt: receiptSchema,
  root: treeRowSchema,
  spend: z.strictObject({
    usd: z.number().nonnegative().nullable(),
    pricedMembers: z.int().nonnegative(),
    members: z.int().nonnegative(),
    unread: z.int().nonnegative(),
    responses: z.int().nonnegative(),
    window: windowSchema,
  }),
  children: pageSchema(treeRowSchema),
});

export type Fleet = z.infer<typeof fleetSchema>;
export type FleetRow = z.infer<typeof fleetRowSchema>;
export type FleetTree = z.infer<typeof treeSchema>;
export type FleetTreeRow = z.infer<typeof treeRowSchema>;
