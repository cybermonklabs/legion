import {
  BODY_BLOCK_RULE,
  commentValidation,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  imagesArgument,
  WRITE_REFUSAL_RETRY,
} from "./shared";

export function dispatch_comment() {
  return {
    name: "dispatch_comment",
    order: 1500,
    example: { issue: "DSP-1", body: "Step 3 never stops retrying when the list is empty." },
    description:
      "Comment on an issue or document, reply in a comment thread or under an ask, or post to one agent session with --session. " +
      "Use dispatch suggest for an exact replacement. " +
      "Ask for clarification in the ask's thread, or use dispatch edit-ask to reword it. " +
      "A comment does not answer an ask. Use dispatch answer only with the person's authorization to answer for them. " +
      "A person-picker link such as [@Bob](dispatch://person/bob@example.com) puts the thread in that person's Inbox if they can read the project and did not write the comment. " +
      "A plain reference to a person does not mention them. " +
      "When the result lists an audience, Dispatch calculates it at reply time and recalculates it on replay. " +
      "This list is not a delivery receipt. Unknown or missing does not mean nobody. " +
      "Use --issue for an issue, --project with --artifact for a project document, or --ref to name the issue or document. " +
      "If you omit all three selectors, the command uses the issue or document a --reply-to reference names, else the issue --under names, else LEGION_ISSUE. Explicit selectors must agree. " +
      "With none of them, --reply-to <id> with a whole comment ID posts in that comment's conversation instead, including a direct conversation. " +
      "An answer in a direct conversation reaches that conversation alone: its links notify nobody, and it takes no mentions. " +
      "Use --session alone for a direct post with no issue; read it with dispatch read --comment <id>. " +
      "Use --delivery btw, aside or steer to set how mentioned agents receive the comment; the default is steer. " +
      WRITE_REFUSAL_RETRY,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z
        .string()
        .describe("Document ID, slug, or filename. A quote needs a document named here or in ref.")
        .optional(),
      ref: z.string().describe("Optional dispatch:// issue or document reference.").optional(),
      under: z
        .string()
        .describe(
          "Pass the dispatch:// address of the issue, or of an ask, comment, message, requirement or check of it, to write under that node of the issue's conversation tree: under an ask, comment or message the comment is a reply."
        )
        .optional(),
      after: z
        .string()
        .describe(
          "With --under, pass the dispatch:// address of the node right above the comment's place among the nodes right under that node, or the --under address itself for the first place."
        )
        .optional(),
      responds_to: z
        .string()
        .describe(
          "Pass the dispatch:// address of the earlier ask or comment of the issue that the comment responds to, one that stands right under the same node: without --under the comment goes under that node too, and without --after right after that row and the rows that respond to it."
        )
        .optional(),
      note: z
        .boolean()
        .describe(
          "Mark a comment that is for everyone on the issue: it stands under All in the issue's Conversation and comes to nobody's Inbox. " +
            "If you need a person to read or answer it, name them with --mention-person instead. " +
            "Without either, a comment that names nobody stands under Agents. " +
            "Omit project, artifact, quote, occurrence, reply_to, reply_to_ask and mentions."
        )
        .optional(),
      quote: z
        .string()
        .describe("Optional exact passage. Dispatch marks the quoted text.")
        .optional(),
      occurrence: z
        .number({ int: true, min: 0 })
        .describe("Optional zero-based occurrence of quote.")
        .optional(),
      body: z
        .string()
        .describe(
          `Write the comment. ${BODY_BLOCK_RULE} The lines images appends count toward it. ` +
            "Links to agents and roles in authored prose notify those targets. Links in quotes, code and footnote definitions remain citations."
        ),
      reply_to: z
        .string()
        .describe(
          "Pass a comment ID to reply in its thread. " +
            "The CLI also takes a unique start of the ID, at least 8 hex characters, which it looks up on the issue or document of the call, " +
            "or a reference: dispatch://KEY/comment/<id> or dispatch://PROJECT/artifact/<document>/comment/<id>. " +
            "Add #b-<block id> to a reference to reply to a passage. " +
            "Give a whole ID without issue, project, artifact, quote or ref to post in that comment's conversation, including a direct conversation. " +
            "Replies can reach thread participants and the issue's routed session. Use --reply-to-ask to reply directly to an ask."
        )
        .optional(),
      session: z
        .string({ min: 1 })
        .describe(
          "Bare session ID for a direct post in that session's conversation, with no issue or document. " +
            "Omit issue, project, artifact, quote, ref, reply_to_ask, turn, under, after, responds_to and note. With reply_to, continues that conversation. " +
            "Needs the person scope. Mentions only that session."
        )
        .optional(),
      delivery: z
        .enum(["btw", "aside", "steer"])
        .describe(
          "btw is answered in a side turn. aside is picked up at the session's next step. " +
            "steer, the default, reaches a mentioned session as a comment card, and the session of a direct post as if you had typed it."
        )
        .optional(),
      reply_to_ask: z
        .string()
        .describe(
          "Pass an ask ID to reply in its thread, or dispatch://KEY/ask/<id>#b-<part id> to reply to one part. " +
            "Use this flag instead of --reply-to. Ask followers receive replies from agents too. " +
            "A reply on an answered or resolved ask returns the thread to each participating person's Inbox if they can still read the project. " +
            "Reply there to answer a person, ask them a question, disagree, give a fact they need, or add a required record line. " +
            "Keep any mentions the record requires. Use Envoy to reach an agent. " +
            "Reply with a correction if your earlier words could make the person decide or act wrongly. Otherwise use dispatch edit-comment."
        )
        .optional(),
      turn: z
        .enum(["agent", "human"])
        .describe(
          "With --reply-to-ask on an open ask, use agent to wait on the agent or human (the default) to wait on the person. " +
            "Neither changes an active snooze. The ask stays under Snoozed in the web Inbox and Later in dispatch inbox. " +
            "If a new version moved an approval request to you, only dispatch request-approval returns it to the person."
        )
        .optional(),
      mentions: z
        .array(z.string())
        .describe(
          "Add role:<name>, session:<id> or person:<login> targets. Use lowercase letters, digits or hyphens in role names. " +
            "Session IDs may use letters, digits, underscores or hyphens. For a person who has signed in, use a lowercase email with a dotted domain, such as bob@example.com. " +
            "List each target once. Body links dispatch://agent/<id> and dispatch://role/<name> in authored prose also send the comment. Links in quotes, code and footnote definitions remain citations. " +
            "The limit is 10 distinct role or session targets across the list and body. Person mentions put the thread in the person's Inbox and do not count toward the limit. " +
            "Dispatch uses --delivery (default steer) to deliver comment cards, not typed input. " +
            "Dispatch can retry temporary delivery failures. Read each attempt's state and role holder in the result. " +
            "Kept means Envoy queued the attempt. Correct a refused target, or put the reference in a quote or code."
        )
        .optional(),
      images: imagesArgument(
        z,
        "the issue (or the project document's project; for session, that session's conversation, dispatch://agent/<session id>; for a reply_to in a direct conversation, your own conversation, dispatch://agent/<your session id>)"
      ),
    }),
    validation: commentValidation,
  } as const satisfies DispatchToolSpec;
}
