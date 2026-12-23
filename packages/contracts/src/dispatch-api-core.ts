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

/** Methods a setting writes through. Read-only settings have none. */
export function dispatchSettingWriteMethods(
  setting: DispatchSetting
): readonly ("PUT" | "DELETE")[] {
  if (setting.shape === "readonly") return [];
  if (setting.shape === "source" || setting.unset === "delete") return ["PUT", "DELETE"];
  return ["PUT"];
}

/** Settings exposed by `dispatch config`; paths are relative to `/api/v1`. */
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

/**
 * Who writes, what a write points at, and the records a project is made of: the shapes every
 * other area of the Dispatch API is built from.
 */

/** A write's audience is not a member of the row returned by a read. */
export type WithWriteRecipients<Row> = Row & { readonly write_recipients?: WriteRecipients };

/** Negotiated for a write whose older answer is an array or has no body. */
export type WriteValue<Row> = {
  readonly value: Row;
  readonly write_recipients?: WriteRecipients;
};

/**
 * A stored text read as the ProseMirror document a reader is shown (`pmdoc.ReadForDisplay`),
 * carried beside the markdown itself so a page renders what the server read rather than parsing
 * the markdown again. A response carries one only for a request that sent `Dispatch-Trees: 1`,
 * and every `<field>_tree` is absent otherwise; a `/ws/live` event frame carries its trees
 * always, since a browser can set no header on a socket.
 */
export type DisplayTree = {
  readonly type: string;
  readonly [key: string]: unknown;
};

/** `DisplayTree` for a schema that must hold one: a ProseMirror node, read as whatever its own
 *  node type names, so nothing the server's schema grows has to be re-declared here. */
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

/** The most characters, counted as Unicode code points, the reason of a request to the secrets
 *  broker may carry (a machine login's, a Dispatch sign-in's, a secret request's): the broker
 *  refuses a longer one (`record.MaxReasonRunes`), and a client refuses it before it asks.
 *  `scripts/gen-go.ts` emits it as `contracts.BrokerRequestReasonMax`. */
export const BROKER_REQUEST_REASON_MAX = 400;

export type DispatchTokenScope = (typeof DISPATCH_TOKEN_SCOPES)[number];

/** The session or personal token that acted: for a person, their agent's credential; for a
 *  session, its own broker token or the daemon the broker proved acted for it. It is absent
 *  when a person acted directly at a browser.
 *
 *  `agent` and `run` name Dispatch's own agent when it made the act: `agent` is `"command-bar"`
 *  (Go's `model.ActAgentCommandBar`) and `run` the command-bar run whose call it was, beside the
 *  scopes of the credential the run acts with and, for a personal token, that token. The server
 *  alone sets them; `actorActText` reads them as the person through the command bar.
 *
 *  `scopes` is the set of `DISPATCH_SCOPES` that credential held at
 *  the act (a Legion daemon's `legion-status` and `read` are never recorded), recorded with it and
 *  never read back from the token. A person who narrows a token afterwards narrows what it may do
 *  next, and does not undo what it did while it held `approve` or `p0`. `p0` lets a credential
 *  make work P0, as `DISPATCH_SCOPES` says, and no mint gives it by default.
 *
 *  `session_proven` is `true` only when the credential itself proved `session`, as its own
 *  session or its delegated actor; a personal token's body-supplied session carries no mark. */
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

/** `proven` is `true` only when the write's credential itself proved the actor's `id`: a
 *  browser's person, a person a credential acts for, or a broker-issued token's session. The
 *  server sets it and never reads it from a body; an actor whose `id` the request only named (the
 *  shared agent token, a personal token or a service token naming a session) and every row
 *  written before the mark carry none, so a reader that trusts only proven writers trusts no
 *  claimed one. */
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
      /** The subject of the verified service token that authenticated the write
       *  (`system:serviceaccount:<namespace>:<name>`); absent under any other bearer. */
      service: z.string().optional(),
      /** The project key the write's credential's token names. The server reads it from an
       *  access token the secrets broker issued for that project and never from a body, as it
       *  reads `service` from a service token; it is absent under every credential that names
       *  none, a browser cookie, a personal token and a broker token scoped to its person
       *  included. Ordinary named tokens may also write other public projects; delegated tokens
       *  write only their named project, except for an authorized projectless delivery reply. */
      project: z.string().optional(),
      proven: z.literal(true).optional(),
    })
    .readonly(),
  z.strictObject({ kind: z.literal("system"), id: z.string() }).readonly(),
]);

/**
 * The actor and the act exactly as Dispatch writes them: what `ActorSchema` and `ActorActSchema`
 * parse, which is what every `DispatchEvent` payload of this package carries.
 *
 * They are deliberately not the contract's `Actor` and `ActorAct`, which are the OpenAPI
 * document's reading and keep the plain names: that reading's `kind` is a `string` and its
 * optional fields do not carry `undefined`, so neither type is assignable to the other
 * (`dispatch-api-spellings.test.ts`). A renderer handed an actor from a payload names these, as
 * one handed an actor from a served row names `Actor`.
 */
export type WrittenActorAct = z.output<typeof ActorActSchema>;

export type WrittenActor = z.output<typeof ActorSchema>;

// The API's Actor/ActorAct shapes use booleans and open scope strings, and write-response readers
// also use these inbound schemas. Retaining provenance must not reject an API-valid answer.
const inboundActSchema = z.object({
  session: z.string().optional(),
  session_proven: z.boolean().optional(),
  token_id: z.string().optional(),
  token_name: z.string().optional(),
  scopes: z.array(z.string()).optional(),
});

/**
 * An actor as a bus frame carries it, in the three readings the inbound parsers need.
 *
 * `kind` is an open string in each: JetStream retains a frame for 72 hours, so a reader may still
 * see an actor kind the server no longer writes, and a renderer that refuses the frame over it
 * drops an event it could have shown. Each reading keeps the proven subject and acting session.
 * `InboundActorSchema` strips other fields; `InboundWriterSchema` keeps fields it does not
 * declare, as the payloads holding it do; `InboundBySchema` also permits an omitted id.
 */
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

/** What a reader takes a reason Dispatch sends as when it does not know it: one a later Dispatch
 *  adds. */
export const UNKNOWN_REASON = "unknown";

/** `known` as it is, or `UNKNOWN_REASON` for any other text: a reason a later Dispatch adds leaves
 *  the answer or the event that carries it readable, and the reader draws nothing of that reason.
 *  A value that is no text is still refused. */
export function readReason<Known extends string>(known: z.ZodType<Known>) {
  return z.union([known, z.string().transform((): typeof UNKNOWN_REASON => UNKNOWN_REASON)]);
}

/** What a credential request's kind is, as the secrets broker names it: a secret an agent asked
 *  its person for, or a machine login a launcher asked to enrol. */
export type CredentialRequestKind = "agent_secret" | "launcher_credential";

export const anchorFields = {
  artifact_id: z.string(),
  /** Stable owner block for new anchors; null for legacy rows awaiting backfill. */
  block_id: z.string().nullable(),
  mark_id: z.string(),
  version: z.number().int(),
  quote: z.string(),
  orphaned: z.boolean(),
};

export const AnchorSchema = z.strictObject(anchorFields).readonly();

/** The exported type is this schema's reading rather than the generated alias, because the two
 *  are the same type and one name cannot come from both (`scripts/gen-api.ts`). */
export type Anchor = z.output<typeof AnchorSchema>;

/** One node on a block's path from the document's top-level block down to the block: its type,
 *  its block id ("" for a node the live document has not stamped yet) and its index among its
 *  parent's children. */
export const BlockPathEntrySchema = z
  .strictObject({ type: z.string(), id: z.string(), index: z.number().int() })
  .readonly();

export type BlockPathEntry = z.output<typeof BlockPathEntrySchema>;

/** Where a block stands in the table holding it. `row` is the row's index (0 is the header row)
 *  and `column` the cell's index in its row — the indexes `delete_row` and `delete_column` take.
 *  `row` is null for the table block itself; `column` and `header` are null for the table and for
 *  a row block. `header` is the text of the header cell drawn above the cell's column once colspans
 *  and rowspans take their places, "" where no header cell covers it. `cells` is each cell of the
 *  row as its opening words, by child index; null for the table block. */
export const TablePositionSchema = z
  .strictObject({
    id: z.string(),
    row: z.number().int().nullable(),
    column: z.number().int().nullable(),
    header: z.string().nullable(),
    cells: z.array(z.string()).readonly().nullable(),
  })
  .readonly();

/** Where a block stands in its document: `GET /api/v1/artifacts/{id}/blocks/{block_id}`'s answer,
 *  and a comment's or ask's `anchor_block`. `table` is present for a table block and for every
 *  block inside one. */
export const BlockPathSchema = z
  .strictObject({
    id: z.string(),
    type: z.string(),
    path: z.array(BlockPathEntrySchema).readonly(),
    table: TablePositionSchema.optional(),
  })
  .readonly();

/** Where meaning search stands on one block: every window of blocks covering it is embedded at
 *  the text it holds now, one of them is still waiting for its vector, or no window covers the
 *  block at all - a block the indexer leaves out of every window, and every block of an item
 *  whose windows are not written yet. It is read the same way on a document's block
 *  (`ArtifactBlock`) and on a comment's or a message's (`ItemBlock`), which is why it sits here
 *  rather than in either area. */
export type BlockEmbedding = "embedded" | "pending" | "none";

/** Where a comment's or an ask's anchor's block stands in the live document. Set on the
 *  single-record reads alone (`GET /api/v1/comments/{id}`, `GET /api/v1/asks/{id}`); lists and
 *  events never carry it. */
export const anchorPositionFields = {
  /** Absent when the anchor names no block, the block has left the document, the document could
   *  not be read (`anchor_block_error` then says why), or the server predates it. */
  anchor_block: BlockPathSchema.optional(),
  /** Why `anchor_block` is absent although the anchor names a block: the read could not read its
   *  document, named by the code the API answers that error with elsewhere. The read itself still
   *  answers. */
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

/** A design-gate step a Legion deployment gates, as Dispatch stores it: `criteria` names the root
 *  issue's Verification document, `spec` its primary document. `decisions`, the step that named
 *  its decisions document, is still read from a Dispatch of the release before; this build
 *  writes it nowhere. */
export type GatedStep = (typeof GATED_STEPS)[number];

/** The project row: what the project reads answer and `project.updated` carries.
 *  `project.created` carries it with the project's visibility (ProjectCreatedEventPayloadSchema). */
export const ProjectSchema = z
  .strictObject({
    key: z.string(),
    name: z.string(),
    open_asks: z.number().int().optional(),
    /** The design-gate steps the Legion deployment that serves this project gates, in the order
     *  it gates them, as its daemon last published them. The empty list is a deployment that
     *  gates nothing and one that has not published yet alike: neither holds a step waiting for
     *  a person. A Dispatch of the release before may still answer `decisions`. */
    // kept for one release: contract-read-side
    gated_steps: z.array(z.enum(GATED_STEPS)).optional(),
    /** The project's default repository, `owner/name`: an issue that names no repository, and
     *  whose parent chain names none, resolves to it.
     *  `PUT /api/v1/projects/{key}/default-repository` sets and clears it. Absent when the
     *  project has none, and from a Dispatch older than the field. */
    default_repo: z.string().optional(),
    /** Whether the project needs a credential that proves the session: when it is on, a
     *  role-holder publication passes only on a credential that proves
     *  `legion-daemon:<project>`. Off by default. Dispatch always answers it. */
    proven_sessions: z.boolean(),
    /** The project's delivery-rank revision, which a change of its visibility, or of the rank
     *  setting the delivery-rank cutover stores, advances: 0 for a project whose setting and
     *  visibility never changed. Older events and servers omit it. */
    rank_revision: z.number().int().nonnegative().optional(),
    created_at: z.string(),
  })
  .readonly();

/** `project.created`'s row: the project row, and the project's visibility after the create,
 *  which Legion's event store reads to keep a private project's rows out of what every tailnet
 *  member reads. `project.updated`'s row and the project reads carry no visibility, so the
 *  project row's schema leaves it out. Older events omit it. */
export const ProjectCreatedEventPayloadSchema = z
  .strictObject({
    ...ProjectSchema.unwrap().shape,
    visibility: z.enum(["public", "private"]).optional(),
  })
  .readonly();

export type ProjectCreatedEventPayload = z.output<typeof ProjectCreatedEventPayloadSchema>;

/** The `mapping` of a stored `settings.repo_project.updated` event. No current build writes
 *  these events. Dispatch keeps events from earlier builds as history. */
export const RepoProjectSchema = z
  .strictObject({
    repo: z.string(),
    project: z.string(),
    default: z.boolean(),
    /** The full `owner/name` recorded as the repository's new name, or null if it was never
     *  renamed. The schema accepts a stored mapping without this field for compatibility. */
    renamed_to: z.string().nullable().optional(),
    created_by: ActorSchema,
    created_at: z.string(),
  })
  .readonly();

/**
 * One repository a project's architecture documents are imported from (directory
 * fixed at .dispatch/architecture/), on its branch. A project may have several
 * sources, one per repository, and its component model is every source's components
 * together. The GitHub App installation id backing the access check is a server
 * detail and never appears here. The sync fields stay null until the importer runs;
 * `components` is how many components this source currently projects.
 */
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

/** `settings.repo_project.updated`: a write of the repository mapping, which no build makes
 *  now. The events an earlier build stored stay as history, so the type stays for them.
 *  `deleted` is true for a write that removed the mapping, and false for one that set it. */
export const RepoProjectUpdatedEventPayloadSchema = z
  .strictObject({ mapping: RepoProjectSchema, deleted: z.boolean() })
  .readonly();

export type RepoProjectUpdatedEventPayload = z.output<typeof RepoProjectUpdatedEventPayloadSchema>;

/** `settings.project_default_assignee.updated`: a person moved a project's default assignee to
 *  another person. The payload is the stored row - no write clears a default, so `assignee`
 *  names somebody - plus `thread_logins`, the previous default and the new one, sorted and each
 *  named once. The move carries questions without an explicit recipient on unassigned issues
 *  between those two Inboxes. An event retained from before every
 *  project named a default can record a clear, `assignee: null`, and names no `thread_logins`. */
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

/** One repository whose approved spec a project holds, on the branch The Spec of that repository
 *  is read from, as the spec-source routes answer it. A source stays on until it is removed, so
 *  `enabled` is true on every source. */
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

/** `settings.spec_source.updated`: a write of one spec source of a project. `deleted` is true
 *  for the removal, whose `source` is the row as it stood, and false for a save. */
export const SpecSourceUpdatedEventPayloadSchema = z
  .strictObject({ source: SpecSourceSchema, deleted: z.boolean() })
  .readonly();

export type SpecSourceUpdatedEventPayload = z.output<typeof SpecSourceUpdatedEventPayloadSchema>;

/** `architecture.synced`: the importer replaced one source's part of the project's model.
 *  `repo` and `branch` name that source; events retained from before projects had several
 *  sources lack them. */
export const ArchitectureSyncedEventPayloadSchema = z
  .strictObject({
    repo: z.string().optional(),
    branch: z.string().optional(),
    commit: z.string(),
    components: z.number().int(),
  })
  .readonly();

export type ArchitectureSyncedEventPayload = z.output<typeof ArchitectureSyncedEventPayloadSchema>;

/** `architecture.sync_failed`: one source's import was rejected or failed; that source's
 *  previous components stay up and its row carries the same text in `last_error`. `repo` and
 *  `branch` name that source; events retained from before projects had several sources lack
 *  them. */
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

/** `priority.updated`: one write of one priority committed - a create, a PATCH of its title,
 *  description, owner or place in the order, or a delete, which writes the state gone. It names
 *  the priority and which of the three writes it was, and carries no row: a reader refetches its
 *  priorities reads on every write, and on a delete also the work under that priority, the work
 *  under none and every issue read or listing whose rows advance it.
 *  A priority belongs to no project, so the event names no owner (`issue_key` null, `project`
 *  empty), wakes nobody (`notify` false) and the outbox publishes it on no subject. */
export const PriorityUpdatedEventPayloadSchema = z
  .strictObject({ id: z.string(), change: z.enum(["created", "updated", "deleted"]) })
  .readonly();

export type PriorityUpdatedEventPayload = z.output<typeof PriorityUpdatedEventPayloadSchema>;

/** `project.access_changed`: one write of a project's owner, visibility, access list or Slack
 *  channels committed. It names the project, which change it was, the project's visibility after
 *  the write and its delivery-rank revision, and nothing else: no email, group name or channel id,
 *  since every reader of the project's events reads it. It is owned by the project and wakes
 *  nobody. */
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
    /** The project's visibility after the write; absent from an older Dispatch. */
    visibility: z.enum(["public", "private"]).optional(),
    /** The project's delivery-rank revision after the change; absent from an older Dispatch. */
    rank_revision: z.number().int().nonnegative().optional(),
  })
  .readonly();

export type ProjectAccessChangedEventPayload = z.output<
  typeof ProjectAccessChangedEventPayloadSchema
>;

/** `access_group.changed`: one access group was made, had its owner or members written, or was
 *  deleted. It names the group and which of the three writes it was, and carries no owner and no
 *  member: a reader that needs them reads the group. A group belongs to no project, so the event
 *  names no owner (`issue_key` null, `project` empty), wakes nobody (`notify` false) and the
 *  outbox publishes it on no subject. Strict: the Go writer (`AccessGroupEventPayload` in
 *  `packages/envoy/internal/dispatch/model`) emits exactly these two fields. */
export const AccessGroupChangedEventPayloadSchema = z
  .strictObject({ name: z.string(), change: z.enum(["created", "updated", "deleted"]) })
  .readonly();

export type AccessGroupChangedEventPayload = z.output<typeof AccessGroupChangedEventPayloadSchema>;
