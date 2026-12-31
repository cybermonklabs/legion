import { z } from "zod";
import type { WriteRecipients } from "./dispatch-api.generated";
import { DISPATCH_SCOPES, type DISPATCH_TOKEN_SCOPES } from "./dispatch-api-constants";
import type { ASK_URGENCIES } from "./dispatch-tools";
import { lazySchema } from "./lazy-schema";
import { GATED_STEPS } from "./legion-roles";

type SettingBase = {
  readonly scope: "project" | "deployment";
  readonly read: string;
} & (
  | { readonly paged: true; readonly projectField?: string }
  | { readonly paged?: never; readonly projectField?: never }
);
type WritableSetting = SettingBase & {
  readonly write: string;
  readonly sessionQuery?: "always" | "unset";
  readonly noContentOnDelete?: boolean;
};
export type DispatchSetting =
  | (SettingBase & { readonly shape: "readonly"; readonly readOnlyReason: string })
  | (WritableSetting & { readonly shape: "source"; readonly field: string })
  | (WritableSetting & {
      readonly shape: "boolean";
      readonly projectField: string;
      readonly unset: "false";
    })
  | (WritableSetting & {
      readonly shape: "string";
      readonly field: string;
      readonly unset: "delete" | "null" | "unsupported";
    })
  | (WritableSetting & {
      readonly shape: "object";
      readonly fields: readonly string[];
      readonly readOnlyFields: readonly string[];
      readonly requiredStringFields?: readonly string[];
      readonly unset: "delete" | "unsupported";
    });

export function dispatchSettingWriteMethods(
  setting: DispatchSetting
): readonly ("PUT" | "PATCH" | "DELETE")[] {
  if (setting.shape === "readonly") return [];
  if (setting.projectField !== undefined) return ["PATCH"];
  if (setting.shape === "source" || setting.unset === "delete") return ["PUT", "DELETE"];
  return ["PUT"];
}

export const DISPATCH_SETTINGS = {
  "legion-daemon": {
    scope: "project",
    read: "/api/v2/projects/{key}/legion/daemon",
    write: "/api/v2/projects/{key}/legion/daemon",
    shape: "string",
    field: "state_url",
    unset: "delete",
    noContentOnDelete: true,
  },
  "default-repository": {
    scope: "project",
    read: "/api/v2/projects",
    paged: true,
    write: "/api/v2/projects/{key}",
    shape: "string",
    field: "default_repository",
    projectField: "default_repository",
    unset: "null",
  },
  "default-assignee": {
    scope: "project",
    read: "/api/v2/projects?include=default_assignee",
    paged: true,
    write: "/api/v2/projects/{key}",
    shape: "string",
    field: "default_assignee",
    projectField: "default_assignee",
    unset: "unsupported",
    sessionQuery: "always",
  },
  "gated-steps": {
    scope: "project",
    read: "/api/v2/projects",
    paged: true,
    shape: "readonly",
    readOnlyReason:
      "gated-steps is read-only: the daemon publishes its configured steps at every boot.",
    projectField: "gated_steps",
  },
  "proven-sessions": {
    scope: "project",
    read: "/api/v2/projects",
    paged: true,
    write: "/api/v2/projects/{key}",
    shape: "boolean",
    projectField: "proven_sessions",
    unset: "false",
    sessionQuery: "unset",
  },
  "architecture-sources": {
    scope: "project",
    read: "/api/v2/projects/{key}/architecture-sources",
    paged: true,
    write: "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
    shape: "source",
    field: "branch",
    noContentOnDelete: true,
  },
  "spec-sources": {
    scope: "project",
    read: "/api/v1/projects/{key}/spec-sources",
    write: "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
    shape: "source",
    field: "branch",
    sessionQuery: "unset",
    noContentOnDelete: true,
  },
  "new-issue": {
    scope: "deployment",
    read: "/api/v2/settings/new-issue",
    write: "/api/v2/settings/new-issue",
    shape: "object",
    fields: ["label", "session"],
    readOnlyFields: [],
    requiredStringFields: ["label", "session"],
    unset: "delete",
    noContentOnDelete: true,
  },
  delivery: {
    scope: "deployment",
    read: "/api/v2/settings/delivery",
    write: "/api/v2/settings/delivery",
    shape: "object",
    fields: [
      "deploy_repo",
      "deploy_workflow_path",
      "production_job_names",
      "production_apply_step_name",
      "pr_checks_workflow_path",
      "population_authors",
      "excluded_repos",
      "staging_e2e_job_name",
      "staging_apply_job_name",
      "pr_checks_rollup_job_name",
    ],
    readOnlyFields: [
      "last_event_at",
      "last_reconcile_at",
      "last_error",
      "updated_by",
      "updated_at",
    ],
    unset: "unsupported",
  },
} as const satisfies Readonly<Record<string, DispatchSetting>>;

export type WithWriteRecipients<Row> = Row & { readonly write_recipients?: WriteRecipients };

export type WriteValue<Row> = {
  readonly value: Row;
  readonly write_recipients?: WriteRecipients;
};

export type DisplayTree = {
  readonly type: string;
  readonly [key: string]: unknown;
};

export const DisplayTreeSchema: z.ZodType<DisplayTree> = /* @__PURE__ */ lazySchema(
  "DisplayTreeSchema",
  () => z.looseObject({ type: z.string() })
);

export type AskUrgency = (typeof ASK_URGENCIES)[number];

export const ActorOriginSchema = /* @__PURE__ */ lazySchema("ActorOriginSchema", () =>
  z
    .strictObject({
      host: z.string().optional(),
      machine: z.string().optional(),
      cwd: z.string().optional(),
      tmux: z.string().optional(),
      pane: z.string().optional(),
      session_title: z.string().optional(),
    })
    .readonly()
);

export type ActorOrigin = z.output<typeof ActorOriginSchema>;

export type DispatchScope = (typeof DISPATCH_SCOPES)[number];

export const BROKER_REQUEST_REASON_MAX = 400;

export type DispatchTokenScope = (typeof DISPATCH_TOKEN_SCOPES)[number];

export const ActorActSchema = /* @__PURE__ */ lazySchema("ActorActSchema", () =>
  z
    .strictObject({
      session: z.string().optional(),
      session_proven: z.literal(true).optional(),
      token_id: z.string().optional(),
      token_name: z.string().optional(),
      scopes: z.array(z.enum(DISPATCH_SCOPES)).optional(),
      agent: z.string().optional(),
      run: z.string().optional(),
    })
    .readonly()
);

export const ActorSchema = /* @__PURE__ */ lazySchema("ActorSchema", () =>
  z.union([
    z
      .strictObject({
        kind: z.literal("user"),
        id: z.string(),
        act: ActorActSchema.optional(),
        proven: z.literal(true).optional(),
      })
      .readonly(),
    z
      .strictObject({
        kind: z.literal("session"),
        id: z.string(),
        act: ActorActSchema.optional(),
        origin: ActorOriginSchema.optional(),
        owner: z.string().optional(),
        service: z.string().optional(),
        project: z.string().optional(),
        proven: z.literal(true).optional(),
      })
      .readonly(),
    z.strictObject({ kind: z.literal("system"), id: z.string() }).readonly(),
  ])
);

export type WrittenActorAct = z.output<typeof ActorActSchema>;

export type WrittenActor = z.output<typeof ActorSchema>;

const inboundActSchema = /* @__PURE__ */ lazySchema("inboundActSchema", () =>
  z.object({
    session: z.string().optional(),
    session_proven: z.boolean().optional(),
    token_id: z.string().optional(),
    token_name: z.string().optional(),
    scopes: z.array(z.string()).optional(),
  })
);

export const InboundActorSchema = /* @__PURE__ */ lazySchema("InboundActorSchema", () =>
  z.object({
    kind: z.string(),
    id: z.string(),
    proven: z.boolean().optional(),
    act: inboundActSchema.optional(),
  })
);

export const InboundWriterSchema = /* @__PURE__ */ lazySchema("InboundWriterSchema", () =>
  InboundActorSchema.extend({
    act: inboundActSchema.passthrough().optional(),
  }).passthrough()
);

export const InboundBySchema = /* @__PURE__ */ lazySchema("InboundBySchema", () =>
  InboundWriterSchema.extend({ id: z.string().optional() })
);

export type CredentialRequestKind = "agent_secret" | "launcher_credential";

export const anchorFields = /* @__PURE__ */ lazySchema("anchorFields", () => ({
  artifact_id: z.string(),
  block_id: z.string().nullable(),
  mark_id: z.string(),
  version: z.number().int(),
  quote: z.string(),
  orphaned: z.boolean(),
}));

export const AnchorSchema = /* @__PURE__ */ lazySchema("AnchorSchema", () =>
  z.strictObject(anchorFields).readonly()
);

export type Anchor = z.output<typeof AnchorSchema>;

export const BlockPathEntrySchema = /* @__PURE__ */ lazySchema("BlockPathEntrySchema", () =>
  z.strictObject({ type: z.string(), id: z.string(), index: z.number().int() }).readonly()
);

export type BlockPathEntry = z.output<typeof BlockPathEntrySchema>;

export const TablePositionSchema = /* @__PURE__ */ lazySchema("TablePositionSchema", () =>
  z
    .strictObject({
      id: z.string(),
      row: z.number().int().nullable(),
      column: z.number().int().nullable(),
      header: z.string().nullable(),
      cells: z.array(z.string()).readonly().nullable(),
    })
    .readonly()
);

export const BlockPathSchema = /* @__PURE__ */ lazySchema("BlockPathSchema", () =>
  z
    .strictObject({
      id: z.string(),
      type: z.string(),
      path: z.array(BlockPathEntrySchema).readonly(),
      table: TablePositionSchema.optional(),
    })
    .readonly()
);

export type BlockEmbedding = "embedded" | "pending" | "none";

export const anchorPositionFields = /* @__PURE__ */ lazySchema("anchorPositionFields", () => ({
  anchor_block: BlockPathSchema.optional(),
  anchor_block_error: z
    .enum(["DOC_SERVICE_UNAVAILABLE", "DOC_SCHEMA", "DOCUMENT_UNLOADABLE", "INTERNAL"])
    .optional(),
}));

export const AnchorPositionSchema = /* @__PURE__ */ lazySchema("AnchorPositionSchema", () =>
  z.strictObject(anchorPositionFields).readonly()
);

export type AnchorPosition = z.output<typeof AnchorPositionSchema>;

export const ExternalLinkSchema = /* @__PURE__ */ lazySchema("ExternalLinkSchema", () =>
  z.strictObject({ url: z.string(), kind: z.string().optional() }).readonly()
);

export type ExternalLink = z.output<typeof ExternalLinkSchema>;

export type GatedStep = (typeof GATED_STEPS)[number];

export const ProjectSchema = /* @__PURE__ */ lazySchema("ProjectSchema", () =>
  z
    .strictObject({
      key: z.string(),
      name: z.string(),
      open_asks: z.number().int().optional(),
      // kept for one release: contract-read-side
      gated_steps: z.array(z.enum(GATED_STEPS)).optional(),
      default_repo: z.string().optional(),
      proven_sessions: z.boolean(),
      rank_revision: z.number().int().nonnegative().optional(),
      created_at: z.string(),
    })
    .readonly()
);

export const ProjectCreatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ProjectCreatedEventPayloadSchema",
  () =>
    z
      .strictObject({
        ...ProjectSchema.unwrap().shape,
        visibility: z.enum(["public", "private"]).optional(),
      })
      .readonly()
);

export type ProjectCreatedEventPayload = z.output<typeof ProjectCreatedEventPayloadSchema>;

export const RepoProjectSchema = /* @__PURE__ */ lazySchema("RepoProjectSchema", () =>
  z
    .strictObject({
      repo: z.string(),
      project: z.string(),
      default: z.boolean(),
      renamed_to: z.string().nullable().optional(),
      created_by: ActorSchema,
      created_at: z.string(),
    })
    .readonly()
);

export const ArchitectureSourceSchema = /* @__PURE__ */ lazySchema("ArchitectureSourceSchema", () =>
  z
    .strictObject({
      project: z.string(),
      repo: z.string(),
      branch: z.string(),
      enabled: z.boolean(),
      created_by: ActorSchema,
      created_at: z.string(),
      last_sync_at: z.string().nullable(),
      last_commit: z.string().nullable(),
      last_error: z.string().nullable(),
      components: z.number().int(),
    })
    .readonly()
);

export const RepoProjectUpdatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "RepoProjectUpdatedEventPayloadSchema",
  () => z.strictObject({ mapping: RepoProjectSchema, deleted: z.boolean() }).readonly()
);

export type RepoProjectUpdatedEventPayload = z.output<typeof RepoProjectUpdatedEventPayloadSchema>;

export const ProjectDefaultAssigneeUpdatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ProjectDefaultAssigneeUpdatedEventPayloadSchema",
  () =>
    z
      .strictObject({
        project: z.string(),
        assignee: z.string().nullable(),
        thread_logins: z.array(z.string()).optional(),
      })
      .readonly()
);

export type ProjectDefaultAssigneeUpdatedEventPayload = z.output<
  typeof ProjectDefaultAssigneeUpdatedEventPayloadSchema
>;

export const ArchitectureSourceUpdatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ArchitectureSourceUpdatedEventPayloadSchema",
  () => z.strictObject({ source: ArchitectureSourceSchema, deleted: z.boolean() }).readonly()
);

export type ArchitectureSourceUpdatedEventPayload = z.output<
  typeof ArchitectureSourceUpdatedEventPayloadSchema
>;

export const SpecSourceSchema = /* @__PURE__ */ lazySchema("SpecSourceSchema", () =>
  z
    .strictObject({
      project: z.string(),
      repo: z.string(),
      branch: z.string(),
      enabled: z.boolean(),
      created_by: ActorSchema,
      created_at: z.string(),
      updated_at: z.string(),
    })
    .readonly()
);

export const SpecSourceUpdatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "SpecSourceUpdatedEventPayloadSchema",
  () => z.strictObject({ source: SpecSourceSchema, deleted: z.boolean() }).readonly()
);

export type SpecSourceUpdatedEventPayload = z.output<typeof SpecSourceUpdatedEventPayloadSchema>;

export const ArchitectureSyncedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ArchitectureSyncedEventPayloadSchema",
  () =>
    z
      .strictObject({
        repo: z.string().optional(),
        branch: z.string().optional(),
        commit: z.string(),
        components: z.number().int(),
      })
      .readonly()
);

export type ArchitectureSyncedEventPayload = z.output<typeof ArchitectureSyncedEventPayloadSchema>;

export const ArchitectureSyncFailedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ArchitectureSyncFailedEventPayloadSchema",
  () =>
    z
      .strictObject({
        repo: z.string().optional(),
        branch: z.string().optional(),
        error: z.string(),
      })
      .readonly()
);

export type ArchitectureSyncFailedEventPayload = z.output<
  typeof ArchitectureSyncFailedEventPayloadSchema
>;

export const PriorityUpdatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "PriorityUpdatedEventPayloadSchema",
  () =>
    z.strictObject({ id: z.string(), change: z.enum(["created", "updated", "deleted"]) }).readonly()
);

export type PriorityUpdatedEventPayload = z.output<typeof PriorityUpdatedEventPayloadSchema>;

export const ProjectAccessChangedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ProjectAccessChangedEventPayloadSchema",
  () =>
    z
      .strictObject({
        project: z.string(),
        change: z.enum([
          "owner",
          "visibility",
          "person_added",
          "person_removed",
          "group_added",
          "group_removed",
          "slack_channels",
        ]),
        visibility: z.enum(["public", "private"]).optional(),
        rank_revision: z.number().int().nonnegative().optional(),
      })
      .readonly()
);

export type ProjectAccessChangedEventPayload = z.output<
  typeof ProjectAccessChangedEventPayloadSchema
>;

export const AccessGroupChangedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "AccessGroupChangedEventPayloadSchema",
  () =>
    z
      .strictObject({ name: z.string(), change: z.enum(["created", "updated", "deleted"]) })
      .readonly()
);

export type AccessGroupChangedEventPayload = z.output<typeof AccessGroupChangedEventPayloadSchema>;
