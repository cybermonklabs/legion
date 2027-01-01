import type { DispatchToolSpec } from "./shared";

export function dispatch_merge_bot_stops() {
  return {
    name: "dispatch_merge_bot_stops",
    order: 3675,
    example: {},
    description:
      "List the standing stops of the merge bot's landings, one for each repository, with who set each stop, when and why. " +
      "Use a person's credential: a person's sign-in or personal token, or an agent token that names a person. " +
      "While a stop stands, the bot posts no merge-bot success and sends no merge call in its repository, and a merge already sent finishes.",
    arguments: (z) => ({
      json: z.boolean().describe("Print the full response as JSON.").optional(),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
