import { z } from "zod";
import { experimentIdSchema, issueKeySchema, receiptSchema, timestampSchema } from "./contract";
import { decodeTimelineLink, timelinePagePath, timelineSessionTargetSchema } from "./timeline-link";

export const askIdSchema = z.uuid();
export const askInputSchema = z.strictObject({
  question: z.string().trim().min(1).max(4_000),
  previous: askIdSchema.optional(),
  mode: z.enum(["scoped", "exploratory"]).optional(),
});

const dataRow = z.record(z.string(), z.unknown());
const querySchema = z.strictObject({
  source: z.string().min(1),
  sql: z.string().min(1),
  params: dataRow,
  rows: z.array(dataRow),
  truncated: z.boolean(),
  queryId: z.string().min(1).optional(),
});

const timelineHref = z.string().startsWith(`${timelinePagePath}?`).regex(/^\S+$/);
const linkSchema = z.discriminatedUnion("kind", [
  z.strictObject({
    kind: z.enum(["transcript", "dispatch", "pull"]),
    label: z.string().min(1),
    href: z.string().regex(/^(https?:\/\/[^\s]+|\/api\/(?!\/)[^\s]+)$/),
  }),
  z
    .strictObject({
      kind: z.literal("session"),
      label: z.string().min(1),
      href: timelineHref,
      target: timelineSessionTargetSchema,
    })
    // One identity: the target names the session that the href opens.
    .refine(({ href, target }) => {
      const opened = decodeTimelineLink(new URLSearchParams(href.slice(href.indexOf("?") + 1)));
      return (
        opened !== null &&
        opened.group === target.group &&
        opened.role === target.role &&
        opened.host === target.host &&
        opened.session === target.session
      );
    }, "The session link's target must be the session its href opens."),
  z.strictObject({ kind: z.literal("timeline"), label: z.string().min(1), href: timelineHref }),
]);

const focusSchema = z.strictObject({
  named: z.array(issueKeySchema).min(1),
  issues: z.int().nonnegative(),
});

export const askFollowUpSchema = z
  .string()
  .trim()
  .min(2)
  .max(300)
  .regex(/^[^\p{Cc}\p{Cf}<>[\]`]+\?$/u);

export const askResultSchema = z.strictObject({
  kind: z.enum(["verified", "exploratory"]),
  text: z.string().min(1),
  receipt: receiptSchema,
  focus: focusSchema.nullable(),
  queries: z.array(querySchema),
  links: z.array(linkSchema),
  followUps: z.array(askFollowUpSchema).min(1).max(1).optional(),
});

export const askFailureCodes = [
  "deadline",
  "memory_limit",
  "stale_generation",
  "scope_conflict",
  "window_conflict",
  "unsupported_question",
  "source_unavailable",
  "model_unavailable",
  "model_failed",
  "invalid_plan",
  "invalid_sql",
  "answer_unavailable",
  "window_unavailable",
  "invalid_pull_number",
] as const;

const job = {
  id: askIdSchema,
  elapsedMs: z.int().nonnegative(),
};

export const askJobSchema = z.discriminatedUnion("status", [
  z.strictObject({ ...job, status: z.literal("planning") }),
  z.strictObject({ ...job, status: z.literal("reading") }),
  z.strictObject({ ...job, status: z.literal("cancelled") }),
  z.strictObject({ ...job, status: z.literal("complete"), answer: askResultSchema }),
  z.strictObject({
    ...job,
    status: z.literal("failed"),
    error: z.strictObject({ code: z.enum(askFailureCodes), message: z.string().min(1) }),
  }),
]);

const transcript = {
  receipt: receiptSchema,
  host: z.string().min(1),
  session: z.string().min(1),
  entries: z.array(
    z.strictObject({
      id: z.string().min(1),
      at: timestampSchema,
      kind: z.string(),
      text: z.string(),
    })
  ),
  truncated: z.boolean(),
};

export const askTranscriptSchema = z.union([
  // An issue transcript keeps the shape that deployed clients read: it has no `experiment` key.
  z.strictObject({ ...transcript, issue: issueKeySchema }),
  z.strictObject({ ...transcript, issue: z.null(), experiment: experimentIdSchema }),
]);

export type AskInput = z.infer<typeof askInputSchema>;
export type AskResult = z.infer<typeof askResultSchema>;
export type AskFocus = z.infer<typeof focusSchema>;
export type AskJob = z.infer<typeof askJobSchema>;
export type AskFailureCode = (typeof askFailureCodes)[number];
export type AskTranscript = z.infer<typeof askTranscriptSchema>;
