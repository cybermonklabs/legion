import {
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  NODE_UNDER_ISSUE,
  REASONING_WRITE_RULE,
} from "./shared";

export const dispatch_settle = {
  name: "dispatch_settle",
  order: 7300,
  example: { issue: "DSP-1", node: "dispatch://DSP-1/spec#b-r-cache" },
  description:
    "Settle one proposed node of an issue: its state becomes settled, written by you. A " +
    "person settles any proposal. An agent settles only a proposal whose author (for a block " +
    "of a document, the writer of the version that first held the block) is the author its " +
    "credential proves: the same person for a personal token or a secrets-broker session " +
    "that names a person, the same session for a broker session that names none, the same " +
    "workload for a pod's service-account token. Any other is refused with 403 " +
    "SETTLE_NOT_PERMITTED; the deployment's shared agent token proves no author, so it " +
    "settles nothing. A gone node is refused with 409 NODE_GONE. A settle on the block of " +
    "an :::ask block returns 409 ASK_HOLDS_STATE and writes nothing, naming the ask whose " +
    "node holds the question's state (its own ask or the source ask for a copy) or saying " +
    "no ask holds it yet. Any other node not at proposed is refused with 409 NODE_NOT_PROPOSED. " +
    "For a document block supplied as node, this rule takes precedence: " +
    `${BLOCK_INDEX_OWED_RULE}. dispatch proposed lists the issue's proposed nodes. ` +
    `${REASONING_WRITE_RULE} ${ISSUE_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
    node: z.string({ min: 1 }).describe(`The proposed node to settle: ${NODE_UNDER_ISSUE}.`),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
