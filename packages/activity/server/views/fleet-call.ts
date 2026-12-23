import type { FleetCall } from "../../shared/fleet";

export interface LastCallRow {
  id: string;
  host: string;
  tool: string;
  at: number;
  firstAt: number | null;
  count: number;
  command: string | null;
  intent: string | null;
}

export function readCallEvidence(row: LastCallRow): FleetCall {
  return {
    host: row.host,
    tool: row.tool,
    at: Number(row.at),
    firstAt: row.firstAt === null ? null : Number(row.firstAt),
    count: Number(row.count),
    detail: row.tool === "wait" && row.command === "{}" ? "{}" : row.intent || null,
  };
}
