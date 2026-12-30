import {
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  LENS_KIND_RULE,
  NODE_UNDER_ISSUE,
  REASONING_WRITE_RULE,
  reasoningVisibility,
} from "./shared";

export function dispatch_lens() {
  return {
    name: "dispatch_lens",
    order: 6500,
    example: {
      issue: "DSP-1",
      on: "dispatch://DSP-1/spec",
      kind: "trade-off",
      findings: ["A second region doubles the write path's cost."],
    },
    description:
      "Record a lens, a named kind of analysis, on one issue node. " +
      "Include a verdict and findings if you have them. Use dispatch finding to add findings later. " +
      "A pre-mortem also accepts findings. To record a failure with its warning and prevention, use dispatch risk. " +
      "Use dispatch pointer to change the kind or add, remove or change a trigger. A pre-mortem keeps its kind. " +
      "The response gives addresses for the lens and its findings. " +
      "If NODE_GONE names the target, choose a current node. " +
      `\n\nCheck the block address rule before the type of --on or --triggered-by: ${BLOCK_INDEX_OWED_RULE}. ${REASONING_WRITE_RULE}`,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      on: z.string({ min: 1 }).describe(`The node the lens looks at: ${NODE_UNDER_ISSUE}.`),
      kind: z.string({ min: 1 }).describe(`The lens's kind. ${LENS_KIND_RULE}.`),
      verdict: z.string({ min: 1 }).describe("What the analysis concluded.").optional(),
      findings: z
        .array(z.string({ min: 1 }), { min: 1 })
        .describe("The lens's findings, in order, each the text of one finding block.")
        .optional(),
      triggered_by: z
        .string({ min: 1 })
        .describe(
          "Address of the earlier lens on this issue whose finding prompted this one: dispatch://lens/<uuid>."
        )
        .optional(),
      visibility: reasoningVisibility(z, "the lens and its findings are"),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
