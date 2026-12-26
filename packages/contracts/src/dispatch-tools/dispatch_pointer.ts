import {
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  NODE_UNDER_ISSUE,
  POINTER_ACTIONS,
  POINTER_FROM_RULE,
  POINTER_KINDS,
  REASONING_WRITE_RULE,
} from "./shared";

export const dispatch_pointer = {
  name: "dispatch_pointer",
  order: 7000,
  example: {
    issue: "DSP-1",
    node: "dispatch://lens/01234567-0000-4000-8000-000000000001",
    kind: "has_kind",
    action: "retarget",
    from: "trade-off",
    to: "botec",
  },
  description:
    "Append, retract or retarget one pointer out of a node of an issue. kind is has_kind (a " +
    "lens to its kind, from and to being lens_kind ids such as trade-off), triggered_by (a " +
    "lens to a lens of the issue invoked before it, whose finding asked for it), " +
    "constrained_by (a requirement block of the issue's spec to a constraint of the issue or " +
    "of the catalogue, dispatch://constraint/<uuid>) or prevented_by (a risk to a check block " +
    "that covers it, of any issue of the issue's project). action append adds a pointer at to, " +
    "retract removes the one at to, and retarget moves the one at from to to in one write. " +
    "node is the dispatch:// address of the node the pointer goes out of. Dispatch holds " +
    "every pointer to its type rule: a far end of the wrong type, a prevented_by at a check of " +
    "another project or of a retired document (naming the check), a triggered_by at the lens " +
    "itself or at a lens invoked after it (naming both lenses), so no trigger closes a " +
    "cycle, and a lens left with no kind are refused with 400 INVALID_POINTER, and a second " +
    "has_kind on a lens, or a retarget of a pre-mortem's kind away from pre-mortem, with 409 " +
    "POINTER_ALREADY_ASSERTED. A node outside the issue, a far end outside it (but a " +
    "has_kind's lens_kind, a constrained_by's constraint of the catalogue, which stand under " +
    "no issue, and a prevented_by's check of another issue of the project), one you may not " +
    "see, and a pointer to retract or retarget that the node does not hold are 404 NOT_FOUND; " +
    "a gone far end answers the same, and a gone node, the one the pointer goes out of, is 409 " +
    "NODE_GONE, naming it. For document blocks supplied as node, to or from, this rule takes precedence: " +
    `${BLOCK_INDEX_OWED_RULE}. No pointer moves a node to another ` +
    `parent. ${REASONING_WRITE_RULE} ${ISSUE_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
    node: z.string({ min: 1 }).describe(`The node the pointer goes out of: ${NODE_UNDER_ISSUE}.`),
    kind: z.enum(POINTER_KINDS).describe("The pointer's kind."),
    action: z
      .enum(POINTER_ACTIONS)
      .describe("append adds a pointer at to; retract removes it; retarget moves it from from."),
    to: z
      .string({ min: 1 })
      .describe(
        "The pointer's far end: the one added or removed, or the one a retarget moves it to. A has_kind's is a lens_kind id; a constrained_by's is the dispatch://constraint/<uuid> address of a constraint of the issue or of the catalogue; a prevented_by's is the dispatch:// address of a check block of any issue of the issue's project; any other is a dispatch:// address of the issue."
      ),
    from: z
      .string({ min: 1 })
      .describe("For retarget alone: the far end the node's pointer is at now.")
      .optional(),
  }),
  validation: {
    check: (value) => {
      const { action, from } = value as { readonly action?: unknown; readonly from?: unknown };
      return (action === "retarget") === (typeof from === "string");
    },
    message: POINTER_FROM_RULE,
  },
  strict: true,
} as const satisfies DispatchToolSpec;
