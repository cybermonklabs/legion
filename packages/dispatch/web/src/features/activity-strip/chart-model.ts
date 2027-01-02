export type ChartTone = "work" | "still" | "bad" | "done" | "plain" | "muted";

export interface ChartWindow {
  readonly amber: boolean;
  readonly first: number;
  readonly last: number;
  readonly now: number;
}

export interface WorkBucket {
  readonly ms: number;
  readonly start: number;
  readonly unknownMs: number;
  readonly waitMs: number;
  readonly workMs: number;
}

export interface CountBucket {
  readonly count: number;
  readonly ms: number;
  readonly start: number;
}

export type MarkKind = "closed" | "event" | "failres" | "merged" | "person" | "question" | "wrote";

export interface ChartMark {
  readonly at: number;
  readonly kind: MarkKind;
  readonly title: string;
}

export interface StageDot {
  readonly at: number;
  readonly passed: boolean;
  readonly title: string;
}

export interface ChartLabel {
  readonly compactions?: number;
  readonly count?: string;
  readonly strong?: boolean;
  readonly text: string;
  readonly title?: string;
  readonly to?: string;
}

export interface ChartState {
  readonly lead?: string;
  readonly text: string;
  readonly title?: string;
  readonly tone: ChartTone;
}

interface RowBase {
  readonly id: string;
  readonly label: ChartLabel;
  readonly state: ChartState;
}

export interface AgentRow extends RowBase {
  readonly compactions: readonly number[];
  readonly hours: string | null;
  readonly kind: "agent";
  readonly open: { readonly from: number; readonly to: number | null } | null;
  readonly size: "big" | "normal";
  readonly stages: readonly StageDot[];
  readonly stop: { readonly at: number; readonly failed: boolean } | null;
  readonly work: readonly WorkBucket[];
}

export interface SubagentRow extends RowBase {
  readonly cap: number;
  readonly counts: readonly CountBucket[];
  readonly hours: string | null;
  readonly kind: "subagents";
  readonly size: "big" | "kid";
}

export interface MarkRow extends RowBase {
  readonly kind: "marks";
  readonly marks: readonly ChartMark[];
}

export type ChartRow = AgentRow | MarkRow | SubagentRow;
