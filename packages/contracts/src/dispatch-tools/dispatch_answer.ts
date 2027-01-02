import { DISPATCH_EVENT_BODY_MAX } from "../dispatch-tools-constants";
import { answerValidation, type DispatchToolSpec } from "./shared";

export function dispatch_answer() {
  return {
    name: "dispatch_answer",
    order: 900,
    example: {
      ask: "01234567-0000-4000-8000-000000000001",
      options: ["Ship"],
      edited_at: "null",
    },
    description:
      "Answer an open ask only if the person authorized you to answer for them. Use their credential with the person scope. " +
      "Dispatch refuses pod credentials and credentials limited to approvals. " +
      "Dispatch records their answer and the agent that gave it. Supply options, text, or both. " +
      "The command refuses approval requests. Have the person review the version on the document page in Dispatch. " +
      "The answer reaches the ask's current followers. The agent that asked follows by default.",
    arguments: (z) => ({
      ask: z
        .string()
        .describe(
          "Full ask ID or a dispatch://KEY/ask/<id> or dispatch://PROJECT/artifact/<slug>/ask/<id> link with the full ID."
        ),
      options: z
        .array(z.string({ min: 1 }), { max: 8 })
        .describe(
          "Copy each selected label from Options in dispatch read, without its description. " +
            "Give at most one label for a single-choice ask."
        )
        .optional(),
      text: z
        .string({ max: DISPATCH_EVENT_BODY_MAX })
        .describe(
          `Pass the person's words, with or instead of selected options. Limit: ${DISPATCH_EVENT_BODY_MAX} UTF-16 code units. ` +
            "Valid dispatch://agent/<id> and dispatch://role/<name> links in authored prose notify those targets. Links in quotes, code, footnote definitions and option labels remain citations."
        )
        .optional(),
      edited_at: z
        .string({ min: 1 })
        .describe(
          "In dispatch read, copy the Edited: time between State: and Ask id:. Use the literal null if that line is absent there. " +
            "ASK_EDITED means Dispatch recorded nothing. Read the new question and get the person's answer to it before retrying."
        ),
    }),
    validation: answerValidation,
    strict: true,
  } as const satisfies DispatchToolSpec;
}
