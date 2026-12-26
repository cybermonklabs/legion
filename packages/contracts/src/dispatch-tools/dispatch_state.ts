import {
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  NODE_UNDER_ISSUE,
  REASONING_WRITE_RULE,
  WRITABLE_NODE_STATES,
} from "./shared";

export const dispatch_state = {
  name: "dispatch_state",
  order: 7200,
  example: {
    issue: "DSP-1",
    node: "dispatch://DSP-1/spec#b-r-cache",
    state: "proposed",
  },
  description:
    "Write the state of one node of an issue. proposed marks it a question still open: a " +
    "proposed requirement raises no coverage gap, and dispatch proposed lists the issue's " +
    "proposed nodes. overtaken marks it outdated by later work, live puts it back, and gone " +
    "takes a lens, a finding, a risk or a constraint out of every read for good: a node taken " +
    "gone takes every node under it gone with it, at every depth - a finding, a risk, a lens " +
    "invoked on it and what stands under that lens - and a block of a document is removed " +
    "by editing its document. gone is final, so any write on a gone node is refused with " +
    "409 NODE_GONE, naming the node. A state the node cannot take is refused with 409 " +
    "NODE_STATE_NOT_WRITABLE, naming the node's kind, its state and the value: gone on a " +
    "block of a document, an issue, a document, an ask, a comment or a message, and any " +
    "state on a block of an ask, a comment or a message, which the store keeps no node of " +
    "and every read answers live. A write on the block of an :::ask block of a document " +
    "returns 409 ASK_HOLDS_STATE and writes nothing, naming the ask whose node holds the " +
    "question's state (its own ask or the source ask for a copy) or saying no ask holds " +
    "it yet. Write the state on the named ask instead. " +
    "Settle a proposal with dispatch settle. A node taken gone " +
    "takes what stands under it, those nodes you may not see included, so a person alone " +
    "takes a lens, a finding, a risk or a constraint to gone: any other caller, the node's " +
    "own author included, is refused with 403 STATE_NOT_PERMITTED naming the node, whatever " +
    "stands under it, and an agent marks a node it wrote overtaken instead. Any other move " +
    "into or out of proposed or settled takes the settle's rule: a person makes it on any " +
    "node, and an agent only on a node whose author is the author its credential proves; " +
    "any other is refused with 403 STATE_NOT_PERMITTED, naming the node, so the " +
    "deployment's shared agent token makes no such move, ends no proposal and takes nothing " +
    "out. The result names the node's state before and after. For a document block supplied as node, this rule takes precedence: " +
    `${BLOCK_INDEX_OWED_RULE}. ${REASONING_WRITE_RULE} ${ISSUE_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
    node: z.string({ min: 1 }).describe(`The node whose state to write: ${NODE_UNDER_ISSUE}.`),
    state: z
      .enum(WRITABLE_NODE_STATES)
      .describe(
        "The node's new state: proposed, overtaken, live, or gone on a lens, a finding, a risk or a constraint alone."
      ),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
