import {
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  REASONING_WRITE_RULE,
  reasoningVisibility,
} from "./shared";

export const dispatch_finding = {
  name: "dispatch_finding",
  order: 6600,
  example: {
    issue: "DSP-1",
    lens: "dispatch://lens/01234567-0000-4000-8000-000000000001",
    text: "The cache doubles the write path's cost.",
  },
  description:
    "Add one finding to a lens invoked with dispatch lens: one block of the lens's finding, " +
    "after every finding it holds, at an address of its own, dispatch://lens/<uuid>#b-<id>. " +
    "lens is the lens's dispatch://lens/<uuid> address; a lens outside the issue, or one you " +
    "may not see, is 404 NOT_FOUND, a gone lens is 409 NODE_GONE, naming it, and a node that " +
    "is no lens is 400 INVALID_POINTER. For a document block supplied as lens, this rule takes precedence: " +
    `${BLOCK_INDEX_OWED_RULE}. With no visibility the finding is for whoever its ` +
    "lens is for, and project under a lens kept for its author is refused with 400 " +
    "VISIBILITY_WIDER_THAN_PARENT, naming the finding and the lens. A pre-mortem's " +
    "findings are its risks: write each with dispatch risk. The result names the finding's " +
    `address. ${REASONING_WRITE_RULE} ${ISSUE_REFERENCE}`,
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
