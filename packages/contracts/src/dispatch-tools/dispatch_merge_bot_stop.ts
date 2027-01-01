import { type DispatchToolSpec, MERGE_BOT_STOP_REASON_MAX, mergeBotStopProblem } from "./shared";

export function dispatch_merge_bot_stop() {
  return {
    name: "dispatch_merge_bot_stop",
    order: 3625,
    example: { repo: "acme/widgets", reason: "main is red" },
    description:
      "Stop the merge bot's landings in one repository until dispatch merge-bot-resume clears the stop. " +
      "Use a person's credential: a person's sign-in or personal token, or an agent token that names a person. " +
      "While the stop stands, the bot posts no merge-bot success and sends no merge call in the repository. " +
      "A landing under way stops before its next merge call, a merge already sent finishes, and stagings stay in place. " +
      "Where a stop already stands, Dispatch keeps it as it is and the answer names it.",
    arguments: (z) => ({
      repo: z.string().describe("The repository, owner/name."),
      reason: z
        .string()
        .describe(
          `Why the landings stop, in your words, 1 to ${MERGE_BOT_STOP_REASON_MAX} characters.`
        ),
      json: z.boolean().describe("Print the full response as JSON.").optional(),
    }),
    validation: {
      check: (value) => mergeBotStopProblem(value) === undefined,
      message: "repo must be owner/name and reason must say why",
      refusal: (value) =>
        mergeBotStopProblem(value) ?? "repo must be owner/name and reason must say why",
    },
    strict: true,
  } as const satisfies DispatchToolSpec;
}
