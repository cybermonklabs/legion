import { type DispatchToolSpec, mergeBotDayProblem } from "./shared";

export function dispatch_merge_bot_staging() {
  return {
    name: "dispatch_merge_bot_staging",
    order: 3600,
    example: { repo: "acme/widgets", day: "2026-12-07" },
    description:
      "Read the merge bot's stagings that started on a UTC day, oldest first. " +
      "Each staging lists its verdict, ordered members, intended and sent pushes, links to CI runs and cancellation counts. " +
      "Each member departure lists its reason and any test and issue comment link. " +
      "Tests and links are empty for projects you cannot see.",
    arguments: (z) => ({
      repo: z.string().describe("The repository, owner/name."),
      day: z.string().describe("The UTC day to read, YYYY-MM-DD."),
      json: z.boolean().describe("Print the full response as JSON.").optional(),
    }),
    validation: {
      check: (value) => mergeBotDayProblem(value) === undefined,
      message: "repo must be owner/repo and day a UTC date, YYYY-MM-DD",
      refusal: (value) =>
        mergeBotDayProblem(value) ?? "repo must be owner/repo and day a UTC date, YYYY-MM-DD",
    },
    strict: true,
  } as const satisfies DispatchToolSpec;
}
