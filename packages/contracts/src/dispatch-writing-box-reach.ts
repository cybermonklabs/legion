import { type DispatchWritingBoxRow, dispatchWritingBox } from "./dispatch-writing-boxes";

export interface DispatchWritingBoxReach extends DispatchWritingBoxRow {
  readonly reach: string;
  readonly files: readonly string[];
  readonly covered: boolean;
  readonly reason?: string;
}

const SETTINGS_REASON =
  "One setting per line rather than prose: a job name, a login or an owner/repo, which a reference would not name.";

const REACHES: readonly Omit<DispatchWritingBoxReach, "delivers">[] = [
  {
    box: "conversation-composer",
    covered: true,
    files: ["packages/dispatch/web/src/features/conversation/ConversationTab.tsx"],
    reach: "Comment",
    write: "comment",
  },
  {
    box: "conversation-composer",
    covered: true,
    files: ["packages/dispatch/web/src/features/conversation/ConversationTab.tsx"],
    reach: "Comment",
    write: "message-reply",
  },
  {
    box: "phone-thread-composer",
    covered: true,
    files: ["packages/dispatch/web/src/features/conversation/ConversationTab.tsx"],
    reach: "Comment",
    write: "comment",
  },
  {
    box: "phone-thread-composer",
    covered: false,
    files: ["packages/dispatch/web/src/features/conversation/ConversationTab.tsx"],
    reach: "Comment",
    reason:
      "No reader reaches it: a message's Reply on a phone is answered by the docked conversation composer, and this box opens over a comment thread alone.",
    write: "message-reply",
  },
  {
    box: "issue-page-composer",
    covered: true,
    files: ["packages/dispatch/web/src/features/issue-page/IssueComposer.tsx"],
    reach: "[data-issue-composer]",
    write: "comment",
  },
  {
    box: "issue-page-composer",
    covered: true,
    files: ["packages/dispatch/web/src/features/issue-page/IssueComposer.tsx"],
    reach: "[data-issue-composer]",
    write: "ask",
  },
  {
    box: "issue-page-composer",
    covered: true,
    files: ["packages/dispatch/web/src/features/issue-page/IssueComposer.tsx"],
    reach: "[data-issue-composer]",
    write: "message-reply",
  },
  {
    box: "issue-page-composer",
    covered: false,
    files: ["packages/dispatch/web/src/features/issue-page/IssueComposer.tsx"],
    reach: "[data-issue-composer]",
    reason:
      "No reader reaches it yet: only an Edit opens the box's edit line - part M's in the facts, or part T's on the row of the reader's own comment - and the row is covered, with a driver step through that Edit, once the first of them is under the box.",
    write: "comment-edit",
  },
  {
    box: "threads-reply",
    covered: true,
    files: ["packages/dispatch/web/src/features/issue-page/threads/CommentBox.tsx"],
    reach: "Reply",
    write: "comment",
  },
  {
    box: "threads-comment-edit",
    covered: true,
    files: ["packages/dispatch/web/src/features/issue-page/threads/CommentBox.tsx"],
    reach: "Edit comment",
    write: "comment-edit",
  },
  {
    box: "threads-message",
    covered: false,
    files: ["packages/dispatch/web/src/features/issue-threads/MessageBox.tsx"],
    reach: "Reply",
    reason:
      "A message names its agent by its target, so the box offers no @ and stores no mention (R11 of dispatch://INFRA-5704): it is Threads' own field, which mounts no picker.",
    write: "message-reply",
  },
  {
    box: "threads-new-thread",
    covered: false,
    files: [
      "packages/dispatch/web/src/features/issue-threads/MessageBox.tsx",
      "packages/dispatch/web/src/features/issue-threads/NewMessageThread.tsx",
      "packages/dispatch/web/src/features/issue-threads/ThreadActions.tsx",
    ],
    reach: "Message",
    reason:
      "A message names its agent by its target, which the chooser above the box picks, so the box offers no @ and stores no mention (R10 and R11 of dispatch://INFRA-5704): it is Threads' own field, which mounts no picker.",
    write: "issue-message",
  },
  {
    box: "inbox-thread-reply",
    covered: true,
    files: [
      "packages/dispatch/web/src/features/dashboard/ThreadItem.tsx",
      "packages/dispatch/web/src/features/inbox/ThreadBody.tsx",
    ],
    reach: "Reply",
    write: "comment",
  },
  {
    box: "inbox-thread-reply",
    covered: true,
    files: [
      "packages/dispatch/web/src/features/dashboard/ThreadItem.tsx",
      "packages/dispatch/web/src/features/inbox/ThreadBody.tsx",
    ],
    reach: "Reply",
    write: "message-reply",
  },
  {
    box: "margin-composer",
    covered: true,
    files: ["packages/dispatch/web/src/features/margin/CommentsTab.tsx"],
    reach: "Comment",
    write: "comment",
  },
  {
    box: "margin-composer",
    covered: true,
    files: ["packages/dispatch/web/src/features/margin/CommentsTab.tsx"],
    reach: "Reason",
    write: "suggestion",
  },
  {
    box: "margin-composer",
    covered: true,
    files: ["packages/dispatch/web/src/features/margin/CommentsTab.tsx"],
    reach: "Question",
    write: "ask",
  },
  {
    box: "margin-comment-edit",
    covered: true,
    files: ["packages/dispatch/web/src/features/margin/ThreadCard.tsx"],
    reach: "Edit comment",
    write: "comment-edit",
  },
  {
    box: "margin-thread-reply",
    covered: true,
    files: ["packages/dispatch/web/src/features/margin/ThreadCard.tsx"],
    reach: "Reply",
    write: "comment",
  },
  {
    box: "document-body",
    covered: true,
    files: [
      "packages/dispatch/web/src/features/doc/DocumentRefPicker.tsx",
      "packages/dispatch/web/src/features/doc/editor.ts",
    ],
    reach: "Document editor",
    write: "document-text",
  },
  {
    box: "agents-row-composer",
    covered: true,
    files: ["packages/dispatch/web/src/features/agents/AgentMessageComposer.tsx"],
    reach: "Comment",
    write: "agent-message",
  },
  {
    box: "agents-row-composer",
    covered: true,
    files: ["packages/dispatch/web/src/features/agents/AgentMessageComposer.tsx"],
    reach: "Comment",
    write: "comment",
  },
  {
    box: "agents-row-composer",
    covered: true,
    files: ["packages/dispatch/web/src/features/agents/AgentMessageComposer.tsx"],
    reach: "Comment",
    write: "message-reply",
  },
  {
    box: "agent-live-composer",
    covered: true,
    files: [
      "packages/dispatch/web/src/features/agent-view/AgentThread.tsx",
      "packages/dispatch/web/src/features/agent-view/ReferenceTriggers.tsx",
    ],
    reach: "[data-agent-message]",
    write: "agent-message",
  },
  {
    box: "suggestion-replacement",
    covered: true,
    files: ["packages/dispatch/web/src/features/conversation/MentionComposer.tsx"],
    reach: "Replacement",
    write: "suggestion",
  },
  {
    box: "ask-option-label",
    covered: true,
    files: ["packages/dispatch/web/src/features/conversation/MentionComposer.tsx"],
    reach: "Option 1 label",
    write: "ask",
  },
  {
    box: "ask-option-description",
    covered: true,
    files: ["packages/dispatch/web/src/features/conversation/MentionComposer.tsx"],
    reach: "Option 1 description",
    write: "ask",
  },
  {
    box: "ask-answer",
    covered: true,
    files: ["packages/dispatch/web/src/features/ask-body/AskBody.tsx"],
    reach: "[data-ask-answer]",
    write: "ask-answer",
  },
  {
    box: "ask-answer",
    covered: true,
    files: ["packages/dispatch/web/src/features/ask-body/AskBody.tsx"],
    reach: "[data-ask-answer]",
    write: "ask-back",
  },
  {
    box: "ask-decline-note",
    covered: true,
    files: ["packages/dispatch/web/src/features/ask-body/DeclineControl.tsx"],
    reach: "Note (optional)",
    write: "ask-decline",
  },
  {
    box: "ask-thread-reply",
    covered: true,
    files: ["packages/dispatch/web/src/features/inbox/AskThread.tsx"],
    reach: "Reply",
    write: "comment",
  },
  {
    box: "rewrite-instructions",
    covered: false,
    files: ["packages/dispatch/web/src/features/ask-body/RewriteInstructionsBox.tsx"],
    reach: "Rewrite with instructions",
    reason:
      "Instructions tell the model how to rewrite the question for its reader and are sent to nobody, so the box takes no picker.",
    write: "rewrite-instructions",
  },
  {
    box: "decisions-change",
    covered: true,
    files: [
      "packages/dispatch/web/src/features/decision-card/DecisionCard.tsx",
      "packages/dispatch/web/src/features/issue-page/DecisionActions.tsx",
    ],
    reach: "Your change",
    write: "comment",
  },
  {
    box: "create-issue-spec",
    covered: true,
    files: ["packages/dispatch/web/src/features/issue/CreateIssueDialog.tsx"],
    reach: "Spec (optional)",
    write: "issue-spec",
  },
  {
    box: "approval-reason",
    covered: true,
    files: ["packages/dispatch/web/src/features/doc/ApprovalChip.tsx"],
    reach: "Reason",
    write: "approval-reason",
  },
  {
    box: "broadcast",
    covered: true,
    files: ["packages/dispatch/web/src/features/agents/BroadcastComposer.tsx"],
    reach: "Broadcast message",
    write: "broadcast",
  },
  {
    box: "broadcast",
    covered: true,
    files: ["packages/dispatch/web/src/features/agents/BroadcastComposer.tsx"],
    reach: "Broadcast message",
    write: "comment",
  },
  {
    box: "architecture-reason",
    covered: true,
    files: ["packages/dispatch/web/src/features/architecture/AttachmentLists.tsx"],
    reach: "Why <ISSUE> is not architectural",
    write: "architecture-reason",
  },
  {
    box: "priority-description",
    covered: true,
    files: [
      "packages/dispatch/web/src/features/priorities/PriorityDescription.tsx",
      "packages/dispatch/web/src/features/doc/editor.ts",
    ],
    reach: "/priorities/<ID>, the Description editor",
    write: "priority-description",
  },
  {
    box: "priority-title",
    covered: false,
    files: ["packages/dispatch/web/src/features/priorities/InPlaceField.tsx"],
    reach: "/priorities/<ID>, the Title heading",
    reason: "A title is one line of text that holds no markup, so the box takes no picker.",
    write: "priority-title",
  },
  {
    box: "issue-title",
    covered: false,
    files: ["packages/dispatch/web/src/features/issue-page/IssueTitleRow.tsx"],
    reach: "Issue title",
    reason: "A title is one line of text that holds no markup, so the box takes no picker.",
    write: "issue-title",
  },
  {
    box: "delivery-production-jobs",
    covered: false,
    files: ["packages/dispatch/web/src/features/delivery/DeliverySettingsForm.tsx"],
    reach: "Production jobs",
    reason: SETTINGS_REASON,
    write: "delivery-settings",
  },
  {
    box: "delivery-population-authors",
    covered: false,
    files: ["packages/dispatch/web/src/features/delivery/DeliverySettingsForm.tsx"],
    reach: "Population authors",
    reason: SETTINGS_REASON,
    write: "delivery-settings",
  },
  {
    box: "delivery-excluded-repos",
    covered: false,
    files: ["packages/dispatch/web/src/features/delivery/DeliverySettingsForm.tsx"],
    reach: "Excluded repositories",
    reason: SETTINGS_REASON,
    write: "delivery-settings",
  },
];

export const DISPATCH_WRITING_BOXES: readonly DispatchWritingBoxReach[] = REACHES.map((row) => ({
  ...row,
  delivers: dispatchWritingBox(row.box, row.write).delivers,
}));
