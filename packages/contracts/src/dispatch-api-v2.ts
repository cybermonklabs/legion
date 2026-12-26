import { z } from "zod";
import type {
  IssuePullRequest,
  IssuePullRequestHead,
  Receipt,
  Submission,
  WriteRecipient,
  WriteRecipientAttempt,
  WriteRecipients,
} from "./dispatch-api-v2.generated";

export type * from "./dispatch-api-v2.generated";
export {
  IssueClosedDispositionSchema,
  type IssueClosedDisposition,
  PlanCancellationsSchema,
  type PlanTaskCancellation,
  PlanTaskCancellationSchema,
  type PlanTaskFixesDefect,
  PlanTaskFixesDefectSchema,
  PullRequestFinalizedPayloadSchema,
  type PullRequestFinalizedPayload,
  VerifiedCloseRecordSchema,
  type VerifiedCloseRecord,
  type VerifiedCloseRefusalCode,
  VerifiedCloseRefusalCodes,
  VerifiedCloseRequestSchema,
  type VerifiedCloseRequest,
  VerifiedCloseStateSchema,
  type VerifiedCloseState,
  type TaskSlotCancelReason,
  TaskSlotCancelReasonSchema,
} from "./dispatch-verified-close";

export type WorkflowRunReportInput = Omit<Submission, "session"> & { readonly session?: never };

const WriteRecipientAttemptSchema = z.object({
  attempt: z.number().int(),
  delivery: z.string(),
  item_id: z.string(),
  kept: z.boolean(),
  session_id: z.string().optional(),
  state: z.string(),
  target: z.string(),
} satisfies Record<keyof WriteRecipientAttempt, z.ZodType>);

const WriteRecipientSchema = z.object({
  attempts: z.array(WriteRecipientAttemptSchema).optional(),
  id: z.string(),
  kind: z.string(),
  session_id: z.string().optional(),
  state: z.string(),
} satisfies Record<keyof WriteRecipient, z.ZodType>);

export const WriteRecipientsSchema = z.object({
  event_ids: z.array(z.number().int()).nullable(),
  items: z.array(WriteRecipientSchema).nullable(),
  known: z.boolean(),
} satisfies Record<keyof WriteRecipients, z.ZodType>);

export const WorkflowRunReportReceiptSchema = z.object({
  id: z.uuid(),
  issue: z.string().min(1),
  run: z.uuid(),
  launch: z.number().int().positive(),
  session: z.string().min(1),
  summary: z.string(),
  body: z.string(),
  status: z.enum(["accepted", "applied", "returned", "historical"]),
  verdict: z.string().optional(),
  commit: z.string().optional(),
  rating: z.number().int().nullish(),
  rating_reason: z.string().nullish(),
  return_to: z.number().int().positive().optional(),
  failed_tasks: z.array(z.string()).optional(),
  pull_request: z.object({ repository: z.string(), number: z.number().int().positive() }).optional(),
  reason: z.string().optional(),
  handoff_id: z.uuid().optional(),
  handoff_version: z.number().int().positive().optional(),
  write_recipients: WriteRecipientsSchema.optional(),
} satisfies Record<keyof Receipt, z.ZodType>);

export type WorkflowRunReportReceipt = z.output<typeof WorkflowRunReportReceiptSchema>;

type Mutual<Written, Declared> = [Written] extends [Declared]
  ? [Declared] extends [Written]
    ? true
    : false
  : false;

type JSONProperties<T> = T extends readonly (infer Item)[]
  ? JSONProperties<Item>[]
  : T extends object
    ? { [Key in keyof T]: JSONProperties<Exclude<T[Key], undefined>> }
    : T;

type EverySchemaAgrees<Agreements extends readonly true[]> = Agreements;

export type WorkflowRunReportSchemasAgreeWithTheDocument = EverySchemaAgrees<
  [
    Mutual<JSONProperties<WorkflowRunReportReceipt>, Receipt>,
    Mutual<JSONProperties<z.output<typeof WriteRecipientsSchema>>, WriteRecipients>,
    Mutual<JSONProperties<z.output<typeof WriteRecipientSchema>>, WriteRecipient>,
    Mutual<JSONProperties<z.output<typeof WriteRecipientAttemptSchema>>, WriteRecipientAttempt>,
  ]
>;

const PULL_REQUEST_STATES = ["open", "merged", "closed"] as const;

export const IssuePullRequestSchema = z.object({
  repo: z.string(),
  number: z.number().int(),
  state: z.enum(PULL_REQUEST_STATES),
  url: z.string(),
} satisfies Record<keyof IssuePullRequest, z.ZodType>);

export const IssuePullRequestHeadSchema = z.object({
  repo: z.string(),
  number: z.number().int(),
  state: z.enum(PULL_REQUEST_STATES),
  head_sha: z.string().regex(/^(?:[0-9a-f]{40}|[0-9a-f]{64})$/),
  head_ref: z.string().min(1),
} satisfies Record<keyof IssuePullRequestHead, z.ZodType>);

export const IssuePullRequestFactsSchema = z.object({
  key: z.string(),
  pull_request: IssuePullRequestSchema.nullable(),
  pull_request_heads: z.array(IssuePullRequestHeadSchema),
});

export type IssuePullRequestFacts = z.output<typeof IssuePullRequestFactsSchema>;

export type IssuePullRequestSchemasAgreeWithTheDocument = EverySchemaAgrees<
  [
    Mutual<z.output<typeof IssuePullRequestSchema>, IssuePullRequest>,
    Mutual<z.output<typeof IssuePullRequestHeadSchema>, IssuePullRequestHead>,
  ]
>;
