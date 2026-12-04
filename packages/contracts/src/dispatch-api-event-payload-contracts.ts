import { z } from "zod";
import type { components } from "./dispatch-api.generated";
import {
  AskAnsweredEventPayloadSchema,
  AskResolutionSchema,
  askEventPayloadFields,
  WrittenAskEditEventPayloadSchema,
  WrittenAskEventPayloadSchema,
  WrittenAskFollowerEventPayloadSchema,
} from "./dispatch-api-asks";
import {
  CommentDeliveryEventPayloadSchema,
  WrittenCommentEventPayloadSchema,
  WrittenThreadFollowerEventPayloadSchema,
} from "./dispatch-api-comments";
import {
  ArchitectureSourceUpdatedEventPayloadSchema,
  ArchitectureSyncedEventPayloadSchema,
  ArchitectureSyncFailedEventPayloadSchema,
  PriorityUpdatedEventPayloadSchema,
  ProjectAccessChangedEventPayloadSchema,
  ProjectDefaultAssigneeUpdatedEventPayloadSchema,
  RepoProjectUpdatedEventPayloadSchema,
  SpecSourceUpdatedEventPayloadSchema,
} from "./dispatch-api-core";
import {
  ArtifactRemovedEventPayloadSchema,
  ArtifactRenamedEventPayloadSchema,
  BlockInvalidEventPayloadSchema,
  BlockRepairedEventPayloadSchema,
  DecisionKeptEventPayloadSchema,
  WrittenArtifactCreatedEventPayloadSchema,
  WrittenArtifactHumanEditedEventPayloadSchema,
  WrittenArtifactReviewEventPayloadSchema,
  WrittenArtifactVersionEventPayloadSchema,
} from "./dispatch-api-documents";
import {
  type DispatchEvent,
  type EventType,
  HandoffRecordedPayloadSchema,
} from "./dispatch-api-events";
import {
  CheckResultEventPayloadSchema,
  CheckResultRetractedEventPayloadSchema,
  ChildEventPayloadSchema,
  DeployRecordedEventPayloadSchema,
  IssueClaimEventPayloadSchema,
  IssueDeployedEventPayloadSchema,
  IssuePullRequestAttributionEventPayloadSchema,
  IssuePullRequestClosedEventPayloadSchema,
  IssueReleasedEventPayloadSchema,
  IssueRoleHoldersChangedEventPayloadSchema,
  WrittenChildStatusEventPayloadSchema,
  WrittenIssueEventPayloadSchema,
} from "./dispatch-api-issues";
import {
  MessageAcceptedEventPayloadSchema,
  WrittenMessageDeliveryEventPayloadSchema,
  WrittenMessageEventPayloadSchema,
} from "./dispatch-api-messages";
import {
  RoleUndeliveredEventPayloadSchema,
  WrittenSubscriptionRemovedEventPayloadSchema,
} from "./dispatch-api-sessions";
import {
  UserAgentStateUpdatedEventPayloadSchema,
  UserStateUpdatedEventPayloadSchema,
  UserThreadStateUpdatedEventPayloadSchema,
} from "./dispatch-api-user";

/**
 * The payload contract of every event type: what a payload of that type must be for a writer to
 * append it. The Go server has no reader of each type, so `scripts/gen-go.ts`
 * (`gen-go-event-payloads.ts`) renders each contract as JSON Schema into
 * `schemas/dispatch-event-payloads.schema.json`, one `$defs` entry per type, and into the copy
 * `packages/envoy/internal/contracts` carries, which the server's test hook that publishes an
 * event of a given type checks a payload against. `fixtures/event-payloads.json` holds one payload
 * of each type that its contract reads.
 */

/** The payload an event of type `T` carries: its member of the `DispatchEvent` union. */
export type PayloadOf<T extends EventType> = Extract<
  DispatchEvent,
  { readonly type: T }
>["payload"];

/** A component of `schemas/dispatch-openapi.json` that is the payload of `T` itself. */
type OpenApiPayloadOf<T extends EventType> = {
  [Name in keyof components["schemas"]]: [components["schemas"][Name]] extends [PayloadOf<T>]
    ? [PayloadOf<T>] extends [components["schemas"][Name]]
      ? Name
      : never
    : never;
}[keyof components["schemas"]];

/**
 * One type's contract: the zod schema whose output is its payload, the exact one (`Written*`)
 * where a family is read two ways, since the contract is what a writer may write; or, for a
 * payload the Go route table declares (a project row), the name of its OpenAPI component.
 */
export type EventPayloadContract<T extends EventType> =
  | { readonly zod: z.ZodType<PayloadOf<T>> }
  | { readonly openapi: OpenApiPayloadOf<T> };

/** `ask.resolved`: the ask row with its resolution, which every resolved ask carries. */
const AskResolvedEventPayloadSchema = z
  .strictObject({
    ...askEventPayloadFields,
    state: z.literal("resolved"),
    resolution: AskResolutionSchema,
  })
  .readonly();

/** `project.controller_changed`: the project's controller session moved from `previous_session`
 *  to `session`, either null for none, at `written_at` (`projectControllerChange` in the Go
 *  route). */
const ProjectControllerChangedEventPayloadSchema = z
  .strictObject({
    previous_session: z.string().nullable(),
    session: z.string().nullable(),
    written_at: z.string(),
  })
  .readonly();

/** Each event type's contract. The type holds one entry for every member of `EventType`, so a
 *  type added to the union without a contract fails the type check. */
export const EVENT_PAYLOAD_CONTRACTS: { readonly [T in EventType]: EventPayloadContract<T> } = {
  "architecture.sync_failed": { zod: ArchitectureSyncFailedEventPayloadSchema },
  "architecture.synced": { zod: ArchitectureSyncedEventPayloadSchema },
  "artifact.approved": { zod: WrittenArtifactReviewEventPayloadSchema },
  "artifact.changes_requested": { zod: WrittenArtifactReviewEventPayloadSchema },
  "artifact.created": { zod: WrittenArtifactCreatedEventPayloadSchema },
  "artifact.human_edited": { zod: WrittenArtifactHumanEditedEventPayloadSchema },
  "artifact.removed": { zod: ArtifactRemovedEventPayloadSchema },
  "artifact.renamed": { zod: ArtifactRenamedEventPayloadSchema },
  "artifact.version": { zod: WrittenArtifactVersionEventPayloadSchema },
  "ask.anchor_refreshed": { zod: WrittenAskEventPayloadSchema },
  "ask.answered": { zod: AskAnsweredEventPayloadSchema },
  "ask.asked_of": { zod: WrittenAskEventPayloadSchema },
  "ask.edited": { zod: WrittenAskEditEventPayloadSchema },
  "ask.follower_added": { zod: WrittenAskFollowerEventPayloadSchema },
  "ask.follower_removed": { zod: WrittenAskFollowerEventPayloadSchema },
  "ask.handed_back": { zod: WrittenAskEventPayloadSchema },
  "ask.opened": { zod: WrittenAskEventPayloadSchema },
  "ask.resolved": { zod: AskResolvedEventPayloadSchema },
  "block.invalid": { zod: BlockInvalidEventPayloadSchema },
  "block.repaired": { zod: BlockRepairedEventPayloadSchema },
  "child.added": { zod: ChildEventPayloadSchema },
  "child.removed": { zod: ChildEventPayloadSchema },
  "child.status": { zod: WrittenChildStatusEventPayloadSchema },
  "comment.anchor_refreshed": { zod: WrittenCommentEventPayloadSchema },
  "comment.answered": { zod: WrittenCommentEventPayloadSchema },
  "comment.created": { zod: WrittenCommentEventPayloadSchema },
  "comment.deleted": { zod: WrittenCommentEventPayloadSchema },
  "comment.delivery": { zod: CommentDeliveryEventPayloadSchema },
  "comment.edited": { zod: WrittenCommentEventPayloadSchema },
  "comment.reopened": { zod: WrittenCommentEventPayloadSchema },
  "comment.resolved": { zod: WrittenCommentEventPayloadSchema },
  "decision.kept": { zod: DecisionKeptEventPayloadSchema },
  "deploy.recorded": { zod: DeployRecordedEventPayloadSchema },
  "handoff.recorded": { zod: HandoffRecordedPayloadSchema },
  "issue.claimed": { zod: IssueClaimEventPayloadSchema },
  "issue.closed": { zod: WrittenIssueEventPayloadSchema },
  "issue.created": { zod: WrittenIssueEventPayloadSchema },
  "issue.deployed": { zod: IssueDeployedEventPayloadSchema },
  "issue.pull_request_attribution_changed": { zod: IssuePullRequestAttributionEventPayloadSchema },
  "issue.pull_request_closed": { zod: IssuePullRequestClosedEventPayloadSchema },
  "issue.released": { zod: IssueReleasedEventPayloadSchema },
  "issue.role_holders_changed": { zod: IssueRoleHoldersChangedEventPayloadSchema },
  "issue.updated": { zod: WrittenIssueEventPayloadSchema },
  "message.accepted": { zod: MessageAcceptedEventPayloadSchema },
  "message.answered": { zod: WrittenMessageEventPayloadSchema },
  "message.created": { zod: WrittenMessageEventPayloadSchema },
  "message.deleted": { zod: WrittenMessageEventPayloadSchema },
  "message.delivery": { zod: WrittenMessageDeliveryEventPayloadSchema },
  "message.edited": { zod: WrittenMessageEventPayloadSchema },
  "priority.updated": { zod: PriorityUpdatedEventPayloadSchema },
  "project.access_changed": { zod: ProjectAccessChangedEventPayloadSchema },
  "project.controller_changed": { zod: ProjectControllerChangedEventPayloadSchema },
  "project.created": { openapi: "Project" },
  "project.updated": { openapi: "Project" },
  "result.recorded": { zod: CheckResultEventPayloadSchema },
  "result.retracted": { zod: CheckResultRetractedEventPayloadSchema },
  "role.undelivered": { zod: RoleUndeliveredEventPayloadSchema },
  "settings.architecture_source.updated": { zod: ArchitectureSourceUpdatedEventPayloadSchema },
  "settings.project_default_assignee.updated": {
    zod: ProjectDefaultAssigneeUpdatedEventPayloadSchema,
  },
  "settings.repo_project.updated": { zod: RepoProjectUpdatedEventPayloadSchema },
  "settings.spec_source.updated": { zod: SpecSourceUpdatedEventPayloadSchema },
  "subscription.remove_requested": { zod: WrittenSubscriptionRemovedEventPayloadSchema },
  "subscription.removed": { zod: WrittenSubscriptionRemovedEventPayloadSchema },
  "suggestion.accepted": { zod: WrittenCommentEventPayloadSchema },
  "suggestion.rejected": { zod: WrittenCommentEventPayloadSchema },
  "thread.follower_added": { zod: WrittenThreadFollowerEventPayloadSchema },
  "thread.follower_removed": { zod: WrittenThreadFollowerEventPayloadSchema },
  "user_agent_state.updated": { zod: UserAgentStateUpdatedEventPayloadSchema },
  "user_state.updated": { zod: UserStateUpdatedEventPayloadSchema },
  "user_thread_state.updated": { zod: UserThreadStateUpdatedEventPayloadSchema },
};
