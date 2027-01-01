import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";

const NODE_STATES: Readonly<Record<string, string>> = {
  proposed: "proposed",
  settled: "accepted",
  rejected: "rejected",
  withdrawn: "withdrawn",
  gone: "deleted",
  overtaken: "overtaken",
};

export function nodeKindWord(kind: string): string {
  return kind === "requirement" ? DISPATCH_NAMES.statement.toLowerCase() : kind;
}

export function turnWord(waitingOn: string): string {
  return waitingOn === "human" ? "person" : waitingOn;
}

export function nodeStateWord(state: string): string | undefined {
  return NODE_STATES[state];
}

export function coverageGapWords(gap: string): string {
  return gap === "the spec marks no requirements" ? "the spec marks no statements" : gap;
}
