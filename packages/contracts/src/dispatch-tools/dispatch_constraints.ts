import { type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export function dispatch_constraints() {
  return {
    name: "dispatch_constraints",
    order: 6900,
    example: { issue: "DSP-1" },
    description:
      "List the constraints you can see on an issue, oldest first. " +
      "Read its address, state, author if known, and either its standard and reference or its measurement, value and location. " +
      "The list marks private constraints with `for you alone`. A workload-only record names no author.",
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
