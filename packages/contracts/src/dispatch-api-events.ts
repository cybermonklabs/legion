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
  CommentAcceptedEventPayload,
  CommentDeliveryEventPayload,
  CommentEventPayload,
  CommentWithdrawnEventPayload,
  CommentWrittenEventPayload,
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
import { ActorSchema } from "./dispatch-api-core";
import type {
  ArtifactCreatedEventPayload,
  ArtifactHumanEditedEventPayload,
  ArtifactPlacedEventPayload,
  ArtifactRemovedEventPayload,
  ArtifactRenamedEventPayload,
  ArtifactRestoredEventPayload,
  ArtifactReviewEventPayload,
  ArtifactVersionEventPayload,
  BlockInvalidEventPayload,
  BlockRepairedEventPayload,
  DecisionKeptEventPayload,
  DocumentRetiredEventPayload,
  FolderCreatedEventPayload,
  FolderMovedEventPayload,
  FolderRemovedEventPayload,
  FolderRenamedEventPayload,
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
  IssueEligibilityChangedEventPayload,
  IssueEventPayload,
  IssuePullRequestAttributionEventPayload,
  IssuePullRequestClosedEventPayload,
  IssueReleasedEventPayload,
  IssueRoleFailedEventPayload,
  IssueRoleHoldersChangedEventPayload,
  IssueStoppedEventPayload,
  NodeChangedEventPayload,
  NodeChangedPageEventPayload,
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
import type { PullRequestFinalizedPayload } from "./dispatch-verified-close";
import { lazySchema } from "./lazy-schema";

export const HandoffRecordedPayloadSchema = /* @__PURE__ */ lazySchema(
  "HandoffRecordedPayloadSchema",
  () =>
    z.strictObject({
      handoff_id: z.string(),
      phase: z.string(),
      version: z.number().int().positive(),
      waits_for: z.array(z.string()).min(1).optional(),
    })
);

export type HandoffRecordedPayload = z.output<typeof HandoffRecordedPayloadSchema>;

const STEP_RECORD_RESULTS = ["", ...STEP_RESULTS] as const;

export const StepRecordSchema = /* @__PURE__ */ lazySchema("StepRecordSchema", () =>
  z.object({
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
    answers: z
      .array(z.object({ model: z.string(), calls: z.number().int().positive() }))
      .nullable(),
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
  })
);

export const StepRecordedPayloadSchema = /* @__PURE__ */ lazySchema(
  "StepRecordedPayloadSchema",
  () =>
    StepRecordSchema.extend({
      changed: z.array(z.string()).nonempty(),
    })
);

export type StepRecordedPayload = z.output<typeof StepRecordedPayloadSchema>;

export const PlanRecordSchema = /* @__PURE__ */ lazySchema("PlanRecordSchema", () =>
  z.object({
    id: z.string(),
    issue: z.string(),
    generation: z.number().int().positive(),
    source: z.enum(["default", "owner"]),
    plan_group: z.enum(["owner", "default", "owner-alone"]).optional(),
    artifact_id: z.string().nullable(),
    version: z.number().int().positive().nullable(),
    text_edit_base_version: z.number().int().optional(),
    attempts: z
      .array(
        z.object({
          task: z.string(),
          task_key: z.string(),
          attempt: z.string(),
          state: z.enum(["running", "waiting"]),
        })
      )
      .optional(),
    tasks: z.array(
      z.object({
        id: z.string(),
        block_id: z.string().optional(),
        steps: z.array(z.string()).optional(),
        role: z.string().optional(),
        type: z.string().optional(),
        agent: z.string().optional(),
        model: z.string().optional(),
        attests: z.array(z.string()).optional(),
        workspace: z.enum(["issue", "worktree", "pod"]).optional(),
        merges: z.boolean().optional(),
        repository: z.string().optional(),
        pull_request: z.number().int().positive().optional(),
        fixes_defect: z.uuid().optional(),
        needs: z.array(z.string()).nullable(),
        attesters: z
          .array(z.object({ task: z.string(), place: z.number().int().positive() }))
          .nullable(),
        guidance: z.object({ skills: z.string(), docs: z.string() }).optional(),
        role_prompt: z.string().nullable().optional(),
      })
    ),
  })
);

export const PlanRecordedPayloadSchema = /* @__PURE__ */ lazySchema(
  "PlanRecordedPayloadSchema",
  () =>
    PlanRecordSchema.extend({
      changed: z.array(z.string()).nonempty(),
    })
);

export type PlanRecordedPayload = z.output<typeof PlanRecordedPayloadSchema>;

export const DispatchServerStartedPayloadSchema = /* @__PURE__ */ lazySchema(
  "DispatchServerStartedPayloadSchema",
  () =>
    z.strictObject({
      commit: z.string().min(1),
      started_at: z.iso.datetime(),
      emits: z.array(z.string().min(1)).nullable().optional(),
      emits_fields: z
        .array(z.string().regex(/^[^:\s]+:[^:\s]+$/))
        .nullable()
        .optional(),
    })
);

export type DispatchServerStartedPayload = z.output<typeof DispatchServerStartedPayloadSchema>;

export const GitHubRepositoryInvalidatedPayloadSchema = /* @__PURE__ */ lazySchema(
  "GitHubRepositoryInvalidatedPayloadSchema",
  () =>
    z.object({
      repository_ids: z.array(z.string().regex(/^[1-9][0-9]*$/)),
      every_repository: z.boolean(),
    })
);

export type GitHubRepositoryInvalidatedPayload = z.output<
  typeof GitHubRepositoryInvalidatedPayloadSchema
>;

export const ControllerFeedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ControllerFeedEventPayloadSchema",
  () =>
    z
      .object({
        project: z.string(),
        write: z
          .object({
            event_type: z.enum([
              "issue.created",
              "issue.updated",
              "issue.closed",
              "priority.updated",
            ]),
            event_id: z.number().int().positive(),
            actor: ActorSchema,
          })
          .readonly(),
        changes: z
          .array(
            z
              .object({
                kind: z.enum(["created", "closed", "level", "membership", "priority"]),
                issue: z.string().optional(),
                title: z.string().optional(),
                priority: z.string().optional(),
                field: z
                  .enum(["priority", "resolved_priority", "title", "rank", "deleted"])
                  .optional(),
                before: z.string().optional(),
                after: z.string().optional(),
              })
              .readonly()
          )
          .readonly(),
        text: z.string(),
      })
      .readonly()
);

export type ControllerFeedEventPayload = z.output<typeof ControllerFeedEventPayloadSchema>;

export interface CheckInChangedEventPayload {
  readonly check_in_id: string;
  readonly thread_id: string;
  readonly previous_thread_id?: string;
  readonly session_id: string;
  readonly previous_session_id?: string;
  readonly state: "active" | "paused" | "removed";
  readonly change:
    | "created"
    | "moved"
    | "agent"
    | "paused"
    | "resumed"
    | "removed"
    | "settings"
    | "claim_takeover"
    | "reopened";
}

export interface CheckInRemindedEventPayload {
  readonly issue: string;
  readonly check_in_id: string;
  readonly thread_id: string;
  readonly session_id: string;
  readonly due_at: string;
  readonly recorded_at: string;
  readonly inserted_at: string;
  readonly text: string;
}

interface DispatchEventBase {
  readonly id: number;
  readonly issue_key: string | null;
  readonly artifact_id?: string | null;
  readonly project?: string;
  readonly seq: number;
  readonly actor: Actor;
  readonly notify: boolean;
  readonly created_at: string;
  readonly trees?: Readonly<Record<string, DisplayTree>>;
  readonly question_document?: string | null;
  readonly ask_question_document?: string | null;
}

export type DispatchEvent =
  | (DispatchEventBase & {
      readonly type: "project.created";
      readonly payload: Project & Pick<ProjectCreatedEventPayload, "visibility">;
    })
  | (DispatchEventBase & {
      readonly type: "project.updated";
      readonly payload: Project & {
        readonly changed?: readonly string[];
        readonly rank_order?: {
          readonly revision: number;
          readonly keys: readonly string[];
        };
      };
    })
  | (DispatchEventBase & {
      readonly type: "github_repository.invalidated";
      readonly payload: GitHubRepositoryInvalidatedPayload;
    })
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
  | (DispatchEventBase & {
      readonly type: "priority.updated";
      readonly payload: PriorityUpdatedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "project.access_changed";
      readonly payload: ProjectAccessChangedEventPayload;
    })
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
  | (DispatchEventBase & {
      readonly type: "controller.feed";
      readonly payload: ControllerFeedEventPayload;
    })
  | (DispatchEventBase & { readonly type: "issue.created"; readonly payload: IssueEventPayload })
  | (DispatchEventBase & { readonly type: "issue.updated"; readonly payload: IssueEventPayload })
  | (DispatchEventBase & { readonly type: "issue.closed"; readonly payload: IssueEventPayload })
  | (DispatchEventBase & {
      readonly type: "issue.eligibility_changed";
      readonly payload: IssueEligibilityChangedEventPayload;
    })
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
      readonly type: "issue.role_failed";
      readonly payload: IssueRoleFailedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "issue.deployed";
      readonly payload: IssueDeployedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "issue.stopped";
      readonly payload: IssueStoppedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "deploy.recorded";
      readonly payload: DeployRecordedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "deploy.written";
      readonly payload: Deploy;
    })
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
      readonly type: "milestone.recorded";
      readonly payload: {
        readonly issue: string;
        readonly id: string;
        readonly removed: boolean;
        readonly expected_change?: {
          readonly before: string | null;
          readonly after: string | null;
        };
      };
    })
  | (DispatchEventBase & {
      readonly type: "workflow.report.accepted";
      readonly payload: { readonly run: string; readonly receipt: string };
    })
  | (DispatchEventBase & {
      readonly type: "workflow.task.changed";
      readonly payload: { readonly task: string };
    })
  | (DispatchEventBase & {
      readonly type: "workflow.task.github_readiness.changed";
      readonly payload: {
        readonly repository: string;
        readonly number: number;
        readonly head: string;
      };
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
      readonly type: "artifact.placed";
      readonly payload: ArtifactPlacedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "folder.created";
      readonly payload: FolderCreatedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "folder.renamed";
      readonly payload: FolderRenamedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "folder.moved";
      readonly payload: FolderMovedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "folder.removed";
      readonly payload: FolderRemovedEventPayload;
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
  | (DispatchEventBase & {
      readonly type: "ask.edited";
      readonly payload: AskEditEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "ask.handed_back";
      readonly payload: AskEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "ask.asked_of";
      readonly payload: AskEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "ask.rewriting";
      readonly payload: AskRewriteEventPayload;
    })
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
      readonly type: "result.superseded";
      readonly payload: {
        readonly result_id: string;
        readonly supersedes: string;
        readonly check_block_id: string;
        readonly commit_sha?: string;
      };
    })
  | (DispatchEventBase & {
      readonly type: "check.state_changed";
      readonly payload: CheckStateChangedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "node.changed";
      readonly payload: NodeChangedEventPayload | NodeChangedPageEventPayload;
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
      readonly type: "pull_request.finalized";
      readonly payload: PullRequestFinalizedPayload;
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
      readonly type: "comment.accepted";
      readonly payload: CommentAcceptedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "comment.withdrawn";
      readonly payload: CommentWithdrawnEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "comment.written";
      readonly payload: CommentWrittenEventPayload;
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
  | (DispatchEventBase & {
      readonly type: "thread.follower_added";
      readonly payload: ThreadFollowerEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "thread.follower_removed";
      readonly payload: ThreadFollowerEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "check_in.changed";
      readonly payload: CheckInChangedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "check_in.reminded";
      readonly payload: CheckInRemindedEventPayload;
    })
  | (DispatchEventBase & {
      readonly type: "workflow.wait.declared";
      readonly payload: {
        readonly wait_id: string;
        readonly ask_id: string;
        readonly ask_revision: number;
        readonly deadline?: string;
      };
    })
  | (DispatchEventBase & {
      readonly type: "workflow.wait.acknowledged";
      readonly payload: {
        readonly wait_id: string;
        readonly disposition: "received" | "superseded";
      } & (
        | { readonly answer_event_id: number; readonly deadline_event_id?: never }
        | { readonly deadline_event_id: number; readonly answer_event_id?: never }
      );
    });

export type EventType = DispatchEvent["type"];

export type PublishedDispatchEvent = DispatchEvent & { readonly quiet?: boolean };

export const DispatchEventSchema = /* @__PURE__ */ lazySchema("DispatchEventSchema", () =>
  z.object({
    issue_key: z.string().nullable(),
    artifact_id: z.string().nullish(),
    project: z.string().optional(),
    type: z.string(),
    actor: z.object({ kind: z.string(), id: z.string().optional() }).passthrough(),
    payload: z.object({}).passthrough(),
  })
);

export type InboundDispatchEvent = z.output<typeof DispatchEventSchema>;
