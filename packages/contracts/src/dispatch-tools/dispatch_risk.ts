import {
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  REASONING_WRITE_RULE,
  reasoningVisibility,
} from "./shared";

export const dispatch_risk = {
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
    "Write one risk under a pre-mortem lens of an issue: the failure it names (heading), the " +
    "sign it is seen coming by (early_warning) and what keeps it from happening (prevention). " +
    "lens is the dispatch://lens/<uuid> address of a lens of kind pre-mortem; a lens of any " +
    "other kind is refused with 400 INVALID_POINTER, which says a risk belongs under a " +
    "pre-mortem. prevented_by is the dispatch:// address of a check block that covers the " +
    "risk, of any issue of the issue's project " +
    "(dispatch://KEY-1/artifact/verification-md#b-<id>); a block that is no check, a check " +
    "of another project and a check of a retired document are 400 INVALID_POINTER, the last " +
    "two naming the check. Add a second check, or move one, with dispatch pointer. A lens " +
    "outside the issue, and a lens or a check you may not see, are 404 NOT_FOUND, and a gone " +
    "lens is 409 NODE_GONE, naming it. The result names the risk's dispatch://risk/<uuid> " +
    "address. For document blocks supplied as lens or prevented_by, this rule takes precedence: " +
    `${BLOCK_INDEX_OWED_RULE}. ${REASONING_WRITE_RULE} ${ISSUE_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
    lens: z
      .string({ min: 1 })
      .describe("The dispatch://lens/<uuid> address of the pre-mortem the risk stands under."),
    heading: z.string({ min: 1 }).describe("The failure the risk names."),
    early_warning: z.string({ min: 1 }).describe("The sign the failure is seen coming by."),
    prevention: z.string({ min: 1 }).describe("What keeps the failure from happening."),
    prevented_by: z
      .string({ min: 1 })
      .describe(
        "The dispatch:// address of a check block that covers the risk, of any issue of the issue's project."
      )
      .optional(),
    visibility: reasoningVisibility(z, "the risk is"),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
