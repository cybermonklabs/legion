import type { Page } from "@playwright/test";

export type View =
  | "conversation"
  | "spec"
  | "verification"
  | "plan"
  | "decisions"
  | "graph"
  | "documents";
export const VIEWS: readonly View[] = [
  "conversation",
  "spec",
  "verification",
  "plan",
  "decisions",
  "graph",
  "documents",
];
export type FixtureName =
  | "ordinary"
  | "paging"
  | "results"
  | "missing"
  | "decisions"
  | "performance"
  | RedesignFixtureName;

export type RedesignFixtureName =
  | "plan"
  | "documents"
  | "versions"
  | "address"
  | "lenses"
  | "chain"
  | "criteria"
  | "children"
  | "node-states"
  | "decision-nodes"
  | "decision-paging"
  | "outline"
  | "threads"
  | "thread-paging"
  | "native";

export interface Readback {
  path: string;
  property: readonly string[];
}

export interface ExpectedTask extends ExpectedNode {
  issue: string;
  block: string;
  needs: readonly string[];
  serves: readonly string[];
  size?: string;
  minutes?: number;
  start?: string;
  end?: string;
}

export interface ExpectedLens extends ExpectedNode {
  reference: string;
  on: string;
  kindId: string;
  kindWords: string;
  verdict: string | null;
  findings: readonly ExpectedNode[];
  triggeredBy: readonly string[];
  triggered: readonly string[];
}

/** Captured product requests describe supplier paths; scenarios do not invent a native API. */
export interface ProductWrite {
  method: "POST" | "PUT" | "PATCH" | "DELETE";
  path: string;
  body: object;
}

/** Native fixture paths come from the carrying provider, not a guessed endpoint in a row. */
export interface ProductEndpoint {
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE";
  path: string;
}

/** Independent native records, real operation routes, and supported writes used to drive races. */
export interface GraphEditingFixture {
  target: ExpectedNode;
  prose: ExpectedNode;
  multiParagraph: ExpectedNode;
  parent: ExpectedNode;
  shared: ExpectedCheck;
  foreign: ExpectedNode;
  resultHolder: ExpectedNode;
  container: ExpectedNode & { href: string };
  paged: ExpectedNode;
  retained: readonly ExpectedNode[];
  menuNodes: readonly (ExpectedNode & { reason?: string; under: boolean })[];
  create: ProductEndpoint;
  move: ProductEndpoint;
  remove: ProductEndpoint;
  dryRun: ProductEndpoint;
  pagedDryRun: ProductEndpoint;
  pagedRemove: ProductEndpoint;
  retypes: readonly {
    node: ExpectedNode;
    label: "Criterion" | "Statement" | "Check" | "Plan task";
    kind: string;
    attribute: { name: string; value: unknown };
    endpoint: ProductEndpoint;
    allowed: boolean;
    reason?: string;
  }[];
  versioned: readonly { node: ExpectedNode; version: Readback; approval: Readback }[];
  refusedMoves: readonly {
    node: ExpectedNode;
    endpoint: ProductEndpoint;
    prepare: readonly ProductWrite[];
    status: number;
    code: string;
  }[];
  nodes: Readback;
  placements: Readback;
  version: Readback;
  placement: Readback;
  preparations: {
    changedCount: ProductWrite;
    changedPlacement: readonly ProductWrite[];
    addResult: ProductWrite;
    emptyContainer: ProductWrite;
    gone: ProductWrite;
    close: ProductWrite;
  };
  refusals: readonly {
    code: string;
    sentence: string;
    prepare: readonly ProductWrite[];
  }[];
  history: {
    read: string;
    href: string;
    hiddenNode: ExpectedNode;
    hiddenRead: string;
    hiddenHref: string;
    hide: ProductWrite;
  };
}

/** Content reads select the complete editor document JSON, including its marks and atoms. */
export interface NodeEditorFixture {
  target: ExpectedNode;
  /** Full neighboring node heads, including revisions, detect a whole-document save. */
  neighbors: readonly { node: ExpectedNode; read: Readback }[];
  content: Readback;
  revision: Readback;
  transport:
    | { kind: "http"; write: ProductEndpoint; revisionHeader: string }
    | { kind: "websocket"; url: string };
  refusedRead: { node: ExpectedNode; path: string; status: number; reason: string };
  authorizeRead: ProductWrite;
  readOnly: ExpectedNode;
  protected: ExpectedNode;
  refuseSave: ProductWrite;
  saveReason: string;
  conflict: ProductWrite;
  conflictReason: string;
  conflictAction: string;
  atom: { selector: string; before: number; after: number };
}

export interface ExpectedThread {
  root: ExpectedNode;
  replies: readonly ExpectedNode[];
  node: string;
  quote: string;
  state: "unresolved" | "resolved" | "orphaned";
}

export interface MarginFixture {
  deep: ExpectedThread;
  records: readonly ExpectedThread[];
  views: Readonly<Record<Exclude<View, "documents">, ExpectedThread>>;
  document: { id: string; slug: string; name: string };
  repeated: { node: ExpectedNode; quote: string; occurrence: number };
  reply: { root: ExpectedNode; quoted: ExpectedNode; quote: string; block: string };
  message: { root: ExpectedNode; reply: ExpectedNode; quote: string; block: string };
  agent: ExpectedThread;
  suggestion: ExpectedThread;
  nodeTargets?: readonly (ExpectedNode & { route: string })[];
  excluded?: readonly ExpectedNode[];
}
export interface CanonicalFixture {
  members: readonly (ExpectedNode & { parents: readonly string[] })[];
  memo: ExpectedNode;
  callout: ExpectedNode;
  daemonMessage: ExpectedNode;
  criteria: readonly ExpectedNode[];
  readings: readonly ExpectedNode[];
  childChecks: readonly (ExpectedCheck & { issue: string })[];
  childTasks: readonly ExpectedTask[];
  criterionTargets: readonly ExpectedNode[];
  lensTargets: readonly (ExpectedNode & {
    issue: string;
    reference: string;
    view: View;
    document?: string;
  })[];
  foreignView: { key: string; target: ExpectedNode };
  nodes: Readback;
  version: Readback;
  approval: Readback;
  criterionWrite: { method: string; path: string; author: string };
  refuseCriterion: ProductWrite;
  deleteLensTarget: ProductWrite;
}

export interface FolderAudit {
  readyHead: string;
  mergingHead: string;
  comparedHead: string;
  lastPushAt: string;
  readyAt: string;
  comparedAt: string;
  enqueuedAt: string;
  readyRecord: string;
  comparisonRecord: string;
}

export interface FolderUse {
  parentUsedAt: string;
  ownerUsedAt: string;
  parentRecord: string;
  ownerRecord: string;
  resources: number;
}

export interface ExpectedNode {
  /** Canonical store identity, never a document URL or a document-local block id. */
  id: string;
  kind: string;
  words: string;
  parent?: string;
  /** Stored document block id, separate from the store identity and authored reference. */
  block?: string;
  /** Actual document UUID from a product receipt or artifact metadata read. */
  artifactId?: string;
  /** Stored artifact slug for an explicitly pinned legacy renderer. */
  slug?: string;
  /** Authored Dispatch URL; never reconstructed from the store identity. */
  reference?: string;
  author?: string;
  time?: string;
  state?: string;
  variant?: string;
  actions?: readonly string[];
}

/** The wire read, not the client's outline model. Context members retain their source facts. */
export interface OutlineNode {
  id: string;
  block_id?: string;
  document?: { artifact_id: string; slug: string; position?: number };
  kind: string;
  supertag: string;
  role: "tree" | "query" | "context";
  parent: { id: string; kind: string } | null;
  author: readonly { id: string; kind: string }[];
  state: string;
  visibility: string;
  text: string;
  made_at: string | null;
  attributes: Readonly<Record<string, unknown>>;
  memo?: boolean;
  issue?: string;
  status?: string;
  decision?: { text_sha256: string; waiting_review: boolean };
}

export interface OutlineRead {
  issue: string;
  view: string;
  nodes: readonly OutlineNode[];
  tuples: readonly {
    kind: string;
    from: { id: string; kind: string };
    to: { id: string; kind: string };
  }[];
  counts?: Readonly<Record<string, number | null>>;
  cursor: string | null;
  comments_before: string | null;
  remaining: number | null;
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
  /** The missing fixture's named Verification cut, the `number` of the Version that
   *  `POST /api/v1/artifacts/{id}/versions` answered, and the one check the seed rewrote after it:
   *  its canonical identity (its document's `ref_key`, `#`, its stored block id), its document,
   *  and its whole words at the cut and after it. */
  missingEvidence?: {
    cut: number;
    check: Required<Pick<ExpectedNode, "id" | "block" | "artifactId" | "slug">>;
    atCut: string;
    afterCut: string;
  };
  plan?: {
    artifact: { id: string; slug: string };
    tasks: readonly ExpectedTask[];
    chain: readonly string[];
    cycle: readonly string[];
    descendant: ExpectedTask;
    overtaken: readonly string[];
    /** Actual producer-returned tasks with exact stored sizes and their document identities.
     *  Undefined means no producer; any supplied list, including an empty one, must be checked. */
    storedSizes?: readonly (ExpectedTask & { artifactId: string; size: string })[];
  };
  documents?: {
    resources: readonly {
      id: string;
      slug: string;
      name: string;
      kind: string;
      changedAt: string;
      versions: readonly number[];
    }[];
    total: number;
  };
  boundary?: { at: string; over: string; long: string };
  lenses?: {
    records: readonly ExpectedLens[];
    risks: readonly (ExpectedNode & {
      lens: string;
      warning: string;
      prevention: string;
      checks: readonly string[];
    })[];
    constraints: readonly (ExpectedNode & { reference: string })[];
    chain?: readonly ExpectedLens[];
  };
  canonical?: CanonicalFixture;
  folderAudit?: FolderAudit;
  folderUse?: FolderUse;
  detailsBaseline?: readonly { label: string; x: number; width: number }[];
  readings?: readonly ExpectedNode[];
  children?: {
    direct: readonly { key: string; title: string; status: string }[];
    otherKey: string;
    progress: {
      directDone: number;
      directTotal: number;
      subtreeDone: number;
      subtreeTotal: number;
    };
  };
  nodeStates?: {
    proposed: readonly ExpectedNode[];
    overtaken: readonly ExpectedNode[];
    reserved: ExpectedNode;
    visibleChild: ExpectedNode;
    visibleAncestor: string;
  };
  decisionNodes?: {
    person: ExpectedNode;
    restating: ExpectedNode & { ask: string; comment: ExpectedNode };
    additional: ExpectedNode;
    loose: ExpectedNode;
    paged: readonly ExpectedNode[];
  };
  outlineTotals?: { spec: number; verification: number; decisions: number };
  graphEditing?: GraphEditingFixture;
  nodeEditor?: NodeEditorFixture;
  margin?: MarginFixture;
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
  /** Fault injection is allowed only when the caller explicitly identifies an isolated stack. */
  mode?: "isolated" | "production";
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
  constructor(
    readonly row: number,
    message = `pending: capability ledger row ${row} not ready`
  ) {
    super(message);
    this.name = "PendingCapability";
  }
}
