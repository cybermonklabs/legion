import type { LensFindingRead, LensRead, RiskRead } from "@legion/contracts/dispatch-api-v2";
import type { TreeReading } from "../conversation-wire";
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
