export type DispatchWritingBox =
  | "conversation-composer"
  | "phone-thread-composer"
  | "issue-page-composer"
  | "threads-reply"
  | "threads-comment-edit"
  | "threads-message"
  | "threads-new-thread"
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
  readonly delivers: boolean;
}

export const DISPATCH_WRITINGS: readonly DispatchWritingBoxRow[] = [
  { box: "conversation-composer", delivers: true, write: "comment" },
  { box: "conversation-composer", delivers: false, write: "message-reply" },
  { box: "phone-thread-composer", delivers: true, write: "comment" },
  { box: "phone-thread-composer", delivers: false, write: "message-reply" },
  { box: "issue-page-composer", delivers: true, write: "comment" },
  { box: "issue-page-composer", delivers: false, write: "ask" },
  { box: "issue-page-composer", delivers: false, write: "message-reply" },
  { box: "issue-page-composer", delivers: false, write: "comment-edit" },
  { box: "threads-reply", delivers: true, write: "comment" },
  { box: "threads-comment-edit", delivers: false, write: "comment-edit" },
  { box: "threads-message", delivers: false, write: "message-reply" },
  { box: "threads-new-thread", delivers: false, write: "issue-message" },
  { box: "inbox-thread-reply", delivers: true, write: "comment" },
  { box: "inbox-thread-reply", delivers: false, write: "message-reply" },
  { box: "margin-composer", delivers: true, write: "comment" },
  { box: "margin-composer", delivers: true, write: "suggestion" },
  { box: "margin-composer", delivers: false, write: "ask" },
  { box: "margin-comment-edit", delivers: false, write: "comment-edit" },
  { box: "margin-thread-reply", delivers: true, write: "comment" },
  { box: "document-body", delivers: false, write: "document-text" },
  { box: "agents-row-composer", delivers: false, write: "agent-message" },
  { box: "agents-row-composer", delivers: true, write: "comment" },
  { box: "agents-row-composer", delivers: false, write: "message-reply" },
  { box: "agent-live-composer", delivers: false, write: "agent-message" },
  { box: "suggestion-replacement", delivers: false, write: "suggestion" },
  { box: "ask-option-label", delivers: false, write: "ask" },
  { box: "ask-option-description", delivers: false, write: "ask" },
  { box: "ask-answer", delivers: true, write: "ask-answer" },
  { box: "ask-answer", delivers: true, write: "ask-back" },
  { box: "ask-decline-note", delivers: false, write: "ask-decline" },
  { box: "ask-thread-reply", delivers: true, write: "comment" },
  { box: "rewrite-instructions", delivers: false, write: "rewrite-instructions" },
  { box: "decisions-change", delivers: true, write: "comment" },
  { box: "create-issue-spec", delivers: false, write: "issue-spec" },
  { box: "approval-reason", delivers: false, write: "approval-reason" },
  { box: "broadcast", delivers: false, write: "broadcast" },
  { box: "broadcast", delivers: true, write: "comment" },
  { box: "architecture-reason", delivers: false, write: "architecture-reason" },
  { box: "priority-description", delivers: false, write: "priority-description" },
  { box: "priority-title", delivers: false, write: "priority-title" },
  { box: "issue-title", delivers: false, write: "issue-title" },
  { box: "delivery-production-jobs", delivers: false, write: "delivery-settings" },
  { box: "delivery-population-authors", delivers: false, write: "delivery-settings" },
  { box: "delivery-excluded-repos", delivers: false, write: "delivery-settings" },
];

export function dispatchWritingBox(
  box: DispatchWritingBox,
  write: DispatchWriting
): DispatchWritingBoxRow {
  const row = DISPATCH_WRITINGS.find((one) => one.box === box && one.write === write);
  if (row === undefined) {
    throw new Error(`no writing row for ${box} writing ${write}`);
  }
  return row;
}
