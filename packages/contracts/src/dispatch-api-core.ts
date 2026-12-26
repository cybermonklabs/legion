import { z } from "zod";
import type { WriteRecipients } from "./dispatch-api.generated";
import { DISPATCH_SCOPES, type DISPATCH_TOKEN_SCOPES } from "./dispatch-api-constants";
import type { ASK_URGENCIES } from "./dispatch-tools";
import { GATED_STEPS } from "./legion-roles";

type SettingBase = {
  readonly scope: "project" | "deployment";
  readonly read: string;
  readonly projectField?: string;
};
type WritableSetting = SettingBase & {
  readonly write: string;
  readonly sessionQuery?: "always" | "delete";
  readonly noContentOnDelete?: boolean;
};
export type DispatchSetting =
  | (SettingBase & { readonly shape: "readonly"; readonly readOnlyReason: string })
  | (WritableSetting & { readonly shape: "source"; readonly field: string })
  | (WritableSetting & { readonly shape: "boolean"; readonly unset: "delete" })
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
): readonly ("PUT" | "DELETE")[] {
  if (setting.shape === "readonly") return [];
  if (setting.shape === "source" || setting.unset === "delete") return ["PUT", "DELETE"];
  return ["PUT"];
}

export const DISPATCH_SETTINGS = {
  "legion-daemon": {
    scope: "project",
    read: "/projects/{key}/legion/daemon",
    write: "/projects/{key}/legion/daemon",
    shape: "string",
    field: "state_url",
    unset: "delete",
    noContentOnDelete: true,
  },
  "default-repository": {
    scope: "project",
    read: "/projects",
    write: "/projects/{key}/default-repository",
    shape: "string",
    field: "repo",
    projectField: "default_repo",
    unset: "null",
  },
  "default-assignee": {
    scope: "project",
    read: "/settings/project-default-assignees",
    write: "/projects/{key}/default-assignee",
    shape: "string",
    field: "assignee",
    projectField: "assignee",
    unset: "unsupported",
    sessionQuery: "always",
  },
  "gated-steps": {
    scope: "project",
    read: "/projects",
    shape: "readonly",
    readOnlyReason:
      "gated-steps is read-only: the daemon publishes its configured steps at every boot.",
    projectField: "gated_steps",
  },
  "proven-sessions": {
    scope: "project",
    read: "/projects",
    write: "/projects/{key}/proven-sessions",
    shape: "boolean",
    projectField: "proven_sessions",
    unset: "delete",
    sessionQuery: "delete",
  },
  "architecture-sources": {
    scope: "project",
    read: "/projects/{key}/architecture-sources",
    write: "/projects/{key}/architecture-sources/{owner}/{repo}",
    shape: "source",
    field: "branch",
    noContentOnDelete: true,
  },
  "spec-sources": {
    scope: "project",
    read: "/projects/{key}/spec-sources",
    write: "/projects/{key}/spec-sources/{owner}/{repo}",
    shape: "source",
    field: "branch",
    sessionQuery: "delete",
    noContentOnDelete: true,
  },
  "new-issue": {
    scope: "deployment",
    read: "/settings/new-issue",
    write: "/settings/new-issue",
    shape: "object",
    fields: ["label", "session"],
    readOnlyFields: [],
    requiredStringFields: ["label", "session"],
    unset: "delete",
    noContentOnDelete: true,
  },
  delivery: {
    scope: "deployment",
    read: "/settings/delivery",
    write: "/settings/delivery",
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

export const DisplayTreeSchema: z.ZodType<DisplayTree> = z.looseObject({ type: z.string() });

export type AskUrgency = (typeof ASK_URGENCIES)[number];

export const ActorOriginSchema = z
  .strictObject({
    host: z.string().optional(),
    machine: z.string().optional(),
    cwd: z.string().optional(),
    tmux: z.string().optional(),
    pane: z.string().optional(),
    session_title: z.string().optional(),
  })
  .readonly();

export type ActorOrigin = z.output<typeof ActorOriginSchema>;

export type DispatchScope = (typeof DISPATCH_SCOPES)[number];

export const BROKER_REQUEST_REASON_MAX = 400;

export type DispatchTokenScope = (typeof DISPATCH_TOKEN_SCOPES)[number];

export const ActorActSchema = z
  .strictObject({
    session: z.string().optional(),
    session_proven: z.literal(true).optional(),
    token_id: z.string().optional(),
    token_name: z.string().optional(),
    scopes: z.array(z.enum(DISPATCH_SCOPES)).optional(),
    agent: z.string().optional(),
    run: z.string().optional(),
  })
  .readonly();

export const ActorSchema = z.union([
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
]);

export type WrittenActorAct = z.output<typeof ActorActSchema>;

export type WrittenActor = z.output<typeof ActorSchema>;

const inboundActSchema = z.object({
  session: z.string().optional(),
  session_proven: z.boolean().optional(),
  token_id: z.string().optional(),
  token_name: z.string().optional(),
  scopes: z.array(z.string()).optional(),
});

export const InboundActorSchema = z.object({
  kind: z.string(),
  id: z.string(),
  proven: z.boolean().optional(),
  act: inboundActSchema.optional(),
});

export const InboundWriterSchema = InboundActorSchema.extend({
  act: inboundActSchema.passthrough().optional(),
}).passthrough();

export const InboundBySchema = InboundWriterSchema.extend({ id: z.string().optional() });

export type CredentialRequestKind = "agent_secret" | "launcher_credential";

export const anchorFields = {
  artifact_id: z.string(),
  block_id: z.string().nullable(),
  mark_id: z.string(),
  version: z.number().int(),
  quote: z.string(),
  orphaned: z.boolean(),
};

export const AnchorSchema = z.strictObject(anchorFields).readonly();

export type Anchor = z.output<typeof AnchorSchema>;

export const BlockPathEntrySchema = z
  .strictObject({ type: z.string(), id: z.string(), index: z.number().int() })
  .readonly();

export type BlockPathEntry = z.output<typeof BlockPathEntrySchema>;

export const TablePositionSchema = z
  .strictObject({
    id: z.string(),
    row: z.number().int().nullable(),
    column: z.number().int().nullable(),
    header: z.string().nullable(),
    cells: z.array(z.string()).readonly().nullable(),
  })
  .readonly();

export const BlockPathSchema = z
  .strictObject({
    id: z.string(),
    type: z.string(),
    path: z.array(BlockPathEntrySchema).readonly(),
    table: TablePositionSchema.optional(),
  })
  .readonly();

export type BlockEmbedding = "embedded" | "pending" | "none";

export const anchorPositionFields = {
  anchor_block: BlockPathSchema.optional(),
  anchor_block_error: z
    .enum(["DOC_SERVICE_UNAVAILABLE", "DOC_SCHEMA", "DOCUMENT_UNLOADABLE", "INTERNAL"])
    .optional(),
};

export const AnchorPositionSchema = z.strictObject(anchorPositionFields).readonly();

export type AnchorPosition = z.output<typeof AnchorPositionSchema>;

export const ExternalLinkSchema = z
  .strictObject({ url: z.string(), kind: z.string().optional() })
  .readonly();

export type ExternalLink = z.output<typeof ExternalLinkSchema>;

export type GatedStep = (typeof GATED_STEPS)[number];

export const ProjectSchema = z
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
  .readonly();

export const ProjectCreatedEventPayloadSchema = z
  .strictObject({
    ...ProjectSchema.unwrap().shape,
    visibility: z.enum(["public", "private"]).optional(),
  })
  .readonly();

export type ProjectCreatedEventPayload = z.output<typeof ProjectCreatedEventPayloadSchema>;

export const ProjectRankOrderSchema = z
  .strictObject({ revision: z.number().int().nonnegative(), keys: z.array(z.string()) })
  .readonly();

export type ProjectRankOrder = z.output<typeof ProjectRankOrderSchema>;

export const ProjectRankOrderChangeSchema = z
  .strictObject({
    changed: z.array(z.literal("rank_order")).optional(),
    rank_order: ProjectRankOrderSchema.optional(),
  })
  .readonly();

export type ProjectRankOrderChange = z.output<typeof ProjectRankOrderChangeSchema>;

export const RepoProjectSchema = z
  .strictObject({
    repo: z.string(),
    project: z.string(),
    default: z.boolean(),
    renamed_to: z.string().nullable().optional(),
    created_by: ActorSchema,
    created_at: z.string(),
  })
  .readonly();

export const ArchitectureSourceSchema = z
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
  .readonly();

export const RepoProjectUpdatedEventPayloadSchema = z
  .strictObject({ mapping: RepoProjectSchema, deleted: z.boolean() })
  .readonly();

export type RepoProjectUpdatedEventPayload = z.output<typeof RepoProjectUpdatedEventPayloadSchema>;

export const ProjectDefaultAssigneeUpdatedEventPayloadSchema = z
  .strictObject({
    project: z.string(),
    assignee: z.string().nullable(),
    thread_logins: z.array(z.string()).optional(),
  })
  .readonly();

export type ProjectDefaultAssigneeUpdatedEventPayload = z.output<
  typeof ProjectDefaultAssigneeUpdatedEventPayloadSchema
>;

export const ArchitectureSourceUpdatedEventPayloadSchema = z
  .strictObject({ source: ArchitectureSourceSchema, deleted: z.boolean() })
  .readonly();

export type ArchitectureSourceUpdatedEventPayload = z.output<
  typeof ArchitectureSourceUpdatedEventPayloadSchema
>;

export const SpecSourceSchema = z
  .strictObject({
    project: z.string(),
    repo: z.string(),
    branch: z.string(),
    enabled: z.boolean(),
    created_by: ActorSchema,
    created_at: z.string(),
    updated_at: z.string(),
  })
  .readonly();

export const SpecSourceUpdatedEventPayloadSchema = z
  .strictObject({ source: SpecSourceSchema, deleted: z.boolean() })
  .readonly();

export type SpecSourceUpdatedEventPayload = z.output<typeof SpecSourceUpdatedEventPayloadSchema>;

export const ArchitectureSyncedEventPayloadSchema = z
  .strictObject({
    repo: z.string().optional(),
    branch: z.string().optional(),
    commit: z.string(),
    components: z.number().int(),
  })
  .readonly();

export type ArchitectureSyncedEventPayload = z.output<typeof ArchitectureSyncedEventPayloadSchema>;

export const ArchitectureSyncFailedEventPayloadSchema = z
  .strictObject({
    repo: z.string().optional(),
    branch: z.string().optional(),
    error: z.string(),
  })
  .readonly();

export type ArchitectureSyncFailedEventPayload = z.output<
  typeof ArchitectureSyncFailedEventPayloadSchema
>;

export const PriorityUpdatedEventPayloadSchema = z
  .strictObject({ id: z.string(), change: z.enum(["created", "updated", "deleted"]) })
  .readonly();

export type PriorityUpdatedEventPayload = z.output<typeof PriorityUpdatedEventPayloadSchema>;

export const ProjectAccessChangedEventPayloadSchema = z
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
  .readonly();

export type ProjectAccessChangedEventPayload = z.output<
  typeof ProjectAccessChangedEventPayloadSchema
>;

export const AccessGroupChangedEventPayloadSchema = z
  .strictObject({ name: z.string(), change: z.enum(["created", "updated", "deleted"]) })
  .readonly();

export type AccessGroupChangedEventPayload = z.output<typeof AccessGroupChangedEventPayloadSchema>;
