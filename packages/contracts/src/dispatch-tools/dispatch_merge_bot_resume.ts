import { type DispatchToolSpec, MERGE_BOT_STOP_REASON_MAX, mergeBotStopProblem } from "./shared";

export function dispatch_merge_bot_resume() {
  return {
    name: "dispatch_merge_bot_resume",
    order: 3650,
    example: { repo: "acme/widgets", reason: "main is green again" },
    description:
      "Start the merge bot's landings again in one repository that the merge window serves, where dispatch merge-bot-stop stopped them, and say why. " +
      "Use a person's credential: a person's sign-in or personal token, or the owner proxy's session token, which acts for a person; Dispatch refuses an agent token that acts for no person, and a restricted member. " +
      "The bot then posts merge-bot success and sends merge calls in the repository again, and the stagings that stayed in place while the stop stood are kept. " +
      "Sending the state that already stands changes nothing, and dispatch api GET '/api/v2/settings?include=merge_bot' reads the state without a write.",
    arguments: (z) => ({
      repo: z.string().describe("The repository, owner/name."),
      reason: z
        .string()
        .describe(
          `Why the landings start again, in your words, 1 to ${MERGE_BOT_STOP_REASON_MAX} characters.`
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
