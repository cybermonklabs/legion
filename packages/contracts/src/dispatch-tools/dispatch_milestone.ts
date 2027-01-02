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
      expected_at: "2030-04-05T12:00:00Z",
    },
    description:
      "A milestone is something a person can use or see. Use set to record the owner's expected delivery time. " +
      "Leave the estimate out when you have no basis. Record a deadline with due only when a person gave it to you. " +
      "Use list to read milestones, set to change one, done to mark one done, reopen to clear completion, and remove to delete one.",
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
          "All member issue keys, in order. Repeat --issue-member; use --clear-issues for none."
        )
        .optional(),
      wait_for_milestones: z
        .array(z.string({ min: 1 }), { min: 1 })
        .describe(
          "Other milestone IDs of this issue to wait for. Replaces all waits with --wait-for-issue."
        )
        .optional(),
      wait_for_issues: z
        .array(z.string({ min: 1 }), { min: 1 })
        .describe("Issue keys to wait for. Replaces all waits with --wait-for-milestone.")
        .optional(),
      clear_waits: z.boolean().describe("Clear both lists of milestone waits.").optional(),
      expected_at: z
        .string()
        .describe("The owner's expected delivery time in RFC 3339 format for set.")
        .optional(),
      clear_expected: z.boolean().describe("Clear the expected delivery time for set.").optional(),
      due_date: z
        .string()
        .describe("The date for due (YYYY-MM-DD). Pass an empty string to clear it.")
        .optional(),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
