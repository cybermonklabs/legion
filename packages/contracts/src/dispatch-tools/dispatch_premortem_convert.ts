import { BLOCK_INDEX_OWED_RULE, type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export function dispatch_premortem_convert() {
  return {
    name: "dispatch_premortem_convert",
    order: 7500,
    example: {
      issue: "DSP-1",
      artifact: "premortem-md",
      prevented_by: [
        {
          risk: 0,
          checks: ["dispatch://DSP-1/artifact/verification-md#b-k1"],
          reason: "k1 fails a slice that ships nothing a user sees.",
        },
        { risk: 1, checks: [], reason: "No check covers a second indexer yet." },
      ],
      preview: true,
    },
    description:
      "Convert an issue's pre-mortem document into a lens and risks. " +
      "Run --preview first to validate without writing. Repeat without --preview to convert the document. " +
      "Supply one prevented_by entry for every risk in the document. Include risk 0 only if the document has it. " +
      "Use each number once. Give a nonempty reason even when no check covers the risk. " +
      "\n\nDispatch retires the document and creates the pre-mortem lens and its risks in one transaction. " +
      'The lens verdict includes the original verdict and both closing sections verbatim: "What a world-class implementation looks like" and "The smallest first slice that proves the model". ' +
      "Each risk under the lens keeps its heading, warning and prevention, with links to the checks you supplied. " +
      "The retired document leaves the document list and accepts no edits. Its address points to the lens. " +
      "Dispatch removes prevented_by links to its checks and records one document.retired event naming the lens. " +
      "The response gives the lens and risk addresses. If the document was already converted, it gives the existing lens without writing. " +
      "\n\nFor ARTIFACT_INPUT, fix the document or map entry named in the refusal. Each check address must name a visible check block. " +
      "For INVALID_POINTER, use a check in a different, active document in this project. " +
      "Preview checks the same map as conversion. A refusal writes nothing and does not retire the document. " +
      `\n\nThe block address rule applies before checking the type. BLOCK_INDEX_OWED also names the entry and risk: ${BLOCK_INDEX_OWED_RULE}.`,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      artifact: z
        .string({ min: 1 })
        .describe("The slug of the issue's pre-mortem document, such as graph-premortem-md."),
      prevented_by: z
        .array(
          z.object({
            risk: z
              .number({ int: true, min: 0 })
              .describe("The risk's number as the document numbers it: 0 for risk 0."),
            checks: z
              .array(z.string({ min: 1 }))
              .describe(
                "Addresses of visible check blocks in active documents in the same project. Exclude checks in the document being converted. Use [] if no check covers the risk."
              ),
            reason: z
              .string({ min: 1 })
              .describe("Why those checks prevent the risk, or why none does."),
          }),
          { min: 1 }
        )
        .describe("One entry { risk, checks, reason } for each risk the document holds."),
      preview: z
        .boolean()
        .describe("true answers what the conversion would write and writes nothing.")
        .optional(),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
