import { freeze } from "./page-structure";
import type { PartWords } from "./page-words-parts";

export const THREADS_WORDS = freeze({
  choices: {
    agents: "Agents",
    all: "All",
    mine: "Mine",
    waiting: "Waiting on me",
  },
  new_thread: "New thread",
  new_comment: "New comment",
  new_question: "New question",
  handoffs: "Handoffs",
  handoffs_loading: "Loading handoffs…",
  handoffs_empty: "No handoffs.",
  handoffs_retry: "Retry loading handoffs",
  handoff_version: "handoff, version",
  handoff_missing: "This issue holds no handoff at this address.",
  accept_suggestion: "Accept suggestion",
  reject_suggestion: "Reject suggestion",
  reopen_comment: "Reopen",
  resolve_comment: "Resolve",
  retry_action: "Retry",
  open_quoted_post: "Open quoted post",
  open_in_document: "Open in document",
  back_to_list: "Back to the list",
  close_record: "Close the thread and return to the list",
  jump_to_latest: "Jump to latest",
  unread: "New",
  kinds: {
    ask: "Question",
    comment: "Comment",
    message: "Message",
    message_to: "Message to",
    text: "Comment on text",
  },
  daemon: "Legion daemon",
  open_in_conversation: "Open in Conversation",
  chooser: "Agent",
  chooser_filter: "Filter agents",
  message_box: "Message",
} as const);

const UNASKED: readonly unknown[] = [THREADS_WORDS];
const ANSWERS: readonly unknown[] = [];

export default {
  add: {
    ANSWER_LINES: {
      threads_unreadable: "Could not load the threads.",
      threads_older_build:
        "The server that answered cannot list threads yet, because a new release is in progress.",
      threads_not_found: "This issue holds no thread at this address.",
      threads_reply_not_sent: "Could not send the reply.",
      threads_message_not_sent: "Could not send the message.",
      threads_no_delivery:
        "This agent advertises no delivery mode, so a message sent to it records a failed attempt.",
    },
    EMPTY_STATE_LINES: {
      threads: "This issue has no threads yet.",
      threads_mine: "No thread of this issue holds anything you wrote.",
      threads_waiting: "No thread waits on you.",
      threads_agents: "No thread of this issue is between agents alone.",
      threads_none_open: "Open a thread from the list, or start one with New thread.",
    },
    FILTER_SIGNAL_WORDS: {
      new_replies: "with new replies to you",
    },
  },
  unasked: UNASKED,
  answers: ANSWERS,
} as const satisfies PartWords;
