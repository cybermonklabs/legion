import { z } from "zod";
import { ActorOriginSchema, ActorSchema } from "./dispatch-api-core";
import type { GitHubSnippetMetadata } from "./dispatch-api-limits";
import type { GitHubSnippetAnswer } from "./dispatch-api-v2.generated";
import { lazySchema } from "./lazy-schema";

export interface GitHubSnippetRead extends GitHubSnippetAnswer {
  readonly metadata: GitHubSnippetMetadata | null;
}

export const changedReferenceFields = /* @__PURE__ */ lazySchema("changedReferenceFields", () => ({
  kind: z.enum(["issue", "ask", "artifact", "block"]),
  id: z.string(),
  issue_key: z.string().nullable().optional(),
  artifact_id: z.string().nullable().optional(),
  ref: z.string().optional(),
  project: z.string().nullable().optional(),
}));

export const ChangedReferenceSchema = /* @__PURE__ */ lazySchema("ChangedReferenceSchema", () =>
  z.strictObject(changedReferenceFields).readonly()
);

export type ChangedReference = z.output<typeof ChangedReferenceSchema>;

export const referenceChangesFields = /* @__PURE__ */ lazySchema("referenceChangesFields", () => ({
  references_changed: z.array(ChangedReferenceSchema).optional(),
  references_changed_truncated: z.boolean().optional(),
  references_changed_truncated_kinds: z.array(changedReferenceFields.kind).optional(),
  references_changed_truncated_projects: z
    .record(z.string(), z.record(z.string(), z.number()))
    .optional(),
}));

export const ReferenceChangesPayloadSchema = /* @__PURE__ */ lazySchema(
  "ReferenceChangesPayloadSchema",
  () => z.strictObject(referenceChangesFields).readonly()
);

export type ReferenceChangesPayload = z.output<typeof ReferenceChangesPayloadSchema>;

export const threadLoginsFields = /* @__PURE__ */ lazySchema("threadLoginsFields", () => ({
  thread_logins: z.array(z.string()).optional(),
}));

export const ThreadLoginsPayloadSchema = /* @__PURE__ */ lazySchema(
  "ThreadLoginsPayloadSchema",
  () => z.strictObject(threadLoginsFields).readonly()
);

export type ThreadLoginsPayload = z.output<typeof ThreadLoginsPayloadSchema>;

export const carriedBodyFields = /* @__PURE__ */ lazySchema("carriedBodyFields", () => ({
  body_truncated: z.boolean().optional(),
  payload_omitted: z.boolean().optional(),
}));

export const CarriedBodyPayloadSchema = /* @__PURE__ */ lazySchema("CarriedBodyPayloadSchema", () =>
  z.strictObject(carriedBodyFields).readonly()
);

export type CarriedBodyPayload = z.output<typeof CarriedBodyPayloadSchema>;

export const replyBlockFields = /* @__PURE__ */ lazySchema("replyBlockFields", () => ({
  node: z.string(),
  ref: z.string().optional(),
  block_id: z.string(),
  text: z.string(),
  removed: z.boolean(),
  edited_at: z.string().optional(),
  deleted_at: z.string().optional(),
  quote: z.string().optional(),
  occurrence: z.number().int().optional(),
}));

const DocumentActorSchema = /* @__PURE__ */ lazySchema("DocumentActorSchema", () =>
  z.object({
    kind: z.string(),
    id: z.string(),
    act: z
      .object({
        session: z.string().optional(),
        session_proven: z.boolean().optional(),
        token_id: z.string().optional(),
        token_name: z.string().optional(),
        scopes: z.array(z.string()).optional(),
      })
      .optional(),
    origin: ActorOriginSchema.optional(),
    owner: z.string().optional(),
    service: z.string().optional(),
    project: z.string().optional(),
    proven: z.boolean().optional(),
  })
);

export const WrittenReplyBlockSchema = /* @__PURE__ */ lazySchema("WrittenReplyBlockSchema", () =>
  z.strictObject({ ...replyBlockFields, deleted_by: ActorSchema.optional() }).readonly()
);

export const ReplyBlockSchema = /* @__PURE__ */ lazySchema("ReplyBlockSchema", () =>
  z.object({
    ...replyBlockFields,
    deleted_by: DocumentActorSchema.optional(),
  })
);

export type ReplyBlock = z.output<typeof ReplyBlockSchema>;
