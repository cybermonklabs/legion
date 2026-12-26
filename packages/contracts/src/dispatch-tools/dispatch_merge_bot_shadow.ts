import { type DispatchToolSpec, mergeBotDayProblem } from "./shared";

export const dispatch_merge_bot_shadow = {
  name: "dispatch_merge_bot_shadow",
  order: 3500,
  example: { repo: "cybermonklabs/legion", day: "2026-12-07" },
  description:
    "Print the merge bot's print-only day of a repository beside GitHub's merge-group runs " +
    "(GET /api/v2/merge-bot/shadow). Each recorded group shows its ordered members, their ranks " +
    "and the fixed maximum size N for that pass from DISPATCH_MERGE_BOT_GROUP_SIZES. " +
    "Each omitted pull request has a reason code. Merge-group runs appear oldest first, " +
    "with their conclusions, members, each member's outcome and the bot's group beside them. " +
    "Membership is unknown when no queue read holds the merge group, or the only reads " +
    "that hold it have places that repeat or skip. Each failed run's cause " +
    "comes from the recorded cause for that run, attempt and merge-group commit, not from " +
    "member outcomes. Missing or unknown causes stay unknown. The comparison gives a bot " +
    "verdict only when the proposed group exactly matches the run's ordered members and heads. " +
    "Otherwise its verdict is not_tested. The report lists any CI runs the bot started " +
    "and each reason the day fails as a print-only day. These reasons are no group, no run, " +
    "no known membership, a CI run the bot started, a day not over, or a stage or land group. " +
    "With no such reason, it says the day stands. Any comparison coverage diagnostics follow in a separate Diagnostics " +
    "section: groups_not_tested and no_known_cause. These diagnostics never fail the day. " +
    "--json prints the complete wire answer.",
  arguments: (z) => ({
    repo: z.string().describe("The repository, owner/name, such as cybermonklabs/legion."),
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
