import { type DispatchToolSpec, mergeBotDayProblem } from "./shared";

export function dispatch_merge_bot_shadow() {
  return {
    name: "dispatch_merge_bot_shadow",
    order: 3500,
    example: { repo: "cybermonklabs/legion", day: "2026-12-07" },
    description:
      "Compare a UTC day of proposed merge bot groups with GitHub's merge-group runs. " +
      "Each group lists ordered members, their ranks and the maximum size for that pass. Omitted pull requests have reason codes. " +
      "The report lists GitHub runs oldest first with their members, conclusions and member outcomes. " +
      "To know a run's membership, Dispatch needs a queue read of its merge group with consecutive, unique positions. " +
      "A failed run's cause comes from the record for that run, attempt and merge-group commit. " +
      "The report never infers a missing cause from member outcomes. " +
      "A bot verdict requires a matching known base and the same ordered members and heads. Otherwise it is not_tested. " +
      "\n\nA print-only day stands when all of these conditions hold:\n" +
      "- The UTC day ended.\n" +
      "- The bot recorded a group with members.\n" +
      "- GitHub recorded a merge-group run with known, nonempty membership.\n" +
      "- The bot started no CI runs and recorded no stage or land groups.\n\n" +
      "The report lists any bot-started CI runs and reasons the day fails. " +
      "Diagnostics flags days with merge-group runs but no tested group, and days with no failed run that has a known cause. " +
      "Neither warning fails the day.",
    arguments: (z) => ({
      repo: z.string().describe("The repository, owner/name, such as cybermonklabs/legion."),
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
