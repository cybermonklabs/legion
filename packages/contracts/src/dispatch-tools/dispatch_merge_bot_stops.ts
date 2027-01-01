import { type DispatchToolSpec, mergeBotStopsValidation } from "./shared";

export function dispatch_merge_bot_stops() {
  return {
    name: "dispatch_merge_bot_stops",
    order: 3675,
    example: { repo: "acme/widgets", limit: 20 },
    description:
      "List the record of the stops of the merge bot's landings, newest first: in which repository, who stopped the landings, when and why, who started them again, when and why, and the send records that a stop removed before their sends settled. " +
      "GitHub may have taken each removed send: check the repository's pull requests on GitHub. " +
      "Any signed-in caller may read it, except a restricted member. " +
      "A stop with no one who started the landings again still stands, and while it stands the bot posts no new merge-bot success and sends no new merge call in its repository; dispatch api --path '/api/v2/settings?include=merge_bot' reads the state that stands in each repository. " +
      "Where more stops follow, it prints the next page's token, which --page takes with the same --repo.",
    arguments: (z) => ({
      repo: z.string().describe("Only the stops in this repository, owner/name.").optional(),
      limit: z
        .number({ int: true, min: 0, max: 200 })
        .describe("Maximum stops, 0-200; default 50. 0 prints the number of stops alone.")
        .optional(),
      page: z
        .string({ min: 1 })
        .describe(
          "The next page's token, as the page before it printed it; it holds that page's --repo."
        )
        .optional(),
      json: z.boolean().describe("Print the full response as JSON.").optional(),
    }),
    validation: mergeBotStopsValidation,
    strict: true,
  } as const satisfies DispatchToolSpec;
}
