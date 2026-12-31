import {
  CONVERSATION_NODE_ANSWER,
  CONVERSATION_SOURCES,
  checkArguments,
  conversationNodeRevision,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
} from "./shared";

export function dispatch_check() {
  return {
    name: "dispatch_check",
    order: 6775,
    example: {
      issue: "DSP-1",
      serves: ["dispatch://requirement/01234567-0000-4000-8000-000000000001"],
      text: "Reload the page and count the rows.",
      negative_control: "Drop the last row on save: the count must fail.",
    },
    description:
      "Propose one check that proves requirements of an issue's spec. " +
      "--serves names each requirement it proves; the check stands under the first one, " +
      `unless --under names another source on this issue: ${CONVERSATION_SOURCES}, or a requirement it serves. ` +
      "A before_merge check, the default --when, needs --negative-control, the change that must make the check fail: " +
      "without it Dispatch refuses with 400 NEGATIVE_CONTROL_REQUIRED. " +
      "With --node dispatch://check/<uuid>, change its --text, its fields, its --serves list, move it --under another source, or --delete it. " +
      CONVERSATION_NODE_ANSWER,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      serves: z
        .array(z.string({ min: 1 }), { min: 1 })
        .describe(
          "A dispatch://requirement/<uuid> the check proves. Required to create; with --node it replaces the list."
        )
        .optional(),
      under: z
        .string({ min: 1 })
        .describe(
          "The source address the check stands under, when not the first requirement it serves."
        )
        .optional(),
      ...checkArguments(z),
      node: z
        .string({ min: 1 })
        .describe("The dispatch://check/<uuid> to change or delete.")
        .optional(),
      revision: conversationNodeRevision(z),
      delete: z
        .boolean()
        .describe(
          "With --node: delete the check, or take back your change of an accepted check while it waits, which leaves the check as it was accepted. A session deletes only a proposal it wrote that a person never accepted, and takes back only a change it wrote whole; otherwise Dispatch refuses with DELETE_NOT_PERMITTED, and a person rejects it in the issue's Conversation tab."
        )
        .optional(),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
