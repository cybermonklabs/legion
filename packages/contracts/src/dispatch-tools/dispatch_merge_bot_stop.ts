import { type DispatchToolSpec, MERGE_BOT_STOP_REASON_MAX, mergeBotStopProblem } from "./shared";

export function dispatch_merge_bot_stop() {
  return {
    name: "dispatch_merge_bot_stop",
    order: 3625,
    example: { repo: "acme/widgets", reason: "main is red" },
    description:
      "Stop the merge bot's landings in one repository that the merge window serves, and say why, until dispatch merge-bot-resume starts them again. " +
      "Use a person's credential: a person's sign-in or personal token, or the owner proxy's session token, which acts for a person; Dispatch refuses an agent token that acts for no person, and a restricted member. " +
      "While the stop stands, the bot posts no merge-bot success and sends no merge call in the repository: a landing under way stops before its next merge call, a merge call already sent is not taken back, the bot still takes back each success that no merge holds, and stagings stay in place. " +
      "The stop commits at once; the command answers once each post or merge call that the bot began there before it has returned or passed its deadline, 65 seconds at most, and the bot begins nothing more there while the stop stands. If the command fails or times out, read the settings: the stop may stand all the same. " +
      "Sending the state that already stands changes nothing, and dispatch api GET '/api/v2/settings?include=merge_bot' reads the state without a write.",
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
