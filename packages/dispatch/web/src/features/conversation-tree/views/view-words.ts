import { TREE_WORDS } from "../tree-words";

export const VIEW_WORDS = {
  labels: {
    decisions: "Decisions",
    spec: "Spec",
    verification: "Verification",
  },
  /** Before how a check could fail, as in the outline the person chose. */
  failsWhen: "Fails when",
  noFailsWhen: TREE_WORDS.noFailsWhen,
  noCheck: "No check yet",
  noDecisions: "No answered questions yet.",
  noRequirements: "No requirements yet.",
  open: (words: string) => `Open in the conversation: ${words}`,
  proposed: TREE_WORDS.states.proposed,
  runs: (when: string) => `Runs ${when}`,
  waits: TREE_WORDS.waits,
} as const;
