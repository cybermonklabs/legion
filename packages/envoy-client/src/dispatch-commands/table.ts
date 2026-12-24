import type { dispatchToolSpecs } from "@legion/contracts";
import { answerCommand } from "./answer";
import { apiCommand } from "./api";
import { architectureSourceCommand } from "./architecture-source";
import { askCommand, editAskCommand, openAsksCommand, resolveAskCommand } from "./asks";
import { issueBlockerAddCommand, issueBlockerRemoveCommand } from "./blockers";
import { configCommand } from "./config";
import type {
  CommandContext,
  DispatchToolResult,
  DryRunContext,
  DryRunVerdict,
  ReadingContext,
  SessionContext,
} from "./context";
import {
  acceptSuggestionCommand,
  commentCommand,
  deleteCommentCommand,
  deleteMessageCommand,
  editCommentCommand,
  editMessageCommand,
  followCommand,
  followersCommand,
  messageCommand,
  rejectSuggestionCommand,
  reopenCommentCommand,
  resolveCommentCommand,
  sendToAgentCommand,
  suggestCommand,
  unfollowCommand,
} from "./conversation";
import { defectReportCommand, defectWithdrawCommand } from "./defects";
import { deliveryRankCommand } from "./delivery-rank";
import { deployCommand, deploysCommand } from "./deploy";
import { artifactDeleteCommand, artifactRestoreCommand } from "./document-delete";
import {
  artifactCommand,
  artifactDryRun,
  artifactRenameCommand,
  docEditCommand,
  docReadCommand,
  planApproveCommand,
  requestApprovalCommand,
} from "./documents";
import { engineEventsCommand, engineSnapshotCommand } from "./engine";
import { handoffReadCommand, handoffWriteCommand } from "./handoffs";
import {
  claimCommand,
  issueCommand,
  issuesCommand,
  issueUpdateCommand,
  relatedCommand,
  searchCommand,
} from "./issues";
import { mergeBotShadowCommand } from "./merge-bot-shadow";
import { mergeBotStagingCommand } from "./merge-bot-staging";
import { nextIssueCommand } from "./next-issue";
import { plansCommand } from "./plans";
import { prioritiesCommand } from "./priorities";
import { architectureSyncCommand, projectCommand, projectsCommand } from "./projects";
import { readCommand } from "./read";
import {
  constraintCommand,
  constraintsCommand,
  findingCommand,
  lensCommand,
  lensesCommand,
  pointerCommand,
  premortemConvertCommand,
  proposedCommand,
  riskCommand,
  settleCommand,
  stateCommand,
} from "./reasoning";
import { resultCommand, resultsCommand } from "./result-commands";
import { reviewCommand } from "./reviews";
import { answersCommand, inboxCommand, limitsCommand, whoamiCommand } from "./session";
import { specFormCommand } from "./spec-form";
import { specSourceCommand } from "./spec-source";
import { stepsCommand } from "./steps";
import {
  workCloseCommand,
  workDecideCommand,
  workDeliverySetCommand,
  workReadCommand,
  workReportCommand,
} from "./work";

export type DispatchToolName = (typeof dispatchToolSpecs)[number]["name"];

export type DispatchDryRunStep = (context: DryRunContext) => Promise<DryRunVerdict>;

export type DispatchCommand = (
  | {
      readonly origin: "resolved";
      readonly reads: false;
      readonly run: (context: CommandContext) => Promise<DispatchToolResult>;
    }
  | {
      readonly origin: "none";
      readonly reads: false;
      readonly run: (context: SessionContext) => Promise<DispatchToolResult>;
    }
  | {
      readonly origin: "resolved";
      readonly reads: true;
      readonly run: (context: ReadingContext<CommandContext>) => Promise<DispatchToolResult>;
    }
  | {
      readonly origin: "none";
      readonly reads: true;
      readonly run: (context: ReadingContext<SessionContext>) => Promise<DispatchToolResult>;
    }
) & {
  readonly dryRun?: DispatchDryRunStep;
  readonly documentFields?: readonly string[];
  readonly documentPathField?: string;
  readonly hostless?: "any session" | "named session";
};

function acting(run: (context: CommandContext) => Promise<DispatchToolResult>): DispatchCommand {
  return { origin: "resolved", reads: false, run };
}

function onSession(run: (context: SessionContext) => Promise<DispatchToolResult>): DispatchCommand {
  return { origin: "none", reads: false, run };
}

function reading(
  run: (context: ReadingContext<CommandContext>) => Promise<DispatchToolResult>
): DispatchCommand {
  return { origin: "resolved", reads: true, run };
}

function readingOnSession(
  run: (context: ReadingContext<SessionContext>) => Promise<DispatchToolResult>
): DispatchCommand {
  return { origin: "none", reads: true, run };
}

export const dispatchCommands: Record<DispatchToolName, DispatchCommand> = {
  dispatch_issue: acting(issueCommand),
  dispatch_issue_update: acting(issueUpdateCommand),
  dispatch_issue_blocker_add: acting(issueBlockerAddCommand),
  dispatch_issue_blocker_remove: acting(issueBlockerRemoveCommand),
  dispatch_claim: acting(claimCommand),
  dispatch_issues: acting(issuesCommand),
  dispatch_related: acting(relatedCommand),
  dispatch_next_issue: acting(nextIssueCommand),
  dispatch_delivery_rank: onSession(deliveryRankCommand),
  dispatch_config: acting(configCommand),
  dispatch_search: { ...reading(searchCommand), hostless: "any session" },
  dispatch_project: acting(projectCommand),
  dispatch_projects: acting(projectsCommand),
  dispatch_work_read: { ...acting(workReadCommand), hostless: "any session" },
  dispatch_work_decide: acting(workDecideCommand),
  dispatch_work_delivery_set: acting(workDeliverySetCommand),
  dispatch_work_report: acting(workReportCommand),
  dispatch_work_close: acting(workCloseCommand),
  dispatch_defect_report: acting(defectReportCommand),
  dispatch_defect_withdraw: acting(defectWithdrawCommand),
  dispatch_engine_events: { ...acting(engineEventsCommand), hostless: "any session" },
  dispatch_engine_snapshot: { ...acting(engineSnapshotCommand), hostless: "any session" },
  dispatch_priorities: acting(prioritiesCommand),
  dispatch_architecture_sync: acting(architectureSyncCommand),
  dispatch_architecture_source: acting(architectureSourceCommand),
  dispatch_spec_source: acting(specSourceCommand),
  dispatch_ask: acting(askCommand),
  dispatch_edit_ask: acting(editAskCommand),
  dispatch_resolve_ask: acting(resolveAskCommand),
  dispatch_answer: acting(answerCommand),
  dispatch_follow: acting(followCommand),
  dispatch_unfollow: acting(unfollowCommand),
  dispatch_followers: acting(followersCommand),
  dispatch_open_asks: readingOnSession(openAsksCommand),
  dispatch_comment: acting(commentCommand),
  dispatch_suggest: acting(suggestCommand),
  dispatch_accept_suggestion: acting(acceptSuggestionCommand),
  dispatch_reject_suggestion: acting(rejectSuggestionCommand),
  dispatch_resolve_comment: acting(resolveCommentCommand),
  dispatch_reopen_comment: acting(reopenCommentCommand),
  dispatch_edit_comment: acting(editCommentCommand),
  dispatch_delete_comment: acting(deleteCommentCommand),
  dispatch_edit_message: acting(editMessageCommand),
  dispatch_delete_message: acting(deleteMessageCommand),
  dispatch_message: acting(messageCommand),
  dispatch_send_to_agent: acting(sendToAgentCommand),
  dispatch_doc_edit: { ...acting(docEditCommand), hostless: "named session" },
  dispatch_doc_read: reading(docReadCommand),
  dispatch_spec_form: acting(specFormCommand),
  dispatch_request_approval: acting(requestApprovalCommand),
  dispatch_plan_approve: acting(planApproveCommand),
  dispatch_review: acting(reviewCommand),
  dispatch_result: acting(resultCommand),
  dispatch_results: reading(resultsCommand),
  dispatch_deploy: acting(deployCommand),
  dispatch_deploys: acting(deploysCommand),
  dispatch_merge_bot_shadow: onSession(mergeBotShadowCommand),
  dispatch_merge_bot_staging: acting(mergeBotStagingCommand),
  dispatch_artifact: {
    ...acting(artifactCommand),
    dryRun: artifactDryRun,
    documentFields: ["content"],
    documentPathField: "path",
    hostless: "named session",
  },
  dispatch_artifact_delete: acting(artifactDeleteCommand),
  dispatch_artifact_restore: acting(artifactRestoreCommand),
  dispatch_artifact_rename: acting(artifactRenameCommand),
  dispatch_handoff_write: acting(handoffWriteCommand),
  dispatch_handoff_read: acting(handoffReadCommand),
  dispatch_steps: acting(stepsCommand),
  dispatch_plans: acting(plansCommand),
  dispatch_read: { ...reading(readCommand), hostless: "any session" },
  dispatch_answers: readingOnSession(answersCommand),
  dispatch_whoami: { ...onSession(whoamiCommand), hostless: "any session" },
  dispatch_limits: onSession(limitsCommand),
  dispatch_api: { ...onSession(apiCommand), hostless: "any session" },
  dispatch_inbox: readingOnSession(inboxCommand),
  dispatch_lens: acting(lensCommand),
  dispatch_finding: acting(findingCommand),
  dispatch_risk: acting(riskCommand),
  dispatch_constraint: acting(constraintCommand),
  dispatch_constraints: acting(constraintsCommand),
  dispatch_pointer: acting(pointerCommand),
  dispatch_lenses: onSession(lensesCommand),
  dispatch_state: acting(stateCommand),
  dispatch_settle: acting(settleCommand),
  dispatch_proposed: acting(proposedCommand),
  dispatch_premortem_convert: acting(premortemConvertCommand),
};

export const hostlessTools: readonly string[] = Object.entries(dispatchCommands).flatMap(
  ([tool, command]) => (command.hostless === undefined ? [] : [tool])
);
