import { type DispatchToolSpec, projectKeyValidation } from "./shared";

export function dispatch_next_issue() {
  return {
    name: "dispatch_next_issue",
    order: 4600,
    example: { project: "CORE" },
    description:
      "List the project's ready todo issues in delivery-rank order. Take the first. " +
      "Dispatch excludes each issue that has an open ask or needs an unfinished issue. It refuses more than 2,000 candidates. " +
      'With no candidate, the command exits 0 and prints a notice. With --json, it prints {"order":[]} to stdout and the notice to stderr.',
    arguments: (z) => ({
      project: z.string().describe("Project key whose next issue to read, such as CORE."),
      json: z.boolean().describe("Print the complete rank answer as JSON.").optional(),
    }),
    validation: projectKeyValidation,
    strict: true,
  } as const satisfies DispatchToolSpec;
}
