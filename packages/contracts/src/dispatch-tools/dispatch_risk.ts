import {
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  REASONING_WRITE_RULE,
  reasoningVisibility,
} from "./shared";

export function dispatch_risk() {
  return {
    name: "dispatch_risk",
    order: 6700,
    example: {
      issue: "DSP-1",
      lens: "dispatch://lens/01234567-0000-4000-8000-000000000001",
      heading: "The migration locks the table for minutes.",
      early_warning: "Writes queue behind the migration's lock.",
      prevention: "Build the index concurrently.",
    },
    description:
      "Record a risk under a pre-mortem lens on this issue. " +
      "Give the failure, its early warning and how to prevent it. " +
      "If Dispatch rejects the lens, select a visible, current pre-mortem on this issue. " +
      "Use dispatch pointer to add another check or change the one that prevents the risk. " +
      "The response gives the risk address, dispatch://risk/<uuid>. " +
      `\n\nCheck the block address rule before checking the type of --lens or --prevented-by: ${BLOCK_INDEX_OWED_RULE}. ${REASONING_WRITE_RULE}`,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      lens: z
        .string({ min: 1 })
        .describe("The dispatch://lens/<uuid> address of the pre-mortem the risk stands under."),
      heading: z.string({ min: 1 }).describe("The failure the risk names."),
      early_warning: z.string({ min: 1 }).describe("The sign that the failure may occur."),
      prevention: z.string({ min: 1 }).describe("What keeps the failure from happening."),
      prevented_by: z
        .string({ min: 1 })
        .describe(
          "Use a visible check block in an active document on any issue in this project. For example, dispatch://KEY-1/artifact/verification-md#b-<id>."
        )
        .optional(),
      visibility: reasoningVisibility(z, "the risk is"),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
