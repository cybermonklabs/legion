import { type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export const MILESTONE_ACTIONS = ["list", "set", "done", "reopen", "due", "remove"] as const;

export function dispatch_milestone() {
  return {
    name: "dispatch_milestone",
    order: 9750,
    example: {
      action: "set",
      issue: "DSP-1",
      id: "first-eval",
      name: "First evaluation available",
      wait_for_milestones: ["DSP-2/review"],
      expected_at: "2030-04-05T12:00:00Z",
    },
    description:
      "Read or change the milestones of an issue. " +
      "A milestone is something a person can use or see. Record your own honest delivery estimate with set and update it when facts change. " +
      "Leave the estimate out when you have no basis. Use due only for a date a person gave you. " +
      "Use list to read milestones, set to change one, done to mark one done, reopen to clear completion, and remove to delete one.",
    nearest: {
      name: "dispatch_issue_update",
      why: "an issue has one title and one due date, and a milestone names one of several parts of its work, with its own tasks and deadline",
    },
    arguments: (z) => ({
      action: z.enum(MILESTONE_ACTIONS).describe("What to do with the milestone."),
      issue: z.string().describe(ISSUE_REFERENCE),
      id: z
        .string({ min: 1 })
        .describe("Milestone ID, such as first-eval, required except for list.")
        .optional(),
      name: z
        .string()
        .describe("The name for set, at most 200 characters. A new milestone needs a name.")
        .optional(),
      order: z
        .number({ int: true })
        .describe("The order for set. Lower values appear first.")
        .optional(),
      tasks: z
        .array(z.string())
        .describe(
          "All task keys of the milestone, in order. The list replaces the previous tasks. Repeat --task to give several. Use --clear-tasks for none."
        )
        .optional(),
      issues: z
        .array(z.string({ min: 1 }))
        .describe(
          "Ordered issue keys. Repeat --issue-member to replace the visible members. Use --clear-issues to clear the visible members."
        )
        .optional(),
      wait_for_milestones: z
        .array(z.string({ min: 1 }), { min: 1 })
        .describe(
          "Milestones to wait for. Use a bare ID on this issue and KEY/id on another visible issue. Repeat --wait-for-milestone and give all visible waits to keep."
        )
        .optional(),
      wait_for_issues: z
        .array(z.string({ min: 1 }), { min: 1 })
        .describe("Other issue keys to wait for. Give all visible waits to keep.")
        .optional(),
      wait_for_asks: z
        .array(z.string({ min: 1 }), { min: 1 })
        .describe("Ask IDs to wait for. An answered or withdrawn ask fulfills the wait.")
        .optional(),
      clear_waits: z.boolean().describe("Clear visible milestone, issue and ask waits.").optional(),
      expected_at: z
        .string()
        .describe("Your honest delivery estimate in RFC 3339 format. Update it when facts change.")
        .optional(),
      clear_expected: z.boolean().describe("Clear the expected delivery time for set.").optional(),
      status: z
        .enum(["not_started", "under_way", "blocked"])
        .nullable()
        .optional()
        .describe("Your milestone status. Use done to mark the milestone complete."),
      status_note: z
        .string()
        .describe("The reason required for blocked, at most 200 characters.")
        .optional(),
      due_date: z
        .string()
        .describe("A date a person gave you (YYYY-MM-DD). Pass an empty string to clear it.")
        .optional(),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
