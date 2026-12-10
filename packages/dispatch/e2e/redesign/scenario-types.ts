import type { Page } from "@playwright/test";

export type View = "conversation" | "spec" | "verification" | "plan" | "decisions" | "graph" | "documents";
export const VIEWS: readonly View[] = ["conversation", "spec", "verification", "plan", "decisions", "graph", "documents"];
export type FixtureName = "ordinary" | "paging" | "results" | "missing" | "decisions" | "performance";

export interface ExpectedNode {
  id: string;
  kind: string;
  words: string;
  parent?: string;
  reference?: string;
  author?: string;
  time?: string;
  state?: string;
  variant?: string;
  actions?: readonly string[];
}
export interface ExpectedAsk extends ExpectedNode {
  answer?: string;
  selected?: readonly string[];
}
export interface ExpectedCheck extends ExpectedNode {
  block: string;
  serves: readonly string[];
  results: readonly ExpectedNode[];
  total?: number;
}
export interface ScenarioFixture {
  key: string;
  mode: "document" | "node";
  spec: { id: string; slug: string };
  resource: { id: string; slug: string; name: string };
  statements: readonly ExpectedNode[];
  decisions: readonly ExpectedNode[];
  asks: readonly ExpectedAsk[];
  comments: readonly ExpectedNode[];
  checks: readonly ExpectedCheck[];
  anchored: ExpectedNode & { quote: string };
  branch?: { root: string; children: readonly ExpectedNode[] };
  previewQuestion?: ExpectedAsk;
  produced?: { node: ExpectedNode; a: string; b: string };
  namedCommit?: string;
}

/** A probe names a real product read and the independent ready-path evidence for this build. */
export interface CapabilityEvidence {
  path: string;
  property: readonly string[];
  expected: unknown;
  carryingCommits: readonly string[];
  readyCases: readonly string[];
  testedHead: string;
}
export interface ScenarioSource {
  surface: { width: 1440 | 390; height: 900 | 844; hasTouch: boolean };
  load(name: FixtureName): Promise<ScenarioFixture>;
  request<T>(method: string, path: string, body?: object): Promise<T>;
  capabilities: Readonly<Partial<Record<number, CapabilityEvidence>>>;
  record(name: string, value: unknown): Promise<void>;
}
export type Scenario = (page: Page, source: ScenarioSource) => Promise<void>;
export interface ScenarioCase {
  id: string;
  state?: string;
  run: Scenario;
  base: string;
}

export class PendingCapability extends Error {
  constructor(readonly row: number) {
    super(`pending: capability ledger row ${row} not ready`);
    this.name = "PendingCapability";
  }
}
