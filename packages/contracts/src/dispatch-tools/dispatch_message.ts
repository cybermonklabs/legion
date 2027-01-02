import {
  BODY_BLOCK_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  imagesArgument,
  MESSAGE_IS_A_COMMENT,
  messageValidation,
  WRITE_RECIPIENTS_RULE,
} from "./shared";

export function dispatch_message() {
  return {
    name: "dispatch_message",
    order: 2100,
    example: { issue: "DSP-1", body: "Implementation started." },
    description:
      "Post a message on an issue or answer a direct message, with a reply or completed result a person needs now, not a progress report. " +
      "Use dispatch ask for an action only a person can take. " +
      "For a design question, put an ask block in the issue's document. " +
      "For a design decision, put a decision block in the spec's Decisions section. " +
      "Use dispatch comment for document feedback. " +
      "If the incoming message includes a reply_with command, use it. " +
      "A message with expects_reply: false asks for no reply. Its card identifies the item if you need to answer anyway. " +
      "If an Agents-page Send or Aside arrives as a user message in Oh My Pi, reply there instead of calling dispatch message. " +
      `${MESSAGE_IS_A_COMMENT} Use dispatch comment --issue for an issue note, dispatch comment --reply-to <id> to answer a direct post, and dispatch read --comment <id> to read it.`,
    arguments: (z) => ({
      issue: z
        .string()
        .describe(
          `${ISSUE_REFERENCE} Name the issue when posting or replying on it. Omit --issue to answer a person's direct Agents-page message.`
        )
        .optional(),
      body: z
        .string()
        .describe(
          `Write the message. ${BODY_BLOCK_RULE} Appended image links count toward these limits. ` +
            "When the result lists an audience, Dispatch calculates it at reply time and recalculates it on replay. " +
            "This list is not a delivery receipt. Unknown or missing does not mean nobody."
        ),
      in_reply_to: z
        .string()
        .describe(
          "For an issue reply, give --issue and either the message ID or a dispatch://KEY/message/<id> link. " +
            "Append #b-<block id> to the link to reply to one passage. " +
            "To answer a person's Agents-page message with no issue, pass its bare message ID and omit --issue. " +
            "Dispatch skips a final body this session already posted in reply to that direct message. New bodies follow the first reply. " +
            "Repeating an image upload can add a new version link and post another reply. " +
            `Read the conversation with dispatch read --message <id>. ${WRITE_RECIPIENTS_RULE}`
        )
        .optional(),
      images: imagesArgument(
        z,
        "the issue (a reply to a direct message: your own conversation, dispatch://agent/<your session id>)"
      ),
    }),
    validation: messageValidation,
  } as const satisfies DispatchToolSpec;
}
