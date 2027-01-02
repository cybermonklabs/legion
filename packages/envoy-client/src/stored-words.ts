import { NO_REQUIREMENTS_GAP } from "@legion/contracts/dispatch-api-constants";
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
  return gap === NO_REQUIREMENTS_GAP ? "the spec marks no statements" : gap;
}
