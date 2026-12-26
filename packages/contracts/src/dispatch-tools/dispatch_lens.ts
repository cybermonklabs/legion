import {
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  LENS_KIND_RULE,
  NODE_UNDER_ISSUE,
  REASONING_WRITE_RULE,
  reasoningVisibility,
} from "./shared";

export const dispatch_lens = {
  name: "dispatch_lens",
  order: 6500,
  example: {
    issue: "DSP-1",
    on: "dispatch://DSP-1/spec",
    kind: "trade-off",
    findings: ["A second region doubles the write path's cost."],
  },
  description:
    "Invoke a lens on one node of an issue: one analysis, of one kind of the lens catalogue, " +
    `logged under the node it looks at. ${LENS_KIND_RULE}, and a call naming no kind with 400 ` +
    `LENS_KIND_REQUIRED. on is ${NODE_UNDER_ISSUE}. An on that is gone is refused with 409 ` +
    "NODE_GONE, naming it. verdict is what the analysis concluded. " +
    "Each findings item is one finding of the lens, in order; add one later with dispatch " +
    "finding. A pre-mortem's findings are its risks: write each with dispatch risk. " +
    "triggered_by is the dispatch://lens/<uuid> address of the lens of the issue whose " +
    "finding asked for this one. For document blocks supplied as on or triggered_by, this " +
    `rule takes precedence: ${BLOCK_INDEX_OWED_RULE}. ` +
    "Change a lens's kind, or add or remove a triggered_by, with dispatch pointer; " +
    "a lens of kind pre-mortem keeps that kind. The result names the lens's " +
    "dispatch://lens/<uuid> address and each finding's dispatch://lens/<uuid>#b-<id> address. " +
    `${REASONING_WRITE_RULE} ${ISSUE_REFERENCE}`,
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
        "The dispatch://lens/<uuid> address of the lens of the issue whose finding asked for this one."
      )
      .optional(),
    visibility: reasoningVisibility(z, "the lens and its findings are"),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
