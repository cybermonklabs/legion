import { BODY_BLOCK_RULE, type DispatchToolSpec, MESSAGE_IS_A_COMMENT } from "./shared";

export function dispatch_send_to_agent() {
  return {
    name: "dispatch_send_to_agent",
    order: 2400,
    example: {
      session: "01234567-0000-4000-8000-000000000001",
      body: "DSP-1: the rota is nowhere written down. Please write it up.",
      delivery: "aside",
    },
    description:
      "Send a message to one agent in its own conversation. Use a credential with the person scope. " +
      "Send once. A pending attempt can still deliver, and a new call can send a duplicate. " +
      "Check the latest attempt. The session can receive a queued message if it runs again within the time shown. " +
      "Use the returned ID with dispatch read --message <id> to check the conversation and any reply. " +
      "To post on an issue, use dispatch comment --issue. " +
      `${MESSAGE_IS_A_COMMENT} dispatch comment --session <id> --delivery <mode> posts the same post, and dispatch read --comment <id> reads it.`,
    arguments: (z) => ({
      session: z
        .string({ min: 1 })
        .describe("Bare session ID. For an issue's claim holder, use the session ID on its claim."),
      body: z
        .string({ min: 1 })
        .describe(
          `Name the issue in the message if it concerns one. This command does not attach an issue. ${BODY_BLOCK_RULE}`
        ),
      delivery: z
        .enum(["btw", "aside", "steer"])
        .describe(
          "Use btw for a side question with a separate reply, not a work request. On Oh My Pi it cannot use tools. " +
            "Use aside to add a note alongside the session's work or steer to direct it. The host may accept either as user input. " +
            "Use a mode the target session advertises. Dispatch does not fall back to another delivery mode."
        ),
      in_reply_to: z
        .string()
        .describe(
          "Pass a message ID in the same conversation to reply. Omit it to start a conversation."
        )
        .optional(),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
