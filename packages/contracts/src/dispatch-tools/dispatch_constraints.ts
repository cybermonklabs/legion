import { type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export const dispatch_constraints = {
  name: "dispatch_constraints",
  order: 6900,
  example: { issue: "DSP-1" },
  description:
    "List the constraints under an issue that you may see, in the order they were written: " +
    "each one's dispatch://constraint/<uuid> address, its standard and reference or its " +
    "measurement, value and where it was taken, who wrote it (a person or a session: under " +
    "the deployment's shared agent token the session the call named, and nobody where the " +
    "write named only a workload), its state, and author where it is yours alone. " +
    ISSUE_REFERENCE,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
