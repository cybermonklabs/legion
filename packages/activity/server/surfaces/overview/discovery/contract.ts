import { z } from "zod";
import { issueKeySchema, timestampSchema } from "../../../../shared/contract";

export const discoveryPageSize = 20;
export const discoveryCheckSchema = z.enum([
  "unlinked-session",
  "answered-wait",
  "review-receipts",
  "estimated-cost",
  "check-gap",
  "message-flood",
]);
const leadId = z.string().regex(/^lead-[0-9a-f]{64}$/);
const reason = z.string().trim().min(1).max(1000);
const reference = z
  .string()
  .max(2048)
  .regex(/^(?:https?:\/\/[^\s/]+|(?:dispatch|envoy):\/\/[^\s/]+)[^\s]*$/);
export const discoveryDecisionInputSchema = z.discriminatedUnion("action", [
  z.strictObject({ leadId, action: z.literal("confirm") }),
  z.strictObject({ leadId, action: z.literal("dismiss"), reason }),
]);
export const discoveryDecisionSchema = z.strictObject({
  leadId,
  action: z.enum(["confirm", "dismiss"]),
  maker: z.string().min(1),
  decidedAt: timestampSchema,
  reason: reason.nullable(),
});
export const controllerResponseInputSchema = z.strictObject({
  leadId,
  controllerSession: z.string().trim().min(1).max(128),
  outcome: z.enum(["acted", "dismissed"]),
  answer: z.string().trim().min(1).max(4000),
  evidenceRef: reference,
  answeredAt: timestampSchema.optional(),
});
const controllerResponseSchema = controllerResponseInputSchema.omit({ leadId: true }).extend({
  recordedAt: timestampSchema,
});
export const discoveryCandidateSchema = z.strictObject({
  id: leadId,
  check: discoveryCheckSchema,
  occurredAt: timestampSchema,
  text: z.string().min(1).max(420),
  evidenceClass: z.enum([
    "transcript-span",
    "dispatch-wait-view",
    "review-submissions",
    "cost-estimate",
    "workflow-attempts",
    "agent-messages",
  ]),
  evidence: z
    .array(z.strictObject({ label: z.string().min(1), href: reference }))
    .min(1)
    .max(2),
  nextCheck: z.string().min(1).max(320),
  issueKeys: z.array(issueKeySchema),
  host: z.string().min(1).nullable(),
  sessionId: z.string().min(1).nullable(),
  elapsedSeconds: z.number().nonnegative().nullable(),
  /** The thing the lead is about, the same across scans, so a later lead can show that it came back. */
  subject: z.string().min(1).max(600).optional(),
});
const checkReceipt = z.strictObject({
  check: discoveryCheckSchema,
  sources: z.array(z.string().min(1)).min(1),
  finishedAt: timestampSchema,
  hits: z.number().int().nonnegative().nullable(),
  limit: z.number().int().positive(),
  inputLimit: z.number().int().positive().nullable().optional(),
  capped: z.boolean(),
  error: z.string().min(1).nullable(),
  /** The read model generation whose memberships screened the unlinked spans: the one current
   * when the screen ran, which can be newer than the scan's own generation. Null when no span
   * needed a screen, and absent on other checks and on scans saved before the screen recorded it. */
  membershipGeneration: z.string().min(1).nullable().optional(),
});
export const discoveryScanSchema = z.strictObject({
  generation: z.string().min(1),
  from: timestampSchema,
  to: timestampSchema,
  observedAt: timestampSchema,
  finishedAt: timestampSchema,
  checks: z.array(checkReceipt).min(1),
});
const cameBackSchema = z.strictObject({
  leadId,
  occurredAt: timestampSchema,
  outcome: z.enum(["confirmed", "dismissed", "acted"]),
  by: z.string().min(1),
  at: timestampSchema,
});
const discoveryLeadSchema = discoveryCandidateSchema.extend({
  decision: discoveryDecisionSchema.nullable(),
  controllerResponse: controllerResponseSchema.nullable(),
  cameBack: cameBackSchema.nullable(),
});
export const discoverySchema = z.strictObject({
  state: z.enum(["not_scanned", "partial", "complete"]),
  detail: z.string().min(1).nullable(),
  scan: discoveryScanSchema.nullable(),
  pending: z.number().int().nonnegative().nullable(),
  leads: z.array(discoveryLeadSchema).max(discoveryPageSize),
  next: z.string().min(1).nullable(),
});

export type Discovery = z.infer<typeof discoverySchema>;
export type DiscoveryCandidate = z.infer<typeof discoveryCandidateSchema>;
export type DiscoveryLead = z.infer<typeof discoveryLeadSchema>;
export type DiscoveryScan = z.infer<typeof discoveryScanSchema>;
export type DiscoveryDecision = z.infer<typeof discoveryDecisionSchema>;
export type DiscoveryDecisionInput = z.infer<typeof discoveryDecisionInputSchema>;
export type ControllerResponse = z.infer<typeof controllerResponseSchema>;
export type ControllerResponseInput = z.infer<typeof controllerResponseInputSchema>;
