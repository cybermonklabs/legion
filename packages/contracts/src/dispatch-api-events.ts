import { z } from "zod";
import type { Actor, AskResolution, Deploy, Project } from "./dispatch-api.generated";
import type {
  AskAnsweredEventPayload,
  AskEditEventPayload,
  AskEventPayload,
  AskFollowerEventPayload,
  AskRewriteEventPayload,
} from "./dispatch-api-asks";
import type {
  CommentDeliveryEventPayload,
  CommentEventPayload,
  ThreadFollowerEventPayload,
} from "./dispatch-api-comments";
import type {
  AccessGroupChangedEventPayload,
  ArchitectureSourceUpdatedEventPayload,
  ArchitectureSyncedEventPayload,
  ArchitectureSyncFailedEventPayload,
  DisplayTree,
  PriorityUpdatedEventPayload,
  ProjectAccessChangedEventPayload,
  ProjectCreatedEventPayload,
  ProjectDefaultAssigneeUpdatedEventPayload,
  RepoProjectUpdatedEventPayload,
  SpecSourceUpdatedEventPayload,
} from "./dispatch-api-core";
import type {
  ArtifactCreatedEventPayload,
  ArtifactHumanEditedEventPayload,
  ArtifactRemovedEventPayload,
  ArtifactRenamedEventPayload,
  ArtifactRestoredEventPayload,
  ArtifactReviewEventPayload,
  ArtifactVersionEventPayload,
  BlockInvalidEventPayload,
  BlockRepairedEventPayload,
  DecisionKeptEventPayload,
  DocumentRetiredEventPayload,
  ReferencesPublishedEventPayload,
} from "./dispatch-api-documents";
import type {
  CheckResultEventPayload,
  CheckResultRetractedEventPayload,
  CheckStateChangedEventPayload,
  ChildEventPayload,
  ChildStatusEventPayload,
  DeployRecordedEventPayload,
  IssueClaimEventPayload,
  IssueDeployedEventPayload,
  IssueEventPayload,
  IssuePullRequestAttributionEventPayload,
  IssuePullRequestClosedEventPayload,
  IssueReleasedEventPayload,
  IssueRoleHoldersChangedEventPayload,
} from "./dispatch-api-issues";
import type {
  MessageAcceptedEventPayload,
  MessageDeliveryEventPayload,
  MessageEventPayload,
  MessageWithdrawnEventPayload,
} from "./dispatch-api-messages";
import type {
  RoleUndeliveredEventPayload,
  SubscriptionRemovedEventPayload,
} from "./dispatch-api-sessions";
import type {
  UserAgentStateUpdatedEventPayload,
  UserStateUpdatedEventPayload,
  UserThreadStateUpdatedEventPayload,
} from "./dispatch-api-user";
import { STEP_KINDS, STEP_RESULTS } from "./dispatch-tools-constants";

/**
 * The event log: one entry per committed write, its type naming the payload it carries, and the
 * framing a reader of the bus validates before it looks at that payload.
 */

/**
 * `handoff.recorded`: a session recorded version `version` of the issue's `phase` handoff, the
 * record `handoff_id`. It never carries the body; a reader fetches the record by id. `waits_for`
 * is what the body says the handoff waits for: the body's `waits_for` member where that is a
 * non-empty list of texts, in the body's order, and absent where the body names no wait (no such
 * member, null, an empty list or anything but a list of texts) and on each event an earlier
 * Dispatch wrote. The event store reads it to keep a stage visit open while its handoff waits.
 * Appended in the write's own transaction and published on the issue's subject as every issue
 * event is. Strict: the Go writer (`HandoffRecordedEventPayload` in
 * `packages/envoy/internal/dispatch/model`) emits exactly these fields.
 */
export const HandoffRecordedPayloadSchema = z.strictObject({
  handoff_id: z.string(),
  phase: z.string(),
  version: z.number().int().positive(),
  waits_for: z.array(z.string()).min(1).optional(),
});

export type HandoffRecordedPayload = z.output<typeof HandoffRecordedPayloadSchema>;

/** A run's result as the record carries it: one of `STEP_RESULTS`, and "" while the run runs. */
const STEP_RECORD_RESULTS = ["", ...STEP_RESULTS] as const;

/**
 * `step.recorded`: the Legion daemon, or the issue's assignee for a run of role acceptance, wrote
 * one run of one step of the issue's workflow, through
 * `PUT /api/v1|v2/issues/{key}/steps/{id}` or its `rating`, `experiment` or `commit-set` row. The
 * payload is the record as the steps read answers it (`GET /api/v2/issues/{key}/steps`), but for
 * `plan_document`, which is null, as the write's own answer has it, since a write does not read the
 * plan; `id` is its workflow node's id, with `changed`, the fields of the record that write set,
 * named as the record names them. A write that sets no field appends no event, so one event is one
 * write that moved the record, and the two writes of a run - its start and its end - are two
 * events. Appended in the write's own transaction as a row no issue owns, so it never moves the
 * issue's `last_seq` and no
 * issue event list holds it, and published on `notifications.dispatch.record.<PROJECT>.<KEY>.<type>`
 * with `issue_key` and `project` in the event and `seq` 0, by a Dispatch of a build that publishes it
 * (`server.started`'s `emits`): a process of the release before, while a release rolls or after a
 * rollback, and a later build without it, such as a revert, write a run with no event. It is quiet:
 * it wakes nobody, and a session sees it only where it subscribed to the record family.
 *
 * Not strict, where `handoff.recorded` is: a step record has gained fields (`profile`,
 * `fix_check`, `repo`, `pull_request` and `plan_document`), so a field a later Dispatch adds is
 * dropped by this schema rather than refused, and a client deployed before that field still reads
 * the event.
 *
 * `attempt` is the run's place among the issue's runs of its task, step and kind as this write
 * left them, which the read computes and no write stores: a later write of another run of that
 * step can move it with no event of this run's own. A reader that needs it current orders the
 * runs itself by `generation`, then `started_at` (a run with none first), then `id`, which every
 * event carries.
 */
export const StepRecordSchema = z.object({
  id: z.string(),
  issue: z.string(),
  task: z.string(),
  step: z.number().int().nonnegative(),
  kind: z.enum(STEP_KINDS),
  role: z.string(),
  type: z.string(),
  agent: z.string(),
  session: z.string(),
  model: z.string(),
  set_model: z.string(),
  answers: z.array(z.object({ model: z.string(), calls: z.number().int().positive() })).nullable(),
  profile: z.string().nullable(),
  generation: z.number().int().positive(),
  attempt: z.number().int().positive(),
  started_at: z.iso.datetime().nullable(),
  ended_at: z.iso.datetime().nullable(),
  result: z.enum(STEP_RECORD_RESULTS),
  returned_to: z.number().int().nonnegative().nullable(),
  report: z.string().nullable(),
  rating: z.number().int().nullable(),
  rating_reason: z.string().nullable(),
  experiment: z.string().nullable(),
  variant: z.string().nullable(),
  start_commit: z.string().nullable(),
  end_commit: z.string().nullable(),
  fix_check: z.string().nullable(),
  repo: z.string().nullable(),
  pull_request: z.number().int().positive().nullable(),
  plan_document: z
    .object({ artifact_id: z.string(), version: z.number().int().positive() })
    .nullable(),
});

export const StepRecordedPayloadSchema = StepRecordSchema.extend({
  changed: z.array(z.string()).nonempty(),
});

export type StepRecordedPayload = z.output<typeof StepRecordedPayloadSchema>;

/**
 * `plan.recorded`: the Legion daemon wrote the plan of one run of the issue, through
 * `PUT /api/v1|v2/issues/{key}/plans/{id}`. The payload is the plan as that route answers it, with
 * `changed`, the fields that write set, as `step.recorded` names them. A write that sets no field
 * appends no event: one sent again, or one of a version at or below the one the plan holds. Quiet,
 * appended in the write's own transaction as a row no issue owns and published on the record
 * family, as `step.recorded` is, and not strict, for the same reason.
 */
export const PlanRecordSchema = z.object({
  id: z.string(),
  issue: z.string(),
  generation: z.number().int().positive(),
  source: z.enum(["default", "owner"]),
  artifact_id: z.string().nullable(),
  version: z.number().int().positive().nullable(),
  tasks: z.array(
    z.object({
      id: z.string(),
      steps: z.array(z.string()),
      needs: z.array(z.string()).nullable(),
      attesters: z
        .array(z.object({ task: z.string(), place: z.number().int().positive() }))
        .nullable(),
    })
  ),
});

export const PlanRecordedPayloadSchema = PlanRecordSchema.extend({
  changed: z.array(z.string()).nonempty(),
});

export type PlanRecordedPayload = z.output<typeof PlanRecordedPayloadSchema>;

/**
 * The payload of a `server.started` envelope: the build commit every live Dispatch server process
 * serves (a fleet any of whose processes carries no stamped commit is never announced), when
 * the fleet was found serving it, by the database's clock, in UTC, and what that build says it
 * emits: `emits`, the event kinds it publishes for the Legion daemon's step and plan writes
 * (`step.recorded` and `plan.recorded` for a build that publishes them), and `emits_fields`, the
 * fields it adds to events that existed before it, each `<event type>:<field>`
 * (`result.recorded:observed`, say). A list left out, null or empty names none; a build that knows
 * a list writes it even when empty, so an earlier release's announcement is the one without it.
 * The announcement's row of `server_build_announcements` stores both in its `emits` and
 * `emits_fields` columns, and a row without them is a build that publishes neither and adds no
 * field. A payload without them usually is too, but a process of the release before that
 * publishes a newer build's row after a rollback leaves them out, and a bus message can expire, so
 * the row is the record a reader holds a build to. The field is named `started_at` because the Go
 * writer carries that name. The Legion daemon reads none of it: nothing a Dispatch build announces
 * wakes a production check. Strict: the Go writer emits exactly these fields.
 */
export const DispatchServerStartedPayloadSchema = z.strictObject({
  commit: z.string().min(1),
  started_at: z.iso.datetime(),
  emits: z.array(z.string().min(1)).nullable().optional(),
  emits_fields: z
    .array(z.string().regex(/^[^:\s]+:[^:\s]+$/))
    .nullable()
    .optional(),
});

export type DispatchServerStartedPayload = z.output<typeof DispatchServerStartedPayloadSchema>;

/** A verified GitHub event ended repository authority.
 * Numeric ids match X-Dispatch-Snippet-Repository-ID.
 * Every repository is affected when every_repository is true.
 * This ownerless event grants nothing, changes no document and wakes no agent.
 * Its payload remains readable when a later server adds optional fields. */
export const GitHubRepositoryInvalidatedPayloadSchema = z.object({
  repository_ids: z.array(z.string().regex(/^[1-9][0-9]*$/)),
  every_repository: z.boolean(),
});

export type GitHubRepositoryInvalidatedPayload = z.output<
  typeof GitHubRepositoryInvalidatedPayloadSchema
>;

interface DispatchEventBase {
  readonly id: number;
  readonly issue_key: string | null;
  readonly artifact_id?: string | null;
  readonly project?: string;
  readonly seq: number;
  readonly actor: Actor;
  /** Whether the event wakes the issue's route, claimant and authors (`events.Notify`), so an
   *  agent's own event is not a wake. A reader following an owner topic on the bus skips on the
   *  published copy's `quiet` instead (`PublishedDispatchEvent`). */
  readonly notify: boolean;
  readonly created_at: string;
  /** The display tree of every stored text the payload carries, keyed by that text's path in
   *  this envelope (`payload.body`, `payload.options.0.label`). It rides beside the payload, so
   *  each payload keeps the shape its readers know. Absent unless the request sent
   *  `Dispatch-Trees: 1`; present on every `/ws/live` event frame. */
  readonly trees?: Readonly<Record<string, DisplayTree>>;
  /** The document a `#id` in the comment, ask or message the event is about resolves against for
   *  the reader the events read answered (`refs.ScopeOf` of `payload.id`, read as a comment for a
   *  `comment.*` or `suggestion.*` event, a message for a `message.*` event and an ask for an
   *  `ask.*` event): its id, or null where that text belongs to no document for this reader. It
   *  rides beside the payload, as `trees` does, so each payload keeps the shape its readers know.
   *  Only an events read writes it, for its own reader; it is absent from a `/ws/live` event
   *  frame, which every reader shares, from the event the bus carries and from a Dispatch older
   *  than the field, and a reader that finds it absent asks for the text's document itself. */
  readonly question_document?: string | null;
  /** The same, for the question of the ask a reply's `comment.created` quotes
   *  (`payload.ask_question`, of `payload.ask_id`): the ask's own document for this reader, which
   *  the reply's (`question_document`) need not be where one of the two is reserved to its
   *  author. An events read writes it for such an event; it is absent from a live frame, from
   *  the bus and from a Dispatch older than the field, as `question_document` is. */
  readonly ask_question_document?: string | null;
}

export type DispatchEvent =
  | (DispatchEventBase & {
      readonly type: "project.created";
      readonly payload: Project & Pick<ProjectCreatedEventPayload, "visibility">;
    })
  | (DispatchEventBase & { readonly type: "project.updated"; readonly payload: Project })
  | (DispatchEventBase & {
      readonly type: "github_repository.invalidated";
      readonly payload: GitHubRepositoryInvalidatedPayload;
    })
  /** A retained event: no build writes it now. The type stays for the events an earlier build
   *  stored, which a reader of the event log still reads. */
  | (DispatchEventBase & {
      readonly type: "settings.repo_project.updated";
      readonly payload: RepoProjectUpdatedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "settings.project_default_assignee.updated";
      readonly payload: ProjectDefaultAssigneeUpdatedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "settings.architecture_source.updated";
      readonly payload: ArchitectureSourceUpdatedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "settings.spec_source.updated";
      readonly payload: SpecSourceUpdatedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "architecture.synced";
      readonly payload: ArchitectureSyncedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "architecture.sync_failed";
      readonly payload: ArchitectureSyncFailedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "user_state.updated";
      readonly payload: UserStateUpdatedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "user_agent_state.updated";
      readonly payload: UserAgentStateUpdatedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "user_thread_state.updated";
      readonly payload: UserThreadStateUpdatedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "decision.kept";
      readonly payload: DecisionKeptEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "document.retired";
      readonly payload: DocumentRetiredEventPayload;
    })
  /** A priority's write: it names no owner, so `issue_key` is null and `project` empty, and it
   *  never notifies. */
  | (DispatchEventBase & {
      readonly type: "priority.updated";
      readonly payload: PriorityUpdatedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "project.access_changed";
      readonly payload: ProjectAccessChangedEventPayload;
    })
  /** A group's write: it names no owner, so `issue_key` is null and `project` empty, and it
   *  never notifies. */
  | (DispatchEventBase & {
      readonly type: "access_group.changed";
      readonly payload: AccessGroupChangedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "project.controller_changed";
      readonly payload: {
        readonly previous_session: string | null;
        readonly session: string | null;
        readonly written_at: string;
      };
    })
  | (DispatchEventBase & { readonly type: "issue.created"; readonly payload: IssueEventPayload })
  | (DispatchEventBase & { readonly type: "issue.updated"; readonly payload: IssueEventPayload })
  | (DispatchEventBase & { readonly type: "issue.closed"; readonly payload: IssueEventPayload })
  | (DispatchEventBase & {
      readonly type: "issue.claimed";
      readonly payload: IssueClaimEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "issue.released";
      readonly payload: IssueReleasedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "issue.role_holders_changed";
      readonly payload: IssueRoleHoldersChangedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "issue.deployed";
      readonly payload: IssueDeployedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "deploy.recorded";
      readonly payload: DeployRecordedEventPayload;
    })
  /** Each write of a deploy row, in the write's transaction, on each project that names the
   *  deploy's repository as its default or as one of its issues' own: `issue_key` is null and
   *  `project` that project. The payload is the row as the write left it, the shape
   *  `GET /api/v1/deploys` answers; a production run's rerun that moves its row writes it again
   *  under the same `id`. It never notifies. */
  | (DispatchEventBase & {
      readonly type: "deploy.written";
      readonly payload: Deploy;
    })
  /** Each group the merge bot records for a repository (a new group of a pass), in the record's
   *  transaction, on each project that names the repository: `issue_key` is null. Its pull
   *  requests by number alone, with the member each member is stacked on (`lower`, 0 for none),
   *  and each pull request the group leaves out because it waits for the layer below it
   *  (`behind`). Each group is the whole set at its pass; groups are in the order of `judgement`,
   *  then `pass_at`, never of `pass_at` alone. It never notifies. */
  | (DispatchEventBase & {
      readonly type: "merge_bot.group_recorded";
      readonly payload: {
        readonly repo: string;
        readonly group: string;
        readonly judgement: number;
        readonly pass_at: string;
        readonly mode: string;
        readonly members: readonly { readonly number: number; readonly lower: number }[];
        readonly waits: readonly { readonly number: number; readonly behind: number }[];
      };
    })
  /** A completed merge window pass that changes a repository's stack lending, and a process's
   *  first completed pass of it, on each project that names the repository: `issue_key` is null.
   *  Each lending the pass leaves: the ready upper layer `lender` lends its rank to the open lower
   *  layer `lower`, which it waits for, in GitHub stack `stack` on trunk `trunk`. Passes are in the
   *  order of `pass`, never of `pass_at`. It never notifies. */
  | (DispatchEventBase & {
      readonly type: "merge_window.stack_lending_changed";
      readonly payload: {
        readonly repo: string;
        readonly pass: number;
        readonly pass_at: string;
        readonly lending: readonly {
          readonly lower: number;
          readonly lender: number;
          readonly stack: number;
          readonly trunk: string;
        }[];
      };
    })
  | (DispatchEventBase & {
      readonly type: "handoff.recorded";
      readonly payload: HandoffRecordedPayload;
    })
  | (DispatchEventBase & {
      readonly type: "step.recorded";
      readonly payload: StepRecordedPayload;
    })
  | (DispatchEventBase & {
      readonly type: "plan.recorded";
      readonly payload: PlanRecordedPayload;
    })
  | (DispatchEventBase & {
      readonly type: "artifact.created";
      readonly payload: ArtifactCreatedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "artifact.renamed";
      readonly payload: ArtifactRenamedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "artifact.removed";
      readonly payload: ArtifactRemovedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "artifact.restored";
      readonly payload: ArtifactRestoredEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "artifact.version";
      readonly payload: ArtifactVersionEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "references.published";
      readonly payload: ReferencesPublishedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "artifact.human_edited";
      readonly payload: ArtifactHumanEditedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "artifact.approved";
      readonly payload: ArtifactReviewEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "artifact.changes_requested";
      readonly payload: ArtifactReviewEventPayload;
    })
  | (DispatchEventBase & { readonly type: "ask.opened"; readonly payload: AskEventPayload })
  | (DispatchEventBase & {
      readonly type: "ask.anchor_refreshed";
      readonly payload: AskEventPayload;
    })
  /** Every rewording: a PATCH edit, a block ask's new text, and an approval request's move to a new
   *  version or new summary. Each one stamps the ask's `edited_at`. */
  | (DispatchEventBase & {
      readonly type: "ask.edited";
      readonly payload: AskEditEventPayload;
    })
  /** An agent handed its approval request back to the human: `approval.requested_version` is the
   *  version it handed back. It rewords nothing and leaves `edited_at` as it was; a hand-back
   *  with a new summary is an `ask.edited` followed by this event. */
  | (DispatchEventBase & {
      readonly type: "ask.handed_back";
      readonly payload: AskEventPayload;
    })
  /** One person handed an open ask to another: `asked_of` is whom it waits on from now on, empty
   *  where that is the assignee of its own issue, and `asked_of_by` who handed it on. The ask
   *  keeps its question, its thread and its followers; only whose list it sits in moves, so
   *  `thread_logins` names those two people and nobody else. */
  | (DispatchEventBase & {
      readonly type: "ask.asked_of";
      readonly payload: AskEventPayload;
    })
  /** A person's Rewrite of an ask started: the ask's `rewrite` reads
   *  `rewriting`. Quiet: no session gets it as a card, and an open page follows the rewrite on it.
   *  The rewrite ends with the ask's quiet `ask.edited`, or with `ask.rewrite_failed`. */
  | (DispatchEventBase & {
      readonly type: "ask.rewriting";
      readonly payload: AskRewriteEventPayload;
    })
  /** A person's Rewrite failed or was not applied: the ask stays as it was, and its `rewrite`
   *  reads `failed` with the reason. Quiet, as `ask.rewriting` is. */
  | (DispatchEventBase & {
      readonly type: "ask.rewrite_failed";
      readonly payload: AskRewriteEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "ask.answered";
      readonly payload: AskAnsweredEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "ask.resolved";
      readonly payload: AskEventPayload & {
        readonly state: "resolved";
        readonly resolution: AskResolution;
      };
    })
  | (DispatchEventBase & {
      readonly type: "block.repaired";
      readonly payload: BlockRepairedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "block.invalid";
      readonly payload: BlockInvalidEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "result.recorded";
      readonly payload: CheckResultEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "result.retracted";
      readonly payload: CheckResultRetractedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "check.state_changed";
      readonly payload: CheckStateChangedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "issue.pull_request_attribution_changed";
      readonly payload: IssuePullRequestAttributionEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "issue.pull_request_closed";
      readonly payload: IssuePullRequestClosedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "comment.created";
      readonly payload: CommentEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "comment.anchor_refreshed";
      readonly payload: CommentEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "comment.delivery";
      readonly payload: CommentDeliveryEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "comment.answered";
      readonly payload: CommentEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "comment.resolved";
      readonly payload: CommentEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "comment.reopened";
      readonly payload: CommentEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "comment.edited";
      readonly payload: CommentEventPayload;
    })
  /** The author withdrew the comment: its body is cleared, and the payload carries the routing
   *  fields its `comment.created` carried with `deleted_at` and `deleted_by` in place of every
   *  body. A reply's carries no text of the post it answers: its `reply_block` keeps every field
   *  but `text`, `quote` and `occurrence`, `text` empty and the other two absent. */
  | (DispatchEventBase & {
      readonly type: "comment.deleted";
      readonly payload: CommentEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "suggestion.accepted";
      readonly payload: CommentEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "suggestion.rejected";
      readonly payload: CommentEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "message.created";
      readonly payload: MessageEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "message.delivery";
      readonly payload: MessageDeliveryEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "message.accepted";
      readonly payload: MessageAcceptedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "message.withdrawn";
      readonly payload: MessageWithdrawnEventPayload;
    })
  /** Appended by Dispatch's outbox, as a system actor, on the owner of the event whose copy for a
   *  role reached no session: an issue, a project document or a project. It wakes nobody. */
  | (DispatchEventBase & {
      readonly type: "role.undelivered";
      readonly payload: RoleUndeliveredEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "message.answered";
      readonly payload: MessageEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "message.edited";
      readonly payload: MessageEventPayload;
    })
  /** The author withdrew the issue message: its body is cleared, and the payload carries the
   *  routing fields its `message.created` carried with `deleted_at` and `deleted_by` in place of
   *  every body. A reply's carries no text of the post it answers: no `reply_body`, and its
   *  `reply_block` keeps every field but `text`, `quote` and `occurrence`, `text` empty and the
   *  other two absent. */
  | (DispatchEventBase & {
      readonly type: "message.deleted";
      readonly payload: MessageEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "child.status";
      readonly payload: ChildStatusEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "child.added";
      readonly payload: ChildEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "child.removed";
      readonly payload: ChildEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "subscription.remove_requested";
      readonly payload: SubscriptionRemovedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "subscription.removed";
      readonly payload: SubscriptionRemovedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "ask.follower_added";
      readonly payload: AskFollowerEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "ask.follower_removed";
      readonly payload: AskFollowerEventPayload;
    })
  /** A session joined a comment thread, or left it: `comment_id` names the thread's root
   *  comment. An ask's thread is followed through its ask, never through these. */
  | (DispatchEventBase & {
      readonly type: "thread.follower_added";
      readonly payload: ThreadFollowerEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "thread.follower_removed";
      readonly payload: ThreadFollowerEventPayload;
    });

export type EventType = DispatchEvent["type"];

/**
 * One event as Dispatch's outbox publishes it to NATS: the event this API serves, plus `quiet`.
 *
 * `quiet` is whether the event carries nothing for a reader following its owner topic
 * (`events.Quiet` in envoy): a delivery receipt, an anchor refresh, settings or per-viewer
 * bookkeeping, a targeted message its session already had, an ask edit that only moved a version,
 * a rewrite of an already closed ask's resolution, a version nobody named, a check state its
 * payload marks `quiet` (`CheckStateChangedEventPayloadSchema`), or the Legion daemon's own
 * records of its role holders, its plans and its step runs. That is what such a reader skips on,
 * where `notify` answers only
 * whether the event wakes the issue's route, claimant and authors - false for every event an agent
 * wrote, so a reader skipping on it drops the activity a session subscribed to the issue asked
 * for. It is optional because a frame published before Dispatch stated it carries none, and such a
 * frame is judged by `notify` instead. The API's own event shape carries no `quiet`: the outbox
 * adds it to the copy it publishes.
 */
export type PublishedDispatchEvent = DispatchEvent & { readonly quiet?: boolean };

/**
 * Tolerantly validates the Dispatch event framing delivered by Envoy. Payload
 * content is parsed per event type so malformed optional display fields do not
 * discard a valid event header.
 */
export const DispatchEventSchema = z.object({
  issue_key: z.string().nullable(),
  artifact_id: z.string().nullish(),
  project: z.string().optional(),
  type: z.string(),
  actor: z.object({ kind: z.string(), id: z.string().optional() }).passthrough(),
  payload: z.object({}).passthrough(),
});

export type InboundDispatchEvent = z.output<typeof DispatchEventSchema>;
