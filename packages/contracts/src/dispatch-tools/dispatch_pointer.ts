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

export function dispatch_pointer() {
  return {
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
      "Add, remove or change a link from an issue node. " +
      "Choose the link kind:\n" +
      "- has_kind links a lens to its kind ID. To change it, retarget it. A pre-mortem keeps its kind.\n" +
      "- triggered_by links a lens to an earlier lens on this issue. Use the earlier lens that prompted it.\n" +
      "- constrained_by links a spec requirement to a constraint on this issue or in the catalogue.\n" +
      "- prevented_by links a risk to a visible check in an active document on any issue in this project.\n" +
      "- duplicate_of links an issue to another issue.\n" +
      "- filed_from links an issue to a comment, ask or message in this project.\n" +
      "An issue has at most one link of each of these last two kinds. Use retarget to replace one.\n\n" +
      "If NOT_FOUND names a link to remove or change, check that the node still holds it. " +
      "If NODE_GONE names the source, use a current node. Choose a visible target in the allowed scope. " +
      "Each lens keeps exactly one kind. Retarget its kind rather than adding a second or removing its only kind. " +
      "Changing a link does not change the node's parent. " +
      `\n\nFor has_kind, --to and --from go to the kind catalogue. For block addresses, this rule comes before type checks: ${BLOCK_INDEX_OWED_RULE}. ${REASONING_WRITE_RULE}`,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      node: z.string({ min: 1 }).describe(`The node the pointer goes out of: ${NODE_UNDER_ISSUE}.`),
      kind: z.enum(POINTER_KINDS).describe("The pointer's kind."),
      action: z
        .enum(POINTER_ACTIONS)
        .describe(
          "Use append to add --to, retract to remove --to, or retarget to replace --from with --to."
        ),
      to: z
        .string({ min: 1 })
        .describe(
          "Target to add or remove. For retarget, use the new target. Pass a kind ID for has_kind and a dispatch:// address for other kinds."
        ),
      from: z.string({ min: 1 }).describe("Current target. Use only with retarget.").optional(),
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
}
