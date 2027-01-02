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
    },
    description:
      "A milestone is something a person can use or see. Give work estimates on its tasks. " +
      "When none of those tasks has an estimate, give a range of hours of work left on the milestone. Leave it out when you have no basis. " +
      "Never invent a date. Record a deadline with due only when a person gave it to you. " +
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
      hours_left_from: z
        .number({ min: 0 })
        .describe("Low end of the hours of work left. Give both ends of the range.")
        .optional(),
      hours_left_to: z
        .number({ min: 0 })
        .describe("High end of the hours of work left. This is a work estimate, never a date.")
        .optional(),
      clear_hours_left: z.boolean().describe("Clear the milestone's work estimate.").optional(),
      due_date: z
        .string()
        .describe("The date for due (YYYY-MM-DD). Pass an empty string to clear it.")
        .optional(),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
