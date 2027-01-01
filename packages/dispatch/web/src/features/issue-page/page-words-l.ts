import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import { COMPOSER_WORDS, DISCARD_DRAFT_LABEL, OFFER_LABELS } from "../conversation/composer-words";
import { MODE_LABELS, TITLES_JOINER } from "../conversation/delivery";
import { ADDRESS_WORDS, DELIVERY_COMMANDS } from "../conversation/send-words";
import {
  notSentText,
  SEND_KIND_WORDS,
  STOP_TRYING_LABEL,
  STOPPING_LABEL,
  STOPPING_REASON,
} from "../writes/write-words";
import { freeze } from "./page-structure";
import type { PartWords } from "./page-words-parts";

export const ADDRESS_FALLBACK_WORDS = freeze({
  back: { after: "", before: "Back to " },
  block: {
    heading: "No row for this block",
    line: { after: "'s outline.", before: "That link names no row of " },
  },
  children: {
    heading: "No child issues",
    line: { after: ", which has none.", before: "That link names the child issues of " },
  },
  items: {
    ask: {
      missing: {
        heading: "Ask not found",
        line: {
          after: " — it may have been deleted.",
          before: "That link doesn't name an ask on ",
        },
      },
      unreadable: { heading: "Couldn't load this ask", message: "Couldn't load this ask." },
    },
    comment: {
      missing: {
        heading: "Comment not found",
        line: {
          after: " — it may have been deleted.",
          before: "That link doesn't name a comment on ",
        },
      },
      unreadable: { heading: "Couldn't load this comment", message: "Couldn't load this comment." },
    },
    message: {
      missing: {
        heading: "Message not found",
        line: {
          after: " — it may have been deleted.",
          before: "That link doesn't name a message on ",
        },
      },
      unreadable: { heading: "Couldn't load this message", message: "Couldn't load this message." },
    },
  },
} as const);

export const CURRENT_POINT = "location" as const;

function movedAnswer({ noun }: { readonly noun: string }) {
  return {
    after: ", and a new write here can repeat it.",
    before: `Dispatch has not confirmed this ${noun} sent `,
  };
}

export const COMPOSER_ANSWER_WORDS = freeze({
  address: { prepositions: ADDRESS_WORDS.prepositions, reply: ADDRESS_WORDS.reply },
  changed_edit:
    "This comment changed since you wrote your edit, so the field shows it as it reads now and your edit is kept here:",
  commands: DELIVERY_COMMANDS,
  deleted_reply: {
    ask: "The ask this reply answers was deleted and takes no reply, so press Write on the issue instead to send it on the issue.",
    comment:
      "The comment this reply answers was deleted and takes no reply, so press Write on the issue instead to send it on the issue.",
    message:
      "The message this reply answers was deleted and takes no reply, so press Write on the issue instead to send it on the issue.",
  },
  delivery: {
    deaf: {
      mixed:
        " advertise no delivery mode this Dispatch knows or cannot reach their conversations, so sending it records a failed attempt.",
      unknown: {
        many: " list no delivery mode this Dispatch knows, so sending it records a failed attempt.",
        one: " lists no delivery mode this Dispatch knows, so sending it records a failed attempt.",
      },
      unlisted: {
        many: " advertise no delivery mode while their plugins cannot reach their conversations, so sending it records a failed attempt.",
        one: " advertises no delivery mode while its plugin cannot reach its conversation, so sending it records a failed attempt.",
      },
    },
    plain: COMPOSER_WORDS.delivery.plain,
    unsupported: {
      after: COMPOSER_WORDS.delivery.unsupported.after,
      before: COMPOSER_WORDS.delivery.unsupported.before,
      instead: {
        ...COMPOSER_WORDS.delivery.unsupported.instead,
        before: ", so sending it records a failed attempt; prefix with ",
      },
    },
  },
  elsewhere: {
    address: {
      after: ", so go back there to send it, or discard it.",
      before: "This message was written ",
    },
    gone: {
      ask: {
        deleted:
          "This message was written as a reply to an ask that was deleted and takes no reply, so discard it to write here.",
        gone: "This message was written as a reply to an ask that is no longer listed, so discard it to write here.",
      },
      comment: {
        deleted:
          "This message was written as a reply to a comment that was deleted and takes no reply, so discard it to write here.",
        gone: "This message was written as a reply to a comment that is no longer listed, so discard it to write here.",
      },
      message: {
        deleted:
          "This message was written as a reply to a message that was deleted and takes no reply, so discard it to write here.",
        gone: "This message was written as a reply to a message that is no longer listed, so discard it to write here.",
      },
    },
    reply:
      "This message was written as a reply, so press Reply on that row again to send it, or discard it.",
  },
  gone_reply: {
    after: {
      deleted: {
        now: " that your reply answered was deleted and takes no reply, so your reply is kept here:",
        waits:
          " that your reply answered was deleted and takes no reply, so your reply is kept here to use in this field once it is empty:",
      },
      gone: {
        now: " that your reply answered is no longer listed, so your reply is kept here:",
        waits:
          " that your reply answered is no longer listed, so your reply is kept here to use in this field once it is empty:",
      },
    },
    before: { ask: "The ask by ", comment: "The comment by ", message: "The message by " },
  },
  kept_reply: {
    ask: {
      after: " is kept: press Reply on that ask to go on with it.",
      before: "Your reply to the ask by ",
    },
    comment: {
      after: " is kept: press Reply on that comment to go on with it.",
      before: "Your reply to the comment by ",
    },
    message: {
      after: " is kept: press Reply on that message to go on with it.",
      before: "Your reply to the message by ",
    },
  },
  late: "Still sending, since Dispatch has not confirmed it yet: it keeps trying, and the message is delivered once.",
  refused: {
    ANCHOR_MISSING:
      "The words this comment is on are no longer in their document, so it cannot be placed there and your words are kept.",
    CAP_EXCEEDED:
      "Dispatch takes nothing this long, so your words are kept to shorten and send again.",
    DECISION_BLOCK_IN_BODY:
      "A decision cannot stand in a comment, so your words are kept to take it out and send again.",
    INVALID_INPUT:
      "Dispatch could not take this as it is written, so your words are kept to change and send again.",
    ISSUE_CLOSED: "This issue is closed and takes no ask, so your words are kept.",
    KEY_REUSED:
      "Dispatch had already taken other words under this send's key, so this was not sent and your words are kept.",
    POST_DELETED:
      "What you wrote this for has been deleted, so it cannot go there and your words are kept.",
    other: "Dispatch refused this message or did not answer, and your words are kept.",
  },
  send_refusals: COMPOSER_WORDS.refusals,
  stopped: {
    doubted:
      "Dispatch has not confirmed this message, which may be delivered, and a Retry may deliver it a second time.",
    expired:
      "Dispatch has not confirmed this message and no longer holds its key, so a Retry sends it anew and may deliver it a second time.",
    interrupted: {
      comment: notSentText(SEND_KIND_WORDS.comment.what),
      message: notSentText(SEND_KIND_WORDS.message.what),
    },
    moved: {
      comment: movedAnswer(SEND_KIND_WORDS.comment),
      message: movedAnswer(SEND_KIND_WORDS.message),
    },
    unconfirmed: {
      after:
        " hours of the first try delivers it at most once, while a later one may deliver it twice.",
      before: "Dispatch has not confirmed this message, and a Retry within ",
    },
  },
  stopping_reason: STOPPING_REASON,
  titles_joiner: TITLES_JOINER,
  upload: {
    gone: "The document this file replaces was changed or deleted while the file uploaded, so a Retry reads it again and uploads the file.",
    other:
      "The file was not uploaded, since Dispatch refused it or did not answer, and your words are kept.",
    refused: {
      PRECONDITION_FAILED:
        "The document changed while this file uploaded, so open it to see what it says now and upload again.",
      PRECONDITION_REQUIRED:
        "Dispatch needs to know which version this file replaces, so open the document and upload again.",
    },
    stopped: {
      doubted:
        "Dispatch has not confirmed the file, which may be stored, and a Retry may store it a second time.",
      expired:
        "Dispatch has not confirmed the file and no longer holds its key, so a Retry uploads it anew and may store it a second time.",
      unconfirmed: {
        after:
          " hours of the first try stores it at most once, while a later one may store it twice.",
        before: "Dispatch has not confirmed the file, which may be stored, and a Retry within ",
      },
    },
  },
} as const);

export const BOX_PICKER_NAMES = freeze({
  kinds: {
    agent: "Agent",
    ask: "Ask",
    "ask-part": "Ask part",
    check: "Check",
    comment: "Comment",
    "comment-block": "Comment part",
    component: "Component",
    document: "Artifact",
    "document-block": "Document part",
    issue: "Issue",
    message: "Message",
    "message-block": "Message part",
    person: "Person",
    requirement: DISPATCH_NAMES.statement,
    role: "Role",
  },
  label: "References",
  parts: { blocks: "Parts", documents: "Artifacts" },
} as const);

export const BOX_PICKER_LINES = freeze({
  agents: {
    loading: "Loading the agents…",
    refilling: "The list of agents is refilling, so try again in a moment.",
    unreachable: "Could not load the agents.",
  },
  empty: "Nothing matches what you typed.",
  instruction: "Type to search.",
  parts_none: { blocks: "This holds no parts.", documents: "This agent holds no artifacts." },
  stopped_role: "not running, so not told",
  stopped_role_kept: "not running: a mention waits an hour for it",
} as const);

export default {
  add: {
    ANSWER_LINES: {
      sending: "Sending…",
      stopping: STOPPING_LABEL,
      uploading: "Uploading file…",
      uploaded_unanswered:
        "The file was uploaded, but Dispatch lost its answer, so its reference is not in the draft.",
      statement_twice:
        "The statement's words stand twice in its document, so the comment cannot be placed on it.",
      kept_on_issue:
        "What you wrote on the issue is kept: press Write on the issue instead to go on with it.",
      kept_on_statement:
        "What you wrote on a statement is kept: press Reply on that statement to go on with it.",
      kept_statement_gone:
        "The statement you wrote on has changed or is gone, so what you wrote is kept here:",
      kept_statement_gone_waits:
        "The statement you wrote on has changed or is gone, so what you wrote is kept here to use in this field once it is empty:",
    },
    CONTROL_LABELS: {
      edit_title: "Edit title",
      composer_comment_mark: "“",
      composer_question_mark: "?",
      composer_form: "Draft",
      composer_edit: "Edit comment",
      composer_mentioned: "Mentioned",
      agent_running: "running",
      agent_seen: ", seen ",
      agent_unresponsive_note:
        ", but not ended: it keeps its roles and claims, and messages to it are stored",
      discard_draft: DISCARD_DRAFT_LABEL,
      discard_my_draft: OFFER_LABELS.dropDraft,
      discard_my_edit: OFFER_LABELS.dropEdit,
      use_it_here: OFFER_LABELS.takeHere,
      use_my_edit: OFFER_LABELS.takeEdit,
      issue_placeholder: "Write on the issue…",
      issue_placeholder_phone: "Write on the issue…",
      reply_placeholder_phone: "Your reply, under the row…",
      edit_placeholder_phone: "Your comment, rewritten…",
      statement_placeholder: "Your comment on the statement…",
      statement_placeholder_phone: "Comment on the statement…",
      mode_aside: MODE_LABELS.aside,
      mode_btw: MODE_LABELS.btw,
      mode_send: MODE_LABELS.steer,
      stop_trying: STOP_TRYING_LABEL,
      target_end_mark: "×",
      target_separator: "·",
    },
  },
  unasked: [BOX_PICKER_NAMES],
  answers: [ADDRESS_FALLBACK_WORDS, COMPOSER_ANSWER_WORDS, BOX_PICKER_LINES],
} as const satisfies PartWords;
