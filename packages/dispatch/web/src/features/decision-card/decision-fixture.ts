import type { DecisionEntry } from "@legion/contracts";

export const KEY = "CORE-1";

export const decisionRef = (block: string) => `dispatch://${KEY}/spec#b-${block}`;

export type MadeDecision = Pick<
  DecisionEntry,
  | "changed_at"
  | "changed_version"
  | "kept"
  | "kind"
  | "ref"
  | "replaced"
  | "text"
  | "text_sha256"
  | "text_tree"
  | "waiting_review"
> & {
  readonly asks: DecisionEntry["from_ask"];
  readonly block_id: string;
  readonly decided_by?: DecisionEntry["decided_by"];
  readonly heading: string;
  readonly links: DecisionEntry["shaped"];
  readonly unsure: boolean;
};

export function decision(block: string, partial: Partial<MadeDecision> = {}): MadeDecision {
  return {
    asks: [],
    block_id: block,
    changed_at: "2026-11-10T12:00:00Z",
    changed_version: 1,
    heading: `The decision ${block}.`,
    kept: null,
    kind: "agent",
    links: [],
    ref: decisionRef(block),
    replaced: false,
    text: `:::decision{#${block}}\nThe decision ${block}.\n:::\n`,
    text_sha256: `sha256:${block}`,
    unsure: false,
    waiting_review: true,
    ...partial,
  };
}
