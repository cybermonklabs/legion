import { z } from "zod";
import {
  issueKeySchema,
  pageSchema,
  receiptSchema,
  timestampSchema,
} from "../../../shared/contract";

export const sections = z.enum([
  "command",
  "model",
  "subagent",
  "message",
  "compaction",
  "between",
]);
export type Section = z.infer<typeof sections>;
const count = z.int().nonnegative();
const windowFields = { from: timestampSchema, to: timestampSchema };
const text = z.string().nullable();
const focusedIssue = issueKeySchema.nullable();
const action = z.strictObject({ at: timestampSchema, text: z.string() }).nullable();
const commandTotals = z.strictObject({ count, timed: count, durationMs: count.nullable() });
const command = commandTotals.extend({ name: z.string() });
const usage = z.strictObject({
  sessions: count,
  median: z.number().nonnegative().nullable(),
  max: count,
});

const measure = z.enum([
  "commands",
  "modelRecords",
  "subagents",
  "messages",
  "compactions",
  "betweenIssues",
]);
export type WorkMeasure = z.infer<typeof measure>;

const checkpoint = z.string().min(1).optional();

export const summarySchema = z.strictObject({
  receipt: receiptSchema,
  checkpoint,
  pendingRepairSessions: count.optional(),
  checkingForChangedSessions: z.literal(true).optional(),
  focus: z.strictObject({
    issue: focusedIssue,
    experimentId: text,
    host: text,
    session: text,
    label: text,
  }),
  availability: z.strictObject({
    window: z.enum(["complete", "partial", "unavailable"]),
    uncertain: z.array(measure).max(measure.options.length),
  }),
  totals: z.strictObject({
    commands: count,
    modelRecords: count,
    subagents: count,
    messages: count,
    compactions: count,
    betweenIssues: count,
  }),
  commands: z.array(command),
  waitingCommands: z.array(command).optional(),
  commandGroups: z
    .strictObject({
      commands: commandTotals,
      waiting: commandTotals,
      otherShellDurationMs: count.nullable(),
    })
    .optional(),
  subagentUsage: usage
    .extend({ top: z.array(z.strictObject({ name: z.string(), count })).max(5) })
    .optional(),
  subagentKinds: z
    .strictObject({
      knownLaunches: count,
      top: z
        .array(
          z.strictObject({
            kind: z.string(),
            launches: count,
            timed: count,
            durationMs: count.nullable(),
          })
        )
        .max(5),
    })
    .optional(),
  compactionUsage: usage
    .extend({
      top: z
        .array(z.strictObject({ host: z.string(), session: z.string(), title: text, count }))
        .max(5),
    })
    .optional(),
  models: z.array(z.strictObject({ name: z.string(), count, outputTokens: count.nullable() })),
  modelClock: z.strictObject({ durationMs: count.nullable(), partialSessions: count }).optional(),
  messageBuckets: z.array(z.strictObject({ ...windowFields, count })).max(168),
  peak: z
    .strictObject({
      ...windowFields,
      sender: z.string(),
      senderTitle: text.optional(),
      count,
      recipients: count,
    })
    .nullable(),
  senders: z.array(z.strictObject({ name: z.string(), count, title: text.optional() })).max(12),
});

export const eventSchema = z.strictObject({
  id: z.string(),
  at: timestampSchema,
  kind: sections,
  name: z.string(),
  detail: z.null(),
  durationMs: count.nullable(),
  count: z.int().positive(),
  timed: count.nullable(),
  bucketFrom: timestampSchema.nullable(),
  bucketTo: timestampSchema.nullable(),
  endedAt: timestampSchema.nullable(),
  outputTokens: count.nullable(),
  channel: text,
  host: z.string(),
  session: z.string(),
  title: text,
  senderTitle: text.optional(),
  peerHost: text,
  peerSession: text,
  sourceIssue: focusedIssue,
  targetIssue: focusedIssue,
  result: z.null(),
  before: z.null(),
  after: z.null(),
});

export const detailSchema = z.strictObject({
  receipt: receiptSchema,
  checkpoint,
  events: pageSchema(eventSchema),
});

const evidenceRowSchema = z.strictObject({
  id: z.string(),
  at: timestampSchema,
  detail: text,
  result: text,
  before: action,
  after: action,
});

export const evidenceSchema = z.strictObject({
  receipt: receiptSchema,
  checkpoint,
  events: pageSchema(evidenceRowSchema),
});

export type WorkSummary = z.infer<typeof summarySchema>;
export type WorkEvent = z.infer<typeof eventSchema>;
export type WorkEvidence = z.infer<typeof evidenceSchema>;
export type WorkEvidenceRow = z.infer<typeof evidenceRowSchema>;
