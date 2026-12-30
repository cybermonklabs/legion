import {
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  NODE_UNDER_ISSUE,
  REASONING_WRITE_RULE,
  WRITABLE_NODE_STATES,
} from "./shared";

export function dispatch_state() {
  return {
    name: "dispatch_state",
    order: 7200,
    example: {
      issue: "DSP-1",
      node: "dispatch://DSP-1/spec#b-r-cache",
      state: "proposed",
    },
    description:
      "Change one issue node's state. The response gives the old and new state. " +
      "Use proposed for an open question, overtaken for outdated work, or live to restore a node that is not gone. " +
      "A proposed requirement does not count as a coverage gap. Use dispatch settle to settle it. " +
      "\n\nOnly a person can mark a lens, finding, risk or constraint gone. " +
      "Gone permanently removes the node and every node beneath it, even ones the caller cannot see. " +
      "Edit a document to remove its block. If NODE_GONE names the target, use a current node. " +
      "A recorded check result or a block inside an ask, comment or message cannot change state here. " +
      "\n\nA person can mark a node proposed or move it out of proposed or settled. " +
      "An agent needs a credential that proves the node's author. The shared agent token proves no author. " +
      "If STATE_NOT_PERMITTED rejects gone, use overtaken if you have permission to move the node. " +
      "If NODE_STATE_NOT_WRITABLE rejects the value, choose a state that the node can take or use its own command. " +
      "If ASK_HOLDS_STATE names an ask, change the named ask instead of its document block. " +
      "For a copy, use the source ask if the response names it. If no ask exists yet, there is nothing to move. " +
      `\n\nCheck the block address rule before changing state: ${BLOCK_INDEX_OWED_RULE}. ${REASONING_WRITE_RULE}`,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      node: z.string({ min: 1 }).describe(`The node whose state to write: ${NODE_UNDER_ISSUE}.`),
      state: z
        .enum(WRITABLE_NODE_STATES)
        .describe(
          "Use proposed, overtaken or live. Use gone only for a lens, finding, risk or constraint."
        ),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
