import { z } from "zod";
import type { IssueCollaboratorPerson } from "./dispatch-api.generated";
import { ActorSchema, ExternalLinkSchema } from "./dispatch-api-core";
import { referenceChangesFields } from "./dispatch-api-refs";
import type { ISSUE_ROUTE_STATUSES } from "./dispatch-tools";
import { COMMIT_ID_PATTERN, ISSUE_COMPONENTS_MODES } from "./dispatch-tools-constants";
import { IssueClosedDispositionSchema } from "./dispatch-verified-close";
import { lazySchema } from "./lazy-schema";
import { legionStepRole } from "./legion-claim-recovery";
import { STEP_ROLE_PATTERN } from "./legion-roles";

export const IssuePrioritySchema = /* @__PURE__ */ lazySchema("IssuePrioritySchema", () =>
  z.union([z.literal(0), z.literal(1), z.literal(2), z.literal(3)])
);

export type IssuePriority = z.output<typeof IssuePrioritySchema>;

export type IssueComponentsMode = (typeof ISSUE_COMPONENTS_MODES)[number];

export const IssueComponentsSchema = /* @__PURE__ */ lazySchema("IssueComponentsSchema", () =>
  z
    .strictObject({
      mode: z.enum(ISSUE_COMPONENTS_MODES),
      ids: z.array(z.string()),
      unknown: z.array(z.string()),
      reason: z.string().nullable(),
      inherited_from: z.string().nullable(),
    })
    .readonly()
);

export const IssueClaimSchema = /* @__PURE__ */ lazySchema("IssueClaimSchema", () =>
  z
    .strictObject({
      actor: ActorSchema,
      at: z.string(),
    })
    .readonly()
);

export type IssueClaimHolderState = "live" | "unresponsive" | "gone" | "unknown";

export interface IssueClaimLiveness {
  readonly holder_state: IssueClaimHolderState | null;
  readonly last_seen: string | null;
  readonly takeable_at: string | null;
}

export const issueFields = /* @__PURE__ */ lazySchema("issueFields", () => ({
  key: z.string(),
  project: z.string(),
  number: z.number().int(),
  title: z.string(),
  status: z.string(),
  priority: IssuePrioritySchema.nullable(),
  resolved_priority: IssuePrioritySchema.nullable().optional(),
  priority_from: z.string().nullable().optional(),
  rank: z.string(),
  labels: z.array(z.string()),
  parent: z.string().nullable(),
  blocked_by: z.array(z.string()),
  needs: z.array(z.string()).optional(),
  advances: z
    .array(z.strictObject({ id: z.string(), inherited: z.boolean() }).readonly())
    .nullable()
    .optional(),
  advances_revision: z.number().int().optional(),
  assignee: z.string().nullable(),
  claim: IssueClaimSchema.nullable(),
  components: IssueComponentsSchema,
  external_links: z.array(ExternalLinkSchema),
  route: z.string().nullable(),
  repo: z.string().nullable(),
  resolved_repo: z.string().nullable(),
  due_date: z.string().nullable().optional(),
  created_by: ActorSchema.nullable(),
  created_at: z.string(),
  updated_at: z.string(),
  closed_at: z.string().nullable(),
  cancelled_close_seq: z.number().int().positive().optional(),
  primary_artifact_id: z.string(),
  verification_artifact_id: z.string().optional(),
  plan_artifact_id: z.string().optional(),
  // kept for one release: compat-objects
  decisions_artifact_id: z.string().optional(),
  last_seq: z.number().int(),
  rank_revision: z.number().int().nonnegative().optional(),
}));

export const IssueSchema = /* @__PURE__ */ lazySchema("IssueSchema", () =>
  z.strictObject(issueFields).readonly()
);

export type IssueRouteStatus = (typeof ISSUE_ROUTE_STATUSES)[number];

export type IssueRouteStatusReason = "refilling" | "unreachable";

export interface IssueRouteReach {
  readonly route_status: IssueRouteStatus | null;
  readonly route_holder: string | null;
  readonly route_status_reason: IssueRouteStatusReason | null;
}

export const CheckWhenSchema = /* @__PURE__ */ lazySchema("CheckWhenSchema", () =>
  z.enum(["before_merge", "after_merge", "default_branch"])
);

export type CheckWhen = z.output<typeof CheckWhenSchema>;

export type ArchitectureTreeAttachment = "direct" | "inherited" | "contained";

export type CollaboratorReason = NonNullable<IssueCollaboratorPerson["reasons"]>[number];

export const issueEventChangesFields = /* @__PURE__ */ lazySchema(
  "issueEventChangesFields",
  () => ({
    changed: z.array(z.string()).optional(),
    reason: z.string().optional(),
    ancestors: z.array(z.string()).optional(),
    thread_logins: z.array(z.string()).optional(),
    forced: z
      .strictObject({ past: z.array(z.string()) })
      .readonly()
      .optional(),
    p0_role: z.literal("controller").optional(),
    status_rights: z.boolean().optional(),
    status_role: z.enum(["controller", "managing_parent", "person"]).optional(),
    write_id: z.uuid().optional(),
    acceptance_previous_status: issueFields.status.optional(),
    closed_by_person: z.literal(true).optional(),
    opening_github_reference: z
      .strictObject({
        repository: z.string(),
        number: z.number().int().positive(),
        kind: z.enum(["issue", "pull_request"]).optional(),
      })
      .readonly()
      .optional(),
    rank_revision: z.number().int().nonnegative().optional(),
    cause: z
      .strictObject({ kind: z.enum(["rank", "status"]), issue: z.string() })
      .readonly()
      .optional(),
    close: z.optional(IssueClosedDispositionSchema),
  })
);

export const IssueEventChangesSchema = /* @__PURE__ */ lazySchema("IssueEventChangesSchema", () =>
  z.strictObject(issueEventChangesFields).readonly()
);

export type IssueEventChanges = z.output<typeof IssueEventChangesSchema>;

export const WrittenIssueEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenIssueEventPayloadSchema",
  () =>
    z
      .strictObject({
        ...issueFields,
        ...referenceChangesFields,
        ...issueEventChangesFields,
        eligible: z.boolean().optional(),
        unmet_blockers: z.array(z.string()).optional(),
      })
      .readonly()
);

export type IssueEventPayload = z.output<typeof WrittenIssueEventPayloadSchema>;

export const IssueEventPayloadSchema = /* @__PURE__ */ lazySchema("IssueEventPayloadSchema", () =>
  z.object({
    title: issueFields.title.optional(),
    labels: issueFields.labels.optional(),
    status: issueFields.status.optional(),
    priority: issueFields.priority.optional(),
    resolved_priority: issueFields.resolved_priority,
    priority_from: issueFields.priority_from,
    rank: issueFields.rank.optional(),
    route: issueFields.route.optional(),
    opening_github_reference: issueEventChangesFields.opening_github_reference,
    rank_revision: issueEventChangesFields.rank_revision,
    changed: issueEventChangesFields.changed,
    reason: issueEventChangesFields.reason,
    ancestors: issueEventChangesFields.ancestors,
    thread_logins: issueEventChangesFields.thread_logins,
    p0_role: issueEventChangesFields.p0_role,
    status_rights: issueEventChangesFields.status_rights.catch(undefined),
    status_role: issueEventChangesFields.status_role.catch(undefined),
    forced: z.object({ past: z.array(z.string()) }).optional(),
  })
);

export const issueClaimEventPayloadFields = /* @__PURE__ */ lazySchema(
  "issueClaimEventPayloadFields",
  () => ({
    key: z.string(),
    status: z.string(),
    repo: z.string().nullable(),
    resolved_repo: z.string().nullable(),
    claim: IssueClaimSchema.nullable(),
    previous_claim: IssueClaimSchema.optional(),
    reason: z.enum(["claimed", "takeover", "forced", "released", "closed"]),
    ancestors: issueEventChangesFields.ancestors,
  })
);

export const IssueClaimEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "IssueClaimEventPayloadSchema",
  () => z.strictObject(issueClaimEventPayloadFields).readonly()
);

export type IssueClaimEventPayload = z.output<typeof IssueClaimEventPayloadSchema>;

export const IssueReleasedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "IssueReleasedEventPayloadSchema",
  () =>
    z.strictObject({ ...issueClaimEventPayloadFields, previous_claim: IssueClaimSchema }).readonly()
);

export type IssueReleasedEventPayload = z.output<typeof IssueReleasedEventPayloadSchema>;

export const IssueRoleHolderRecordSchema = /* @__PURE__ */ lazySchema(
  "IssueRoleHolderRecordSchema",
  () =>
    z
      .strictObject({ role: legionStepRole, session: z.string(), recorded_at: z.iso.datetime() })
      .readonly()
);

export type IssueRoleHolderRecord = z.output<typeof IssueRoleHolderRecordSchema>;

export const IssueRoleHoldersChangedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "IssueRoleHoldersChangedEventPayloadSchema",
  () =>
    z
      .strictObject({
        key: z.string(),
        holders: z.array(IssueRoleHolderRecordSchema),
        previous_holders: z.array(IssueRoleHolderRecordSchema),
      })
      .readonly()
);

export type IssueRoleHoldersChangedEventPayload = z.output<
  typeof IssueRoleHoldersChangedEventPayloadSchema
>;

/**
 * The kinds of an agent failure that `issue.role_failed` records: `start_failed`, a launch whose
 * agent never started to run, and `process_lost`, an agent that ran and whose process the daemon
 * lost.
 */
export const ROLE_FAILURE_KINDS = ["start_failed", "process_lost"] as const;

export type RoleFailureKind = (typeof ROLE_FAILURE_KINDS)[number];

/**
 * The payload of `issue.role_failed`: one failure of an agent of the issue's role, as the issue's
 * Legion daemon recorded it. `launch` is the daemon's number of the launch that failed and `at` the
 * time the daemon saw the failure. `task`, `session` and `detail` are absent where the failure names
 * none, and a frame holds `session` as "" for a reader who may not see that session. The event
 * notifies nobody.
 */
export const IssueRoleFailedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "IssueRoleFailedEventPayloadSchema",
  () =>
    z
      .strictObject({
        key: z.string(),
        kind: z.enum(ROLE_FAILURE_KINDS),
        role: z.string().regex(STEP_ROLE_PATTERN),
        task: z.string().optional(),
        session: z.string().optional(),
        cause: z.string(),
        detail: z.string().optional(),
        launch: z.number().int().positive(),
        at: z.iso.datetime(),
      })
      .readonly()
);

export type IssueRoleFailedEventPayload = z.output<typeof IssueRoleFailedEventPayloadSchema>;

export const IssueEligibilityChangedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "IssueEligibilityChangedEventPayloadSchema",
  () =>
    z
      .strictObject({
        key: z.string(),
        eligible: z.boolean(),
        unmet_blockers: z.array(z.string()),
      })
      .readonly()
);

export type IssueEligibilityChangedEventPayload = z.output<
  typeof IssueEligibilityChangedEventPayloadSchema
>;

export const IssueDeployedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "IssueDeployedEventPayloadSchema",
  () =>
    z.strictObject({
      repo: z.string(),
      number: z.number().int().positive(),
      run_id: z.number().int().positive(),
      completed_at: z.iso.datetime(),
    })
);

export type IssueDeployedEventPayload = z.output<typeof IssueDeployedEventPayloadSchema>;

export const IssueGitHubReviewSubmittedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "IssueGitHubReviewSubmittedEventPayloadSchema",
  () =>
    z.strictObject({
      repo: z.string(),
      number: z.number().int().positive(),
      repository_id: z.number().int().positive(),
      pull_id: z.number().int().positive(),
      branch: z.string(),
      review_id: z.number().int().positive(),
      review_node_id: z.string().optional(),
      author: z.string(),
      author_id: z.number().int().positive().optional(),
      author_node_id: z.string().optional(),
      author_type: z.string().optional(),
      state: z.enum(["APPROVED", "CHANGES_REQUESTED", "COMMENTED"]),
      body: z.string().optional(),
      body_truncated: z.literal(true).optional(),
      scoped_read: z.literal(true).optional(),
      reviewed_commit: z.string(),
      webhook_head: z.string(),
      webhook_head_at: z.iso.datetime({ offset: true }).optional(),
      current_head: z.string(),
      submitted_at: z.iso.datetime(),
      delivery_id: z.string(),
    })
);

export type IssueGitHubReviewSubmittedEventPayload = z.output<
  typeof IssueGitHubReviewSubmittedEventPayloadSchema
>;

/** The causes an `issue.stopped` notice may carry: envoy's `DispatchStopCauses`. */
export const DISPATCH_STOP_CAUSES = ["backlog", "label_removed", "cancelled"] as const;

/**
 * The payload of `issue.stopped`, the notice Dispatch writes on each open descendant of an issue
 * whose write stops it: a move into backlog, icebox or triage (cause `backlog`), a removal of the
 * legion label, or a close as cancelled. The event is the recipient's own and claims no stop of
 * it; `by` names the stopped issue and `by_seq` the stopping event's own sequence on that issue.
 * `cause` is the originating cause, never "ancestor". `by` and `by_seq` are both absent for a reader
 * who may not know the stopped issue.
 */
export const IssueStoppedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "IssueStoppedEventPayloadSchema",
  () =>
    z
      .strictObject({
        by: z.string().optional(),
        by_seq: z.number().int().positive().optional(),
        cause: z.enum(DISPATCH_STOP_CAUSES),
      })
      .refine(({ by, by_seq }) => (by === undefined) === (by_seq === undefined), {
        message: "by and by_seq are both there or both absent",
      })
);

export type IssueStoppedEventPayload = z.output<typeof IssueStoppedEventPayloadSchema>;

export const DeployRecordedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "DeployRecordedEventPayloadSchema",
  () =>
    z.strictObject({
      repo: z.string(),
      program: z.string(),
      commit: z.string(),
      deployed_at: z.string(),
      source: z.enum(["delivery_run", "route"]),
    })
);
export type DeployRecordedEventPayload = z.output<typeof DeployRecordedEventPayloadSchema>;

export const childStatusEventPayloadFields = /* @__PURE__ */ lazySchema(
  "childStatusEventPayloadFields",
  () => ({
    child_key: z.string(),
    from: z.string(),
    to: z.string(),
  })
);

export const WrittenChildStatusEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenChildStatusEventPayloadSchema",
  () => z.strictObject(childStatusEventPayloadFields).readonly()
);

export type ChildStatusEventPayload = z.output<typeof WrittenChildStatusEventPayloadSchema>;

export const ChildStatusEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ChildStatusEventPayloadSchema",
  () =>
    z.object({
      child_key: childStatusEventPayloadFields.child_key.optional(),
      from: childStatusEventPayloadFields.from.optional(),
      to: childStatusEventPayloadFields.to.optional(),
    })
);

export const ChildEventPayloadSchema = /* @__PURE__ */ lazySchema("ChildEventPayloadSchema", () =>
  z.strictObject({ child_key: z.string() }).readonly()
);

export type ChildEventPayload = z.output<typeof ChildEventPayloadSchema>;

export const CheckResultEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "CheckResultEventPayloadSchema",
  () =>
    z
      .strictObject({
        result_id: z.string(),
        issue: z.string().optional(),
        check_issue: z.string(),
        check_artifact_id: z.string(),
        check_block_id: z.string(),
        check_version: z.number().int(),
        when: CheckWhenSchema,
        verdict: z.enum(["pass", "fail"]).optional(),
        role: z.string().optional(),
        commit_sha: z.string().optional(),
        request_id: z.string().optional(),
        attempt_id: z.string().optional(),
        ran: z.boolean().optional(),
      })
      .readonly()
);

export type CheckResultEventPayload = z.output<typeof CheckResultEventPayloadSchema>;

export const CheckResultRetractedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "CheckResultRetractedEventPayloadSchema",
  () =>
    z
      .strictObject({
        result_id: z.string(),
        issue: z.string().optional(),
        check_issue: z.string(),
        check_block_id: z.string(),
        commit_sha: z.string().optional(),
        reason: z.string().optional(),
      })
      .readonly()
);

export type CheckResultRetractedEventPayload = z.output<
  typeof CheckResultRetractedEventPayloadSchema
>;

export const CHECK_CI_CASES_ENDED = [
  "success",
  "failure",
  "timed_out",
  "action_required",
  "startup_failure",
  "stale",
  "neutral",
  "skipped",
  "cancelled",
  "job_recorded",
] as const;

export const CHECK_CI_CASES_NOT_ENDED = [
  "not_completed",
  "absent",
  "no_head",
  "github_unreadable",
  "read_failed",
  "not_started",
  "ambiguous",
] as const;

export const CheckStateChangedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "CheckStateChangedEventPayloadSchema",
  () =>
    z
      .strictObject({
        issue: z.string(),
        check_artifact_id: z.string().nullable(),
        repo: z.string(),
        head: z.string().regex(COMMIT_ID_PATTERN),
        pull_requests: z.array(z.number().int()),
        checks: z.array(z.string()),
        check: z.string().nullable(),
        check_version: z.number().int().nullable(),
        state: z.enum(["yes", "no", "unknown"]).nullable(),
        reason: z.enum(["", "fail", "no_result", "pass_and_fail", "read_failed"]),
        roles: z.array(z.string()),
        results: z.array(z.string()),
        result_sources: z
          .array(z.strictObject({ project: z.string(), role: z.string() }).readonly())
          .optional(),
        ci_case: z.enum(["", ...CHECK_CI_CASES_ENDED, ...CHECK_CI_CASES_NOT_ENDED]),
        failed_ci_run_ids: z.array(z.number().int().positive()).optional(),
        serial: z.number().int(),
        quiet: z.literal(true).optional(),
      })
      .readonly()
);

export type CheckStateChangedEventPayload = z.output<typeof CheckStateChangedEventPayloadSchema>;

export const NODE_CHANGED_ACTS = [
  "proposed",
  "accepted",
  "edited",
  "rejected",
  "withdrawn",
  "restored",
  "moved",
] as const;

const NODE_CHANGED_STATES = ["proposed", "settled", "gone", "live", "overtaken"] as const;

const NODE_CHANGED_KINDS = ["requirement", "check", "supersession", "ask", "comment"] as const;

export const NodeChangedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "NodeChangedEventPayloadSchema",
  () =>
    z
      .strictObject({
        nodes: z.array(
          z
            .strictObject({
              address: z.string(),
              kind: z.enum(NODE_CHANGED_KINDS),
              text: z.string(),
              text_cut: z.boolean(),
              under: z.string(),
              state_before: z.enum(NODE_CHANGED_STATES).nullable(),
              state_after: z.enum(NODE_CHANGED_STATES),
              act: z.enum(NODE_CHANGED_ACTS),
              author: ActorSchema,
              fields: z.record(z.string(), z.string()).optional(),
              fields_cut: z.boolean().optional(),
              serves: z.array(z.string()).optional(),
            })
            .readonly()
        ),
        by_person: z.boolean(),
      })
      .readonly()
);

export const NodeChangedPageEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "NodeChangedPageEventPayloadSchema",
  () =>
    z
      .strictObject({
        nodes: z.array(
          z.strictObject({ address: z.string(), act: z.enum(NODE_CHANGED_ACTS) }).readonly()
        ),
      })
      .readonly()
);
export type NodeChangedPageEventPayload = z.infer<typeof NodeChangedPageEventPayloadSchema>;

export type NodeChangedEventPayload = z.output<typeof NodeChangedEventPayloadSchema>;

export const InboundNodeChangedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "InboundNodeChangedEventPayloadSchema",
  () =>
    z.object({
      nodes: z
        .array(
          z.object({
            address: z.string().optional(),
            kind: z.string().optional(),
            text: z.string().optional(),
            text_cut: z.boolean().optional(),
            under: z.string().optional(),
            state_before: z.string().nullish(),
            state_after: z.string().optional(),
            act: z.string().optional(),
            author: z.object({ kind: z.string(), id: z.string() }).passthrough().optional(),
            fields: z.record(z.string(), z.string()).optional(),
            fields_cut: z.boolean().optional(),
            serves: z.array(z.string()).optional(),
          })
        )
        .optional(),
      by_person: z.boolean().optional(),
    })
);

export const WrittenIssuePullRequestAttributionEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenIssuePullRequestAttributionEventPayloadSchema",
  () =>
    z
      .strictObject({
        repo: z.string(),
        number: z.number().int(),
        url: z.string(),
        from: z.string().nullable(),
        to: z.string().nullable(),
        source: z.string(),
        reason: z.string().min(1),
      })
      .readonly()
);

export const IssuePullRequestAttributionEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "IssuePullRequestAttributionEventPayloadSchema",
  () =>
    WrittenIssuePullRequestAttributionEventPayloadSchema.unwrap()
      .partial({ reason: true })
      .readonly()
);

export type IssuePullRequestAttributionEventPayload = z.output<
  typeof IssuePullRequestAttributionEventPayloadSchema
>;

export const IssuePullRequestClosedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "IssuePullRequestClosedEventPayloadSchema",
  () =>
    z
      .strictObject({
        repo: z.string(),
        number: z.number().int(),
        url: z.string(),
        rule: z.enum(["done", "backlog", "idle"]),
        status: z.string(),
        since: z.iso.datetime(),
        comment_id: z.number().int(),
        comment_url: z.string(),
      })
      .readonly()
);

export type IssuePullRequestClosedEventPayload = z.output<
  typeof IssuePullRequestClosedEventPayloadSchema
>;
