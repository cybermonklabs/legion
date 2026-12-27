import {
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  REASONING_WRITE_RULE,
  reasoningVisibility,
} from "./shared";

export function dispatch_finding() {
  return {
    name: "dispatch_finding",
    order: 6600,
    example: {
      issue: "DSP-1",
      lens: "dispatch://lens/01234567-0000-4000-8000-000000000001",
      text: "The cache doubles the write path's cost.",
    },
    description:
      "Append a finding to a lens on this issue. " +
      "A pre-mortem can have findings. To record a failure with its warning and prevention, use dispatch risk. " +
      "Omit --visibility to inherit the lens's visibility. A finding cannot be more visible than its lens. " +
      "For a missing or hidden lens, check its address and your access. For a gone lens, use a current lens. " +
      "The response gives the finding's address, dispatch://lens/<uuid>#b-<id>. " +
      `\n\nCheck the block address rule before checking the type of --lens: ${BLOCK_INDEX_OWED_RULE}. ${REASONING_WRITE_RULE}`,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      lens: z
        .string({ min: 1 })
        .describe("The dispatch://lens/<uuid> address of the lens the finding belongs to."),
      text: z.string({ min: 1 }).describe("The finding's text."),
      visibility: reasoningVisibility(z, "the finding is"),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
