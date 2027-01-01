import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import { MESSAGE_WORDS } from "../issue-threads/message-words";
import { freeze } from "./page-structure";
import type { PartWords } from "./page-words-parts";

export const THREADS_WORDS = freeze({
  choices: {
    agents: "Agents",
    all: "All",
    mine: "Mine",
    waiting: DISPATCH_NAMES.waiting_on_you,
  },
  new_thread: MESSAGE_WORDS.new_thread,
  back_to_list: "Back to the list",
  close_record: "Close the thread and return to the list",
  kinds: {
    ask: "Ask",
    check_in: "Check-in",
    comment: MESSAGE_WORDS.comment,
    message: MESSAGE_WORDS.message,
    message_to: "Message to",
    text: "Comment on text",
  },
  daemon: "Legion daemon",
  open_in_conversation: "Open in Conversation",
  chooser: MESSAGE_WORDS.agent,
  chooser_filter: MESSAGE_WORDS.agent_filter,
  message_box: MESSAGE_WORDS.box,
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
      threads_reply_not_sent: MESSAGE_WORDS.reply_not_sent,
      threads_message_not_sent: MESSAGE_WORDS.message_not_sent,
      threads_no_delivery: MESSAGE_WORDS.no_delivery,
      threads_agent_first: MESSAGE_WORDS.agent_first,
      threads_words_first: MESSAGE_WORDS.words_first,
    },
    EMPTY_STATE_LINES: {
      threads: "This issue has no threads yet.",
      threads_mine: "No thread of this issue holds anything you wrote.",
      threads_waiting: `${DISPATCH_NAMES.nothing_is_waiting_on_you}.`,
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
