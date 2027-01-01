import { type DispatchToolSpec, MERGE_BOT_STOP_REASON_MAX, mergeBotStopProblem } from "./shared";

export function dispatch_merge_bot_stop() {
  return {
    name: "dispatch_merge_bot_stop",
    order: 3625,
    example: { repo: "acme/widgets", reason: "main is red" },
    description:
      "Stop the merge bot's landings in one repository that the merge window serves, and say why, until dispatch merge-bot-resume starts them again. " +
      "Use a person's credential: a person's sign-in or personal token, or the owner proxy's session token, which acts for a person; Dispatch refuses an agent token that acts for no person, and a restricted member. " +
      "While the stop stands, the bot posts no new merge-bot success and sends no new merge call in the repository: a landing under way stops before its next merge call, a merge call already sent is not taken back, the bot still posts the merge-bot failure that takes back each success that no merge holds, and stagings stay in place. " +
      "The command answers once no post or merge call that the bot began there before the stop can still begin: once each has returned, or, where its sender went away, about 65 seconds after the stop. It prints the state that the stop made. " +
      "If the command fails, times out or answers MERGE_BOT_STOP_UNCONFIRMED, read the settings: the stop may stand all the same, and 65 seconds after a read that shows it, no earlier send can begin; or run the command again, which changes nothing and waits again. " +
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
