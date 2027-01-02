import { z } from "zod";
import type {
  paths,
  Receipt,
  Submission,
  WriteRecipient,
  WriteRecipientAttempt,
  WriteRecipients,
} from "./dispatch-api-v2.generated";
import { lazySchema } from "./lazy-schema";

export type * from "./dispatch-api-v2.generated";
export {
  type IssueClosedDisposition,
  IssueClosedDispositionSchema,
  PlanCancellationsSchema,
  type PlanTaskCancellation,
  PlanTaskCancellationSchema,
  type PlanTaskFixesDefect,
  PlanTaskFixesDefectSchema,
  type PullRequestFinalizedPayload,
  PullRequestFinalizedPayloadSchema,
  type TaskSlotCancelReason,
  TaskSlotCancelReasonSchema,
  type VerifiedCloseRecord,
  VerifiedCloseRecordSchema,
  type VerifiedCloseRefusalCode,
  VerifiedCloseRefusalCodes,
  type VerifiedCloseRequest,
  VerifiedCloseRequestSchema,
  type VerifiedCloseState,
  VerifiedCloseStateSchema,
} from "./dispatch-verified-close";
export { type WorkflowSnapshot, WorkflowSnapshotFactsSchema } from "./dispatch-workflow-snapshot";

export type ProjectRead =
  paths["/api/v2/projects/{key}"]["get"]["responses"][200]["content"]["application/json"];

export type ProjectSource = NonNullable<ProjectRead["sources"]>[number];

export type MyCredentialRequests =
  paths["/api/v2/me/credential-requests"]["get"]["responses"][200]["content"]["application/json"];

export type WorkflowRunReportInput = Omit<Submission, "session"> & { readonly session?: never };

const WriteRecipientAttemptSchema = /* @__PURE__ */ lazySchema("WriteRecipientAttemptSchema", () =>
  z.object({
    attempt: z.number().int(),
    delivery: z.string(),
    item_id: z.string(),
    kept: z.boolean(),
    session_id: z.string().optional(),
    state: z.string(),
    target: z.string(),
  } satisfies Record<keyof WriteRecipientAttempt, z.ZodType>)
);

const WriteRecipientSchema = /* @__PURE__ */ lazySchema("WriteRecipientSchema", () =>
  z.object({
    attempts: z.array(WriteRecipientAttemptSchema).optional(),
    id: z.string(),
    kind: z.string(),
    session_id: z.string().optional(),
    state: z.string(),
  } satisfies Record<keyof WriteRecipient, z.ZodType>)
);

export const WriteRecipientsSchema = /* @__PURE__ */ lazySchema("WriteRecipientsSchema", () =>
  z.object({
    event_ids: z.array(z.number().int()).nullable(),
    items: z.array(WriteRecipientSchema).nullable(),
    known: z.boolean(),
  } satisfies Record<keyof WriteRecipients, z.ZodType>)
);

export const WorkflowRunReportReceiptSchema = /* @__PURE__ */ lazySchema(
  "WorkflowRunReportReceiptSchema",
  () =>
    z.object({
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
      pull_request: z
        .object({
          repository: z.string(),
          number: z.number().int().positive(),
          repository_id: z.number().int().positive().optional(),
          pull_id: z.number().int().positive().optional(),
          merge_commit: z.string().optional(),
        })
        .optional(),
      reason: z.string().optional(),
      notice: z.string().optional(),
      received_at: z.iso.datetime({ offset: true }).optional(),
      handoff_id: z.uuid().optional(),
      handoff_version: z.number().int().positive().optional(),
      write_recipients: WriteRecipientsSchema.optional(),
    } satisfies Record<keyof Receipt, z.ZodType>)
);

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
