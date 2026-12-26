import { type DispatchToolSpec, mergeBotDayProblem } from "./shared";

export const dispatch_merge_bot_staging = {
  name: "dispatch_merge_bot_staging",
  order: 3600,
  example: { repo: "acme/widgets", day: "2026-12-07" },
  description:
    "Read the merge bot's stagings started on one UTC day, oldest first. Each staging shows " +
    "its verdict, ordered members, sent and intended pushes, runs, cancellation counts and " +
    "member departures with their reasons, tests and issue comment links. Tests and comment " +
    "links are empty for projects the caller cannot see. This command writes nothing. " +
    "--json prints the complete wire answer.",
  arguments: (z) => ({
    repo: z.string().describe("The repository, owner/name."),
    day: z.string().describe("The UTC day to read, YYYY-MM-DD."),
    json: z.boolean().describe("Print the complete wire answer as JSON.").optional(),
  }),
  validation: {
    check: (value) => mergeBotDayProblem(value) === undefined,
    message: "repo must be owner/repo and day a UTC date, YYYY-MM-DD",
    refusal: (value) =>
      mergeBotDayProblem(value) ?? "repo must be owner/repo and day a UTC date, YYYY-MM-DD",
  },
  strict: true,
} as const satisfies DispatchToolSpec;
