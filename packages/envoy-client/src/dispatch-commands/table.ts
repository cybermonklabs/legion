import type { dispatchToolSpecs } from "@legion/contracts";
import { answerCommand } from "./answer";
import { apiCommand } from "./api";
import { architectureSourceCommand } from "./architecture-source";
import { askCommand, editAskCommand, openAsksCommand, resolveAskCommand } from "./asks";
import { issueBlockerAddCommand, issueBlockerRemoveCommand } from "./blockers";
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
import {
  architectureSyncCommand,
  projectCommand,
  projectsCommand,
  projectUpdateCommand,
} from "./projects";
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

/** Every command the contract names, so a command added there without a handler here fails to
 *  type-check (`__tests__/dispatch-command-table.test.ts` holds the proof). */
export type DispatchToolName = (typeof dispatchToolSpecs)[number]["name"];

/**
 * What a command's `--dry-run` asks Dispatch after the call's own argument check passed: the
 * question the call asks before it writes, whose answer can refuse the call. The dry run prints
 * the refusal the step returns, and otherwise the arguments; it stores nothing. A command with no
 * step asks Dispatch nothing in its dry run, save a `dispatch result` record, whose dry run runs
 * as the record does (`dryRunAsksDispatch`).
 */
export type DispatchDryRunStep = (context: DryRunContext) => Promise<DryRunVerdict>;

/**
 * One command, whether running it resolves this call's origin, and whether it is a read command.
 * `origin: "none"` is a command that answers on the session's context alone, so no subprocess
 * runs for it; every other command is handed the context `commandContext` builds. `reads: true`
 * is one of the seven read commands that take `--as-of` (dispatch://INFRA-4620): it reads whoami
 * before any other request and is handed what it read (`ReadingContext`).
 * `dryRun` is the command's dry-run step, when it has one. `documentFields` are the command's
 * fields it checks as a Markdown document's text, when it has any. Given inline or read from a file
 * or stdin, such a field's text is refused by `runDispatchCli` as the upload of a Markdown file of
 * the same bytes refuses it, the size first, then the first U+0000 or byte that is not UTF-8
 * (`documentBytesRefusal`): bytes read whether or not they are UTF-8, and a text decoded or given
 * inline in its UTF-8 (`documentFieldRefusal`). A text given in argv holds no U+0000 on any kernel,
 * and Linux holds one argument to MAX_ARG_STRLEN, 32 pages, which is 128 KiB on 4 KiB pages and
 * 2 MiB on 64 KiB pages, so with 4 KiB pages argv carries no text past 1 MiB, and with 64 KiB pages
 * it can. An in-process caller's text can be either on any kernel. Inline text is checked however
 * it is given, so what is refused does not depend on the page size. Any other field read from a
 * file or stdin is no document, and is refused only for bytes that are not UTF-8, at their first
 * U+0000 or byte that is not UTF-8 (`unstorableBytes`).
 * `documentPathField` is the command's field whose value names a local file it uploads, when it
 * has one: `runDispatchCli` reads such a file once where Dispatch stores it as a Markdown
 * document, refuses it as the upload does (`documentFileRead`), and hands the bytes it read to the
 * dry run's step, which does not read the file again, and to the call. A file it cannot read it
 * leaves to the dry run's step and the call, which read it and answer with the read's own error;
 * a FIFO, a device or a socket it does not read, nor does the dry run's step, and the call uploads
 * it unchecked. Both checks run
 * once the flags are read, before the arguments are checked and before anything that needs
 * Dispatch, in the call and its dry run alike.
 * `hostless` marks a command `runDispatchCli` also runs where no host is found (`commandHost`),
 * as a GitHub Actions job or a program a systemd timer starts runs it: it reads Dispatch from the
 * environment alone (`unhostedDispatch`), acts as the session `DISPATCH_SESSION_ID` names, keeps no
 * session's state, and runs every check of its own as it does under a host. `"any session"` runs
 * whether `DISPATCH_SESSION_ID` names a session or not. `"named session"` is a write, whose actor
 * names the session it acts as: Dispatch refuses an actor that names another session than the
 * credential proves (`ACTOR_SESSION_MISMATCH`), so with no session named it refuses to run. Every
 * other command refuses to run with no host.
 */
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

/** A command that acts for the session: it is handed the context whose origin was resolved. */
function acting(run: (context: CommandContext) => Promise<DispatchToolResult>): DispatchCommand {
  return { origin: "resolved", reads: false, run };
}

/** A command that answers from the session alone, resolving no origin. */
function onSession(run: (context: SessionContext) => Promise<DispatchToolResult>): DispatchCommand {
  return { origin: "none", reads: false, run };
}

/** A read command that acts for the session. */
function reading(
  run: (context: ReadingContext<CommandContext>) => Promise<DispatchToolResult>
): DispatchCommand {
  return { origin: "resolved", reads: true, run };
}

/** A read command that answers from the session alone. */
function readingOnSession(
  run: (context: ReadingContext<SessionContext>) => Promise<DispatchToolResult>
): DispatchCommand {
  return { origin: "none", reads: true, run };
}

/** What `dispatch <command>` does, one handler per command the contract names. */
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
  dispatch_search: { ...reading(searchCommand), hostless: "any session" },
  dispatch_project: acting(projectCommand),
  dispatch_projects: acting(projectsCommand),
  dispatch_project_update: acting(projectUpdateCommand),
  dispatch_work_read: { ...acting(workReadCommand), hostless: "any session" },
  dispatch_work_decide: acting(workDecideCommand),
  dispatch_work_delivery_set: acting(workDeliverySetCommand),
  dispatch_work_report: acting(workReportCommand),
  dispatch_work_close: acting(workCloseCommand),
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
  // `content` is the text `dispatch artifact` stores as a Markdown document, and `path` names the
  // file it uploads, which it stores as one when the file is Markdown.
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

/** The tools whose command also runs where no host is found (`DispatchCommand.hostless`), in the
 *  table's order: those `dispatch --help` names as such (`commandsHelp`). */
export const hostlessTools: readonly string[] = Object.entries(dispatchCommands).flatMap(
  ([tool, command]) => (command.hostless === undefined ? [] : [tool])
);
