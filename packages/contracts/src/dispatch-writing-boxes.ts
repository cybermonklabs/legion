export type DispatchWritingBox =
  | "conversation-composer"
  | "phone-thread-composer"
  | "issue-page-composer"
  | "threads-reply"
  | "threads-comment-edit"
  | "threads-message"
  | "threads-new-thread"
  | "threads-root-post"
  | "inbox-thread-reply"
  | "margin-composer"
  | "margin-comment-edit"
  | "margin-thread-reply"
  | "document-body"
  | "agents-row-composer"
  | "agent-live-composer"
  | "suggestion-replacement"
  | "ask-option-label"
  | "ask-option-description"
  | "ask-answer"
  | "ask-decline-note"
  | "ask-thread-reply"
  | "rewrite-instructions"
  | "decisions-change"
  | "create-issue-spec"
  | "approval-reason"
  | "broadcast"
  | "architecture-reason"
  | "priority-description"
  | "priority-title"
  | "issue-title"
  | "delivery-production-jobs"
  | "delivery-population-authors"
  | "delivery-excluded-repos";

export type DispatchWriting =
  | "comment"
  | "comment-edit"
  | "suggestion"
  | "ask"
  | "ask-answer"
  | "ask-back"
  | "ask-decline"
  | "message-reply"
  | "issue-message"
  | "agent-message"
  | "broadcast"
  | "document-text"
  | "issue-spec"
  | "approval-reason"
  | "architecture-reason"
  | "priority-description"
  | "priority-title"
  | "issue-title"
  | "delivery-settings"
  | "rewrite-instructions";

export interface DispatchWritingBoxRow {
  readonly box: DispatchWritingBox;
  readonly write: DispatchWriting;
  readonly reach: string;
  readonly files: readonly string[];
  readonly covered: boolean;
  readonly delivers: boolean;
  readonly reason?: string;
}

const SETTINGS_REASON =
  "One setting per line rather than prose: a job name, a login or an owner/repo, which a reference would not name.";

export const DISPATCH_WRITING_BOXES: readonly DispatchWritingBoxRow[] = [
  {
    box: "conversation-composer",
    covered: false,
    delivers: true,
    files: ["packages/dispatch/web/src/features/conversation/ConversationTab.tsx"],
    reach: "Comment",
    reason: "The default issue page no longer mounts the legacy Conversation composer.",
    write: "comment",
  },
  {
    box: "conversation-composer",
    covered: false,
    delivers: false,
    files: ["packages/dispatch/web/src/features/conversation/ConversationTab.tsx"],
    reach: "Comment",
    reason: "The default issue page no longer mounts the legacy Conversation composer.",
    write: "message-reply",
  },
  {
    box: "phone-thread-composer",
    covered: false,
    delivers: true,
    files: ["packages/dispatch/web/src/features/conversation/ConversationTab.tsx"],
    reach: "Comment",
    reason: "The default issue page opens the shared Threads reply box on phones.",
    write: "comment",
  },
  {
    box: "phone-thread-composer",
    covered: false,
    delivers: false,
    files: ["packages/dispatch/web/src/features/conversation/ConversationTab.tsx"],
    reach: "Comment",
    reason:
      "No reader reaches it: a message's Reply on a phone is answered by the docked conversation composer, and this box opens over a comment thread alone.",
    write: "message-reply",
  },
  {
    box: "issue-page-composer",
    covered: true,
    delivers: true,
    files: ["packages/dispatch/web/src/features/issue-page/IssueComposer.tsx"],
    reach: "[data-issue-composer]",
    write: "comment",
  },
  {
    box: "issue-page-composer",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/issue-page/IssueComposer.tsx"],
    reach: "[data-issue-composer]",
    write: "ask",
  },
  {
    box: "issue-page-composer",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/issue-page/IssueComposer.tsx"],
    reach: "[data-issue-composer]",
    write: "message-reply",
  },
  {
    box: "issue-page-composer",
    covered: false,
    delivers: false,
    files: ["packages/dispatch/web/src/features/issue-page/IssueComposer.tsx"],
    reach: "[data-issue-composer]",
    reason:
      "No reader reaches it yet: only an Edit opens the box's edit line - part M's in the facts, or part T's on the row of the reader's own comment - and the row is covered, with a driver step through that Edit, once the first of them is under the box.",
    write: "comment-edit",
  },
  {
    box: "threads-root-post",
    covered: true,
    delivers: true,
    files: ["packages/dispatch/web/src/features/issue-page/threads/RootPostBox.tsx"],
    reach: "New comment",
    write: "comment",
  },
  {
    box: "threads-root-post",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/issue-page/threads/RootPostBox.tsx"],
    reach: "New question",
    write: "ask",
  },
  {
    box: "threads-reply",
    covered: true,
    delivers: true,
    files: ["packages/dispatch/web/src/features/issue-page/threads/CommentBox.tsx"],
    reach: "Reply",
    write: "comment",
  },
  {
    box: "threads-comment-edit",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/issue-page/threads/CommentBox.tsx"],
    reach: "Edit comment",
    write: "comment-edit",
  },
  {
    box: "threads-message",
    covered: false,
    delivers: false,
    files: ["packages/dispatch/web/src/features/issue-page/threads/MessageBox.tsx"],
    reach: "Reply",
    reason:
      "A message names its agent by its target, so the box offers no @ and stores no mention (R11 of dispatch://INFRA-5704): it is Threads' own field, which mounts no picker.",
    write: "message-reply",
  },
  {
    box: "threads-new-thread",
    covered: false,
    delivers: false,
    files: [
      "packages/dispatch/web/src/features/issue-page/threads/MessageBox.tsx",
      "packages/dispatch/web/src/features/issue-page/threads/NewThread.tsx",
    ],
    reach: "Message",
    reason:
      "A message names its agent by its target, which the chooser above the box picks, so the box offers no @ and stores no mention (R10 and R11 of dispatch://INFRA-5704): it is Threads' own field, which mounts no picker.",
    write: "issue-message",
  },
  {
    box: "inbox-thread-reply",
    covered: true,
    delivers: true,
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
    delivers: false,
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
    delivers: true,
    files: ["packages/dispatch/web/src/features/margin/CommentsTab.tsx"],
    reach: "Comment",
    write: "comment",
  },
  {
    box: "margin-composer",
    covered: true,
    delivers: true,
    files: ["packages/dispatch/web/src/features/margin/CommentsTab.tsx"],
    reach: "Reason",
    write: "suggestion",
  },
  {
    box: "margin-composer",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/margin/CommentsTab.tsx"],
    reach: "Question",
    write: "ask",
  },
  {
    box: "margin-comment-edit",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/margin/ThreadCard.tsx"],
    reach: "Edit comment",
    write: "comment-edit",
  },
  {
    box: "margin-thread-reply",
    covered: true,
    delivers: true,
    files: ["packages/dispatch/web/src/features/margin/ThreadCard.tsx"],
    reach: "Reply",
    write: "comment",
  },
  {
    box: "document-body",
    covered: true,
    delivers: false,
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
    delivers: false,
    files: ["packages/dispatch/web/src/features/agents/AgentMessageComposer.tsx"],
    reach: "Comment",
    write: "agent-message",
  },
  {
    box: "agents-row-composer",
    covered: true,
    delivers: true,
    files: ["packages/dispatch/web/src/features/agents/AgentMessageComposer.tsx"],
    reach: "Comment",
    write: "comment",
  },
  {
    box: "agents-row-composer",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/agents/AgentMessageComposer.tsx"],
    reach: "Comment",
    write: "message-reply",
  },
  {
    box: "agent-live-composer",
    covered: true,
    delivers: false,
    files: [
      "packages/dispatch/web/src/features/agent-view/AgentThread.tsx",
      "packages/dispatch/web/src/features/agent-view/FittedTextarea.tsx",
      "packages/dispatch/web/src/features/agent-view/ReferenceTriggers.tsx",
    ],
    reach: "[data-agent-message]",
    write: "agent-message",
  },
  {
    box: "suggestion-replacement",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/conversation/MentionComposer.tsx"],
    reach: "Replacement",
    write: "suggestion",
  },
  {
    box: "ask-option-label",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/conversation/MentionComposer.tsx"],
    reach: "Option 1 label",
    write: "ask",
  },
  {
    box: "ask-option-description",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/conversation/MentionComposer.tsx"],
    reach: "Option 1 description",
    write: "ask",
  },
  {
    box: "ask-answer",
    covered: true,
    delivers: true,
    files: ["packages/dispatch/web/src/features/ask-body/AskBody.tsx"],
    reach: "[data-ask-answer]",
    write: "ask-answer",
  },
  {
    box: "ask-answer",
    covered: true,
    delivers: true,
    files: ["packages/dispatch/web/src/features/ask-body/AskBody.tsx"],
    reach: "[data-ask-answer]",
    write: "ask-back",
  },
  {
    box: "ask-decline-note",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/ask-body/DeclineControl.tsx"],
    reach: "Note (optional)",
    write: "ask-decline",
  },
  {
    box: "ask-thread-reply",
    covered: true,
    delivers: true,
    files: ["packages/dispatch/web/src/features/inbox/AskThread.tsx"],
    reach: "Reply",
    write: "comment",
  },
  {
    box: "rewrite-instructions",
    covered: false,
    delivers: false,
    files: ["packages/dispatch/web/src/features/ask-body/RewriteInstructionsBox.tsx"],
    reach: "Rewrite with instructions",
    reason:
      "Instructions tell the model how to rewrite the question for its reader and are sent to nobody, so the box takes no picker.",
    write: "rewrite-instructions",
  },
  {
    box: "decisions-change",
    covered: true,
    delivers: true,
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
    delivers: false,
    files: ["packages/dispatch/web/src/features/issue/CreateIssueDialog.tsx"],
    reach: "Spec (optional)",
    write: "issue-spec",
  },
  {
    box: "approval-reason",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/doc/ApprovalChip.tsx"],
    reach: "Reason",
    write: "approval-reason",
  },
  {
    box: "broadcast",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/agents/BroadcastComposer.tsx"],
    reach: "Broadcast message",
    write: "broadcast",
  },
  {
    box: "broadcast",
    covered: true,
    delivers: true,
    files: ["packages/dispatch/web/src/features/agents/BroadcastComposer.tsx"],
    reach: "Broadcast message",
    write: "comment",
  },
  {
    box: "architecture-reason",
    covered: true,
    delivers: false,
    files: ["packages/dispatch/web/src/features/architecture/AttachmentLists.tsx"],
    reach: "Why <ISSUE> is not architectural",
    write: "architecture-reason",
  },
  {
    box: "priority-description",
    covered: true,
    delivers: false,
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
    delivers: false,
    files: ["packages/dispatch/web/src/features/priorities/InPlaceField.tsx"],
    reach: "/priorities/<ID>, the Title heading",
    reason: "A title is one line of text that holds no markup, so the box takes no picker.",
    write: "priority-title",
  },
  {
    box: "issue-title",
    covered: false,
    delivers: false,
    files: ["packages/dispatch/web/src/features/issue-page/IssueTitleRow.tsx"],
    reach: "Issue title",
    reason: "A title is one line of text that holds no markup, so the box takes no picker.",
    write: "issue-title",
  },
  {
    box: "delivery-production-jobs",
    covered: false,
    delivers: false,
    files: ["packages/dispatch/web/src/features/delivery/DeliverySettingsForm.tsx"],
    reach: "Production jobs",
    reason: SETTINGS_REASON,
    write: "delivery-settings",
  },
  {
    box: "delivery-population-authors",
    covered: false,
    delivers: false,
    files: ["packages/dispatch/web/src/features/delivery/DeliverySettingsForm.tsx"],
    reach: "Population authors",
    reason: SETTINGS_REASON,
    write: "delivery-settings",
  },
  {
    box: "delivery-excluded-repos",
    covered: false,
    delivers: false,
    files: ["packages/dispatch/web/src/features/delivery/DeliverySettingsForm.tsx"],
    reach: "Excluded repositories",
    reason: SETTINGS_REASON,
    write: "delivery-settings",
  },
];

export function dispatchWritingBox(
  box: DispatchWritingBox,
  write: DispatchWriting
): DispatchWritingBoxRow {
  const row = DISPATCH_WRITING_BOXES.find((one) => one.box === box && one.write === write);
  if (row === undefined) {
    throw new Error(`no writing row for ${box} writing ${write}`);
  }
  return row;
}
