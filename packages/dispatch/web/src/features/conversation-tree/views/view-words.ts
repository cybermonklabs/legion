import { TREE_WORDS } from "../tree-words";

export const VIEW_WORDS = {
  labels: {
    decisions: "Decisions",
    plan: "Plan",
    spec: "Spec",
    verification: "Verification",
  },
  failsWhen: "Fails when",
  noFailsWhen: TREE_WORDS.noFailsWhen,
  noCheck: "No check yet",
  noDecisions: "No answered questions yet.",
  noRequirements: "No requirements yet.",
  noStep: "No step yet",
  open: (words: string) => `Open in the conversation: ${words}`,
  openStep: (words: string) => `Open in the plan: ${words}`,
  passedOf: (passed: number, planned: number) => `${passed} of ${planned} passed`,
  proposed: TREE_WORDS.states.proposed,
  runs: (when: string) => `Runs ${when}`,
  states: {
    failed: "failed",
    passed: "passed",
    running: "running",
    starting: "starting",
    stopped: "stopped",
  },
  waits: TREE_WORDS.waits,
} as const;
