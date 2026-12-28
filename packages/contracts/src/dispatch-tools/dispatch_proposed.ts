import { type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export function dispatch_proposed() {
  return {
    name: "dispatch_proposed",
    order: 7400,
    example: { issue: "DSP-1" },
    description:
      "List the issue's visible nodes in state proposed, with their addresses, kinds and text. " +
      "Coverage does not count proposed requirements as gaps. " +
      "Use dispatch settle to settle a proposal or dispatch state to change its state.",
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
