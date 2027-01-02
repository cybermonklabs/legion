import type { LensFindingRead, LensRead, RiskRead } from "@legion/contracts/dispatch-api-v2";
import type { IssueTreeServingCheck, TreeReading } from "../conversation-wire";
import { AGENT, nodeId } from "../tree-fixtures";

export const PRE_MORTEM = { id: "pre-mortem", words: "Pre-mortem: it failed; say why" } as const;

export const lensAddress = (made: number): string => `dispatch://lens/${nodeId(100 + made)}`;

export function lensRead(made: number, on: string, partial: Partial<LensRead> = {}): LensRead {
  return {
    address: lensAddress(made),
    author: { id: AGENT.id, kind: "session" },
    created_at: `2026-12-21T${String(made).padStart(2, "0")}:00:00Z`,
    findings: [],
    kind: PRE_MORTEM,
    on,
    risks: [],
    state: "live",
    triggered: [],
    triggered_by: [],
    verdict: `Verdict ${made}.`,
    visibility: "project",
    ...partial,
  };
}

export function findingRead(
  lens: number,
  block: string,
  text: string,
  partial: Partial<LensFindingRead> = {}
): LensFindingRead {
  return {
    address: `${lensAddress(lens)}#b-${block}`,
    rank: 1,
    state: "live",
    text,
    visibility: "project",
    ...partial,
  };
}

export function riskRead(made: number, heading: string, partial: Partial<RiskRead> = {}): RiskRead {
  return {
    address: `dispatch://risk/${nodeId(200 + made)}`,
    early_warning: "The canary's error rate climbs past 1%.",
    heading,
    prevented_by: [],
    prevention: "Roll the canary back on the first alert.",
    state: "live",
    visibility: "project",
    ...partial,
  };
}

export function readingOf(made: number, text: string): TreeReading {
  return {
    address: `dispatch://reading/${nodeId(300 + made)}`,
    author: { id: AGENT.id, kind: "session" },
    created_at: `2026-12-22T${String(made).padStart(2, "0")}:00:00Z`,
    state: "live",
    text,
  };
}

export const CHILD_KEY = "CORE-2";

export const CHILD_CHECK = `dispatch://check/${nodeId(400)}`;

export function servingCheck(
  serves: readonly string[],
  partial: Partial<IssueTreeServingCheck> = {}
): IssueTreeServingCheck {
  return {
    address: CHILD_CHECK,
    attributes: {
      negative_control: "Draw the check under the child issue's row: the row test fails.",
      when: "after_merge",
    },
    author: [AGENT],
    issue: CHILD_KEY,
    made_at: "2026-12-22T09:30:00Z",
    revision: "7",
    serves,
    state: "settled",
    text: "A row test reads **both** statements and finds the child's check under each one.",
    ...partial,
  };
}
