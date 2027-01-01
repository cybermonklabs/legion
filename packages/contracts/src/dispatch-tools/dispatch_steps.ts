import { type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export function dispatch_steps() {
  return {
    name: "dispatch_steps",
    order: 6200,
    example: { issue: "DSP-1" },
    description:
      "Read an issue's planned tasks and recorded Legion runs, including on closed issues. " +
      "The task total includes tasks that have not run. The report names the newest run's experiment and variant if available. " +
      "Tasks in the newest plan come first in plan order. Other tasks follow in the order they first ran. " +
      "A task line lists the tasks it needs and planned steps with their state in that plan run. " +
      "A step is not started, running or marked with its latest result within that plan run. " +
      "For the tasks it needs, `[]` means none and `-` means the plan did not record them. " +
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
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
