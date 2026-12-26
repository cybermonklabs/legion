import { type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export const dispatch_proposed = {
  name: "dispatch_proposed",
  order: 7400,
  example: { issue: "DSP-1" },
  description:
    "List the nodes of an issue whose state is proposed and that you may see: the questions " +
    "still open, which coverage counts as no gap. Each comes with its dispatch:// address, " +
    "its kind and the words it is read by. Settle one with dispatch settle, or move it with " +
    `dispatch state. ${ISSUE_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
