import type { SessionTie } from "./types";

export interface FleetPlacement {
  id: string;
  title: string;
  host: string;
  kind: "box" | "pod";
  node?: string;
  fan?: boolean;
  reservation?: { cpu: string; memory: string };
}

export interface FleetActivity {
  at: number;
  label: string;
  host?: string;
}

export interface FleetCall {
  host: string;
  tool: string;
  at: number;
  firstAt: number | null;
  count: number;
  detail: string | null;
  argumentSummary: string | null;
}

export type FleetStarter =
  | { kind: "parent"; id: string; title: string | null }
  | { kind: "typed" }
  | { kind: "unknown" };

export interface FleetRow extends FleetPlacement {
  starter: FleetStarter;
  ties: SessionTie[];
  lastActivity: FleetActivity | null;
  lastCall: FleetCall | null;
  quiet: boolean;
  activityCoverage: "current" | "near-import" | "quiet" | "unknown" | "unimported";
  links: { live: string; timeline: string | null };
}

export interface FleetUsage {
  usd: number;
  priced: number;
  unpriced: number;
}

export interface FleetNode {
  id: string;
  title: string;
  running: boolean;
  children: FleetNode[];
}

export interface FleetTree {
  root: FleetNode;
  descendants: number;
  running: number;
  usage: FleetUsage | null;
}

export interface FleetReading {
  to: number;
  from: number;
  readAt: number;
  historical: boolean;
  coverage: string[];
  frontiers: {
    host: string;
    kind: FleetPlacement["kind"];
    at: number | null;
    source: "records" | "load" | "session" | null;
  }[];
  rows: FleetRow[];
  trees: FleetTree[];
  quietCount: number;
}
