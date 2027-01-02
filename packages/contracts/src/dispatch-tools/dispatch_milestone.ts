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
      "Read or change the milestones of an issue. " +
      "A milestone is something a person can use or see. Give time estimates on its tasks. " +
      "Never invent a date. Record a deadline with due only when a person gave it to you. " +
      "Use list to read milestones, set to write a name, order or task list, done to mark one done, reopen to clear completion, and remove to delete one.",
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
      due_date: z
        .string()
        .describe("The date for due (YYYY-MM-DD). Pass an empty string to clear it.")
        .optional(),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
