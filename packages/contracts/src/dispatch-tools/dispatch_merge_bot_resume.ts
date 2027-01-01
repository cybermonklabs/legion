import { type DispatchToolSpec, mergeBotRepoProblem } from "./shared";

export function dispatch_merge_bot_resume() {
  return {
    name: "dispatch_merge_bot_resume",
    order: 3650,
    example: { repo: "acme/widgets" },
    description:
      "Clear the stop of the merge bot's landings in one repository, so the bot lands there again, and print the stop it cleared. " +
      "Use a person's credential: a person's sign-in or personal token, or an agent token that names a person. " +
      "A staging that waited in flight while the stop stood lands after the stop is cleared. " +
      "Where no stop stands, Dispatch changes nothing and says so.",
    arguments: (z) => ({
      repo: z.string().describe("The repository, owner/name."),
      json: z.boolean().describe("Print the full response as JSON.").optional(),
    }),
    validation: {
      check: (value) => mergeBotRepoProblem(value) === undefined,
      message: "repo must be owner/name",
      refusal: (value) => mergeBotRepoProblem(value) ?? "repo must be owner/name",
    },
    strict: true,
  } as const satisfies DispatchToolSpec;
}
