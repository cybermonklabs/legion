import {
  BODY_BLOCK_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  imagesArgument,
  messageValidation,
  WRITE_RECIPIENTS_RULE,
} from "./shared";

export const dispatch_message = {
  name: "dispatch_message",
  order: 2100,
  example: { issue: "DSP-1", body: "Implementation started." },
  description:
    "Post a note humans must read now: a reply to a human's message or a deliverable that landed. A to-do only a human can " +
    "complete is an ask (dispatch ask), so it reaches their inbox. Never progress or status updates - Dispatch is a high-signal " +
    "record, not a log. Not a design question (write it as an ask block in the document), a design decision you made (write it as a " +
    "`decision` block in the spec's `## Decisions` part), or document feedback (dispatch comment). " +
    "To answer a human's direct message to this session - one sent from the Agents page, which names no issue - pass that message's bare id as " +
    "in_reply_to and no issue; the reply lands in that conversation. Another call with the same in_reply_to and new text posts a follow-up, " +
    "threaded under this session's first reply; the same text again posts nothing. dispatch read --message <id> reads " +
    "that conversation back. " +
    "Every other message names its issue; keep --issue whenever the frame you answer gave one. A frame reading expects_reply: optional or " +
    "required carries a reply_with command: answer with it, on that issue. One reading false carries none and asks for no answer; where " +
    "you answer one anyway, its card names what to answer. On Oh My Pi an Agents-page Send or Aside " +
    "arrives as a user message: answer in the conversation, with no dispatch message. " +
    `${BODY_BLOCK_RULE} The lines images appends count toward it. ${ISSUE_REFERENCE}`,
  arguments: (z) => ({
    issue: z
      .string()
      .describe(
        `${ISSUE_REFERENCE} Omit it only when in_reply_to answers a human's direct message to this session.`
      )
      .optional(),
    body: z.string().describe(`Update text. ${BODY_BLOCK_RULE} ${WRITE_RECIPIENTS_RULE}`),
    in_reply_to: z
      .string()
      .describe(
        "Optional message id or dispatch://KEY/message/<id> reference to reply to, threading " +
          "this message under it so the reply stays with the original in the Conversation. " +
          "A block reference to one block of the message (dispatch://KEY/message/<id>#b-<block id>) " +
          "replies to that message and names the passage the reply answers. " +
          "A bare id with no issue answers a human's direct message to this session; a " +
          "dispatch://KEY/message/<id> names the issue its message lives on, so that form is a " +
          `reply on that issue. ${WRITE_RECIPIENTS_RULE}`
      )
      .optional(),
    images: imagesArgument(
      z,
      "the issue (a reply to a direct message: your own conversation, dispatch://agent/<your session id>)"
    ),
  }),
  validation: messageValidation,
} as const satisfies DispatchToolSpec;
