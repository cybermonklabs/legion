import {
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  NODE_UNDER_ISSUE,
  REASONING_WRITE_RULE,
} from "./shared";

export function dispatch_settle() {
  return {
    name: "dispatch_settle",
    order: 7300,
    example: { issue: "DSP-1", node: "dispatch://DSP-1/spec#b-r-cache" },
    description:
      "Move one proposed node to settled under your identity. Use dispatch proposed to find candidates. " +
      "A person can settle any visible proposal. An agent needs a credential that proves the proposal's author. " +
      "Use a personal token or a broker token that names the author. " +
      "If the author is a session, use the matching broker session token. " +
      "A projected Kubernetes service-account token is refused with 401 UNAUTHORIZED before any node is read. " +
      "For a document block, match the author of the version that introduced it. " +
      "The shared agent token proves no author. Use a credential that does if Dispatch reports SETTLE_NOT_PERMITTED. " +
      "For NODE_NOT_PROPOSED or NODE_GONE, use dispatch proposed to choose a current proposal. " +
      "If ASK_HOLDS_STATE names an ask, settle that ask instead of its document block. " +
      "For a copy, use the source ask if the response names it. If no ask exists yet, there is nothing to settle. " +
      `\n\nCheck the block address rule before settling: ${BLOCK_INDEX_OWED_RULE}. ${REASONING_WRITE_RULE}`,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      node: z.string({ min: 1 }).describe(`The proposed node to settle: ${NODE_UNDER_ISSUE}.`),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
