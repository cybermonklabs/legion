import { z } from "zod";
import { ASK_TURNS } from "./dispatch-api-constants";
import { ActorSchema, InboundWriterSchema } from "./dispatch-api-core";
import { referenceChangesFields } from "./dispatch-api-refs";
import { lazySchema } from "./lazy-schema";

export const versionFields = /* @__PURE__ */ lazySchema("versionFields", () => ({
  number: z.number().int(),
  named: z.boolean(),
  summary: z.string().nullable(),
  authors: z.array(ActorSchema),
  created_at: z.string(),
  size: z.number().int().optional(),
  mime: z.string().optional(),
  sha256: z.string().optional(),
  token: z.string().optional(),
}));

export const VersionSchema = /* @__PURE__ */ lazySchema("VersionSchema", () =>
  z.strictObject(versionFields).readonly()
);

// kept for one release: contract-read-side
export const DocumentRoleSchema = /* @__PURE__ */ lazySchema("DocumentRoleSchema", () =>
  z.enum(["verification", "plan", "decisions"])
);

export type DocumentRole = z.output<typeof DocumentRoleSchema>;

export const ArtifactReviewKindSchema = /* @__PURE__ */ lazySchema("ArtifactReviewKindSchema", () =>
  z.enum(["person", "plan_review", "parent_owner"])
);

export type ArtifactReviewKind = z.output<typeof ArtifactReviewKindSchema>;

export const AskApprovalDocumentSchema = /* @__PURE__ */ lazySchema(
  "AskApprovalDocumentSchema",
  () =>
    z
      .strictObject({
        artifact_id: z.string(),
        name: z.string(),
        version: z.number().int(),
        requested_version: z.number().int(),
      })
      .readonly()
);

export type AskApprovalDocument = z.output<typeof AskApprovalDocumentSchema>;

export const ArtifactApprovalSchema = /* @__PURE__ */ lazySchema("ArtifactApprovalSchema", () =>
  z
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
      requested_by: ActorSchema.optional(),
      waiting_on: z.enum(ASK_TURNS).optional(),
      kind: ArtifactReviewKindSchema.optional(),
      carries_version: z.number().int().nullable().optional(),
      documents: z.array(AskApprovalDocumentSchema).optional(),
    })
    .readonly()
);

export const artifactFields = /* @__PURE__ */ lazySchema("artifactFields", () => ({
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
}));

export const ArtifactSchema = /* @__PURE__ */ lazySchema("ArtifactSchema", () =>
  z.strictObject(artifactFields).readonly()
);

export const WrittenArtifactCreatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenArtifactCreatedEventPayloadSchema",
  () => z.strictObject({ artifact: ArtifactSchema, ...referenceChangesFields }).readonly()
);

export type ArtifactCreatedEventPayload = z.output<typeof WrittenArtifactCreatedEventPayloadSchema>;

export const ArtifactCreatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ArtifactCreatedEventPayloadSchema",
  () =>
    z.object({
      artifact: z
        .object({
          id: artifactFields.id.optional(),
          slug: artifactFields.slug.optional(),
          name: artifactFields.name.optional(),
        })
        .optional(),
    })
);

export const ArtifactRenamedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ArtifactRenamedEventPayloadSchema",
  () => z.strictObject({ artifact: ArtifactSchema, previous_name: z.string() }).readonly()
);

export type ArtifactRenamedEventPayload = z.output<typeof ArtifactRenamedEventPayloadSchema>;

export const ArtifactRemovedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ArtifactRemovedEventPayloadSchema",
  () => z.strictObject({ artifact: ArtifactSchema }).readonly()
);

export type ArtifactRemovedEventPayload = z.output<typeof ArtifactRemovedEventPayloadSchema>;

export const FolderSchema = /* @__PURE__ */ lazySchema("FolderSchema", () =>
  z
    .strictObject({
      id: z.string(),
      issue_key: z.string(),
      project: z.string(),
      name: z.string(),
      parent_id: z.string().nullable(),
      documents: z.array(z.string()).readonly(),
      created_by: ActorSchema,
      created_at: z.string(),
    })
    .readonly()
);

export type Folder = z.output<typeof FolderSchema>;

export const FolderCreatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "FolderCreatedEventPayloadSchema",
  () => z.strictObject({ folder: FolderSchema }).readonly()
);

export type FolderCreatedEventPayload = z.output<typeof FolderCreatedEventPayloadSchema>;

export const FolderRenamedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "FolderRenamedEventPayloadSchema",
  () => z.strictObject({ folder: FolderSchema, previous_name: z.string() }).readonly()
);

export type FolderRenamedEventPayload = z.output<typeof FolderRenamedEventPayloadSchema>;

export const FolderMovedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "FolderMovedEventPayloadSchema",
  () =>
    z.strictObject({ folder: FolderSchema, previous_parent_id: z.string().nullable() }).readonly()
);

export type FolderMovedEventPayload = z.output<typeof FolderMovedEventPayloadSchema>;

export const FolderRemovedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "FolderRemovedEventPayloadSchema",
  () =>
    z
      .strictObject({
        folder: FolderSchema,
        parent_id: z.string().nullable(),
        moved_folders: z.array(z.string()).readonly(),
        moved_documents: z.array(z.string()).readonly(),
      })
      .readonly()
);

export type FolderRemovedEventPayload = z.output<typeof FolderRemovedEventPayloadSchema>;

export const ArtifactPlacedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ArtifactPlacedEventPayloadSchema",
  () =>
    z
      .strictObject({
        artifact_id: z.string(),
        slug: z.string(),
        folder_id: z.string().nullable(),
        previous_folder_id: z.string().nullable(),
      })
      .readonly()
);

export type ArtifactPlacedEventPayload = z.output<typeof ArtifactPlacedEventPayloadSchema>;

export const ArtifactRestoredEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ArtifactRestoredEventPayloadSchema",
  () => z.strictObject({ artifact: ArtifactSchema }).readonly()
);

export type ArtifactRestoredEventPayload = z.output<typeof ArtifactRestoredEventPayloadSchema>;

export const ReferencesPublishedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ReferencesPublishedEventPayloadSchema",
  () =>
    z
      .strictObject({
        artifact_id: z.string(),
        version: z.number().int(),
        version_event_id: z.number().int().nullable(),
      })
      .readonly()
);

export type ReferencesPublishedEventPayload = z.output<
  typeof ReferencesPublishedEventPayloadSchema
>;

export const artifactVersionEventPayloadFields = /* @__PURE__ */ lazySchema(
  "artifactVersionEventPayloadFields",
  () => ({
    artifact_id: z.string(),
    name: z.string(),
    version: VersionSchema,
    diff: z.string().optional(),
  })
);

export const WrittenArtifactVersionEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenArtifactVersionEventPayloadSchema",
  () =>
    z.strictObject({ ...artifactVersionEventPayloadFields, ...referenceChangesFields }).readonly()
);

export type ArtifactVersionEventPayload = z.output<typeof WrittenArtifactVersionEventPayloadSchema>;

export const ArtifactVersionEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ArtifactVersionEventPayloadSchema",
  () =>
    z.object({
      artifact_id: artifactVersionEventPayloadFields.artifact_id.optional(),
      name: artifactVersionEventPayloadFields.name.optional(),
      version: z
        .object({
          number: versionFields.number.optional(),
          summary: versionFields.summary.optional(),
        })
        .optional(),
      diff: artifactVersionEventPayloadFields.diff,
    })
);

export const artifactHumanEditedEventPayloadFields = /* @__PURE__ */ lazySchema(
  "artifactHumanEditedEventPayloadFields",
  () => ({
    artifact_id: z.string(),
    name: z.string(),
    from_version: z.number().int(),
    to_version: z.number().int(),
    editors: z.array(z.string()).readonly(),
    diff: z.string(),
    diff_truncated: z.boolean(),
  })
);

export const WrittenArtifactHumanEditedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenArtifactHumanEditedEventPayloadSchema",
  () => z.strictObject(artifactHumanEditedEventPayloadFields).readonly()
);

export type ArtifactHumanEditedEventPayload = z.output<
  typeof WrittenArtifactHumanEditedEventPayloadSchema
>;

export const ArtifactHumanEditedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ArtifactHumanEditedEventPayloadSchema",
  () =>
    z.object({
      artifact_id: artifactHumanEditedEventPayloadFields.artifact_id.optional(),
      name: artifactHumanEditedEventPayloadFields.name.optional(),
      from_version: artifactHumanEditedEventPayloadFields.from_version.optional(),
      to_version: artifactHumanEditedEventPayloadFields.to_version.optional(),
      editors: artifactHumanEditedEventPayloadFields.editors.optional(),
      diff: artifactHumanEditedEventPayloadFields.diff.optional(),
      diff_truncated: artifactHumanEditedEventPayloadFields.diff_truncated.optional(),
    })
);

export const artifactReviewEventPayloadFields = /* @__PURE__ */ lazySchema(
  "artifactReviewEventPayloadFields",
  () => ({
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
  })
);

export const WrittenArtifactReviewEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenArtifactReviewEventPayloadSchema",
  () => z.strictObject(artifactReviewEventPayloadFields).readonly()
);

export type ArtifactReviewEventPayload = z.output<typeof WrittenArtifactReviewEventPayloadSchema>;

export const ArtifactReviewEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ArtifactReviewEventPayloadSchema",
  () =>
    z.object({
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
    })
);

export const BlockRepairedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "BlockRepairedEventPayloadSchema",
  () =>
    z
      .strictObject({ block_id: z.string(), version: z.number().int(), disturbed_by: ActorSchema })
      .readonly()
);

export type BlockRepairedEventPayload = z.output<typeof BlockRepairedEventPayloadSchema>;

export const BlockInvalidEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "BlockInvalidEventPayloadSchema",
  () =>
    z
      .strictObject({
        block_id: z.string(),
        version: z.number().int(),
        reason: z.string(),
        disturbed_by: ActorSchema,
        block_type: z.literal("check").optional(),
      })
      .readonly()
);

export type BlockInvalidEventPayload = z.output<typeof BlockInvalidEventPayloadSchema>;

export const DecisionKeptEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "DecisionKeptEventPayloadSchema",
  () =>
    z
      .strictObject({
        artifact_id: z.string(),
        block_id: z.string(),
        changed_version: z.number().int(),
      })
      .readonly()
);

export type DecisionKeptEventPayload = z.output<typeof DecisionKeptEventPayloadSchema>;

export const DocumentRetiredEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "DocumentRetiredEventPayloadSchema",
  () =>
    z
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
      .readonly()
);

export type DocumentRetiredEventPayload = z.output<typeof DocumentRetiredEventPayloadSchema>;
