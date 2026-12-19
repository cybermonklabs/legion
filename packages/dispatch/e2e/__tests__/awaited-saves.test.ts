import { describe, expect, test } from "bun:test";
import { appendFileSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, relative, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import type { Route } from "@playwright/test";
import * as ts from "typescript";

import { AWAITED_SAVE_ROWS, type AwaitedSaveRow, type IssuePageKind } from "../awaited-saves";
import {
  failedRequestsSince,
  resetTurn,
  type TurnResetPage,
} from "../backlink-count-awaited-reset";
import { accessLinesSince, serverLogOffset } from "../backlink-count-pages-helpers";

const PACKAGE_ROOT = resolve(import.meta.dir, "../..");
const WEB_SRC = join(PACKAGE_ROOT, "web/src");
const CLIENT_FILE = join(WEB_SRC, "api/client.ts");
const TSCONFIG_PATH = join(PACKAGE_ROOT, "web/tsconfig.app.json");

const PAGE_ROOTS: Readonly<Record<IssuePageKind, string>> = {
  new: join(WEB_SRC, "features/issue-page/IssueOutlinePage.tsx"),
  today: join(WEB_SRC, "features/issue/IssuePage.tsx"),
};

interface ApiWriteMethod {
  readonly bodyParamIndex?: number | undefined;
  readonly routes: readonly string[];
}

interface RequestBuilderInfo {
  readonly bodyParamIndex?: number | undefined;
  readonly route: string;
}

export interface DiscoveredWriteSite {
  readonly bodyKeys: string;
  readonly callee: string;
  readonly enclosing: string;
  readonly file: string;
  readonly id: string;
  readonly kind: "api" | "request";
  readonly line: number;
  readonly pages: readonly IssuePageKind[];
  readonly route: string;
}

interface ClassifiedWriteSite {
  readonly countChanging: boolean;
  /** Row id in `AWAITED_SAVE_ROWS` when `countChanging` is true and the act is awaited on a page. */
  readonly rowId?: string;
  /** Pages for which `rowId` must cover this site (defaults to the site's reachable pages). */
  readonly requiredPages?: readonly IssuePageKind[];
  /** Explicit exclusion reason when `countChanging` is true and the site is excluded from timing. */
  readonly exclusion?: string;
  /** Why this site changes a backlink count or does not. */
  readonly reason: string;
}

/**
 * Every write site reachable from today's issue page (`features/issue/IssuePage.tsx`) or the new
 * issue page (`features/issue-page/IssueOutlinePage.tsx`).
 *
 * A write site is either a direct call of a non-GET method on `DispatchApiClient` (read from
 * `web/src/api/client.ts`) or a call whose return type the TypeScript checker gives as
 * `WriteRequest<...>`. Keyed by `<file>#<enclosing>|<calleeOrRequest>|<routeOrBuilder>|<bodyKeys>`.
 */
const WRITE_SITE_INVENTORY: Readonly<Record<string, ClassifiedWriteSite>> = {
  // Artifacts: upload, rename, remove, versions, rebuild
  "features/artifacts/ArtifactUpload.tsx#uploadFile|api.uploadArtifact|POST /api/v1/agents/{session_id}/artifacts | POST /api/v1/issues/{key}/artifacts | POST /api/v1/projects/{key}/artifacts|<none>":
    {
      countChanging: true,
      reason: "Uploading an artifact inserts an artifacts row (attached_to) and parses links.",
      rowId: "paste-or-drop-file",
    },
  "features/artifacts/CreateDocument.tsx#useDocumentCreate|api.uploadArtifact|POST /api/v1/agents/{session_id}/artifacts | POST /api/v1/issues/{key}/artifacts | POST /api/v1/projects/{key}/artifacts|<none>":
    {
      countChanging: true,
      reason: "Creating a new document inserts an artifacts row owned by the issue.",
      rowId: "new-document-or-upload",
    },
  "features/artifacts/DocumentWayBack.tsx#CorrectTitle|api.renameArtifact|PATCH /api/v1/artifacts/{id}|name":
    {
      countChanging: false,
      reason:
        "PATCH /api/v1/artifacts/{id} updates only artifacts.name; the count reads id, ref_key, and issue_key.",
    },
  "features/artifacts/DocumentWayBack.tsx#RemoveDocument|api.deleteArtifact|DELETE /api/v1/artifacts/{id}|<none>":
    {
      countChanging: false,
      reason:
        "Deleting a document writes its artifact_deletions mark and resolves its open asks, and keeps every row; the count reads neither the mark nor an ask's status.",
    },
  "features/artifacts/DocumentWayBack.tsx#RestoreDocument|api.restoreArtifact|POST /api/v1/artifacts/{id}/restores|<none>":
    {
      countChanging: false,
      reason:
        "Restoring a document clears its artifact_deletions mark and reopens the asks its delete resolved; the count reads neither the mark nor an ask's status.",
    },
  "features/doc/ProofDocument.tsx#ProofDocument|api.createArtifactVersion|POST /api/v1/artifacts/{id}/versions|summary":
    {
      countChanging: true,
      reason:
        "Naming a version writes document blocks and refs; the new-version control is mounted on today's page.",
      requiredPages: ["today"],
      rowId: "new-version-or-rebuild",
    },
  "features/doc/ProofDocument.tsx#ProofDocument|api.rebuildArtifact|POST /api/v1/artifacts/{id}/rebuild|<none>":
    {
      countChanging: true,
      reason:
        "Rebuilding a document rewrites document_blocks and block_refs; the rebuild control is mounted on today's page.",
      requiredPages: ["today"],
      rowId: "new-version-or-rebuild",
    },

  // Asks: answer, decline, clarify, reply, hand on, followers
  "features/inbox/useAskAnswerForm.ts#useAskAnswerForm|api.answerAsk|POST /api/v1/asks/{id}/answer|<dynamic>":
    {
      countChanging: true,
      reason: "Answering an ask indexes citations in the answer into refs and ask_block_refs.",
      rowId: "answer-decline-clarify-ask",
    },
  "features/ask-body/DeclineControl.tsx#DeclineControl|request|POST /api/v1/asks/{id}/decline|<dynamic>":
    {
      countChanging: true,
      reason:
        "Declining an ask with a note indexes citations in the note into refs and ask blocks.",
      rowId: "answer-decline-clarify-ask",
    },
  "features/inbox/useAskAnswerForm.ts#useAskAnswerForm|request|POST /api/v1/asks/{id}/answer|<dynamic>":
    {
      countChanging: true,
      reason: "The answer request indexes citations in the answer into refs and ask_block_refs.",
      rowId: "answer-decline-clarify-ask",
    },
  "features/inbox/AskThread.tsx#AskReplyComposer|request|builder:askCommentRequest|<dynamic>": {
    countChanging: true,
    reason: "Replying to an issue ask creates a comment whose body can cite an issue.",
    rowId: "post-citing-item",
  },
  "features/inbox/ask-comment.ts#askCommentRequest|request|POST /api/v1/artifacts/{id}/comments|<dynamic>":
    {
      countChanging: true,
      reason:
        "Ask back on an open document ask and Reply on an answered one post a comment on the ask's document whose body can cite an issue.",
      rowId: "answer-decline-clarify-ask",
    },
  "features/inbox/ask-comment.ts#askCommentRequest|request|POST /api/v1/issues/{key}/comments|<dynamic>":
    {
      countChanging: true,
      reason: "Ask back and Reply on an issue ask post a comment whose body can cite an issue.",
      rowId: "answer-decline-clarify-ask",
    },
  "features/inbox/useAskAnswerForm.ts#useAskAnswerForm|request|builder:askCommentRequest|<dynamic>":
    {
      countChanging: true,
      reason: "Clarifying an ask posts a comment whose body can cite an issue.",
      rowId: "answer-decline-clarify-ask",
    },
  "features/inbox/useAskSnooze.tsx#useAskSnoozeWrites|request|DELETE /api/v1/me/asks/{id}/snooze|<none>":
    {
      countChanging: false,
      reason:
        "Un-snoozing removes the viewer's user_ask_snooze row and appends user_state.updated, not any relation read by the backlink count.",
    },
  "features/inbox/useAskSnooze.tsx#useAskSnoozeWrites|request|PUT /api/v1/me/asks/{id}/snooze|<none>":
    {
      countChanging: false,
      reason:
        "Snoozing upserts the viewer's user_ask_snooze row and appends user_state.updated, not any relation read by the backlink count.",
    },
  "features/inbox/useAskSnooze.tsx#useAskSnoozeMany|request|PUT /api/v1/me/asks/{id}/snooze|<none>":
    {
      countChanging: false,
      reason:
        "Bulk snoozing upserts the viewer's user_ask_snooze row for each ask and appends user_state.updated, not any relation read by the backlink count.",
    },
  "features/inbox/useAskHandOn.ts#handOnWrite|request|PUT /api/v1/asks/{id}/asked-of|<none>": {
    countChanging: false,
    reason: "Reassigning an ask's asked_of writes no relation read by the backlink count.",
  },
  "features/inbox/AskRecipients.tsx#removeAskFollower|api.removeAskFollower|DELETE /api/v1/asks/{id}/followers/{session_id}|<none>":
    {
      countChanging: false,
      reason: "Removing an ask follower writes no relation read by the backlink count.",
    },
  "features/inbox/AskRecipients.tsx#ownerSubscription|api.unsubscribeIssueSession|DELETE /api/v1/issues/{key}/subscribers/{session_id}|<none>":
    {
      countChanging: false,
      reason:
        "Unsubscribing a session from an issue writes no relation read by the backlink count.",
    },
  "features/inbox/AskRecipients.tsx#ownerSubscription|api.unsubscribeArtifactSession|DELETE /api/v1/artifacts/{id}/subscribers/{session_id}|<none>":
    {
      countChanging: false,
      reason:
        "Unsubscribing a session from an artifact writes no relation read by the backlink count.",
    },
  "features/inbox/define-write.ts#defineAttempt|api.defineWords|POST /api/v1/definitions|words,<dynamic>":
    {
      countChanging: false,
      reason:
        "POST /api/v1/definitions writes the person's definition and their Define use (the definitions and word_questions tables) and appends no event, node, tuple or reference the backlink count reads.",
    },

  // Conversation, composers, messages, comment edits
  "features/conversation/ConversationCards.tsx#ConversationReply|api.createMessageDelivery|POST /api/v1/messages/{id}/deliveries|<none>":
    {
      countChanging: false,
      reason: "Delivering a message to a session writes deliveries, not any counted relation.",
    },
  "features/conversation/ConversationCards.tsx#CommentTurn|api.createCommentDelivery|POST /api/v1/comments/{id}/deliveries|<none>":
    {
      countChanging: false,
      reason: "Delivering a comment to a session writes deliveries, not any counted relation.",
    },
  "features/conversation/ConversationCards.tsx#TargetedMessageTurn|api.createMessageDelivery|POST /api/v1/messages/{id}/deliveries|<none>":
    {
      countChanging: false,
      reason: "Delivering a message to a session writes deliveries, not any counted relation.",
    },
  "features/conversation/ConversationTab.tsx#ConversationTab|request|PUT /api/v1/me/issues/{key}/state|last_read_seq":
    {
      countChanging: false,
      reason:
        "Updating the viewer's read cursor writes user_issue_state, not any counted relation.",
    },
  "features/conversation/send-request.ts#commentEditRequest|request|PUT /api/v2/comments/{id}/body|<dynamic>":
    {
      countChanging: true,
      reason: "Saving an edited comment reindexes its citations in refs and comment_block_refs.",
      rowId: "edit-comment-citation",
    },
  "features/conversation/send-request.ts#sendAttempt|request|builder:commentEditRequest|<dynamic>":
    {
      countChanging: true,
      reason: "An edited send builds the guarded comment-body request from its press.",
      rowId: "edit-comment-citation",
    },
  "features/conversation/held-sends.ts#send|request|builder:commentEditRequest|<dynamic>": {
    countChanging: true,
    reason: "A held edited send builds the same guarded comment-body request from its saved draft.",
    rowId: "edit-comment-citation",
  },
  "features/conversation/send-request.ts#attempt|api.createAsk|POST /api/v1/issues/{key}/asks|<dynamic>":
    {
      countChanging: true,
      reason: "Posting an ask indexes citations in its question into refs and ask_block_refs.",
      rowId: "post-citing-item",
    },
  "features/conversation/send-request.ts#attempt|api.createArtifactAsk|POST /api/v1/artifacts/{id}/asks|<dynamic>":
    {
      countChanging: true,
      reason:
        "Posting a document ask indexes citations in its question into refs and ask_block_refs.",
      rowId: "post-citing-item",
    },
  "features/conversation/send-request.ts#attempt|api.createMessage|POST /api/v1/issues/{key}/messages|body,delivery,in_reply_to,target":
    {
      countChanging: true,
      reason: "Posting a message indexes citations in its body into refs and message_block_refs.",
      rowId: "post-citing-item",
    },
  "features/conversation/send-request.ts#attempt|api.createComment|POST /api/v1/issues/{key}/comments|<dynamic>":
    {
      countChanging: true,
      reason:
        "Posting a comment, reply or suggestion indexes citations in refs and comment_block_refs.",
      rowId: "post-citing-item",
    },
  "features/conversation/send-request.ts#attempt|api.createArtifactComment|POST /api/v1/artifacts/{id}/comments|<dynamic>":
    {
      countChanging: true,
      reason:
        "Posting an anchored comment or suggestion indexes citations in refs and comment_block_refs.",
      rowId: "post-citing-item",
    },
  "features/conversation/send-request.ts#sendAttempt|api.createAgentMessage|POST /api/v1/agents/{session_id}/messages|<dynamic>":
    {
      countChanging: false,
      reason:
        "Shared helper for direct agent-session messages on the Agents page; unreachable as an issue-page user action.",
    },
  "features/issue-page/threads/MessageBox.tsx#MessageBox|api.createMessage|POST /api/v1/issues/{key}/messages|<dynamic>":
    {
      countChanging: true,
      reason: "Starting a new message thread on the new page indexes citations in its body.",
      rowId: "new-message-thread",
    },

  // Decisions and approval reviews
  "features/decision-card/useDecisionWrites.ts#useDecisionWrites|api.keepDecision|POST /api/v1/artifacts/{id}/blocks/{block_id}/keep|<none>":
    {
      countChanging: false,
      reason: "Keep writes no relation of the backlink count (explicitly left out in section 6).",
    },
  "features/decision-card/change-anchor.ts#changeWrite|request|POST /api/v1/issues/{key}/comments|<dynamic>":
    {
      countChanging: true,
      reason: "Changing a decision by comment posts a comment that can cite an issue.",
      rowId: "change-decision-by-comment",
    },
  "features/issue-page/DecisionActions.tsx#DecisionControls|api.keepDecision|POST /api/v1/artifacts/{id}/blocks/{block_id}/keep|<none>":
    {
      countChanging: false,
      reason: "Keep writes no relation of the backlink count (explicitly left out in section 6).",
    },
  "features/doc/ApprovalChip.tsx#ApprovalChip|request|POST /api/v1/artifacts/{id}/reviews|<dynamic>":
    {
      countChanging: true,
      reason:
        "Requesting changes closes the open approval ask with the review reason as its answer, indexing citations in refs and ask_block_refs.",
      rowId: "request-changes-approval",
    },

  // Document read marks, thread read marks, issue read marks, pins, deliveries
  "features/doc/spec-marks.ts#useSpecMarks|request|PUT /api/v1/me/documents/{id}/read|<none>": {
    countChanging: false,
    reason: "Recording a document read version writes user read state, not any counted relation.",
  },
  "features/issue-page/FocusedNodeFacts.tsx#ItemControls|api.createCommentDelivery|POST /api/v1/comments/{id}/deliveries|<none>":
    {
      countChanging: false,
      reason: "Delivering a comment writes deliveries, not any counted relation.",
    },
  "features/issue-page/FocusedNodeFacts.tsx#ItemControls|api.createMessageDelivery|POST /api/v1/messages/{id}/deliveries|<none>":
    {
      countChanging: false,
      reason: "Delivering a message writes deliveries, not any counted relation.",
    },
  "features/issue-page/IssueReadMark.tsx#IssueReadMark|request|PUT /api/v1/me/issues/{key}/state|last_read_seq":
    {
      countChanging: false,
      reason: "Updating the viewer's read mark writes user_issue_state, not any counted relation.",
    },
  "features/threads/useMarkThreadRead.ts#useMarkThreadRead|request|PUT /api/v1/me/threads/{id}/read|<none>":
    {
      countChanging: false,
      reason: "Marking a thread read writes user_threads, not any counted relation.",
    },
  "features/issue/pin-write.ts#pinAttempt|api.putIssueState|PUT /api/v1/me/issues/{key}/state|dismissed,seq":
    {
      countChanging: false,
      reason: "Pinning or dismissing items writes user_issue_state, not any counted relation.",
    },

  // Issue fields: blocked_by, parent_key, status-change, claims, labels, components, picks, priorities
  "features/issue-page/useIssueBlockedBy.ts#useIssueBlockedBy|request|PATCH /api/v1/issues/{key}|blocked_by":
    {
      countChanging: true,
      reason:
        "Saving blocked_by writes issue_links (kind = 'blocked_by'), changing the target issue's backlink count.",
      rowId: "save-blocked-by",
    },
  "features/issue-page/useIssueHeaderWrites.ts#useIssueHeaderWrites|api.releaseIssueClaim|DELETE /api/v1/issues/{key}/claim|<none>":
    {
      countChanging: false,
      reason: "Releasing an issue claim writes no relation read by the backlink count.",
    },
  "features/issue-page/useIssueHeaderWrites.ts#useIssueHeaderWrites|request|PATCH /api/v1/issues/{key}|<dynamic>":
    {
      countChanging: true,
      reason:
        "IssueHeaderWrites sends IssueUpdateInput on PATCH /api/v1/issues/{key}, which includes parent_key (changes issues.parent_key).",
      rowId: "set-or-clear-parent",
    },
  "features/issue-page/useIssueHeaderWrites.ts#useIssueHeaderWrites|request|PATCH /api/v1/issues/{key}|labels":
    {
      countChanging: false,
      reason: "Updating issues.labels touches no column of issues read by the backlink count.",
    },
  "features/issue-page/useIssueHeaderWrites.ts#useIssueHeaderWrites|api.putIssueState|PUT /api/v1/me/issues/{key}/state|pinned":
    {
      countChanging: false,
      reason: "Pinning an issue writes user_issue_state, not any counted relation.",
    },
  "features/issue-page/useIssueSubscribers.ts#useIssueSubscribers|api.unsubscribeIssueSession|DELETE /api/v1/issues/{key}/subscribers/{session_id}|<none>":
    {
      countChanging: false,
      reason: "Unsubscribing a session writes no relation read by the backlink count.",
    },
  "features/issue/IssueHeader.tsx#IssueHeader|api.unsubscribeIssueSession|DELETE /api/v1/issues/{key}/subscribers/{session_id}|<none>":
    {
      countChanging: false,
      reason: "Unsubscribing a session writes no relation read by the backlink count.",
    },
  "features/issue/IssueHeader.tsx#IssueHeader|api.releaseIssueClaim|DELETE /api/v1/issues/{key}/claim|<none>":
    {
      countChanging: false,
      reason: "Releasing an issue claim writes no relation read by the backlink count.",
    },
  "features/issue/IssueHeader.tsx#IssueHeader|request|PATCH /api/v1/issues/{key}|<dynamic>": {
    countChanging: true,
    reason:
      "IssueHeader sends IssueUpdateInput on PATCH /api/v1/issues/{key}, which includes parent_key (changes issues.parent_key).",
    rowId: "set-or-clear-parent",
  },
  "features/issue/IssueHeader.tsx#IssueHeader|request|PATCH /api/v1/issues/{key}|labels": {
    countChanging: false,
    reason: "Updating issues.labels touches no column of issues read by the backlink count.",
  },
  "features/issue/IssueHeader.tsx#IssueHeader|api.putIssueState|PUT /api/v1/me/issues/{key}/state|pinned":
    {
      countChanging: false,
      reason: "Pinning an issue writes user_issue_state, not any counted relation.",
    },
  "features/issue/issue-field-writes.ts#pickRequest|request|PATCH /api/v1/issues/{key}|assignee": {
    countChanging: false,
    reason: "Updating issues.assignee touches no column read by the backlink count.",
  },
  "features/issue/issue-field-writes.ts#pickRequest|request|PATCH /api/v1/issues/{key}|due_date": {
    countChanging: false,
    reason: "Updating issues.due_date touches no column read by the backlink count.",
  },
  "features/issue/issue-field-writes.ts#pickRequest|request|PATCH /api/v1/issues/{key}|priority": {
    countChanging: false,
    reason: "Updating issues.priority touches no column read by the backlink count.",
  },
  "features/issue/issue-field-writes.ts#pickRequest|request|PATCH /api/v1/issues/{key}|repo": {
    countChanging: false,
    reason: "Updating issues.repo touches no column read by the backlink count.",
  },
  "features/issue/useIssueFieldWrite.ts#useIssueFieldWrite|request|builder:pickRequest|<dynamic>": {
    countChanging: true,
    exclusion:
      "pickRequest builds PATCH /api/v1/issues/{key} with dynamic body keys at the call site, but its own implementation only ever sends assignee, priority, or repo (classified above), none of which changes a backlink count.",
    reason:
      "Builder returns WriteRequest<Issue> on PATCH /api/v1/issues/{key}, whose route body allows parent_key/blocked_by, so it is tracked conservatively and excluded by pickRequest's closed field set.",
  },
  "features/issue/issue-field-writes.ts#pickIn|request|builder:writes.requestOf|<dynamic>": {
    countChanging: true,
    exclusion:
      "Generic queue-lookup wrapper over pickRequest (assignee, priority, repo only); introduces no new write payload.",
    reason:
      "Calls the write kind's requestOf builder for IssueFieldPick (PATCH /api/v1/issues/{key} restricted to assignee/priority/repo).",
  },
  "features/issue/useIssueComponents.ts#useIssueComponents|request|PATCH /api/v1/issues/{key}|components":
    {
      countChanging: false,
      reason: "Updating issues.components touches no column read by the backlink count.",
    },
  "features/priorities/IssuePriorityLine.tsx#IssuePriorityLine|request|PATCH /api/v1/issues/{key}|<dynamic>":
    {
      countChanging: true,
      exclusion:
        "Parameter type at this site is strictly { advances: string[]; advances_revision: number }, which writes priority relations and touches neither issues.parent_key nor issue_links.",
      reason:
        "Calls issuePatchRequest with a non-literal input on PATCH /api/v1/issues/{key}; excluded because its narrowed type writes only advances/advances_revision.",
    },
  "features/issue/parent-status/useParentStatusMove.ts#dryRunStatusChange|api.send|<WriteRequest>|<none>":
    {
      countChanging: false,
      reason: "Dry-run preview (dry_run: true) writes nothing to the database.",
    },
  "features/issue/parent-status/useParentStatusMove.ts#dryRunStatusChange|request|POST /api/v1/issues/{key}/status-change|dry_run,<dynamic>":
    {
      countChanging: false,
      reason: "Dry-run preview (dry_run: true) writes nothing to the database.",
    },
  "features/issue/parent-status/useParentStatusMove.ts#useParentStatusMove|request|POST /api/v1/issues/{key}/status-change|<dynamic>":
    {
      countChanging: true,
      reason:
        "POST /api/v1/issues/{key}/status-change with unlink_children clears children's parent_key, changing the parent's backlink count.",
      rowId: "status-move-unlinks-children",
    },

  // Margin comment actions & edits
  "features/margin/useCommentActionQueue.ts#submitCommentAction|api.acceptComment|POST /api/v1/comments/{id}/accept|<none>":
    {
      countChanging: true,
      reason: "Accepting a suggestion modifies the document text and its parsed block links.",
      rowId: "accept-suggestion",
    },
  "features/margin/useCommentActionQueue.ts#submitCommentAction|api.rejectComment|POST /api/v1/comments/{id}/reject|<none>":
    {
      countChanging: true,
      reason:
        "Rejecting a suggestion removes its inserted text and any citation link that insert held.",
      rowId: "reject-suggestion",
    },
  "features/margin/useCommentActionQueue.ts#submitCommentAction|api.reopenComment|POST /api/v1/comments/{id}/reopen|<none>":
    {
      countChanging: false,
      reason: "Reopening a comment updates comment state only; writes no counted relation.",
    },
  "features/margin/useCommentActionQueue.ts#submitCommentAction|api.resolveComment|POST /api/v1/comments/{id}/resolve|<none>":
    {
      countChanging: false,
      reason: "Resolving a comment updates comment state only; writes no counted relation.",
    },

  // Architecture source settings (imported by architecture views reachable from issue pages)
  "features/settings/ArchitectureSourcesSection.tsx#ArchitectureSourcesSection|api.putArchitectureSource|PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo}|branch":
    {
      countChanging: false,
      reason: "Writes architecture_sources, not any relation read by the backlink count.",
    },
  "features/settings/ArchitectureSourcesSection.tsx#ArchitectureSourcesSection|api.deleteArchitectureSource|DELETE /api/v1/projects/{key}/architecture-sources/{owner}/{repo}|<none>":
    {
      countChanging: false,
      reason: "Deletes from architecture_sources, not any relation read by the backlink count.",
    },
  "features/settings/ArchitectureSourcesSection.tsx#ArchitectureSourcesSection|api.syncArchitectureSource|POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync|<none>":
    {
      countChanging: false,
      reason: "Triggers architecture source sync, writing no relation read by the backlink count.",
    },

  // Generic transport/queue wrappers (execute WriteRequest objects built at classified sites above)
  "features/conversation/send-request.ts#editAttempt|api.saveCommentBody|<WriteRequest>|<none>": {
    countChanging: false,
    reason:
      "Sends the guarded request already classified at commentEditRequest without changing it.",
  },
  "features/inbox/outstanding-answers.ts#outstandingAnswerWrite|request|builder:surfaceOf(press).request|<dynamic>":
    {
      countChanging: false,
      reason:
        "Forwards the press surface's request builder, classified at the answer, decline or reply.",
    },
  "features/inbox/outstanding-answers.ts#outstandingAnswerWrite|api.send|<WriteRequest>|<none>": {
    countChanging: false,
    reason: "Transports the press surface's already classified request without changing its body.",
  },
  "features/inbox/outstanding-answers.ts#outstandingAnswerWrite|request|builder:surface.request|<dynamic>":
    {
      countChanging: false,
      reason:
        "Builds the same surface request for transport; its payload builder is classified above.",
    },
  "features/inbox/outstanding-answers.ts#useOutstandingAnswerWrites|request|builder:made.get(entry.press)?.current.request|<dynamic>":
    {
      countChanging: false,
      reason: "Reads a kept press's request method to draw its state; it sends no request.",
    },
  "features/writes/useKeyedWrite.ts#useSubjectWrites|request|builder:writes.requestOf|<dynamic>": {
    countChanging: false,
    reason: "Looks up a kept request to draw pending or refused state; it sends no request.",
  },
  "features/conversation/held-sends.ts#<top-level>|api.send|<WriteRequest>|<none>": {
    countChanging: false,
    reason: "Transport wrapper that replays a WriteRequest already classified at its builder site.",
  },
  "features/conversation/held-sends.ts#send|request|builder:this.#writes.requestOf|<dynamic>": {
    countChanging: false,
    reason:
      "Inbox Compose's retry resends the WriteRequest an earlier send built, which its builder site classifies.",
  },
  "features/writes/useKeyedWrite.ts#useKeyedWrite|request|builder:request|<dynamic>": {
    countChanging: false,
    reason:
      "Generic hook forwarding the caller's request builder, which is classified at each caller site.",
  },
  "features/writes/useSendMarkOnce.ts#useSendMarkOnce|request|builder:latest.current.request|<dynamic>":
    {
      countChanging: false,
      reason:
        "Generic hook forwarding the caller's request builder, which is classified at each caller site.",
    },
  "features/writes/write-store.ts#run|api.send|<WriteRequest>|<none>": {
    countChanging: false,
    reason:
      "Central write-store dispatcher sending WriteRequest objects classified at their builder sites.",
  },
  "features/writes/write-store.ts#claimUnsent|api.send|<WriteRequest>|<none>": {
    countChanging: false,
    reason:
      "Write-store resume dispatcher sending WriteRequest objects classified at their builder sites.",
  },
  "features/writes/write-store.ts#<top-level>|request|builder:requestFrom|<dynamic>": {
    countChanging: false,
    reason:
      "Write-store persistence adapter restoring a WriteRequest already classified at its kind's builder.",
  },
  "features/writes/write-store.ts#<top-level>|api.send|<WriteRequest>|<none>": {
    countChanging: false,
    reason:
      "Write-store persistence dispatcher sending WriteRequest objects classified at their builder sites.",
  },
};

function createWebProgram(): ts.Program {
  const configFile = ts.readConfigFile(TSCONFIG_PATH, ts.sys.readFile);
  if (configFile.error !== undefined) {
    throw new Error(ts.flattenDiagnosticMessageText(configFile.error.messageText, "\n"));
  }
  const parsed = ts.parseJsonConfigFileContent(
    configFile.config,
    ts.sys,
    join(PACKAGE_ROOT, "web")
  );
  const rootFiles = parsed.fileNames.filter((file) => {
    const rel = relative(WEB_SRC, file);
    return (
      !rel.startsWith("..") &&
      !/\.(test|spec)\.tsx?$/.test(rel) &&
      !rel.includes("__tests__/") &&
      !rel.endsWith("-fixture.ts") &&
      !rel.endsWith("-fixture.tsx")
    );
  });
  return ts.createProgram(rootFiles, parsed.options);
}

function unwrapExpr(expr: ts.Expression): ts.Expression {
  let current = expr;
  while (
    ts.isParenthesizedExpression(current) ||
    ts.isAsExpression(current) ||
    ts.isSatisfiesExpression(current) ||
    ts.isNonNullExpression(current)
  ) {
    current = current.expression;
  }
  return current;
}

function stringLiteralText(node: ts.Expression | undefined): string | undefined {
  if (node === undefined) return undefined;
  const unwrapped = unwrapExpr(node);
  if (ts.isStringLiteral(unwrapped) || ts.isNoSubstitutionTemplateLiteral(unwrapped)) {
    return unwrapped.text;
  }
  return undefined;
}

/** The route pattern a client call's argument names: a string literal as written, else the one
 *  string literal type the checker gives the argument, as a `const` read from an `as const`
 *  object has (`const route = DISPATCH_TIMING_POST_ROUTES.issueComments`). */
function routePatternText(
  checker: ts.TypeChecker,
  node: ts.Expression | undefined
): string | undefined {
  if (node === undefined) return undefined;
  const literal = stringLiteralText(node);
  if (literal !== undefined) return literal;
  const type = checker.getTypeAtLocation(unwrapExpr(node));
  return type.isStringLiteral() ? type.value : undefined;
}

function collectObjectKeys(expr: ts.Expression, out: Set<string>): boolean {
  const unwrapped = unwrapExpr(expr);
  if (!ts.isObjectLiteralExpression(unwrapped)) {
    return false;
  }
  let allStatic = true;
  for (const prop of unwrapped.properties) {
    if (ts.isPropertyAssignment(prop) || ts.isShorthandPropertyAssignment(prop)) {
      if (ts.isIdentifier(prop.name) || ts.isStringLiteral(prop.name)) {
        out.add(prop.name.text);
      } else {
        allStatic = false;
      }
    } else if (ts.isMethodDeclaration(prop) && ts.isIdentifier(prop.name)) {
      out.add(prop.name.text);
    } else if (ts.isSpreadAssignment(prop)) {
      const spread = unwrapExpr(prop.expression);
      if (ts.isConditionalExpression(spread)) {
        const leftOk = collectObjectKeys(spread.whenTrue, out);
        const rightOk = collectObjectKeys(spread.whenFalse, out);
        if (!leftOk || !rightOk) allStatic = false;
      } else {
        allStatic = false;
      }
    }
  }
  return allStatic;
}

function extractBodyKeys(expr: ts.Expression | undefined): string {
  if (expr === undefined) return "<none>";
  const unwrapped = unwrapExpr(expr);
  if (ts.isIdentifier(unwrapped) && unwrapped.text === "undefined") {
    return "<none>";
  }
  const keys = new Set<string>();
  const allStatic = collectObjectKeys(unwrapped, keys);
  if (allStatic) {
    if (keys.size === 0) return "<empty>";
    return [...keys].sort().join(",");
  }
  if (keys.size > 0) {
    return `${[...keys].sort().join(",")},<dynamic>`;
  }
  return "<dynamic>";
}

function enclosingName(node: ts.Node): string {
  for (
    let current: ts.Node | undefined = node.parent;
    current !== undefined;
    current = current.parent
  ) {
    if (ts.isFunctionDeclaration(current) && current.name !== undefined) {
      return current.name.text;
    }
    if (ts.isMethodDeclaration(current) && ts.isIdentifier(current.name)) {
      return current.name.text;
    }
    if (
      (ts.isArrowFunction(current) || ts.isFunctionExpression(current)) &&
      ts.isVariableDeclaration(current.parent) &&
      ts.isIdentifier(current.parent.name)
    ) {
      let ancestor: ts.Node | undefined = current.parent.parent;
      let insideNamedFunction = false;
      while (ancestor !== undefined) {
        if (ts.isFunctionDeclaration(ancestor) && ancestor.name !== undefined) {
          insideNamedFunction = true;
          break;
        }
        ancestor = ancestor.parent;
      }
      if (!insideNamedFunction) return current.parent.name.text;
    }
  }
  return "<top-level>";
}

function paramIndexForIdentifier(
  params: ts.NodeArray<ts.ParameterDeclaration>,
  expr: ts.Expression | undefined
): number | undefined {
  if (expr === undefined) return undefined;
  const unwrapped = unwrapExpr(expr);
  if (!ts.isIdentifier(unwrapped)) return undefined;
  const idx = params.findIndex(
    (param) => ts.isIdentifier(param.name) && param.name.text === unwrapped.text
  );
  return idx >= 0 ? idx : undefined;
}

/** Reads `web/src/api/client.ts` to classify every `WriteRequest` builder and every non-GET
 *  method on `DispatchApiClient`. Each route, a builder's `writeRequest` pattern and a method's
 *  helper call's, is read from its argument through the checker (`routePatternText`). */
function analyzeClient(program: ts.Program): {
  apiWriteMethods: Map<string, ApiWriteMethod>;
  clientBuilders: Map<string, RequestBuilderInfo>;
} {
  const clientFile = program.getSourceFile(CLIENT_FILE);
  if (clientFile === undefined) {
    throw new Error(`Could not load ${CLIENT_FILE}`);
  }
  const checker = program.getTypeChecker();

  const clientBuilders = new Map<string, RequestBuilderInfo>();
  for (const stmt of clientFile.statements) {
    if (!ts.isFunctionDeclaration(stmt) || stmt.name === undefined || stmt.body === undefined) {
      continue;
    }
    const fnName = stmt.name.text;
    if (fnName === "writeRequest") continue;
    const visitBuilder = (node: ts.Node): void => {
      if (
        ts.isCallExpression(node) &&
        ts.isIdentifier(node.expression) &&
        node.expression.text === "writeRequest"
      ) {
        const verb = stringLiteralText(node.arguments[0]);
        const pattern = routePatternText(checker, node.arguments[1]);
        if (verb !== undefined && pattern !== undefined) {
          const bodyParamIndex = paramIndexForIdentifier(stmt.parameters, node.arguments[3]);
          clientBuilders.set(fnName, {
            bodyParamIndex,
            route: `${verb.toUpperCase()} ${pattern}`,
          });
        }
      }
      if (ts.isReturnStatement(node) && node.expression !== undefined) {
        const returned = unwrapExpr(node.expression);
        if (ts.isObjectLiteralExpression(returned)) {
          let method: string | undefined;
          let path: string | undefined;
          let bodyParamIndex: number | undefined;
          for (const property of returned.properties) {
            if (!ts.isPropertyAssignment(property) || !ts.isIdentifier(property.name)) continue;
            if (property.name.text === "method") method = stringLiteralText(property.initializer);
            if (property.name.text === "body") {
              bodyParamIndex = paramIndexForIdentifier(stmt.parameters, property.initializer);
            }
            if (property.name.text === "path") {
              const value = unwrapExpr(property.initializer);
              path = stringLiteralText(value);
              if (
                ts.isCallExpression(value) &&
                ts.isIdentifier(value.expression) &&
                value.expression.text === "routeUrl"
              ) {
                path = routePatternText(checker, value.arguments[0]);
              }
            }
          }
          if (method !== undefined && path !== undefined) {
            clientBuilders.set(fnName, {
              bodyParamIndex,
              route: `${method.toUpperCase()} ${path}`,
            });
          }
        }
      }
      ts.forEachChild(node, visitBuilder);
    };
    visitBuilder(stmt.body);
  }

  const apiWriteMethods = new Map<string, ApiWriteMethod>();
  apiWriteMethods.set("send", { routes: ["<WriteRequest>"] });

  for (const stmt of clientFile.statements) {
    if (!ts.isClassDeclaration(stmt) || stmt.name?.text !== "DispatchApiClient") continue;
    for (const member of stmt.members) {
      if (!ts.isMethodDeclaration(member) || !ts.isIdentifier(member.name)) continue;
      const isPrivate = member.modifiers?.some((m) => m.kind === ts.SyntaxKind.PrivateKeyword);
      if (isPrivate || member.body === undefined) continue;
      const methodName = member.name.text;
      if (methodName === "send") continue;

      const routes: string[] = [];
      let bodyParamIndex: number | undefined;

      const visitMethod = (node: ts.Node): void => {
        if (
          ts.isCallExpression(node) &&
          ts.isPropertyAccessExpression(node.expression) &&
          node.expression.expression.kind === ts.SyntaxKind.ThisKeyword
        ) {
          const helper = node.expression.name.text;
          if (helper === "post" || helper === "put" || helper === "patch") {
            const pattern = routePatternText(checker, node.arguments[0]);
            if (pattern !== undefined) {
              routes.push(`${helper.toUpperCase()} ${pattern}`);
            }
            const idx = paramIndexForIdentifier(member.parameters, node.arguments[2]);
            if (idx !== undefined) bodyParamIndex = idx;
          } else if (helper === "remove") {
            const pattern = routePatternText(checker, node.arguments[0]);
            if (pattern !== undefined) {
              routes.push(`DELETE ${pattern}`);
            }
          } else if (helper === "send") {
            const firstArg = node.arguments[0];
            if (
              firstArg !== undefined &&
              ts.isCallExpression(firstArg) &&
              ts.isIdentifier(firstArg.expression)
            ) {
              const builder = clientBuilders.get(firstArg.expression.text);
              if (builder !== undefined) {
                routes.push(builder.route);
                if (builder.bodyParamIndex !== undefined) {
                  const idx = paramIndexForIdentifier(
                    member.parameters,
                    firstArg.arguments[builder.bodyParamIndex]
                  );
                  if (idx !== undefined) bodyParamIndex = idx;
                }
              }
            } else if (
              firstArg !== undefined &&
              isWriteRequestType(checker.getTypeAtLocation(firstArg))
            ) {
              routes.push("<WriteRequest>");
            }
          } else if (helper === "json" || helper === "exchange") {
            const pathArg = routePatternText(checker, node.arguments[0]);
            const initArg = node.arguments[1];
            if (initArg !== undefined && ts.isObjectLiteralExpression(unwrapExpr(initArg))) {
              for (const prop of (unwrapExpr(initArg) as ts.ObjectLiteralExpression).properties) {
                if (
                  ts.isPropertyAssignment(prop) &&
                  ts.isIdentifier(prop.name) &&
                  prop.name.text === "method"
                ) {
                  const httpMethod = stringLiteralText(prop.initializer);
                  if (httpMethod !== undefined && httpMethod.toUpperCase() !== "GET") {
                    routes.push(`${httpMethod.toUpperCase()} ${pathArg ?? "<dynamic>"}`);
                  }
                }
              }
            }
          }
        }
        ts.forEachChild(node, visitMethod);
      };
      visitMethod(member.body);

      if (routes.length > 0) {
        apiWriteMethods.set(methodName, {
          bodyParamIndex,
          routes: [...new Set(routes)].sort(),
        });
      }
    }
  }

  return { apiWriteMethods, clientBuilders };
}

/** Collects every non-test runtime module under `web/src` reachable from `entryFile`. */
function reachableModules(program: ts.Program, entryFile: string): Set<string> {
  const options = program.getCompilerOptions();
  const host = ts.createCompilerHost(options);
  const visited = new Set<string>();
  const queue = [entryFile];

  while (queue.length > 0) {
    const file = queue.pop();
    if (file === undefined || visited.has(file)) continue;
    const sf = program.getSourceFile(file);
    if (sf === undefined) continue;
    visited.add(file);

    const enqueueSpecifier = (specifier: string): void => {
      if (!specifier.startsWith(".")) return;
      const resolved = ts.resolveModuleName(specifier, file, options, host).resolvedModule;
      if (resolved === undefined) return;
      const target = resolved.resolvedFileName;
      const rel = relative(WEB_SRC, target);
      if (rel.startsWith("..") || target.endsWith(".d.ts")) return;
      if (!visited.has(target)) queue.push(target);
    };

    const visit = (node: ts.Node): void => {
      if (ts.isImportDeclaration(node)) {
        if (!node.importClause?.isTypeOnly && ts.isStringLiteral(node.moduleSpecifier)) {
          enqueueSpecifier(node.moduleSpecifier.text);
        }
      } else if (ts.isExportDeclaration(node)) {
        if (
          !node.isTypeOnly &&
          node.moduleSpecifier !== undefined &&
          ts.isStringLiteral(node.moduleSpecifier)
        ) {
          enqueueSpecifier(node.moduleSpecifier.text);
        }
      } else if (
        ts.isCallExpression(node) &&
        node.expression.kind === ts.SyntaxKind.ImportKeyword &&
        node.arguments.length > 0
      ) {
        const arg = stringLiteralText(node.arguments[0]);
        if (arg !== undefined) enqueueSpecifier(arg);
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }

  return visited;
}

function isWriteRequestType(type: ts.Type): boolean {
  if (type.aliasSymbol?.getName() === "WriteRequest") return true;
  if (type.getSymbol()?.getName() === "WriteRequest") return true;
  if (type.isUnion()) {
    return type.types.some(
      (part) =>
        part.aliasSymbol?.getName() === "WriteRequest" ||
        part.getSymbol()?.getName() === "WriteRequest"
    );
  }
  return false;
}

function isApiClientType(type: ts.Type): boolean {
  const name = type.getSymbol()?.getName() ?? type.aliasSymbol?.getName();
  return name === "DispatchApiClient";
}

function discoverWriteSites(program: ts.Program): DiscoveredWriteSite[] {
  const checker = program.getTypeChecker();
  const { apiWriteMethods, clientBuilders } = analyzeClient(program);

  const pageReach: Record<IssuePageKind, Set<string>> = {
    new: reachableModules(program, PAGE_ROOTS.new),
    today: reachableModules(program, PAGE_ROOTS.today),
  };

  const allFiles = [...new Set([...pageReach.today, ...pageReach.new])].sort();
  const discovered: DiscoveredWriteSite[] = [];

  for (const file of allFiles) {
    if (file === CLIENT_FILE) continue;
    const sf = program.getSourceFile(file);
    if (sf === undefined) continue;
    const relFile = relative(WEB_SRC, file).replace(/\\/g, "/");
    const pages: IssuePageKind[] = [];
    if (pageReach.today.has(file)) pages.push("today");
    if (pageReach.new.has(file)) pages.push("new");

    const visit = (node: ts.Node): void => {
      if (ts.isCallExpression(node)) {
        const line = sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;
        const enclosing = enclosingName(node);

        // 1. Direct call on `DispatchApiClient` whose method is non-GET.
        if (ts.isPropertyAccessExpression(node.expression)) {
          const methodName = node.expression.name.text;
          const receiverType = checker.getTypeAtLocation(node.expression.expression);
          const writeMethod = apiWriteMethods.get(methodName);
          if (writeMethod !== undefined && isApiClientType(receiverType)) {
            const route = writeMethod.routes.join(" | ");
            const bodyKeys =
              writeMethod.bodyParamIndex !== undefined
                ? extractBodyKeys(node.arguments[writeMethod.bodyParamIndex])
                : "<none>";
            const id = `${relFile}#${enclosing}|api.${methodName}|${route}|${bodyKeys}`;
            discovered.push({
              bodyKeys,
              callee: `api.${methodName}`,
              enclosing,
              file: relFile,
              id,
              kind: "api",
              line,
              pages,
              route,
            });
            ts.forEachChild(node, visit);
            return;
          }
        }

        // 2. Call whose return type the checker gives as `WriteRequest<...>`.
        const returnType = checker.getTypeAtLocation(node);
        if (isWriteRequestType(returnType)) {
          const calleeText = node.expression.getText(sf);
          let route = calleeText;
          let bodyKeys = "<dynamic>";
          if (calleeText === "writeRequest") {
            const verb = stringLiteralText(node.arguments[0]);
            const pattern = stringLiteralText(node.arguments[1]);
            route =
              verb !== undefined && pattern !== undefined
                ? `${verb.toUpperCase()} ${pattern}`
                : "writeRequest(<dynamic>)";
            bodyKeys = extractBodyKeys(node.arguments[3]);
          } else {
            const builder = clientBuilders.get(calleeText);
            if (builder !== undefined) {
              route = builder.route;
              bodyKeys =
                builder.bodyParamIndex !== undefined
                  ? extractBodyKeys(node.arguments[builder.bodyParamIndex])
                  : "<none>";
            } else {
              route = `builder:${calleeText}`;
              bodyKeys = "<dynamic>";
            }
          }
          const id = `${relFile}#${enclosing}|request|${route}|${bodyKeys}`;
          discovered.push({
            bodyKeys,
            callee: calleeText,
            enclosing,
            file: relFile,
            id,
            kind: "request",
            line,
            pages,
            route,
          });
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }

  return discovered;
}

export function verifyAwaitedSaveInventory(
  sites: readonly DiscoveredWriteSite[],
  rows: readonly AwaitedSaveRow[] = AWAITED_SAVE_ROWS,
  inventory: Readonly<Record<string, ClassifiedWriteSite>> = WRITE_SITE_INVENTORY
): string[] {
  const errors: string[] = [];
  const rowsById = new Map(rows.map((row) => [row.id, row]));
  const seenSiteIds = new Set<string>();

  for (const site of sites) {
    seenSiteIds.add(site.id);
    const entry = inventory[site.id];
    if (entry === undefined) {
      errors.push(
        `unclassified write site on [${site.pages.join(",")}]: ${site.id} (${site.file}:${site.line})`
      );
      continue;
    }
    if (!entry.reason.trim()) {
      errors.push(`site ${site.id} has an empty reason`);
    }
    if (entry.countChanging) {
      if (entry.rowId !== undefined) {
        const row = rowsById.get(entry.rowId);
        if (row === undefined) {
          errors.push(
            `count-changing site ${site.id} (${site.file}:${site.line}) references missing awaited-save row "${entry.rowId}"`
          );
        } else {
          const needed = entry.requiredPages ?? site.pages;
          for (const page of needed) {
            if (!row.pages.includes(page)) {
              errors.push(
                `count-changing site ${site.id} is reachable on "${page}" page, but row "${row.id}" only covers [${row.pages.join(",")}]`
              );
            }
          }
        }
      } else if (!entry.exclusion?.trim()) {
        errors.push(
          `count-changing site ${site.id} (${site.file}:${site.line}) has neither a rowId nor an exclusion reason`
        );
      }
    }
  }

  for (const id of Object.keys(inventory)) {
    if (!seenSiteIds.has(id)) {
      errors.push(`stale inventory entry (no longer reachable from either issue page): ${id}`);
    }
  }

  for (const row of rows) {
    const matched = Object.values(inventory).some(
      (entry) => entry.countChanging && entry.rowId === row.id
    );
    if (!matched) {
      errors.push(`awaited-save row "${row.id}" matches no count-changing write site`);
    }
  }

  return errors;
}

describe("AwaitedSaveInventory", () => {
  const program = createWebProgram();
  const sites = discoverWriteSites(program);

  test("every write site reachable from today's page or the new page is classified and every count-changing act has a timing row or exclusion", () => {
    expect(sites.length).toBeGreaterThan(0);
    const errors = verifyAwaitedSaveInventory(sites, AWAITED_SAVE_ROWS, WRITE_SITE_INVENTORY);
    expect(errors).toEqual([]);
  });

  test("control: removing only Save blocked by fails on the blocked_by site while keeping every other PATCH /api/v1/issues/{key} row", () => {
    const withoutBlockedBy = AWAITED_SAVE_ROWS.filter((row) => row.id !== "save-blocked-by");
    expect(withoutBlockedBy.length).toBe(AWAITED_SAVE_ROWS.length - 1);
    const errors = verifyAwaitedSaveInventory(sites, withoutBlockedBy, WRITE_SITE_INVENTORY);
    expect(errors).toHaveLength(1);
    expect(errors[0]).toContain(
      "features/issue-page/useIssueBlockedBy.ts#useIssueBlockedBy|request|PATCH /api/v1/issues/{key}|blocked_by"
    );
    expect(errors[0]).toContain('missing awaited-save row "save-blocked-by"');
  });

  test("control: an unclassified write site fails the inventory", () => {
    const planted: DiscoveredWriteSite = {
      bodyKeys: "parent_key",
      callee: "issuePatchRequest",
      enclosing: "useNewAct",
      file: "features/issue-page/NewAct.tsx",
      id: "features/issue-page/NewAct.tsx#useNewAct|request|PATCH /api/v1/issues/{key}|parent_key",
      kind: "request",
      line: 10,
      pages: ["new"],
      route: "PATCH /api/v1/issues/{key}",
    };
    const errors = verifyAwaitedSaveInventory(
      [...sites, planted],
      AWAITED_SAVE_ROWS,
      WRITE_SITE_INVENTORY
    );
    expect(errors).toHaveLength(1);
    expect(errors[0]).toContain(planted.id);
  });
});

/** One access line of the server's log for `method path` answered `status`, as the server's
 *  text handler writes it (`accesslog.go`'s `write`). */
function accessLine(method: string, path: string, status: number): string {
  return `time=${new Date().toISOString()} level=INFO msg="dispatch: request" method=${method} path=${path} status=${status} elapsed_ms=1 bytes=0 db_ms=0 db_calls=0 db_wait_ms=0 roster_wait_ms=0\n`;
}

/**
 * A turn's page and the server log of what it sends, as the real ones behave at a turn's end. The
 * server writes a request's line once its answer ends, and the line of a request whose client
 * went (499) once its handler sees the close, which comes after the page has gone. A read the page
 * sends while a route aborts it never reaches the server. The page's refresh sends one more read
 * as soon as it has nothing in flight, as the inbox's does.
 */
function endingTurn(log: string) {
  const writes: Promise<void>[] = [];
  const inFlight = new Set<string>();
  const routes = new Set<(route: Route) => unknown>();
  const send = (path: string, answerMs: number) => {
    if (routes.size > 0) return;
    inFlight.add(path);
    writes.push(
      sleep(answerMs).then(() => {
        if (inFlight.delete(path)) appendFileSync(log, accessLine("GET", path, 200));
      })
    );
  };
  const page: TurnResetPage = {
    goto: async () => {
      for (const path of inFlight) {
        writes.push(sleep(30).then(() => appendFileSync(log, accessLine("GET", path, 499))));
      }
      inFlight.clear();
      appendFileSync(log, accessLine("GET", "/ws/live", 101));
      return null;
    },
    route: async (_url, handler) => {
      routes.add(handler);
    },
    unroute: async (_url, handler) => {
      routes.delete(handler);
    },
  };
  const settled = async () => {
    while (inFlight.size > 0) await sleep(5);
    send("/api/v1/inbox", 50);
  };
  return { done: () => Promise.all(writes), page, send, settled };
}

describe("the reset between two turns", () => {
  test("a turn's reset leaves no failed request-trace event of the turn before", async () => {
    const directory = mkdtempSync(join(tmpdir(), "turn-reset-"));
    const log = join(directory, "dispatch.log");
    writeFileSync(log, "");
    const before = process.env.DISPATCH_E2E_SERVER_LOG;
    process.env.DISPATCH_E2E_SERVER_LOG = log;
    try {
      const turn = endingTurn(log);
      const from = serverLogOffset();
      turn.send("/api/v1/inbox", 50);
      const next = await resetTurn({ from, page: turn.page, settled: turn.settled, sockets: 1 });
      await turn.done();
      expect(failedRequestsSince(from)).toEqual([]);
      expect(accessLinesSince(next)).toEqual([]);
    } finally {
      if (before === undefined) delete process.env.DISPATCH_E2E_SERVER_LOG;
      else process.env.DISPATCH_E2E_SERVER_LOG = before;
      rmSync(directory, { force: true, recursive: true });
    }
  });
});
