import { DISPATCH_EVENT_BODY_MAX } from "../dispatch-tools-constants";
import { answerValidation, type DispatchToolSpec } from "./shared";

export const dispatch_answer = {
  name: "dispatch_answer",
  order: 900,
  example: {
    ask: "01234567-0000-4000-8000-000000000001",
    options: ["Ship"],
    edited_at: "null",
  },
  description:
    "Answer an open ask in the name of the person your token names: what that person's " +
    "answer on the ask's card in Dispatch records. Use it only for a person who lets you answer " +
    "for them. Dispatch records the answer as the person's, and records this session as the " +
    "agent that made it. edited_at names the wording of the ask that you read: the time the " +
    "Edited: line of dispatch read prints, or the literal null for an ask that dispatch read " +
    "shows no Edited: line for. When the ask changed after that, Dispatch refuses the answer " +
    "with 409 ASK_EDITED and records nothing: read the ask again before you answer. options " +
    "lists the chosen option labels, at most one on a single-select ask. text is the answer's " +
    `own words, at most ${DISPATCH_EVENT_BODY_MAX} characters. An answer gives at least one of ` +
    "the two. An approval request is refused after the ask is read and before any write: its " +
    "answer is a review of a document version, which the person records on the document's " +
    "page in Dispatch. Dispatch takes an answer only from " +
    "a token that holds the person scope, and refuses any other with 403 " +
    "OAUTH_SCOPE_REQUIRED. An option the ask does not list, or a second one on a single-select " +
    "ask, is 400 INVALID_ANSWER; an ask already answered is 409 ASK_CLOSED, one already " +
    "resolved 409 ASK_RESOLVED, and one on a closed issue 409 ISSUE_CLOSED. The answer goes to " +
    "the agent that asked, to each follower of the ask, and to each agent and role its text " +
    "names.",
  arguments: (z) => ({
    ask: z
      .string()
      .describe(
        "The ask to answer: its whole id (uuid), or a dispatch://KEY/ask/<id> or " +
          "dispatch://PROJECT/artifact/<slug>/ask/<id> reference with the whole id."
      ),
    options: z
      .array(z.string({ min: 1 }), { max: 8 })
      .describe(
        "The label of an option the answer chooses, exactly as the ask lists it under " +
          "Options: in dispatch read, without the ' — ' and the description after it; " +
          "repeated, one per option, for a multi-select ask."
      )
      .optional(),
    text: z
      .string({ max: DISPATCH_EVENT_BODY_MAX })
      .describe(
        "The answer's own words, beside the options or in their place. They go to the agent " +
          "that asked."
      )
      .optional(),
    edited_at: z
      .string({ min: 1 })
      .describe(
        "The wording of the ask you read: the time its Edited: line in dispatch read prints, " +
          "or the literal null for an ask never edited. Dispatch refuses the answer for any " +
          "other wording."
      ),
  }),
  validation: answerValidation,
  strict: true,
} as const satisfies DispatchToolSpec;
