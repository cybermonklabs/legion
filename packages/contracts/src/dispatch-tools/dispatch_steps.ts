import { type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export function dispatch_steps() {
  return {
    name: "dispatch_steps",
    order: 6200,
    example: { issue: "DSP-1" },
    description:
      "Read an issue's planned tasks and step states, including on closed issues. " +
      "If you hold the ordinary claim, save a steps.md with --file, or record a step with start, done or drop. " +
      "Dispatch supplies the timestamps. Starting with unfinished dependencies prints a warning and still starts the step. " +
      "Done before start records an end with an unknown start. Start after done or drop reopens the step. " +
      "\n\nIn steps.md, begin each task with a heading or a top-level list item. Use the short task ID. " +
      "Indent named steps and `needs: other-task` under their task. A task with no named steps is itself a step. " +
      "For named steps, give the step name or its number after the task on the command line. " +
      "Saving a new outline keeps recorded states for steps that still match. " +
      "\n\nFor Legion work, the command reads recorded runs. " +
      "The task total includes tasks that have not run. The report names the newest run's experiment and variant if available. " +
      "Tasks in the newest plan come first in plan order. Other tasks follow in the order they first ran. " +
      "A task line lists dependencies and planned steps with their state in that plan run. " +
      "A step is not started, running or marked with its latest result within that plan run. " +
      "For dependencies, `[]` means none and `-` means the plan did not record them. " +
      "\n\nEach run shows the step, kind, role, type, attempt, agent claim, last model, start, end and result. " +
      "Kind is step, retro or merge. Step numbers start at 1. A retrospective or merge uses step 0. " +
      "Attempts count from 1 for each task, step and kind. " +
      "The last model to answer appears as provider/model. " +
      "Completed runs show passed, failed or stopped. An active run shows running for its end and result. " +
      "The `set` field shows the configured model. The `answered` field lists models, call counts and percentages. " +
      "That field shows `running` for an active run, `unknown` for unknown counts, or `none` if no model answered. " +
      "\n\nWhen known, the run shows its role profile, pull request and task head at the start and end. " +
      "Each commit prints as its first 10 characters. " +
      "A CI fix ends with `fix of <check>`. Read its check ID as a JSON string if it is quoted. " +
      "A missing field shows `-`. An issue with no plan and no runs shows 0 steps in 0 tasks. A missing issue returns ISSUE_NOT_FOUND.",
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      outline: z
        .string()
        .describe("Contents of steps.md. On the CLI, read them with --file.")
        .optional(),
      action: z.enum(["start", "done", "drop"]).describe("The step change to record.").optional(),
      task: z.string({ min: 1 }).describe("Short task ID for start, done or drop.").optional(),
      step: z
        .string({ min: 1 })
        .describe("A step name or number for a task with named steps.")
        .optional(),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
