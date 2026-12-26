import { type DispatchToolSpec, projectKeyValidation } from "./shared";

export const dispatch_next_issue = {
  name: "dispatch_next_issue",
  order: 4600,
  example: { project: "CORE" },
  description:
    "List the project's todo issues in Dispatch's delivery-rank order, with the next issue first. " +
    "Exclude issues with open asks or unfinished blocked_by links. " +
    "Take the issue it prints first. " +
    "json prints the complete rank answer. " +
    "With no candidate, print a notice and exit 0. " +
    "Dispatch refuses more than 2,000 candidates.",
  arguments: (z) => ({
    project: z.string().describe("Project key whose next issue to read, such as CORE."),
    json: z.boolean().describe("Print the complete rank answer as JSON.").optional(),
  }),
  validation: projectKeyValidation,
  strict: true,
} as const satisfies DispatchToolSpec;
