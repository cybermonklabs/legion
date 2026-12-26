import {
  BODY_BLOCK_RULE,
  commentValidation,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  imagesArgument,
  OWNER_REFERENCE,
  WRITE_RECIPIENTS_RULE,
  WRITE_REFUSAL_RETRY,
} from "./shared";

export const dispatch_comment = {
  name: "dispatch_comment",
  order: 1500,
  example: { issue: "DSP-1", body: "Step 3 never stops retrying when the list is empty." },
  description:
    "Add review feedback to an issue or project document quote, or reply to a question asked with dispatch ask. " +
    "Do not use it for an exact replacement; use " +
    "dispatch suggest instead. A quote anchor is pinned to its block. " +
    "A reply under an open ask asks for clarification, not an answer: answer it with reply_to_ask, or reword the ask with dispatch edit-ask, rather than opening a second ask. " +
    "A party reference in the body delivers this comment to an agent session (dispatch://agent/<session id>) or a role (dispatch://role/<token>). " +
    "This tool sends no delivery mode, so Dispatch steers that party. " +
    "A session ID that cannot be used as a delivery target, such as one with a dot or a colon, is refused with 400 MENTION_INPUT. " +
    "A person-picker link such as [@Bob](dispatch://person/bob@example.com) puts the thread in that person's Inbox if they can read the project and did not write the comment. " +
    "A plain reference to a person does not mention them. References in backticks or in a code block reach nobody. " +
    `${BODY_BLOCK_RULE} The lines images appends count toward it. ${WRITE_REFUSAL_RETRY} ${OWNER_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
    project: z.string().describe("Project key owning the document.").optional(),
    artifact: z
      .string()
      .describe("Project document artifact id, slug, or filename required when quote is given.")
      .optional(),
    ref: z.string().describe("Optional dispatch:// issue or document reference.").optional(),
    quote: z.string().describe("Optional exact quoted document text.").optional(),
    occurrence: z
      .number({ int: true, min: 0 })
      .describe("Optional zero-based occurrence of quote.")
      .optional(),
    body: z.string().describe(`Review comment. ${BODY_BLOCK_RULE}`),
    reply_to: z
      .string()
      .describe(
        "A comment id (uuid); replying to any comment in a thread continues that thread (an " +
          "ask's clarification thread included). A block reference to one block of the comment " +
          "(dispatch://KEY/comment/<id>#b-<block id>) replies to that comment and names the " +
          "passage the reply answers. To reply to an ask, use reply_to_ask with the ask id, or " +
          `with a reference to one of its parts, instead. Replies can reach thread participants and the issue's current route. ${WRITE_RECIPIENTS_RULE}`
      )
      .optional(),
    reply_to_ask: z
      .string()
      .describe(
        "Optional ask id to reply to, threading this comment under that question. A block " +
          "reference to one part of the ask (dispatch://KEY/ask/<id>#b-<part id>, the id an " +
          "option or the answer carries) threads under that ask and names the part the reply " +
          `answers. Mutually exclusive with reply_to. Ask followers receive replies from agents too. ${WRITE_RECIPIENTS_RULE}`
      )
      .optional(),
    turn: z
      .enum(["agent", "human"])
      .describe(
        "Only with reply_to_ask, on an open ask: who holds the turn after this reply. agent: a " +
          "progress note - you keep the turn and the ask stays 'Waiting on agents' for the human; " +
          "human (default): you need the human to act - the ask returns to 'Waiting on you'. An " +
          "answered or resolved ask has no turn: whatever turn says, a reply under it reaches the " +
          "Inbox of each person who asked, answered or replied in its thread, so write one there " +
          "only to answer what a person asked there, or with your own question, a disagreement, a " +
          "fact a person needs to decide or act or a record line a skill fixes for a program to " +
          "read, never an acknowledgement, a status update nobody asked for or a correction of your " +
          "earlier words that nobody would act on wrongly now: fix that comment with dispatch " +
          "edit-comment instead. Write to another agent by Envoy, not there; a record line keeps " +
          "any mention its form names. " +
          "human does not apply to an approval request a newer version moved: it stays with you " +
          "until dispatch request-approval hands it back at the current version."
      )
      .optional(),
    mentions: z
      .array(z.string())
      .describe(
        "Targets the comment mentions in addition to the ones in its body: role:<name> " +
          "(lowercase letters, digits and -), session:<id> (letters, digits, _ and -), or " +
          "person:<login> (a lowercase email with a dotted domain, such as bob@example.com). " +
          "Do not repeat a target in this list. A person must have signed in before. " +
          "A person mention puts the thread in their Inbox. It does not count toward the limit of 10 agent deliveries. " +
          "Role and session targets from this list and the body count toward that limit, each target once. " +
          "Dispatch retries failed agent deliveries and records every attempt on the comment. " +
          `The result reports each attempt's recorded state, holder and kept copy. ${WRITE_RECIPIENTS_RULE}`
      )
      .optional(),
    images: imagesArgument(z, "the issue (or the project document's project)"),
  }),
  validation: commentValidation,
} as const satisfies DispatchToolSpec;
