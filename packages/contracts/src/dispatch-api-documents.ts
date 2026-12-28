import { z } from "zod";
import { ASK_TURNS } from "./dispatch-api-constants";
import { ActorSchema, InboundWriterSchema } from "./dispatch-api-core";
import { referenceChangesFields } from "./dispatch-api-refs";

export const versionFields = {
  number: z.number().int(),
  named: z.boolean(),
  summary: z.string().nullable(),
  authors: z.array(ActorSchema),
  created_at: z.string(),
  size: z.number().int().optional(),
  mime: z.string().optional(),
  sha256: z.string().optional(),
  token: z.string().optional(),
};

export const VersionSchema = z.strictObject(versionFields).readonly();

// kept for one release: contract-read-side
export const DocumentRoleSchema = z.enum(["verification", "plan", "decisions"]);

export type DocumentRole = z.output<typeof DocumentRoleSchema>;

export const ArtifactReviewKindSchema = z.enum(["person", "plan_review", "parent_owner"]);

export type ArtifactReviewKind = z.output<typeof ArtifactReviewKindSchema>;

export const AskApprovalDocumentSchema = z
  .strictObject({
    artifact_id: z.string(),
    name: z.string(),
    version: z.number().int(),
    requested_version: z.number().int(),
    query_revision: z.number().int().nonnegative().optional(),
    query_digest: z.string().optional(),
  })
  .readonly();

export type AskApprovalDocument = z.output<typeof AskApprovalDocumentSchema>;

export const ArtifactApprovalSchema = z
  .strictObject({
    state: z.enum(["draft", "awaiting", "approved", "stale", "changes_requested"]),
    latest_version: z.number().int(),
    version: z.number().int().optional(),
    by: ActorSchema.optional(),
    at: z.string().optional(),
    seq: z.number().int().optional(),
    reason: z.string().nullable().optional(),
    ask_id: z.string().nullable().optional(),
    content_sha256: z.string().optional(),
    content_sha256_source: z.enum(["insert", "backfill"]).optional(),
    query_revision: z.number().int().nonnegative().optional(),
    current_sha256: z.string().nullable().optional(),
    digest_owed: z.boolean().optional(),
    requested_by: ActorSchema.optional(),
    waiting_on: z.enum(ASK_TURNS).optional(),
    kind: ArtifactReviewKindSchema.optional(),
    carries_version: z.number().int().nullable().optional(),
    documents: z.array(AskApprovalDocumentSchema).optional(),
  })
  .readonly();

export const artifactFields = {
  id: z.string(),
  issue_key: z.string().nullable(),
  project: z.string(),
  session_id: z.string().nullable(),
  ref_key: z.string().optional(),
  slug: z.string(),
  name: z.string(),
  kind: z.enum(["doc", "image", "file"]),
  primary: z.boolean(),
  role: DocumentRoleSchema.optional(),
  created_by: ActorSchema,
  created_at: z.string(),
  versions: z.array(VersionSchema),
  approval: ArtifactApprovalSchema.optional(),
  deleted_at: z.string().optional(),
  deleted_by: ActorSchema.optional(),
};

export const ArtifactSchema = z.strictObject(artifactFields).readonly();

export const WrittenArtifactCreatedEventPayloadSchema = z
  .strictObject({ artifact: ArtifactSchema, ...referenceChangesFields })
  .readonly();

export type ArtifactCreatedEventPayload = z.output<typeof WrittenArtifactCreatedEventPayloadSchema>;

export const ArtifactCreatedEventPayloadSchema = z.object({
  artifact: z
    .object({
      id: artifactFields.id.optional(),
      slug: artifactFields.slug.optional(),
      name: artifactFields.name.optional(),
    })
    .optional(),
});

export const ArtifactRenamedEventPayloadSchema = z
  .strictObject({ artifact: ArtifactSchema, previous_name: z.string() })
  .readonly();

export type ArtifactRenamedEventPayload = z.output<typeof ArtifactRenamedEventPayloadSchema>;

export const ArtifactRemovedEventPayloadSchema = z
  .strictObject({ artifact: ArtifactSchema })
  .readonly();

export type ArtifactRemovedEventPayload = z.output<typeof ArtifactRemovedEventPayloadSchema>;

export const ArtifactRestoredEventPayloadSchema = z
  .strictObject({ artifact: ArtifactSchema })
  .readonly();

export type ArtifactRestoredEventPayload = z.output<typeof ArtifactRestoredEventPayloadSchema>;

export const ReferencesPublishedEventPayloadSchema = z
  .strictObject({
    artifact_id: z.string(),
    version: z.number().int(),
    version_event_id: z.number().int().nullable(),
  })
  .readonly();

export type ReferencesPublishedEventPayload = z.output<
  typeof ReferencesPublishedEventPayloadSchema
>;

export const artifactVersionEventPayloadFields = {
  artifact_id: z.string(),
  name: z.string(),
  version: VersionSchema,
  diff: z.string().optional(),
};

export const WrittenArtifactVersionEventPayloadSchema = z
  .strictObject({ ...artifactVersionEventPayloadFields, ...referenceChangesFields })
  .readonly();

export type ArtifactVersionEventPayload = z.output<typeof WrittenArtifactVersionEventPayloadSchema>;

export const ArtifactVersionEventPayloadSchema = z.object({
  artifact_id: artifactVersionEventPayloadFields.artifact_id.optional(),
  name: artifactVersionEventPayloadFields.name.optional(),
  version: z
    .object({ number: versionFields.number.optional(), summary: versionFields.summary.optional() })
    .optional(),
  diff: artifactVersionEventPayloadFields.diff,
});

export const artifactHumanEditedEventPayloadFields = {
  artifact_id: z.string(),
  name: z.string(),
  from_version: z.number().int(),
  to_version: z.number().int(),
  editors: z.array(z.string()).readonly(),
  diff: z.string(),
  diff_truncated: z.boolean(),
};

export const WrittenArtifactHumanEditedEventPayloadSchema = z
  .strictObject(artifactHumanEditedEventPayloadFields)
  .readonly();

export type ArtifactHumanEditedEventPayload = z.output<
  typeof WrittenArtifactHumanEditedEventPayloadSchema
>;

export const ArtifactHumanEditedEventPayloadSchema = z.object({
  artifact_id: artifactHumanEditedEventPayloadFields.artifact_id.optional(),
  name: artifactHumanEditedEventPayloadFields.name.optional(),
  from_version: artifactHumanEditedEventPayloadFields.from_version.optional(),
  to_version: artifactHumanEditedEventPayloadFields.to_version.optional(),
  editors: artifactHumanEditedEventPayloadFields.editors.optional(),
  diff: artifactHumanEditedEventPayloadFields.diff.optional(),
  diff_truncated: artifactHumanEditedEventPayloadFields.diff_truncated.optional(),
});

const artifactDigestEventPayloadFields = {
  artifact_id: z.string(),
  name: z.string(),
  version: z.number().int(),
  content_sha256: z.string(),
  approval_current: z.boolean(),
  approved_version: z.number().int().nullable(),
  approved_sha256: z.string().nullable(),
};

export const WrittenArtifactDigestEventPayloadSchema = z
  .strictObject(artifactDigestEventPayloadFields)
  .readonly();

export type ArtifactDigestEventPayload = z.output<typeof WrittenArtifactDigestEventPayloadSchema>;

export const ArtifactDigestEventPayloadSchema = z.object({
  ...artifactDigestEventPayloadFields,
  approved_version: artifactDigestEventPayloadFields.approved_version.optional(),
  approved_sha256: artifactDigestEventPayloadFields.approved_sha256.optional(),
});

export const artifactReviewEventPayloadFields = {
  artifact_id: z.string(),
  name: z.string(),
  version: z.number().int(),
  actor: ActorSchema,
  reason: z.string().nullable(),
  ask_id: z.string().nullable(),
  kind: ArtifactReviewKindSchema.optional(),
  parent_issue_key: z.string().optional(),
  carries_version: z.number().int().nullable().optional(),
  content_sha256: z.string().optional(),
  content_sha256_source: z.enum(["insert", "backfill"]).optional(),
};

export const WrittenArtifactReviewEventPayloadSchema = z
  .strictObject(artifactReviewEventPayloadFields)
  .readonly();

export type ArtifactReviewEventPayload = z.output<typeof WrittenArtifactReviewEventPayloadSchema>;

export const ArtifactReviewEventPayloadSchema = z.object({
  artifact_id: artifactReviewEventPayloadFields.artifact_id.optional(),
  name: artifactReviewEventPayloadFields.name.optional(),
  version: artifactReviewEventPayloadFields.version.optional(),
  actor: InboundWriterSchema.optional(),
  reason: artifactReviewEventPayloadFields.reason.optional(),
  ask_id: artifactReviewEventPayloadFields.ask_id.optional(),
  content_sha256: artifactReviewEventPayloadFields.content_sha256,
  content_sha256_source: artifactReviewEventPayloadFields.content_sha256_source,
  parent_issue_key: artifactReviewEventPayloadFields.parent_issue_key,
  carries_version: artifactReviewEventPayloadFields.carries_version,
});

export const BlockRepairedEventPayloadSchema = z
  .strictObject({ block_id: z.string(), version: z.number().int(), disturbed_by: ActorSchema })
  .readonly();

export type BlockRepairedEventPayload = z.output<typeof BlockRepairedEventPayloadSchema>;

export const BlockInvalidEventPayloadSchema = z
  .strictObject({
    block_id: z.string(),
    version: z.number().int(),
    reason: z.string(),
    disturbed_by: ActorSchema,
    block_type: z.literal("check").optional(),
  })
  .readonly();

export type BlockInvalidEventPayload = z.output<typeof BlockInvalidEventPayloadSchema>;

export const DecisionKeptEventPayloadSchema = z
  .strictObject({
    artifact_id: z.string(),
    block_id: z.string(),
    changed_version: z.number().int(),
  })
  .readonly();

export type DecisionKeptEventPayload = z.output<typeof DecisionKeptEventPayloadSchema>;

export const DocumentRetiredEventPayloadSchema = z
  .strictObject({
    artifact_id: z.string(),
    ref_key: z.string(),
    name: z.string(),
    role: z.string().optional(),
    reason: z.string(),
    superseded_approval: z
      .strictObject({
        review_id: z.string(),
        approved_version: z.number().int(),
        carries_version: artifactReviewEventPayloadFields.carries_version,
        approved_by: ActorSchema,
        kind: ArtifactReviewKindSchema,
      })
      .readonly()
      .nullable(),
    versions_through: z.number().int(),
  })
  .readonly();

export type DocumentRetiredEventPayload = z.output<typeof DocumentRetiredEventPayloadSchema>;
